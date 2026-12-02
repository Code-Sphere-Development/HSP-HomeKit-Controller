package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// recSink records what the plugin reports.
type recSink struct {
	mu      sync.Mutex
	devices map[string]pluginsdk.Device
	removed []string
	states  map[string]rec
	history []string
	logs    []string
}

type rec struct {
	avail  pluginsdk.Availability
	reason string
	state  map[string]any
}

func newRecSink() *recSink {
	return &recSink{devices: map[string]pluginsdk.Device{}, states: map[string]rec{}}
}

func (r *recSink) UpsertDevice(d pluginsdk.Device) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices[d.ExternalID] = d
	return nil
}

func (r *recSink) RemoveDevice(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.devices, id)
	r.removed = append(r.removed, id)
	return nil
}

func (r *recSink) StateWithReason(id string, a pluginsdk.Availability, reason string, rep any) error {
	var m map[string]any
	if rep != nil {
		b, _ := json.Marshal(rep)
		_ = json.Unmarshal(b, &m)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states[id] = rec{a, reason, m}
	r.history = append(r.history, id)
	return nil
}

func (r *recSink) Logf(level, format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, level+": "+sprintf(format, args...))
}

func (r *recSink) get(id string) (rec, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	x, ok := r.states[id]
	return x, ok
}

func (r *recSink) logText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.logs, "\n")
}

func (r *recSink) hasDevice(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.devices[id]
	return ok
}

func (r *recSink) stateIs(id string, key string, want any) bool {
	x, ok := r.get(id)
	if !ok || x.avail != pluginsdk.Available {
		return false
	}
	b1, _ := json.Marshal(x.state[key])
	b2, _ := json.Marshal(want)
	return string(b1) == string(b2)
}

type testEnv struct {
	h   *handler
	out *recSink
	acc *fakeAccessory
	dir string
}

func startEnv(t *testing.T, db []map[string]any, pairIt bool) *testEnv {
	t.Helper()
	acc := newFakeAccessory(t, "123-45-678", db)
	dir := t.TempDir()
	out := newRecSink()
	h := &handler{dataDir: dir, bMin: 20 * time.Millisecond, bMax: 100 * time.Millisecond,
		browse: func(context.Context) ([]found, error) { return nil, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		for _, s := range h.sessionList() {
			s.stop()
		}
	})
	if err := h.start(ctx, out, nil); err != nil {
		t.Fatal(err)
	}
	h.poll.Store(100) // ms
	env := &testEnv{h: h, out: out, acc: acc, dir: dir}
	if pairIt {
		env.pair(t, "Test")
	}
	return env
}

func (e *testEnv) pair(t *testing.T, name string) json.RawMessage {
	t.Helper()
	host, port := e.acc.addr()
	res, err := e.h.Action(context.Background(), "pair", mustJSON(map[string]any{"id": e.acc.id, "name": name, "host": host, "port": port, "code": "12345678"}))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func errCode(err error) string {
	if e, ok := err.(*pluginsdk.Error); ok {
		return e.Code
	}
	return ""
}

func (e *testEnv) cmd(t *testing.T, capID, name string, args map[string]any) error {
	t.Helper()
	return e.h.Command(context.Background(), capID, name, args)
}

const lampDev = "hk-aabbcc112233-1"

func TestPairingCreatesDevices(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	waitFor(t, "device", func() bool { return e.out.hasDevice(lampDev) })
	d := e.out.devices[lampDev]
	if d.Name != "Stehlampe" || d.Manufacturer != "Acme" || d.Model != "Model X" || len(d.Identifiers) != 1 {
		t.Fatalf("device %+v", d)
	}
	keys := map[string]pluginsdk.Capability{}
	for _, c := range d.Capabilities {
		keys[c.Key] = c
	}
	if keys["light"].Type != pluginsdk.TypeLight || keys["outlet"].Type != pluginsdk.TypeSwitch || keys["outlet"].DisplayHint != "outlet" {
		t.Fatalf("caps %+v", keys)
	}
	if keys["outlet"].Diagnostic || len(d.Capabilities) != 2 {
		t.Errorf("unexpected capabilities: %d", len(d.Capabilities))
	}
	modes := keys["light"].Attributes["color_modes"].([]string)
	if len(modes) != 2 || keys["light"].Attributes["min_kelvin"] != float64(2000) || keys["light"].Attributes["max_kelvin"] != float64(6536) {
		t.Errorf("attrs %+v", keys["light"].Attributes)
	}
	waitFor(t, "state", func() bool { return e.out.stateIs(lampDev+".light", "brightness", 40) })
	st, _ := e.out.get(lampDev + ".light")
	if st.state["on"] != false || st.state["color_temp"] != float64(4000) || st.state["color"] == nil {
		t.Errorf("state %+v", st.state)
	}
	// persisted, 0600, no code in it
	raw, err := os.ReadFile(filepath.Join(e.dir, storeFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "123-45-678") || strings.Contains(string(raw), "12345678") {
		t.Error("setup code stored")
	}
	fi, _ := os.Stat(filepath.Join(e.dir, storeFile))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
}

func TestLightCommands(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	id := lampDev + ".light"
	waitFor(t, "state", func() bool { return e.out.stateIs(id, "on", false) })
	if err := e.cmd(t, id, "turn_on", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "on", func() bool { return e.out.stateIs(id, "on", true) })
	if err := e.cmd(t, id, "set_brightness", map[string]any{"value": 75.0}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bri", func() bool { return e.out.stateIs(id, "brightness", 75) })
	if err := e.cmd(t, id, "set_color_temp", map[string]any{"kelvin": 2500.0}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "ct", func() bool { return e.out.stateIs(id, "color_temp", 2500) })
	if err := e.cmd(t, id, "set_color", map[string]any{"rgb": "#ff0000"}); err != nil {
		t.Fatal(err)
	}
	if e.acc.value(1, 13) != float64(0) || e.acc.value(1, 14) != float64(100) {
		t.Errorf("hue/sat = %v/%v", e.acc.value(1, 13), e.acc.value(1, 14))
	}
	if err := e.cmd(t, id, "toggle", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "off", func() bool { return e.out.stateIs(id, "on", false) })
	if err := e.cmd(t, id, "set_brightness", map[string]any{"value": "x"}); errCode(err) != "invalid_args" {
		t.Errorf("err = %v", err)
	}
	if err := e.cmd(t, id, "set_color", map[string]any{"rgb": "red"}); errCode(err) != "invalid_args" {
		t.Errorf("err = %v", err)
	}
	if err := e.cmd(t, id, "explode", nil); errCode(err) != "unsupported" {
		t.Errorf("err = %v", err)
	}
	if err := e.cmd(t, "nope", "turn_on", nil); errCode(err) != "unknown_capability" {
		t.Errorf("err = %v", err)
	}
	// outlet
	if err := e.cmd(t, lampDev+".outlet", "turn_off", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "outlet off", func() bool { return e.out.stateIs(lampDev+".outlet", "on", false) })
}

func TestEventsUpdateState(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	id := lampDev + ".light"
	waitFor(t, "state", func() bool { return e.out.stateIs(id, "on", false) })
	waitFor(t, "subscriptions", func() bool {
		e.acc.mu.Lock()
		defer e.acc.mu.Unlock()
		for c := range e.acc.conns {
			if len(c.subs) >= 6 {
				return true
			}
		}
		return false
	})
	e.acc.setValue(1, 11, true) // somebody switched the lamp
	waitFor(t, "event", func() bool { return e.out.stateIs(id, "on", true) })
}

func TestWriteRefused(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	waitFor(t, "state", func() bool { return e.out.stateIs(lampDev+".light", "on", false) })
	e.acc.mu.Lock()
	e.acc.writeErr = -70402
	e.acc.mu.Unlock()
	if err := e.cmd(t, lampDev+".light", "turn_on", nil); errCode(err) != "device_error" {
		t.Errorf("err = %v", err)
	}
}

func TestPollingWithoutEvents(t *testing.T) {
	e := startEnv(t, lampDB(), false)
	e.acc.noEvents = true
	e.pair(t, "Test")
	id := lampDev + ".light"
	waitFor(t, "state", func() bool { return e.out.stateIs(id, "on", false) })
	e.acc.mu.Lock()
	e.acc.vals[charRef{1, 11}] = true // no event is sent
	e.acc.mu.Unlock()
	waitFor(t, "poll", func() bool { return e.out.stateIs(id, "on", true) })
}

func TestUnavailableAndReconnect(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	id := lampDev + ".light"
	waitFor(t, "state", func() bool { return e.out.stateIs(id, "on", false) })
	e.acc.mu.Lock()
	e.acc.dropAll = true
	e.acc.mu.Unlock()
	e.acc.dropConnections()
	waitFor(t, "unavailable", func() bool {
		x, _ := e.out.get(id)
		return x.avail == pluginsdk.Unavailable && x.reason == pluginsdk.ReasonNoResponse && x.state == nil
	})
	if err := e.cmd(t, id, "turn_on", nil); errCode(err) != "unavailable" {
		t.Errorf("err = %v", err)
	}
	// one warning for the whole outage, not one per attempt
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(e.out.logText(), "not reachable"); n != 1 {
		t.Errorf("%d warnings: %s", n, e.out.logText())
	}
	e.acc.mu.Lock()
	e.acc.dropAll = false
	e.acc.mu.Unlock()
	waitFor(t, "available again", func() bool { return e.out.stateIs(id, "on", false) })
	if !strings.Contains(e.out.logText(), "connected") {
		t.Error("no info about the reconnect")
	}
	list, _ := e.h.Action(context.Background(), "list", nil)
	if !strings.Contains(string(list), `"connected":true`) {
		t.Errorf("list: %s", list)
	}
}

func TestRestartKeepsPairing(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	waitFor(t, "device", func() bool { return e.out.hasDevice(lampDev) })
	// a second handler with the same data directory uses the stored keys
	out2 := newRecSink()
	h2 := &handler{dataDir: e.dir, bMin: 20 * time.Millisecond, browse: func(context.Context) ([]found, error) { return nil, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		for _, s := range h2.sessionList() {
			s.stop()
		}
	}()
	if err := h2.start(ctx, out2, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "device after restart", func() bool { return out2.hasDevice(lampDev) })
	if e.acc.pairedCount() != 1 {
		t.Error("restart paired again")
	}
}

func TestPairErrors(t *testing.T) {
	e := startEnv(t, lampDB(), false)
	host, port := e.acc.addr()
	pay := func(m map[string]any) json.RawMessage {
		base := map[string]any{"id": e.acc.id, "name": "X", "host": host, "port": port, "code": "12345678"}
		for k, v := range m {
			base[k] = v
		}
		return mustJSON(base)
	}
	for _, c := range []struct {
		p    map[string]any
		code string
	}{
		{map[string]any{"code": "1234"}, "bad_code"},
		{map[string]any{"code": "87654321"}, "wrong_code"},
		{map[string]any{"host": "8.8.8.8"}, "bad_host"},
		{map[string]any{"host": "example.com/x"}, "bad_host"},
		{map[string]any{"port": 0}, "bad_host"},
	} {
		_, err := e.h.Action(context.Background(), "pair", pay(c.p))
		if errCode(err) != c.code {
			t.Errorf("%v: err %v, want %s", c.p, err, c.code)
		}
	}
	if _, err := e.h.Action(context.Background(), "pair", pay(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Action(context.Background(), "pair", pay(nil)); errCode(err) != "already_added" {
		t.Errorf("second pairing: %v", err)
	}
	if _, err := e.h.Action(context.Background(), "nope", nil); errCode(err) != "unknown_action" {
		t.Errorf("err = %v", err)
	}
}

func TestSecretsNeverLeak(t *testing.T) {
	e := startEnv(t, lampDB(), false)
	res := e.pair(t, "Test")
	waitFor(t, "device", func() bool { return e.out.hasDevice(lampDev) })
	list, _ := e.h.Action(context.Background(), "list", nil)
	_ = e.cmd(t, lampDev+".light", "turn_on", nil)
	raw, _ := os.ReadFile(filepath.Join(e.dir, storeFile))
	var l storedList
	_ = json.Unmarshal(raw, &l)
	p := l.Pairings[0]
	everything := string(res) + string(list) + e.out.logText()
	e.out.mu.Lock()
	b, _ := json.Marshal(e.out.devices)
	st, _ := json.Marshal(e.out.states)
	e.out.mu.Unlock()
	everything += string(b) + string(st)
	for _, secret := range []string{p.ControllerKey, p.AccessoryLTPK, "12345678", "123-45-678"} {
		if strings.Contains(everything, secret) {
			t.Errorf("secret %q leaked", secret[:4])
		}
	}
}

func TestRemoveUnpairsAndDeletes(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	waitFor(t, "device", func() bool { return e.out.hasDevice(lampDev) })
	res, err := e.h.Action(context.Background(), "remove", mustJSON(map[string]any{"id": e.acc.id}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res), `"unpaired":true`) || e.acc.pairedCount() != 0 {
		t.Errorf("res %s paired %d", res, e.acc.pairedCount())
	}
	if e.out.hasDevice(lampDev) {
		t.Error("device not removed")
	}
	list, _, _ := store{e.dir}.load()
	if len(list) != 0 {
		t.Errorf("store still has %d pairings", len(list))
	}
	if _, err := e.h.Action(context.Background(), "remove", mustJSON(map[string]any{"id": e.acc.id})); errCode(err) != "not_found" {
		t.Errorf("err = %v", err)
	}
}

func TestRemoveWhileUnreachable(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	waitFor(t, "device", func() bool { return e.out.hasDevice(lampDev) })
	e.acc.close()
	res, err := e.h.Action(context.Background(), "remove", mustJSON(map[string]any{"id": e.acc.id}))
	if err != nil || !strings.Contains(string(res), `"unpaired":false`) {
		t.Fatalf("res %s err %v", res, err)
	}
	if list, _, _ := (store{e.dir}).load(); len(list) != 0 {
		t.Error("pairing kept")
	}
}

func TestDiscoverMarksAdded(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	e.h.browse = func(context.Context) ([]found, error) {
		return []found{{ID: "ZZ:00", Name: "b-free", Host: "192.168.1.5", Port: 1, Pairable: true},
			{ID: e.acc.id, Name: "A-added", Host: "192.168.1.6", Port: 2}}, nil
	}
	res, err := e.h.Action(context.Background(), "discover", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Devices []struct {
			ID    string `json:"id"`
			Added bool   `json:"added"`
		} `json:"devices"`
	}
	_ = json.Unmarshal(res, &out)
	if len(out.Devices) != 2 || !out.Devices[0].Added || out.Devices[1].Added {
		t.Errorf("%s", res)
	}
}

func TestAddressRefreshedByMDNS(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	id := lampDev + ".light"
	waitFor(t, "state", func() bool { return e.out.stateIs(id, "on", false) })
	host, port := e.acc.addr()
	// wrong stored address, the mDNS lookup knows the right one
	for _, s := range e.h.sessionList() {
		s.mu.Lock()
		s.p.Port = 1
		s.mu.Unlock()
	}
	e.h.browse = func(context.Context) ([]found, error) {
		return []found{{ID: e.acc.id, Name: "x", Host: host, Port: port}}, nil
	}
	e.h.browseMu.Lock()
	e.h.browseAt = time.Time{}
	e.h.browseMu.Unlock()
	e.acc.dropConnections()
	waitFor(t, "reconnect", func() bool {
		for _, s := range e.h.sessionList() {
			if s.info()["connected"] == true {
				return true
			}
		}
		return false
	})
	list, _, _ := store{e.dir}.load()
	if len(list) != 1 || list[0].Port != port {
		t.Errorf("address not persisted: %+v", list)
	}
}

func TestHouseMapping(t *testing.T) {
	e := startEnv(t, houseDB(), true)
	want := map[string][]string{
		"hk-aabbcc112233-2": {"climate", "humidity"},
		"hk-aabbcc112233-3": {"lock", "battery", "low_battery"},
		"hk-aabbcc112233-4": {"cover"},
		"hk-aabbcc112233-5": {"motion", "contact", "button", "diag.40.41"},
	}
	waitFor(t, "devices", func() bool {
		for id := range want {
			if !e.out.hasDevice(id) {
				return false
			}
		}
		return true
	})
	if e.out.hasDevice("hk-aabbcc112233-1") {
		t.Error("the bridge itself became a device")
	}
	for id, keys := range want {
		var got []string
		for _, c := range e.out.devices[id].Capabilities {
			got = append(got, c.Key)
		}
		if strings.Join(got, ",") != strings.Join(keys, ",") {
			t.Errorf("%s caps %v, want %v", id, got, keys)
		}
	}
	for _, c := range e.out.devices["hk-aabbcc112233-5"].Capabilities {
		if (c.Key == "diag.40.41") != c.Diagnostic {
			t.Errorf("%s diagnostic = %v", c.Key, c.Diagnostic)
		}
	}
	clim := "hk-aabbcc112233-2.climate"
	waitFor(t, "climate", func() bool { return e.out.stateIs(clim, "mode", "heat") })
	st, _ := e.out.get(clim)
	if st.state["target_temperature"] != 21.0 || st.state["current_temperature"] != 20.5 || st.state["hvac_action"] != "heating" {
		t.Errorf("climate %+v", st.state)
	}
	if err := e.cmd(t, clim, "set_target_temperature", map[string]any{"value": 40.0}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "clamped", func() bool { return e.out.stateIs(clim, "target_temperature", 30) })
	if err := e.cmd(t, clim, "set_mode", map[string]any{"mode": "cool"}); errCode(err) != "invalid_args" {
		t.Errorf("cool is not valid on this thermostat: %v", err)
	}
	if err := e.cmd(t, clim, "set_mode", map[string]any{"mode": "auto"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "auto", func() bool { return e.out.stateIs(clim, "mode", "auto") })

	lock := "hk-aabbcc112233-3.lock"
	waitFor(t, "locked", func() bool { return e.out.stateIs(lock, "locked", true) })
	if err := e.cmd(t, lock, "unlock", nil); err != nil {
		t.Fatal(err)
	}
	if e.acc.value(3, 12) != float64(0) {
		t.Errorf("target state %v", e.acc.value(3, 12))
	}
	e.acc.setValue(3, 11, 0.0)
	waitFor(t, "unlocked", func() bool { return e.out.stateIs(lock, "locked", false) })
	e.acc.setValue(3, 11, 2.0) // jammed: no value
	waitFor(t, "jammed", func() bool {
		x, _ := e.out.get(lock)
		return x.avail == pluginsdk.Available && x.state == nil
	})
	if e.out.stateIs("hk-aabbcc112233-3.battery", "value", 80) == false {
		t.Error("battery level")
	}

	cover := "hk-aabbcc112233-4.cover"
	waitFor(t, "cover", func() bool { return e.out.stateIs(cover, "position", 100) })
	if err := e.cmd(t, cover, "set_position", map[string]any{"value": 30.0}); err != nil {
		t.Fatal(err)
	}
	if e.acc.value(4, 12) != float64(30) {
		t.Errorf("target %v", e.acc.value(4, 12))
	}
	if err := e.cmd(t, cover, "stop", nil); err != nil {
		t.Fatal(err)
	}
	if e.acc.value(4, 14) != true {
		t.Error("hold position not written")
	}

	e.acc.setValue(5, 11, true)
	waitFor(t, "motion", func() bool { return e.out.stateIs("hk-aabbcc112233-5.motion", "on", true) })
	e.acc.setValue(5, 21, 1.0)
	waitFor(t, "contact open", func() bool { return e.out.stateIs("hk-aabbcc112233-5.contact", "on", true) })

	btn := "hk-aabbcc112233-5.button"
	e.acc.fire(5, 31, 0.0)
	waitFor(t, "press", func() bool {
		x, _ := e.out.get(btn)
		return x.state["event"] == "press"
	})
	first, _ := e.out.get(btn)
	e.acc.fire(5, 31, 2.0)
	waitFor(t, "long press", func() bool {
		x, _ := e.out.get(btn)
		return x.state["event"] == "long_press" && x.state["seq"].(float64) > first.state["seq"].(float64)
	})
	waitFor(t, "diag", func() bool { return e.out.stateIs("hk-aabbcc112233-5.diag.40.41", "value", 3.5) })
}

func TestConfig(t *testing.T) {
	for in, want := range map[string]int{"": 30, "null": 30, `{}`: 30, `{"poll_seconds": 5}`: 5, `{"poll_seconds": 3600}`: 3600} {
		cfg, err := parseConfig(json.RawMessage(in))
		if err != nil || cfg.PollSeconds != want {
			t.Errorf("%q -> %+v %v", in, cfg, err)
		}
	}
	for _, bad := range []string{`{"poll_seconds": 4}`, `{"poll_seconds": 3601}`, `[`, `{"poll_seconds":"x"}`} {
		if _, err := parseConfig(json.RawMessage(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func newTestSession(t *testing.T, e *testEnv) *session {
	t.Helper()
	l := e.h.sessionList()
	if len(l) != 1 {
		t.Fatalf("%d sessions", len(l))
	}
	return l[0]
}

// An mDNS answer with a public address is ignored.
func TestMDNSPublicAddressIgnored(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	s := newTestSession(t, e)
	waitFor(t, "connected", func() bool { return s.info()["connected"] == true })
	e.h.browse = func(context.Context) ([]found, error) {
		return []found{{ID: e.acc.id, Name: "x", Host: "8.8.8.8", Port: 51827}}, nil
	}
	e.h.browseMu.Lock()
	e.h.browseAt = time.Time{}
	e.h.browseMu.Unlock()
	s.reresolve(context.Background())
	s.mu.Lock()
	cand := s.cand
	s.mu.Unlock()
	if cand != nil {
		t.Errorf("public address became a candidate: %+v", cand)
	}
}

// A new address is stored only after pair-verify with the stored keys: an
// impostor on a local address (it does not know our pairing) is not kept.
func TestAddressPersistedOnlyAfterVerify(t *testing.T) {
	e := startEnv(t, lampDB(), true)
	s := newTestSession(t, e)
	waitFor(t, "connected", func() bool { return s.info()["connected"] == true })
	origHost, origPort := e.acc.addr()
	impostor := newFakeAccessory(t, "123-45-678", lampDB()) // no pairing with us
	ih, ip := impostor.addr()
	e.h.browse = func(context.Context) ([]found, error) {
		return []found{{ID: e.acc.id, Name: "x", Host: ih, Port: ip}}, nil
	}
	e.h.browseMu.Lock()
	e.h.browseAt = time.Time{}
	e.h.browseMu.Unlock()
	e.acc.mu.Lock()
	e.acc.dropAll = true
	e.acc.mu.Unlock()
	e.acc.dropConnections()
	waitFor(t, "candidate tried", func() bool {
		x := s.info()
		return x["connected"] == false
	})
	time.Sleep(300 * time.Millisecond)
	list, _, _ := store{e.dir}.load()
	if len(list) != 1 || list[0].Port != origPort || list[0].Host != origHost {
		t.Errorf("unverified address persisted: %+v", list)
	}
	if impostor.pairedCount() != 0 {
		t.Error("impostor paired")
	}
	// now the real accessory answers on a different port: verified, so stored
	e.acc.mu.Lock()
	e.acc.dropAll = false
	e.acc.mu.Unlock()
	e.h.browse = func(context.Context) ([]found, error) {
		return []found{{ID: e.acc.id, Name: "x", Host: origHost, Port: origPort}}, nil
	}
	e.h.browseMu.Lock()
	e.h.browseAt = time.Time{}
	e.h.browseMu.Unlock()
	s.mu.Lock()
	s.p.Port = 1
	s.mu.Unlock()
	stale, _, _ := store{e.dir}.load()
	stale[0].Port = 1
	if err := (store{e.dir}).save(stale); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "reconnected", func() bool { return s.info()["connected"] == true })
	list, _, _ = store{e.dir}.load()
	if len(list) != 1 || list[0].Port != origPort {
		t.Errorf("verified address not persisted: %+v", list)
	}
}
