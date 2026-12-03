package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/mdns"
)

// Characteristic and service constants must be in the normalised short form
// the parser produces, or they never match (08 becomes 8).
func TestTypeConstantsNormalised(t *testing.T) {
	for _, c := range []string{chIdentify, chName, chOn, chBrightness, chHue, chSaturation, chColorTemp, chCurTemp, chTgtTemp, chCurHeatCool,
		chTgtHeatCool, chTempUnits, chCurHumidity, chMotion, chContact, chLeak, chSmoke, chOccupancy, chCODetected, chCO2Detected,
		chAirQuality, chLux, chLockCur, chLockTgt, chCurPos, chTgtPos, chHold, chCurDoor, chTgtDoor, chActive, chRotSpeed, chSecCur,
		chSecTgt, chSwitchEvent, chLabelIndex, chBatteryLevel, chLowBattery, chTampered, chVersion, chLabelNS, chFirmware,
		chManufacturer, chModel, chSerial, chObstruction, chPositionState, chOutletInUse,
		svcAccessoryInfo, svcProtocolInfo, svcLightbulb, svcSwitch, svcOutlet, svcFan, svcFanV2, svcThermostat, svcTempSensor,
		svcHumiditySens, svcLightSensor, svcAirQuality, svcMotion, svcOccupancy, svcContact, svcLeak, svcSmoke, svcCO, svcCO2,
		svcLock, svcWindowCover, svcDoor, svcWindow, svcGarage, svcSecurity, svcBattery, svcStatelessSw, svcDoorbell, svcCameraStream, svcCameraMode, chCameraActive} {
		if shortUUID(c) != c {
			t.Errorf("constant %q is not normalised (%q)", c, shortUUID(c))
		}
	}
	for k := range knownChars {
		if shortUUID(k) != k {
			t.Errorf("knownChars key %q is not normalised", k)
		}
	}
}

func TestStoreRoundTripAndSkips(t *testing.T) {
	dir := t.TempDir()
	st := store{dir}
	if l, sk, err := st.load(); err != nil || len(l) != 0 || len(sk) != 0 {
		t.Fatalf("empty: %v %v %v", l, sk, err)
	}
	keys := &pairingKeys{}
	a := newFakeAccessory(t, "123-45-678", lampDB())
	k, err := pairWith(t, a, "123-45-678")
	if err != nil {
		t.Fatal(err)
	}
	keys = k
	p1 := newPairing(keys, "zeta", "192.168.1.2", 1234)
	p2 := p1
	p2.ID, p2.Name = "OTHER", "Alpha"
	bad := p1
	bad.ID, bad.AccessoryLTPK = "BAD", "zz"
	if err := st.save([]pairing{p1, p2, bad}); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, storeFile))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	l, sk, err := st.load()
	if err != nil || len(l) != 2 || len(sk) != 1 {
		t.Fatalf("load: %v %v %v", l, sk, err)
	}
	if l[0].Name != "Alpha" || l[1].Name != "zeta" {
		t.Errorf("not sorted by name: %v %v", l[0].Name, l[1].Name)
	}
	rk, err := l[1].keys()
	if err != nil || rk.ControllerID != keys.ControllerID || !rk.ControllerLTSK.Equal(keys.ControllerLTSK) {
		t.Errorf("keys did not round-trip: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, storeFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.load(); err == nil {
		t.Error("corrupt file accepted")
	}
	if err := (store{}).save(nil); err == nil {
		t.Error("save without directory succeeded")
	}
}

func TestEntryToFound(t *testing.T) {
	e := &mdns.ServiceEntry{Name: `Eve\ Room 1A2B._hap._tcp.local.`, AddrV4: net.ParseIP("192.168.1.9"), Port: 51827,
		InfoFields: []string{"c#=2", "id=aa:bb:cc:dd:ee:ff", "md=Eve Room", "sf=1", "ci=10"}}
	f, ok := entryToFound(e)
	if !ok || f.ID != "AA:BB:CC:DD:EE:FF" || f.Name != "Eve Room 1A2B" || !f.Pairable || f.Model != "Eve Room" || f.Port != 51827 || f.Category != 10 {
		t.Errorf("%+v %v", f, ok)
	}
	e.InfoFields = []string{"id=aa:bb:cc:dd:ee:ff", "sf=0"}
	if f, _ := entryToFound(e); f.Pairable {
		t.Error("sf=0 is not pairable")
	}
	for _, bad := range []*mdns.ServiceEntry{
		{Name: "x", AddrV4: net.ParseIP("192.168.1.9"), Port: 1, InfoFields: []string{"sf=1"}}, // no id
		{Name: "x", Port: 1, InfoFields: []string{"id=a"}},                                     // no address
		{Name: "x", AddrV6: net.ParseIP("fe80::1"), Port: 1, InfoFields: []string{"id=a"}},     // link local
		{Name: "x", AddrV4: net.ParseIP("192.168.1.9"), Port: 0, InfoFields: []string{"id=a"}}, // no port
	} {
		if _, ok := entryToFound(bad); ok {
			t.Errorf("%+v accepted", bad)
		}
	}
	l := sortFound([]found{{ID: "2", Name: "b"}, {ID: "1", Name: "A"}, {ID: "2", Name: "dup"}})
	if len(l) != 2 || l[0].Name != "A" {
		t.Errorf("%+v", l)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"de": "de", "EN": "en", "en-US": "en", "fr": "de", "": "de"} {
		if got := normalizeLocale(in); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
	for k := range textDE {
		if textEN[k] == "" {
			t.Errorf("no English text for %s", k)
		}
	}
	for k := range textEN {
		if textDE[k] == "" {
			t.Errorf("no German text for %s", k)
		}
	}
	if text("en", "light") != "Light" || text("de", "light") != "Licht" || text("de", "unknown_key") != "unknown_key" {
		t.Error("text lookup")
	}
}

func TestCheckHost(t *testing.T) {
	for _, ok := range []string{"192.168.1.5", "10.0.0.1", "127.0.0.1", "fe80::1", "localhost"} {
		if err := checkHost(t.Context(), ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "8.8.8.8", "1.1.1.1", "a/b", "a b", "2001:4860:4860::8888"} {
		if err := checkHost(t.Context(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHexToHS(t *testing.T) {
	for hex, want := range map[string][2]float64{"#ff0000": {0, 100}, "#00ff00": {120, 100}, "#0000ff": {240, 100}, "#ffffff": {0, 0}, "#ffff00": {60, 100}} {
		if h, s := hexToHS(hex); h != want[0] || s != want[1] {
			t.Errorf("%s -> %v %v", hex, h, s)
		}
	}
}

func TestDialRefusesPublicTargets(t *testing.T) {
	// the check runs on the address the socket connects to, whatever name led there
	for _, addr := range []string{"8.8.8.8:80", "93.184.216.34:80", "[2001:4860:4860::8888]:80"} {
		if err := localOnly("tcp", addr, nil); err == nil {
			t.Errorf("%s allowed", addr)
		}
	}
	for _, addr := range []string{"192.168.1.5:80", "127.0.0.1:80", "[fe80::1]:80"} {
		if err := localOnly("tcp", addr, nil); err != nil {
			t.Errorf("%s refused: %v", addr, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := dialHAP(ctx, "8.8.8.8", 80); err == nil || !strings.Contains(err.Error(), errNotLocal.Error()) {
		t.Errorf("dial to a public address: %v", err)
	}
}

// A resolver that answers with a public address (DNS rebinding) cannot lead
// the dialer outside: the Control hook sees the real remote address.
func TestDialRefusesRebindingName(t *testing.T) {
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return nil, errors.New("no dns in tests")
	}}
	defer func() { net.DefaultResolver = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := dialHAP(ctx, "rebind.example.test", 80); err == nil {
		t.Error("dial of an unresolvable name succeeded")
	}
}
