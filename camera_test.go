package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const camDev = "hk-aabbcc112233-1"

func startCamera(t *testing.T) *testEnv {
	t.Helper()
	homekitAllowLoopback = true // the fake accessory is on loopback
	t.Cleanup(func() { homekitAllowLoopback = false })
	e := startEnv(t, cameraDB(), true)
	waitFor(t, "camera device", func() bool { return e.out.hasDevice(camDev) })
	waitFor(t, "camera online", func() bool { _, ok := e.out.get(camDev + ".camera"); return ok })
	return e
}

func TestCameraServiceMapping(t *testing.T) {
	e := startCamera(t)
	e.out.mu.Lock()
	d := e.out.devices[camDev]
	e.out.mu.Unlock()
	caps := map[string]pluginsdk.Capability{}
	for _, c := range d.Capabilities {
		caps[c.Key] = c
	}
	if caps["camera"].Type != pluginsdk.TypeCamera || caps["camera"].Name != "Kamera" {
		t.Fatalf("camera: %+v", caps["camera"])
	}
	if c := caps["camera_active"]; c.Type != pluginsdk.TypeSwitch || c.Name != "Kamera aktiv" || !c.ConfirmsState {
		t.Fatalf("camera_active: %+v", c)
	}
	if caps["motion"].Type != pluginsdk.TypeBinarySensor || caps["doorbell"].Type != pluginsdk.TypeEvent {
		t.Fatalf("motion/doorbell: %+v %+v", caps["motion"], caps["doorbell"])
	}
	// The stream management characteristics (iids 11-14) are not shown as
	// diagnostics.
	for k := range caps {
		if strings.HasPrefix(k, "diag.10.") {
			t.Errorf("stream management shown as diagnostic: %s", k)
		}
	}
	waitFor(t, "active state", func() bool { return e.out.stateIs(camDev+".camera_active", "on", true) })
	if err := e.cmd(t, camDev+".camera_active", "turn_off", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "inactive", func() bool { return e.out.stateIs(camDev+".camera_active", "on", false) })
}

func TestCameraSnapshot(t *testing.T) {
	e := startCamera(t)
	img, ct, err := e.h.Snapshot(context.Background(), camDev+".camera")
	if err != nil || ct != "image/jpeg" || len(img) < 4 || img[0] != 0xFF || img[1] != 0xD8 {
		t.Fatalf("snapshot: %v %q %x", err, ct, img)
	}
	e.acc.mu.Lock()
	reqs := e.acc.resReqs
	e.acc.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("%d resource requests", len(reqs))
	}
	var body map[string]any
	if err := json.Unmarshal(reqs[0], &body); err != nil {
		t.Fatal(err)
	}
	if body["resource-type"] != "image" || body["image-width"] != float64(snapshotWidth) || body["image-height"] != float64(snapshotHeight) || body["aid"] != float64(1) {
		t.Fatalf("request body %s", reqs[0])
	}
}

func TestCameraSnapshotErrors(t *testing.T) {
	e := startCamera(t)
	set := func(status string, body []byte) {
		e.acc.mu.Lock()
		e.acc.resStatus, e.acc.resBody = status, body
		e.acc.mu.Unlock()
	}
	set("500 Internal Server Error", []byte(`{"status":-70412}`))
	if _, _, err := e.h.Snapshot(context.Background(), camDev+".camera"); errCode(err) != "device_error" {
		t.Errorf("refused: %v", err)
	}
	set("", []byte("<html>not an image</html>"))
	if _, _, err := e.h.Snapshot(context.Background(), camDev+".camera"); errCode(err) != "device_error" {
		t.Errorf("no jpeg: %v", err)
	}
	if _, _, err := e.h.Snapshot(context.Background(), camDev+".motion"); errCode(err) != "unknown_capability" {
		t.Errorf("not a camera: %v", err)
	}
	if _, _, err := e.h.Snapshot(context.Background(), "nope"); errCode(err) != "unknown_capability" {
		t.Errorf("unknown: %v", err)
	}
}

func TestCameraStreamSourceURL(t *testing.T) {
	e := startCamera(t)
	src, err := e.h.Stream(context.Background(), camDev+".camera")
	if err != nil {
		t.Fatal(err)
	}
	if src.Kind != "homekit" || !src.ExpiresAt.IsZero() {
		t.Fatalf("source %+v", src)
	}
	u, err := url.Parse(src.URL)
	if err != nil || u.Scheme != "homekit" {
		t.Fatalf("url: %v", err)
	}
	host, port := e.acc.addr()
	if u.Hostname() != host || u.Port() != strconv.Itoa(port) {
		t.Errorf("address %s, want %s:%d", u.Host, host, port)
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, storeFile))
	var l storedList
	_ = json.Unmarshal(raw, &l)
	p := l.Pairings[0]
	q := u.Query()
	if len(q) != 4 {
		t.Fatalf("parameters %v", q)
	}
	if q.Get("device_id") != e.acc.id || q.Get("client_id") != p.ControllerID {
		t.Errorf("ids: %q %q", q.Get("device_id"), q.Get("client_id"))
	}
	// The IDs contain ':': escaped in the URL, intact after parsing.
	if !strings.Contains(src.URL, "device_id=AA%3ABB%3ACC%3A11%3A22%3A33") {
		t.Errorf("device_id not escaped: %s", strings.Split(src.URL, "?")[0])
	}
	if q.Get("device_public") != hex.EncodeToString(e.acc.pub) || q.Get("device_public") != p.AccessoryLTPK {
		t.Errorf("device_public wrong")
	}
	// client_private: 64 bytes, seed first, public key last, as go2rtc expects.
	priv, err := hex.DecodeString(q.Get("client_private"))
	if err != nil || len(priv) != 64 || hex.EncodeToString(priv[:32]) != p.ControllerKey {
		t.Fatalf("client_private: %v len %d", err, len(priv))
	}
	if !privateHost(u.Hostname()) {
		t.Error("not a local address")
	}
}

func TestCameraStreamUnavailableAndPublicHost(t *testing.T) {
	e := startCamera(t)
	s := e.h.sessionList()[0]
	for _, h := range []string{"8.8.8.8", "camera.local", "fe80::1%en0"} {
		s.mu.Lock()
		s.p.Host = h
		s.mu.Unlock()
		if _, err := e.h.Stream(context.Background(), camDev+".camera"); err != pluginsdk.ErrUnavailable {
			t.Errorf("host %q: %v", h, err)
		}
	}
	if _, err := e.h.Stream(context.Background(), "nope"); errCode(err) != "unknown_capability" {
		t.Errorf("unknown: %v", err)
	}
	// Offline: the source is not handed out.
	e.acc.dropConnections()
	waitFor(t, "offline", func() bool { st, _ := e.out.get(camDev + ".camera"); return st.avail != pluginsdk.Available })
	if _, err := e.h.Stream(context.Background(), camDev+".camera"); err != pluginsdk.ErrUnavailable {
		t.Errorf("offline: %v", err)
	}
}

// TestCameraSecretsNeverLeak: the private key only ever appears in the
// stream source, not in logs, devices, states or errors.
func TestCameraSecretsNeverLeak(t *testing.T) {
	e := startCamera(t)
	src, err := e.h.Stream(context.Background(), camDev+".camera")
	if err != nil {
		t.Fatal(err)
	}
	e.acc.mu.Lock()
	e.acc.resStatus = "500 Internal Server Error"
	e.acc.mu.Unlock()
	_, _, serr := e.h.Snapshot(context.Background(), camDev+".camera")
	raw, _ := os.ReadFile(filepath.Join(e.dir, storeFile))
	var l storedList
	_ = json.Unmarshal(raw, &l)
	p := l.Pairings[0]
	e.out.mu.Lock()
	b, _ := json.Marshal(e.out.devices)
	st, _ := json.Marshal(e.out.states)
	e.out.mu.Unlock()
	list, _ := e.h.Action(context.Background(), "list", nil)
	everything := string(b) + string(st) + string(list) + e.out.logText()
	if serr != nil {
		everything += serr.Error()
	}
	q, _ := url.ParseQuery(strings.SplitN(src.URL, "?", 2)[1])
	for _, secret := range []string{p.ControllerKey, q.Get("client_private"), p.AccessoryLTPK, src.URL} {
		if strings.Contains(everything, secret) {
			t.Errorf("secret %q leaked", secret[:6])
		}
	}
}

func TestCameraAddressRule(t *testing.T) {
	for in, want := range map[string]bool{
		"192.168.1.5": true, "10.1.2.3": true, "172.20.0.1": true, "fd00::1": true,
		"127.0.0.1": false, "::1": false, "169.254.169.254": false, "fe80::1": false, "::ffff:127.0.0.1": false,
		"::ffff:192.168.1.5": false, "0.0.0.0": false, "224.0.0.1": false, "8.8.8.8": false, "fe80::1%eth0": false,
	} {
		a, err := netip.ParseAddr(in)
		if err != nil {
			t.Fatal(in, err)
		}
		if got := cameraAddrAllowed(a); got != want {
			t.Errorf("%s: %v, want %v", in, got, want)
		}
	}
	// Loopback only behind the test hook.
	lo := netip.MustParseAddr("127.0.0.1")
	if cameraAddrAllowed(lo) {
		t.Fatal("loopback allowed without the hook")
	}
	homekitAllowLoopback = true
	defer func() { homekitAllowLoopback = false }()
	if !cameraAddrAllowed(lo) || cameraAddrAllowed(netip.MustParseAddr("::ffff:127.0.0.1")) {
		t.Fatal("hook or 4in6 rule wrong")
	}
}

func TestCameraNamesBothLanguages(t *testing.T) {
	for _, k := range []string{"camera", "camera_active"} {
		if text("de", k) == k || text("en", k) == k || text("de", k) == text("en", k) {
			t.Errorf("text %q missing or equal", k)
		}
	}
}
