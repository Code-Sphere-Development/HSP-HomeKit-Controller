package main

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginutil"
)

// Service types (short HAP UUIDs).
const (
	svcAccessoryInfo = "3E"
	svcProtocolInfo  = "A2"
	svcLightbulb     = "43"
	svcSwitch        = "49"
	svcOutlet        = "47"
	svcFan           = "40"
	svcFanV2         = "B7"
	svcThermostat    = "4A"
	svcTempSensor    = "8A"
	svcHumiditySens  = "82"
	svcLightSensor   = "84"
	svcAirQuality    = "8D"
	svcMotion        = "85"
	svcOccupancy     = "86"
	svcContact       = "80"
	svcLeak          = "83"
	svcSmoke         = "87"
	svcCO            = "7F"
	svcCO2           = "97"
	svcLock          = "45"
	svcWindowCover   = "8C"
	svcDoor          = "81"
	svcWindow        = "8B"
	svcGarage        = "41"
	svcSecurity      = "7E"
	svcBattery       = "96"
	svcStatelessSw   = "89"
	svcDoorbell      = "121"
)

// Characteristic types (short HAP UUIDs).
const (
	chIdentify      = "14"
	chName          = "23"
	chOn            = "25"
	chBrightness    = "8"
	chHue           = "13"
	chSaturation    = "2F"
	chColorTemp     = "CE"
	chCurTemp       = "11"
	chTgtTemp       = "35"
	chCurHeatCool   = "F"
	chTgtHeatCool   = "33"
	chTempUnits     = "36"
	chCurHumidity   = "10"
	chMotion        = "22"
	chContact       = "6A"
	chLeak          = "70"
	chSmoke         = "76"
	chOccupancy     = "71"
	chCODetected    = "69"
	chCO2Detected   = "92"
	chAirQuality    = "95"
	chLux           = "6B"
	chLockCur       = "1D"
	chLockTgt       = "1E"
	chCurPos        = "6D"
	chTgtPos        = "7C"
	chHold          = "6F"
	chCurDoor       = "E"
	chTgtDoor       = "32"
	chActive        = "B0"
	chRotSpeed      = "29"
	chSecCur        = "66"
	chSecTgt        = "67"
	chSwitchEvent   = "73"
	chLabelIndex    = "CB"
	chBatteryLevel  = "68"
	chLowBattery    = "79"
	chTampered      = "7A"
	chVersion       = "37"
	chLabelNS       = "CD"
	chFirmware      = "52"
	chChargingState = "8F"
	chManufacturer  = "20"
	chModel         = "21"
	chSerial        = "30"
	chObstruction   = "24"
	chPositionState = "72"
	chOutletInUse   = "26"
)

// valueSource returns the last known value of a characteristic.
type valueSource func(charRef) (any, bool)

// binding ties one HomeSphere capability to the characteristics behind it.
type binding struct {
	aid   int
	cap   pluginsdk.Capability
	chars map[string]*hapChar // role → characteristic
	event bool                // value changes arrive as events only (buttons)
	state func(b *binding, v valueSource) map[string]any
	cmd   func(b *binding, name string, args map[string]any, v valueSource) ([]charWrite, error)

	kind    string // for naming
	svcName string // the service's own name, if it has one
}

func (b *binding) ref(role string) charRef { return charRef{b.aid, b.chars[role].IID} }

func (b *binding) has(role string) bool { return b.chars[role] != nil }

func (b *binding) num(v valueSource, role string) (float64, bool) {
	if !b.has(role) {
		return 0, false
	}
	x, ok := v(b.ref(role))
	if !ok {
		return 0, false
	}
	return toFloat(x)
}

func (b *binding) on(v valueSource, role string) (bool, bool) {
	if !b.has(role) {
		return false, false
	}
	x, ok := v(b.ref(role))
	if !ok {
		return false, false
	}
	return toBool(x)
}

// refs lists all characteristics the capability reads.
func (b *binding) refs() []charRef {
	var out []charRef
	for role := range b.chars {
		out = append(out, b.ref(role))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IID < out[j].IID })
	return out
}

// write builds a value write; booleans go out as JSON booleans or as 0/1
// depending on the characteristic's format.
func (b *binding) write(role string, value any) charWrite {
	c := b.chars[role]
	if bv, ok := value.(bool); ok && c.Format != "bool" {
		if bv {
			value = 1
		} else {
			value = 0
		}
	}
	return charWrite{charRef: b.ref(role), Value: value}
}

func unsupported(what string) error {
	return pluginsdk.Errorf("unsupported", "the accessory does not support %s", what)
}

func argNum(args map[string]any, key string) (float64, error) {
	f, ok := args[key].(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, pluginsdk.Errorf("invalid_args", "%s is not a number", key)
	}
	return f, nil
}

func clamp(x, lo, hi float64) float64 { return math.Min(math.Max(x, lo), hi) }

// bounds returns min and max of a characteristic with defaults.
func bounds(c *hapChar, dlo, dhi float64) (float64, float64) {
	lo, hi := dlo, dhi
	if c != nil && c.MinValue != nil {
		lo = *c.MinValue
	}
	if c != nil && c.MaxValue != nil {
		hi = *c.MaxValue
	}
	return lo, hi
}

func unitOf(u string) string {
	switch u {
	case "celsius":
		return "°C"
	case "percentage":
		return "%"
	case "lux":
		return "lx"
	case "arcdegrees":
		return "°"
	case "seconds":
		return "s"
	}
	return ""
}

// accessoryDevice is the mapping result of one HAP accessory.
type accessoryDevice struct {
	device   pluginsdk.Device
	bindings []*binding
}

// devIDFor is the external device ID of an accessory behind a pairing.
func devIDFor(pairingID string, aid int) string {
	id := strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(pairingID))
	return fmt.Sprintf("hk-%s-%d", id, aid)
}

type mapper struct {
	locale string
	aid    int
	used   map[int]bool // characteristic IIDs consumed
	out    []*binding
	count  map[string]int
}

// mapAccessory maps one accessory. ok is false if it has nothing to show
// (bridges without services of their own).
func mapAccessory(pairingID string, acc hapAccessory, locale string) (accessoryDevice, bool) {
	m := &mapper{locale: normalizeLocale(locale), aid: acc.AID, used: map[int]bool{}, count: map[string]int{}}
	dev := pluginsdk.Device{ExternalID: devIDFor(pairingID, acc.AID)}
	for _, s := range acc.Services {
		if s.Type != svcAccessoryInfo {
			continue
		}
		str := func(t string) string {
			if c := s.find(t); c != nil {
				if v, ok := c.Value.(string); ok {
					return strings.TrimSpace(v)
				}
			}
			return ""
		}
		dev.Name, dev.Manufacturer, dev.Model = str(chName), str(chManufacturer), str(chModel)
		if sn := str(chSerial); sn != "" {
			dev.Identifiers = append(dev.Identifiers, pluginsdk.Identifier{Kind: "serial", Value: sn})
		}
		for _, c := range s.Chars {
			m.used[c.IID] = true
		}
		m.firmware(s)
	}
	if dev.Name == "" {
		dev.Name = dev.Model
	}
	if dev.Name == "" {
		dev.Name = fmt.Sprintf("HomeKit %d", acc.AID)
	}
	for _, s := range acc.Services {
		if s.Hidden || s.Type == svcAccessoryInfo || s.Type == svcProtocolInfo {
			continue
		}
		m.service(s)
	}
	m.diagnostics(acc)
	if len(m.out) == 0 {
		return accessoryDevice{}, false
	}
	// Names: a service's own name, else the kind's name, numbered if the kind repeats.
	for _, b := range m.out {
		if b.cap.Name != "" {
			continue
		}
		name := b.svcName
		if name == "" {
			name = text(locale, b.kind)
			if n := b.ord(); m.count[b.kind] > 1 {
				name = fmt.Sprintf("%s %d", name, n)
			}
		}
		b.cap.Name = name
	}
	for _, b := range m.out {
		b.cap.ExternalID = dev.ExternalID + "." + b.cap.Key
		dev.Capabilities = append(dev.Capabilities, b.cap)
	}
	return accessoryDevice{device: dev, bindings: m.out}, true
}

// ord is the 1-based number of the binding among those of its kind (the key
// suffix, or 1).
func (b *binding) ord() int {
	if i := strings.LastIndex(b.cap.Key, "."); i >= 0 {
		var n int
		if _, err := fmt.Sscanf(b.cap.Key[i+1:], "%d", &n); err == nil {
			return n
		}
	}
	return 1
}

// add registers a binding, giving its key the kind and a running number.
func (m *mapper) add(b *binding) {
	b.aid = m.aid
	m.count[b.kind]++
	key := b.kind
	if n := m.count[b.kind]; n > 1 {
		key = fmt.Sprintf("%s.%d", b.kind, n)
	}
	b.cap.Key = key
	for _, c := range b.chars {
		m.used[c.IID] = true
	}
	m.out = append(m.out, b)
}

// pick returns the roles' characteristics of a service; ok is false when a
// required role is missing.
func pick(s hapService, roles map[string]string, required ...string) (map[string]*hapChar, bool) {
	chars := map[string]*hapChar{}
	for role, typ := range roles {
		if c := s.find(typ); c != nil {
			chars[role] = c
		}
	}
	for _, r := range required {
		if chars[r] == nil {
			return nil, false
		}
	}
	return chars, true
}

func serviceName(s hapService) string {
	if c := s.find(chName); c != nil {
		if v, ok := c.Value.(string); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (m *mapper) service(s hapService) {
	name := serviceName(s)
	if c := s.find(chName); c != nil {
		m.used[c.IID] = true
	}
	for _, t := range []string{chIdentify, chLabelNS, chVersion, chFirmware, chTempUnits} {
		if c := s.find(t); c != nil {
			m.used[c.IID] = true
		}
	}
	switch s.Type {
	case svcLightbulb:
		m.light(s, name)
	case svcSwitch, svcOutlet:
		if chars, ok := pick(s, map[string]string{"on": chOn}, "on"); ok {
			kind, hint := "switch", ""
			if s.Type == svcOutlet {
				kind, hint = "outlet", "outlet"
				if c := s.find(chOutletInUse); c != nil {
					m.used[c.IID] = true
				}
			}
			m.add(&binding{kind: kind, svcName: name, chars: chars, state: onState, cmd: switchCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeSwitch, DisplayHint: hint, ConfirmsState: true}})
		}
	case svcFan, svcFanV2:
		onType := chOn
		if s.Type == svcFanV2 {
			onType = chActive
		}
		if chars, ok := pick(s, map[string]string{"on": onType, "speed": chRotSpeed}, "on"); ok {
			m.add(&binding{kind: "fan", svcName: name, chars: chars, state: fanState, cmd: fanCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeFan, ConfirmsState: true}})
		}
	case svcThermostat:
		m.thermostat(s, name)
	case svcTempSensor:
		m.sensor(s, name, "temperature", chCurTemp, "temperature")
	case svcHumiditySens:
		m.sensor(s, name, "humidity", chCurHumidity, "humidity")
	case svcLightSensor:
		m.sensor(s, name, "light_level", chLux, "")
	case svcAirQuality:
		m.airQuality(s, name)
	case svcCameraStream:
		m.camera(s, name)
	case svcCameraMode:
		m.cameraMode(s, name)
	case svcMotion:
		m.binaryChar(s, name, "motion", chMotion, "motion")
	case svcOccupancy:
		m.binaryChar(s, name, "occupancy", chOccupancy, "motion")
	case svcContact:
		m.binaryChar(s, name, "contact", chContact, "door")
	case svcLeak:
		m.binaryChar(s, name, "leak", chLeak, "water")
	case svcSmoke:
		m.binaryChar(s, name, "smoke", chSmoke, "smoke")
	case svcCO:
		m.binaryChar(s, name, "co", chCODetected, "co")
	case svcCO2:
		m.binaryChar(s, name, "co2", chCO2Detected, "")
	case svcLock:
		if chars, ok := pick(s, map[string]string{"cur": chLockCur, "tgt": chLockTgt}, "cur", "tgt"); ok {
			m.add(&binding{kind: "lock", svcName: name, chars: chars, state: lockState, cmd: lockCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeLock, ConfirmsState: true}})
		}
	case svcWindowCover, svcDoor, svcWindow:
		if chars, ok := pick(s, map[string]string{"cur": chCurPos, "tgt": chTgtPos, "hold": chHold, "pos_state": chPositionState}, "cur", "tgt"); ok {
			kind := map[string]string{svcWindowCover: "cover", svcDoor: "door", svcWindow: "window"}[s.Type]
			m.add(&binding{kind: kind, svcName: name, chars: chars, state: coverState, cmd: coverCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeCover}})
		}
	case svcGarage:
		if chars, ok := pick(s, map[string]string{"cur": chCurDoor, "tgt": chTgtDoor}, "cur", "tgt"); ok {
			m.add(&binding{kind: "garage", svcName: name, chars: chars, state: garageState, cmd: garageCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeCover}})
		}
	case svcSecurity:
		if chars, ok := pick(s, map[string]string{"cur": chSecCur, "tgt": chSecTgt}, "cur", "tgt"); ok {
			m.add(&binding{kind: "alarm", svcName: name, chars: chars, state: alarmState, cmd: alarmCmd,
				cap: pluginsdk.Capability{Type: pluginsdk.TypeAlarm, ConfirmsState: true}})
		}
	case svcBattery:
		if chars, ok := pick(s, map[string]string{"level": chBatteryLevel}, "level"); ok {
			m.add(&binding{kind: "battery", svcName: name, chars: chars, state: numState("level"),
				cap: pluginsdk.Capability{Type: pluginsdk.TypeSensor, DisplayHint: "battery", Attributes: map[string]any{"unit": "%"}}})
			m.batteryCharging(s)
		}
	case svcStatelessSw, svcDoorbell:
		if chars, ok := pick(s, map[string]string{"event": chSwitchEvent}, "event"); ok {
			kind := "button"
			if s.Type == svcDoorbell {
				kind = "doorbell"
			}
			events := []string{}
			for _, e := range []struct {
				v    int
				name string
			}{{0, pluginsdk.EventPress}, {1, pluginsdk.EventDoublePress}, {2, pluginsdk.EventLongPress}} {
				if len(chars["event"].ValidValues) == 0 || containsInt(chars["event"].ValidValues, e.v) {
					events = append(events, e.name)
				}
			}
			m.add(&binding{kind: kind, svcName: name, chars: chars, event: true, state: func(*binding, valueSource) map[string]any { return nil },
				cap: pluginsdk.Capability{Type: pluginsdk.TypeEvent, Attributes: map[string]any{"events": events}}})
			if c := s.find(chLabelIndex); c != nil {
				m.used[c.IID] = true
			}
		}
	}
	// Extras any service may carry.
	if s.find(chLowBattery) != nil {
		m.binaryChar(s, name, "low_battery", chLowBattery, "")
		if b := m.out[len(m.out)-1]; b.kind == "low_battery" {
			plain := b.state
			b.state = func(b *binding, v valueSource) map[string]any {
				out := plain(b, v)
				if on, ok := out["on"].(bool); ok && on {
					out["problem"] = true
				}
				return out
			}
		}
	}
	if s.find(chTampered) != nil {
		m.binaryChar(s, name, "tamper", chTampered, "")
	}
	if s.Type == svcThermostat && s.find(chCurHumidity) != nil {
		m.sensor(s, name, "humidity", chCurHumidity, "humidity")
	}
}

func containsInt(l []int, v int) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// --- states and commands ------------------------------------------------------

func onState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if on, ok := b.on(v, "on"); ok {
		out["on"] = on
	}
	return out
}

func toggleTarget(b *binding, v valueSource, name string) (bool, error) {
	switch name {
	case "turn_on":
		return true, nil
	case "turn_off":
		return false, nil
	case "toggle":
		cur, ok := b.on(v, "on")
		if !ok {
			return false, pluginsdk.ErrUnavailable
		}
		return !cur, nil
	}
	return false, pluginsdk.Errorf("unsupported", "unknown command %s", name)
}

func switchCmd(b *binding, name string, _ map[string]any, v valueSource) ([]charWrite, error) {
	on, err := toggleTarget(b, v, name)
	if err != nil {
		return nil, err
	}
	return []charWrite{b.write("on", on)}, nil
}

func fanState(b *binding, v valueSource) map[string]any {
	out := onState(b, v)
	if p, ok := b.num(v, "speed"); ok {
		out["percentage"] = math.Round(p)
	}
	return out
}

func fanCmd(b *binding, name string, args map[string]any, v valueSource) ([]charWrite, error) {
	switch name {
	case "turn_on", "turn_off":
		return []charWrite{b.write("on", name == "turn_on")}, nil
	case "set_percentage":
		p, err := argNum(args, "value")
		if err != nil {
			return nil, err
		}
		if !b.has("speed") {
			return nil, unsupported("a fan speed")
		}
		if p <= 0 {
			return []charWrite{b.write("on", false)}, nil
		}
		lo, hi := bounds(b.chars["speed"], 0, 100)
		return []charWrite{b.write("on", true), b.write("speed", clamp(math.Round(p), lo, hi))}, nil
	}
	return nil, pluginsdk.Errorf("unsupported", "unknown command %s", name)
}

func numState(role string) func(*binding, valueSource) map[string]any {
	return func(b *binding, v valueSource) map[string]any {
		out := map[string]any{}
		if x, ok := b.num(v, role); ok {
			out["value"] = x
		}
		return out
	}
}

func lockState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if x, ok := b.num(v, "cur"); ok {
		switch int(x) {
		case 1:
			out["locked"] = true
		case 0:
			out["locked"] = false
		} // jammed (2) and unknown (3): no value
	}
	return out
}

func lockCmd(b *binding, name string, _ map[string]any, _ valueSource) ([]charWrite, error) {
	switch name {
	case "lock":
		return []charWrite{b.write("tgt", 1)}, nil
	case "unlock":
		return []charWrite{b.write("tgt", 0)}, nil
	}
	return nil, unsupported("the command " + name)
}

func coverState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if x, ok := b.num(v, "cur"); ok {
		out["position"] = clamp(math.Round(x), 0, 100)
	}
	return out
}

func coverCmd(b *binding, name string, args map[string]any, _ valueSource) ([]charWrite, error) {
	switch name {
	case "open":
		return []charWrite{b.write("tgt", 100)}, nil
	case "close":
		return []charWrite{b.write("tgt", 0)}, nil
	case "stop":
		if !b.has("hold") {
			return nil, unsupported("stopping")
		}
		return []charWrite{b.write("hold", true)}, nil
	case "set_position":
		p, err := argNum(args, "value")
		if err != nil {
			return nil, err
		}
		return []charWrite{b.write("tgt", clamp(math.Round(p), 0, 100))}, nil
	}
	return nil, unsupported("the command " + name)
}

// Garage door: CurrentDoorState 0 open, 1 closed, 2 opening, 3 closing,
// 4 stopped; TargetDoorState 0 open, 1 closed.
func garageState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if x, ok := b.num(v, "cur"); ok {
		switch int(x) {
		case 0:
			out["position"] = 100
		case 1:
			out["position"] = 0
		default:
			out["position"] = 50
		}
	}
	return out
}

func garageCmd(b *binding, name string, args map[string]any, _ valueSource) ([]charWrite, error) {
	switch name {
	case "open":
		return []charWrite{b.write("tgt", 0)}, nil
	case "close":
		return []charWrite{b.write("tgt", 1)}, nil
	case "set_position":
		p, err := argNum(args, "value")
		if err != nil {
			return nil, err
		}
		if p >= 50 {
			return []charWrite{b.write("tgt", 0)}, nil
		}
		return []charWrite{b.write("tgt", 1)}, nil
	}
	return nil, unsupported("the command " + name)
}

var alarmModes = []string{"armed_home", "armed_away", "armed_night", "disarmed"} // HAP 0..3

func alarmState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if x, ok := b.num(v, "cur"); ok && int(x) >= 0 && int(x) < len(alarmModes) { // 4 = triggered: no mode
		out["mode"] = alarmModes[int(x)]
	}
	return out
}

func alarmCmd(b *binding, name string, _ map[string]any, _ valueSource) ([]charWrite, error) {
	m := map[string]int{"arm_home": 0, "arm_away": 1, "arm_night": 2, "disarm": 3}
	t, ok := m[name]
	if !ok {
		return nil, unsupported("the command " + name)
	}
	return []charWrite{b.write("tgt", t)}, nil
}

// --- lights ---------------------------------------------------------------------

func (m *mapper) light(s hapService, name string) {
	chars, ok := pick(s, map[string]string{"on": chOn, "bri": chBrightness, "hue": chHue, "sat": chSaturation, "ct": chColorTemp}, "on")
	if !ok {
		return
	}
	attrs := map[string]any{}
	var modes []string
	if chars["ct"] != nil {
		modes = append(modes, "color_temp")
		lo, hi := bounds(chars["ct"], 50, 400) // mired
		if lo > 0 && hi >= lo {
			attrs["min_kelvin"] = math.Round(1e6 / hi)
			attrs["max_kelvin"] = math.Round(1e6 / lo)
		}
	}
	if chars["hue"] != nil && chars["sat"] != nil {
		modes = append(modes, "hs")
	} else {
		delete(chars, "hue")
		delete(chars, "sat")
	}
	if len(modes) > 0 {
		attrs["color_modes"] = modes
	}
	c := pluginsdk.Capability{Type: pluginsdk.TypeLight, ConfirmsState: true}
	if len(attrs) > 0 {
		c.Attributes = attrs
	}
	m.add(&binding{kind: "light", svcName: name, chars: chars, state: lightState, cmd: lightCmd, cap: c})
}

func lightState(b *binding, v valueSource) map[string]any {
	out := onState(b, v)
	if x, ok := b.num(v, "bri"); ok {
		out["brightness"] = math.Round(x)
	}
	if x, ok := b.num(v, "ct"); ok && x > 0 {
		out["color_temp"] = math.Round(1e6 / x)
	}
	h, okH := b.num(v, "hue")
	s, okS := b.num(v, "sat")
	if okH && okS {
		out["color"] = pluginutil.HSToHex(h, s)
	}
	return out
}

func lightCmd(b *binding, name string, args map[string]any, v valueSource) ([]charWrite, error) {
	switch name {
	case "turn_on", "turn_off", "toggle":
		on, err := toggleTarget(b, v, name)
		if err != nil {
			return nil, err
		}
		return []charWrite{b.write("on", on)}, nil
	case "set_brightness":
		p, err := argNum(args, "value")
		if err != nil {
			return nil, err
		}
		if !b.has("bri") {
			return nil, unsupported("dimming")
		}
		if p <= 0 {
			return []charWrite{b.write("on", false)}, nil
		}
		lo, hi := bounds(b.chars["bri"], 0, 100)
		return []charWrite{b.write("on", true), b.write("bri", int(clamp(math.Round(p), lo, hi)))}, nil
	case "set_color_temp":
		k, err := argNum(args, "kelvin")
		if err != nil {
			return nil, err
		}
		if !b.has("ct") || k <= 0 {
			return nil, unsupported("a color temperature")
		}
		lo, hi := bounds(b.chars["ct"], 50, 400)
		return []charWrite{b.write("on", true), b.write("ct", int(clamp(math.Round(1e6/k), lo, hi)))}, nil
	case "set_color":
		rgb, _ := args["rgb"].(string)
		if !pluginutil.HexColor.MatchString(rgb) {
			return nil, pluginsdk.Errorf("invalid_args", "rgb is not a color like #rrggbb")
		}
		if !b.has("hue") {
			return nil, unsupported("colors")
		}
		h, s := hexToHS(rgb)
		return []charWrite{b.write("on", true), b.write("hue", h), b.write("sat", s)}, nil
	}
	return nil, unsupported("the command " + name)
}

// hexToHS converts "#rrggbb" to hue (0–360) and saturation (0–100).
func hexToHS(hex string) (float64, float64) {
	var r, g, bl int
	_, _ = fmt.Sscanf(hex[1:], "%02x%02x%02x", &r, &g, &bl)
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(bl)/255
	mx, mn := math.Max(rf, math.Max(gf, bf)), math.Min(rf, math.Min(gf, bf))
	d := mx - mn
	var h float64
	switch {
	case d == 0:
		h = 0
	case mx == rf:
		h = math.Mod((gf-bf)/d, 6)
	case mx == gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	s := 0.0
	if mx > 0 {
		s = d / mx * 100
	}
	return math.Round(h), math.Round(s)
}

// --- climate ----------------------------------------------------------------------

var heatCoolModes = map[int]string{0: "off", 1: "heat", 2: "cool", 3: "auto"}

func (m *mapper) thermostat(s hapService, name string) {
	chars, ok := pick(s, map[string]string{"cur": chCurTemp, "tgt": chTgtTemp, "cur_mode": chCurHeatCool, "tgt_mode": chTgtHeatCool}, "tgt")
	if !ok {
		return
	}
	lo, hi := bounds(chars["tgt"], 10, 38)
	attrs := map[string]any{"min_temperature": lo, "max_temperature": hi, "temperature_step": 0.5}
	if chars["tgt"].MinStep != nil {
		attrs["temperature_step"] = *chars["tgt"].MinStep
	}
	if t := chars["tgt_mode"]; t != nil {
		var modes []string
		labels := map[string]string{}
		for v := 0; v <= 3; v++ {
			if len(t.ValidValues) > 0 && !containsInt(t.ValidValues, v) {
				continue
			}
			modes = append(modes, heatCoolModes[v])
			labels[heatCoolModes[v]] = text(m.locale, "mode."+heatCoolModes[v])
		}
		attrs["modes"] = modes
		attrs["mode_labels"] = labels
	}
	m.add(&binding{kind: "climate", svcName: name, chars: chars, state: climateState, cmd: climateCmd,
		cap: pluginsdk.Capability{Type: pluginsdk.TypeClimate, ConfirmsState: true, Attributes: attrs}})
}

func climateState(b *binding, v valueSource) map[string]any {
	out := map[string]any{}
	if x, ok := b.num(v, "tgt_mode"); ok {
		if mode, known := heatCoolModes[int(x)]; known {
			out["mode"] = mode
		}
	}
	if x, ok := b.num(v, "tgt"); ok {
		out["target_temperature"] = x
	}
	if x, ok := b.num(v, "cur"); ok {
		out["current_temperature"] = x
	}
	if x, ok := b.num(v, "cur_mode"); ok {
		out["hvac_action"] = map[int]string{0: "idle", 1: "heating", 2: "cooling"}[int(x)]
	}
	return out
}

func climateCmd(b *binding, name string, args map[string]any, _ valueSource) ([]charWrite, error) {
	switch name {
	case "set_mode":
		mode, _ := args["mode"].(string)
		if !b.has("tgt_mode") {
			return nil, unsupported("switching the mode")
		}
		for v, n := range heatCoolModes {
			if n == mode && (len(b.chars["tgt_mode"].ValidValues) == 0 || containsInt(b.chars["tgt_mode"].ValidValues, v)) {
				return []charWrite{b.write("tgt_mode", v)}, nil
			}
		}
		return nil, pluginsdk.Errorf("invalid_args", "unknown mode %q", mode)
	case "set_target_temperature":
		t, err := argNum(args, "value")
		if err != nil {
			return nil, err
		}
		lo, hi := bounds(b.chars["tgt"], 10, 38)
		return []charWrite{b.write("tgt", clamp(t, lo, hi))}, nil
	}
	return nil, unsupported("the command " + name)
}

// --- sensors ----------------------------------------------------------------------

func (m *mapper) sensor(s hapService, name, kind, charType, hint string) {
	c := s.find(charType)
	if c == nil {
		return
	}
	attrs := map[string]any{}
	switch kind {
	case "temperature":
		attrs["unit"] = "°C"
	case "humidity":
		attrs["unit"] = "%"
	default:
		if u := unitOf(c.Unit); u != "" {
			attrs["unit"] = u
		}
	}
	cp := pluginsdk.Capability{Type: pluginsdk.TypeSensor, DisplayHint: hint}
	if len(attrs) > 0 {
		cp.Attributes = attrs
	}
	m.add(&binding{kind: kind, svcName: name, chars: map[string]*hapChar{"value": c}, state: numState("value"), cap: cp})
}

func (m *mapper) airQuality(s hapService, name string) {
	c := s.find(chAirQuality)
	if c == nil {
		return
	}
	labels := map[string]string{}
	for _, k := range []string{"excellent", "good", "fair", "inferior", "poor", "unknown"} {
		labels[k] = text(m.locale, "aq."+k)
	}
	names := []string{"unknown", "excellent", "good", "fair", "inferior", "poor"}
	m.add(&binding{kind: "air_quality", svcName: name, chars: map[string]*hapChar{"value": c},
		state: func(b *binding, v valueSource) map[string]any {
			out := map[string]any{}
			if x, ok := b.num(v, "value"); ok && int(x) >= 0 && int(x) < len(names) {
				out["value"] = names[int(x)]
			}
			return out
		},
		cap: pluginsdk.Capability{Type: pluginsdk.TypeSensor, DisplayHint: "air_quality", Attributes: map[string]any{"value_labels": labels}}})
}

// binaryChar maps a detection characteristic (0 = nothing, 1 = detected; for
// contact sensors 1 = open) to a binary sensor.
func (m *mapper) binaryChar(s hapService, name, kind, charType, hint string) {
	c := s.find(charType)
	if c == nil {
		return
	}
	m.add(&binding{kind: kind, svcName: name, chars: map[string]*hapChar{"value": c},
		state: func(b *binding, v valueSource) map[string]any {
			out := map[string]any{}
			if x, ok := b.num(v, "value"); ok {
				out["on"] = x != 0
			}
			return out
		},
		cap: pluginsdk.Capability{Type: pluginsdk.TypeBinarySensor, DisplayHint: hint}})
}

// batteryCharging adds the charging state of a battery service (HAP "Charging
// State": 1 = charging). The characteristic stays free, so its generic
// diagnostic value (diag.<svc>.<char>) keeps existing.
func (m *mapper) batteryCharging(s hapService) {
	c := s.find(chChargingState)
	if c == nil || !c.readable() {
		return
	}
	m.add(&binding{kind: "battery_charging", chars: map[string]*hapChar{"value": c},
		state: func(b *binding, v valueSource) map[string]any {
			if x, ok := b.num(v, "value"); ok {
				return map[string]any{"on": x == 1}
			}
			return map[string]any{}
		},
		cap: pluginsdk.Capability{Type: pluginsdk.TypeBinarySensor, DisplayHint: "battery_charging"}})
	delete(m.used, c.IID)
}

// firmware maps the firmware revision of the accessory information service to
// a diagnostic sensor.
func (m *mapper) firmware(s hapService) {
	c := s.find(chFirmware)
	if c == nil || !c.readable() || c.Format != "string" {
		return
	}
	m.add(&binding{kind: "firmware", chars: map[string]*hapChar{"value": c},
		state: func(b *binding, v valueSource) map[string]any {
			if x, ok := v(b.ref("value")); ok {
				if str, ok := x.(string); ok && strings.TrimSpace(str) != "" {
					return map[string]any{"value": strings.TrimSpace(str)}
				}
			}
			return map[string]any{}
		},
		cap: pluginsdk.Capability{Type: pluginsdk.TypeSensor, Diagnostic: true,
			Attributes: map[string]any{"report_on_change": true}}})
}

// --- diagnostics ------------------------------------------------------------------

// knownChars names characteristics shown as diagnostic values.
var knownChars = map[string]string{
	chOn: "On", chBrightness: "Brightness", chHue: "Hue", chSaturation: "Saturation", chColorTemp: "Color temperature",
	"D": "Cooling threshold", "12": "Heating threshold", "34": "Target humidity", chCurHeatCool: "Current heating/cooling state",
	chLowBattery: "Low battery", chTampered: "Tampered", "77": "Fault", "75": "Active", "8F": "Charging state",
	chObstruction: "Obstruction detected", chPositionState: "Position state", chOutletInUse: "Outlet in use",
	"C6": "PM2.5 density", "C7": "PM10 density", "C8": "VOC density", "90": "CO level", "91": "CO peak level",
	"93": "CO2 level", "94": "CO2 peak level", "6B": "Ambient light level", chBatteryLevel: "Battery level",
	"1C": "Lock last known action", "1F": "Lock management auto security timeout", "28": "Rotation direction",
	"5B": "Current tilt angle", "C1": "Target tilt angle", "B6": "Swing mode", "BF": "Filter life", "AC": "Filter change indication",
}

var diagFormats = map[string]bool{"bool": true, "int": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "float": true, "string": true}

// diagnostics maps every readable characteristic no capability uses to a
// diagnostic sensor (created disabled, an administrator can enable it).
func (m *mapper) diagnostics(acc hapAccessory) {
	for _, s := range acc.Services {
		if s.Hidden || s.Type == svcAccessoryInfo || s.Type == svcProtocolInfo {
			continue
		}
		for i := range s.Chars {
			c := &s.Chars[i]
			if m.used[c.IID] || !c.readable() || !diagFormats[c.Format] || c.Type == chName || c.Type == chIdentify {
				continue
			}
			label := c.Description
			if l, ok := knownChars[c.Type]; ok {
				label = l
			}
			if label == "" {
				label = "Characteristic " + c.Type
			}
			if sn := serviceName(s); sn != "" {
				label = sn + " " + label
			}
			key := fmt.Sprintf("diag.%d.%d", s.IID, c.IID)
			cp := pluginsdk.Capability{Key: key, Name: label, Diagnostic: true}
			chars := map[string]*hapChar{"value": c}
			b := &binding{kind: "diag", chars: chars}
			if c.Format == "bool" {
				cp.Type = pluginsdk.TypeBinarySensor
				b.state = func(b *binding, v valueSource) map[string]any {
					if on, ok := b.on(v, "value"); ok {
						return map[string]any{"on": on}
					}
					return map[string]any{}
				}
			} else {
				cp.Type = pluginsdk.TypeSensor
				if u := unitOf(c.Unit); u != "" {
					cp.Attributes = map[string]any{"unit": u}
				}
				b.state = func(b *binding, v valueSource) map[string]any {
					x, ok := v(b.ref("value"))
					if !ok || x == nil {
						return map[string]any{}
					}
					return map[string]any{"value": x}
				}
			}
			b.cap = cp
			// diagnostics are numbered by their own key, not by kind
			b.aid = m.aid
			m.used[c.IID] = true
			m.count["diag"]++
			m.out = append(m.out, b)
		}
	}
}
