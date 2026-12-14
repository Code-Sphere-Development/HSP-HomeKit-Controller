package main

import "strings"

// defaultLocale is used when the core sends no or an unknown language.
const defaultLocale = "de"

// normalizeLocale reduces the system language sent by the core ("de", "en",
// perhaps "de-DE") to a supported one; anything else becomes "de".
func normalizeLocale(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if l == "de" || l == "en" {
		return l
	}
	return defaultLocale
}

// Texts of capabilities and labels, by key; both tables have the same keys
// (tested).
var textDE = map[string]string{
	"light": "Licht", "switch": "Schalter", "outlet": "Steckdose", "fan": "Ventilator", "climate": "Thermostat",
	"temperature": "Temperatur", "humidity": "Luftfeuchtigkeit", "light_level": "Helligkeit", "air_quality": "Luftqualität",
	"motion": "Bewegung", "occupancy": "Anwesenheit", "contact": "Kontakt", "leak": "Wasser", "smoke": "Rauch",
	"co": "Kohlenmonoxid", "co2": "Kohlendioxid", "lock": "Schloss", "cover": "Rollladen", "garage": "Garagentor",
	"alarm": "Alarmanlage", "button": "Taste", "doorbell": "Klingel", "battery": "Batterie", "low_battery": "Batterie schwach", "battery_charging": "Batterie lädt", "firmware": "Firmware",
	"tamper": "Manipulation", "camera": "Kamera", "camera_active": "Kamera aktiv", "door": "Tür", "window": "Fenster",
	"mode.off": "Aus", "mode.heat": "Heizen", "mode.cool": "Kühlen", "mode.auto": "Automatik",
	"aq.excellent": "Ausgezeichnet", "aq.good": "Gut", "aq.fair": "Mittel", "aq.inferior": "Schlecht", "aq.poor": "Sehr schlecht", "aq.unknown": "Unbekannt",
}

var textEN = map[string]string{
	"light": "Light", "switch": "Switch", "outlet": "Outlet", "fan": "Fan", "climate": "Thermostat",
	"temperature": "Temperature", "humidity": "Humidity", "light_level": "Light level", "air_quality": "Air quality",
	"motion": "Motion", "occupancy": "Occupancy", "contact": "Contact", "leak": "Water", "smoke": "Smoke",
	"co": "Carbon monoxide", "co2": "Carbon dioxide", "lock": "Lock", "cover": "Cover", "garage": "Garage door",
	"alarm": "Alarm system", "button": "Button", "doorbell": "Doorbell", "battery": "Battery", "low_battery": "Battery low", "battery_charging": "Battery charging", "firmware": "Firmware",
	"tamper": "Tamper", "camera": "Camera", "camera_active": "Camera active", "door": "Door", "window": "Window",
	"mode.off": "Off", "mode.heat": "Heat", "mode.cool": "Cool", "mode.auto": "Auto",
	"aq.excellent": "Excellent", "aq.good": "Good", "aq.fair": "Fair", "aq.inferior": "Inferior", "aq.poor": "Poor", "aq.unknown": "Unknown",
}

// text returns the text with the given key in the locale (normalized here);
// an unknown key comes back unchanged.
func text(locale, key string) string {
	tbl := textDE
	if normalizeLocale(locale) == "en" {
		tbl = textEN
	}
	if t, ok := tbl[key]; ok {
		return t
	}
	return key
}
