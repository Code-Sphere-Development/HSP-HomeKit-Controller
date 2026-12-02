package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readTexts(t *testing.T) map[string]map[string]string {
	t.Helper()
	texts := map[string]map[string]string{}
	for _, lang := range []string{"de", "en"} {
		b, err := os.ReadFile(filepath.Join("plugin", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		tx := map[string]string{}
		if err := json.Unmarshal(b, &tx); err != nil {
			t.Fatal(err)
		}
		texts[lang] = tx
	}
	return texts
}

func readPage(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "homekit-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestManifest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := string(raw)
	got := map[string]string{}
	for _, line := range strings.Split(manifest, "\n") {
		line, _, _ = strings.Cut(line, "#")
		k, v, ok := strings.Cut(line, ":")
		if ok && !strings.HasPrefix(k, " ") {
			got[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	for k, v := range map[string]string{"id": "homekit", "name": "{de: HomeKit-Geräte, en: HomeKit devices}", "protocol": "1",
		"executable": "plugin-homekit", "config_schema": "schema.json", "translations": "i18n"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(got["version"]) {
		t.Errorf("version %q", got["version"])
	}
	for _, k := range []string{"builtin", "needs", "provides"} {
		if _, ok := got[k]; ok {
			t.Errorf("unexpected %s", k)
		}
	}
	for _, want := range []string{"element: homekit-page", "element: homekit-add-page", "script: ui/homekit-page.js", "add_device:", "page: add"} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if n := strings.Count(manifest, "min: admin"); n != 6 { // 2 pages + 4 actions
		t.Errorf("%d admin-only entries, want 6", n)
	}
	for _, bad := range []string{"min: control", "min: view"} {
		if strings.Contains(manifest, bad) {
			t.Errorf("manifest has %q", bad)
		}
	}
	for _, a := range []string{"discover", "pair", "list", "remove"} {
		if !strings.Contains(manifest, "{id: "+a+", min: admin}") {
			t.Errorf("action %s missing or not admin-only", a)
		}
	}
}

func TestSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Type       string `json:"type"`
		Properties map[string]struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			Default any    `json:"default"`
			Min     *int   `json:"minimum"`
			Max     *int   `json:"maximum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	p := s.Properties["poll_seconds"]
	if s.Type != "object" || len(s.Properties) != 1 || p.Type != "integer" || p.Min == nil || *p.Min != minPollSeconds ||
		p.Max == nil || *p.Max != maxPollSeconds || p.Default != float64(defaultPollSeconds) {
		t.Errorf("schema %+v", s)
	}
	for lang, tx := range readTexts(t) {
		if tx[p.Title] == "" {
			t.Errorf("%s: no text for %s", lang, p.Title)
		}
	}
}

func TestTextsComplete(t *testing.T) {
	texts := readTexts(t)
	for k, v := range texts["de"] {
		if v == "" || texts["en"][k] == "" {
			t.Errorf("key %s: de %q, en %q", k, v, texts["en"][k])
		}
	}
	for k := range texts["en"] {
		if texts["de"][k] == "" {
			t.Errorf("key %s missing in de", k)
		}
	}
}

var pageKey = regexp.MustCompile(`'(homekit\.(?:ui|add|val|err)\.[a-z_.]+)'`)

// Every text key the page uses exists in both languages and none is stale.
func TestPageTextKeysBothWays(t *testing.T) {
	js := readPage(t)
	used := map[string]bool{}
	for _, m := range pageKey.FindAllStringSubmatch(js, -1) {
		used[m[1]] = true
	}
	if len(used) < 40 {
		t.Fatalf("found only %d keys", len(used))
	}
	for lang, tx := range readTexts(t) {
		for k := range used {
			if tx[k] == "" {
				t.Errorf("%s: no text for %s", lang, k)
			}
		}
		for k := range tx {
			dynamic := strings.HasPrefix(k, "homekit.err.") || strings.HasPrefix(k, "homekit.config.")
			if !used[k] && !dynamic {
				t.Errorf("%s: key %s is not used by the page", lang, k)
			}
		}
	}
}

// Every error code the plugin can answer with has a text.
func TestErrorCodesHaveTexts(t *testing.T) {
	src := ""
	for _, f := range []string{"actions.go", "hapconn.go"} {
		b, _ := os.ReadFile(f)
		src += string(b)
	}
	codes := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:Errorf|newPairErr)\("([a-z_]+)"`).FindAllStringSubmatch(src, -1) {
		codes[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`return "([a-z_]+)"`).FindAllStringSubmatch(src, -1) {
		codes[m[1]] = true
	}
	for _, c := range []string{"bad_code", "wrong_code", "busy", "already_added", "unreachable"} {
		if !codes[c] {
			t.Errorf("expected code %s not found in the source", c)
		}
	}
	delete(codes, "unknown_action")
	for lang, tx := range readTexts(t) {
		for c := range codes {
			if tx["homekit.err."+c] == "" {
				t.Errorf("%s: no text for error code %s", lang, c)
			}
		}
	}
}

// The page runs in a sandboxed iframe (allow-scripts only, opaque origin).
func TestPageWorksInSandbox(t *testing.T) {
	js := readPage(t)
	for _, bad := range []string{"createElement('form'", "el('form'", "addEventListener('submit'", "window.top", "window.parent", "parent.",
		"XMLHttpRequest", "localStorage", "document.cookie", "innerHTML"} {
		if strings.Contains(js, bad) {
			t.Errorf("page uses %q, which does not work or is unsafe in the sandbox", bad)
		}
	}
	if n := strings.Count(js, "fetch("); n != 1 || !strings.Contains(js, "window.origin === 'null'") {
		t.Errorf("%d fetch calls, the only one must be the text fallback guarded against the sandbox", n)
	}
	if !strings.Contains(js, "window.smarthome.t") || strings.Index(js, "window.smarthome.t") > strings.Index(js, "texts[key]") {
		t.Error("window.smarthome.t must be asked before the fallback texts")
	}
	if !strings.Contains(js, "type: 'button'") || !strings.Contains(js, "ev.key === 'Enter'") {
		t.Error("buttons must be type=button and Enter handled by hand")
	}
	for _, call := range regexp.MustCompile(`call\('(\w+)'`).FindAllStringSubmatch(js, -1) {
		switch call[1] {
		case "list", "remove", "discover", "pair":
		default:
			t.Errorf("page calls action %q", call[1])
		}
	}
}
