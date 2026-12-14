package main

import "testing"

func mapJSON(t *testing.T, js string) accessoryDevice {
	t.Helper()
	accs, err := parseAccessories([]byte(`{"accessories":[` + js + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	d, ok := mapAccessory("AA:BB:CC:DD:EE:FF", accs[0], "de")
	if !ok {
		t.Fatal("not mapped")
	}
	return d
}

func capByKey(d accessoryDevice, key string) *binding {
	for _, b := range d.bindings {
		if b.cap.Key == key {
			return b
		}
	}
	return nil
}

func TestBatteryChargingAndFirmware(t *testing.T) {
	d := mapJSON(t, `{"aid":3,"services":[
	 {"iid":1,"type":"3E","characteristics":[
	  {"iid":2,"type":"23","format":"string","perms":["pr"],"value":"Tür"},
	  {"iid":3,"type":"52","format":"string","perms":["pr"],"value":" 1.2.3 "}]},
	 {"iid":20,"type":"96","characteristics":[
	  {"iid":21,"type":"68","format":"uint8","perms":["pr"],"value":80},
	  {"iid":22,"type":"79","format":"uint8","perms":["pr"],"value":1},
	  {"iid":23,"type":"8F","format":"uint8","perms":["pr"],"value":1}]}]}`)
	val := func(b *binding, v any) map[string]any {
		return b.state(b, func(r charRef) (any, bool) { return v, true })
	}
	ch := capByKey(d, "battery_charging")
	if ch == nil || ch.cap.Type != "binary_sensor" || val(ch, 1)["on"] != true || val(ch, 0)["on"] != false {
		t.Fatalf("charging %+v", ch)
	}
	fw := capByKey(d, "firmware")
	if fw == nil || !fw.cap.Diagnostic || fw.cap.Attributes["report_on_change"] != true || val(fw, " 1.2.3 ")["value"] != "1.2.3" {
		t.Fatalf("firmware %+v", fw)
	}
	lb := capByKey(d, "low_battery")
	if lb == nil || val(lb, 1)["problem"] != true || val(lb, 0)["problem"] != nil {
		t.Fatalf("low_battery %+v", lb)
	}
	// existing keys unchanged, diagnostic of the charging state still there
	for _, k := range []string{"battery", "low_battery", "diag.20.23"} {
		if capByKey(d, k) == nil {
			t.Errorf("key %s missing", k)
		}
	}
}

func TestNoBatteryChargingNoFirmwareWithoutData(t *testing.T) {
	d := mapJSON(t, `{"aid":3,"services":[
	 {"iid":1,"type":"3E","characteristics":[{"iid":2,"type":"23","format":"string","perms":["pr"],"value":"Tür"}]},
	 {"iid":20,"type":"96","characteristics":[{"iid":21,"type":"68","format":"uint8","perms":["pr"],"value":80}]}]}`)
	if capByKey(d, "battery_charging") != nil || capByKey(d, "firmware") != nil {
		t.Error("capabilities without data")
	}
	if capByKey(d, "battery") == nil {
		t.Error("battery missing")
	}
}
