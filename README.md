# HSP-HomeKit-Controller

HomeKit-Controller-Plugin für HomeSphere (Plugin-ID `homekit`, Name „HomeKit-Geräte“). Es koppelt sich als Controller direkt mit HomeKit-IP-Geräten
(HomeKit Accessory Protocol, wie die HA-Integration „HomeKit Device“) und zeigt deren Funktionen als HomeSphere-Geräte – ohne Apple-Home-Zentrale, ohne Cloud.

## Was es kann

- **Suche** per mDNS (`_hap._tcp`): ungekoppelte Geräte (Status-Flag `sf=1`) werden zum Koppeln angeboten, bereits anderweitig gekoppelte angezeigt.
- **Koppeln** mit dem 8-stelligen Setup-Code: Pair-Setup (SRP-6a 3072/SHA-512, Ed25519, HKDF-SHA-512, ChaCha20-Poly1305), danach bei jeder
  Verbindung Pair-Verify (X25519) und verschlüsselte HTTP-Sitzung.
- **Zustand** über `/accessories` und `/characteristics`; Änderungen kommen sofort per Ereignis (EVENT/1.0). Werte ohne Ereignisunterstützung werden
  zusätzlich im konfigurierbaren Intervall (`poll_seconds`, Standard 30 s) abgefragt; alle 15 Minuten wird die Geräteliste neu gelesen.
- **Steuern**: Befehle schreiben die Eigenschaft und lesen sie zurück.
- **Mehrere Geräte/Brücken**: jede Kopplung kann beliebig viele Zubehörteile enthalten (Brücke); jedes Zubehör wird ein HomeSphere-Gerät.

### Abbildung

| HomeKit-Dienst | HomeSphere |
|---|---|
| Lightbulb | Licht: an/aus, Helligkeit, Farbtemperatur (Kelvin, aus Mired umgerechnet), Farbe (Hue/Sättigung ↔ `#rrggbb`) |
| Switch, Outlet | Schalter (Steckdose mit Darstellung „Steckdose“) |
| Fan, Fan v2 | Ventilator: an/aus, Prozent |
| Thermostat | Klima: Modus (Aus/Heizen/Kühlen/Automatik, nur die vom Gerät erlaubten), Solltemperatur (Grenzen/Schritt vom Gerät), Isttemperatur, Heiz-/Kühlstatus; Luftfeuchte als eigener Sensor |
| Temperature/Humidity/Light/Air-Quality Sensor | Sensoren |
| Motion, Occupancy, Contact, Leak, Smoke, CO, CO₂ | Binärsensoren (Kontakt: an = offen) |
| Lock Mechanism | Schloss: verriegeln/entriegeln (Zustand „klemmt“/unbekannt wird nicht als Wert gemeldet) |
| Window Covering, Door, Window | Rollladen/Abdeckung: öffnen, schließen, Position, Anhalten (wenn das Gerät `HoldPosition` kann) |
| Garage Door Opener | Abdeckung: offen = 100, zu = 0, in Bewegung = 50 |
| Security System | Alarmanlage: Zuhause/Unterwegs/Nacht/Aus (Auslösung wird nicht als Modus gemeldet) |
| Stateless Programmable Switch, Doorbell | Ereignis: Drücken, Doppeldruck, Langdruck (nur, was das Gerät meldet) |
| Battery Service, Status Low Battery, Tampered | Batteriesensor, „Batterie lädt“, „Batterie schwach“ (meldet dann `problem`), „Manipulation“ |
| Accessory Information (Firmware Revision) | Diagnose-Sensor „Firmware“ |
| alles andere Lesbare | Diagnose-Sensor (standardmäßig deaktiviert; ein Administrator kann ihn einschalten) |

Namen folgen der Systemsprache (de/en). Unerreichbare Geräte werden „nicht erreichbar“ (nie „aus“); je Ausfall gibt es eine Warnung im Log, nicht je Versuch.

## Installation

In HomeSphere unter **Verwaltung → Erweiterungen → Plugins → Von GitHub installieren** die Repo-URL
`https://github.com/Code-Sphere-Development/HSP-HomeKit-Controller` eintragen. HomeSphere lädt das Paket des neuesten Releases für die eigene Plattform
(linux/amd64, linux/arm64, darwin/arm64) und installiert es deaktiviert. Die Pakete sind nicht signiert: nur aus diesem Repo installieren.

## Gerät hinzufügen

1. Das HomeKit-Gerät einschalten, im selben Netzwerk (kein Gastnetz), **nicht** mit Apple Home gekoppelt. Ein gekoppeltes Gerät in Apple Home entfernen
   oder am Gerät zurücksetzen.
2. HomeSphere: **Verwaltung → Geräte & Dienste → Integrationen → Gerät hinzufügen → „HomeKit-Gerät koppeln“**. Die Seite sucht (ca. 4 s) und listet
   gefundene Geräte nach Name.
3. Gerät **Auswählen**, **Setup-Code** eingeben (`123-45-678` oder `12345678`; steht am Gerät, im Handbuch oder auf der Verpackung), **Koppeln**
   (oder Enter im Code-Feld). Nach dem Koppeln erscheinen die Geräte nach einigen Sekunden.
4. Nur wenn die Suche das Gerät nicht findet: unter „Weitere Angaben (optional)“ Adresse und Port eintragen. Es sind nur Adressen im Heimnetz erlaubt.

Die **Übersichtsseite** des Plugins (Verwaltung → Erweiterungen → Plugins → HomeKit-Geräte) listet alle Kopplungen nach Name mit Adresse und Zustand und
bietet **Entfernen**. Dabei meldet das Plugin sich zusätzlich am Gerät ab (Pairing entfernen); war das Gerät nicht erreichbar, weist die Seite darauf hin
(dann am Gerät zurücksetzen).

Fehler zeigt die Seite in Klartext (falscher Code, Gerät blockiert nach zu vielen Fehlversuchen, schon gekoppelt, nicht erreichbar …).

## Sicherheit

- Der **Setup-Code** wird nur für das Koppeln benutzt und weder gespeichert noch geloggt noch zurückgegeben (per Test geprüft).
- Die **Schlüssel der Kopplung** (langlebiger Ed25519-Schlüssel dieses Controllers, öffentlicher Schlüssel des Geräts) liegen im Datenverzeichnis des
  Plugins in `pairings.json` (atomar geschrieben, Rechte `0600`). Je Kopplung gibt es eine eigene Controller-Identität. Sie erscheinen nie in Logs, Fehlern,
  Fähigkeiten oder Aktionsergebnissen. Ein Sicherungsbild des Datenverzeichnisses enthält sie: wie ein Passwort behandeln.
- Alle Verbindungen sind zeitbegrenzt, Antworten größenbegrenzt (4 MiB), Pair-Verify prüft die Identität des Geräts anhand des beim Koppeln gespeicherten
  Schlüssels. Es werden nur Ziele im Heimnetz angesprochen (manuelle Adressen: private/Loopback-/Link-Local-Adressen).
- Alle Aktionen und Seiten sind nur für Administratoren.

## Kameras (ab 0.2.0)

Eine HomeKit-Kamera (Dienst „Camera RTP Stream Management“, z. B. Aqara Camera E1) erscheint als **Kamera** mit Standbild und Livebild; ihre Bewegungs- und
Klingel-Dienste sowie der Schalter **Kamera aktiv** („Camera Operating Mode“, wie der Schalter in der Home-App) werden wie andere Dienste abgebildet.

- **Standbild:** HAP-Anfrage `POST /resource` (`{"resource-type":"image", …}`) über die ohnehin bestehende verschlüsselte Sitzung.
- **Livebild:** Das Plugin meldet dem Kern eine Stream-Quelle der Art `homekit` (`homekit://<IP>:<Port>?device_id=…&device_public=…&client_id=…&client_private=…`).
  Der Kern lässt **go2rtc** (MIT) die Kamera mit derselben Controller-Identität ansprechen (eigene HAP-Sitzung, Kamera-Videostrom per SRTP); HAP erlaubt mehrere
  Sitzungen einer Kopplung. Die Adresse enthält den privaten Schlüssel der Kopplung: sie geht nur an den Kern, nie in Logs, Fehler, Fähigkeiten oder zum Browser.
  Voraussetzung ist ein Kern ab **0.8.6** (Quellart `homekit`), Host-Netzwerk und eine Kamera im selben Netz.
- Kameras mit HomeKit Secure Video lassen das Livebild weiterhin zu (HSV betrifft nur die Aufzeichnung); eine Aufzeichnung wird hier nicht angeboten.
- Eine Kamera erlaubt nur wenige gleichzeitige Videoströme (oft 1–2). Ist **Kamera aktiv** aus, liefert sie weder Livebild noch Standbild.
- **Nicht gegen eine echte Kamera geprüft:** Die Tests prüfen die Abbildung, die Standbild-Anfrage/-Antwort (gegen das lokale Test-Gerät) und den Aufbau der Quell-URL
  (Schlüsselkodierung gemäß go2rtc 1.9.15: `client_private` = 64 Byte Ed25519-Schlüssel hex, `device_public` hex). Ob go2rtc die Kamera E1 tatsächlich streamt
  (Audio-Codec AAC-ELD ohne Ton im Browser, Auflösungen, ob die Kamera zusätzlich zum Standbild weitere Sitzungen annimmt), ist angenommen.

## Docker

Die Suche nutzt mDNS (Multicast) und braucht daher **Host-Netzwerk** (`network_mode: host`), sonst findet das Plugin nichts. Mit manueller Adresse und
Port geht das Koppeln auch im Bridge-Netz, solange das Gerät erreichbar ist; die automatische Neu-Zuordnung bei geänderter IP braucht mDNS.

## Grenzen

- **Nur IP-Geräte.** Bluetooth-LE-Geräte (HAP-BLE) und **Thread-Geräte** (HAP über Thread/CoAP, `_hap._udp`) werden weder gefunden noch angesprochen.
  Matter-Geräte gehören ins Matter-Plugin.
- Geräte mit Hardware-Authentifizierung (Apple MFi) werden gekoppelt; der Authentifizierungs-Chip wird nicht geprüft (wie bei anderen Controllern).
- Lautsprecher, Fernseher, Türschlossverwaltung, Wasserventile/Sprinkler, Luftreiniger, Luftbefeuchter, Zubehör mit Kippwinkel u. ä. sind **nicht
  als eigene Funktion** abgebildet; ihre einfachen lesbaren Werte erscheinen als Diagnose-Sensoren, Steuern geht dort nicht.
- HomeKit-Geräte nehmen die Kopplung nur im ungekoppelten Zustand an: vor dem Koppeln hier muss das Gerät aus Apple Home entfernt oder zurückgesetzt sein.
- Ändert ein Gerät seine Dienste im Betrieb, übernimmt das Plugin das spätestens nach 15 Minuten oder bei der nächsten Verbindung.

## Geprüft und angenommen

**Automatisch geprüft (Tests mit einem lokalen Test-Gerät, keine echten Geräte):** TLV8; SRP-6a (Client gegen eine eigene Server-Hälfte); kompletter Pair-Setup
inkl. falschem Code und Fehlercodes des Geräts (belegt, zu viele Versuche, schon gekoppelt, kein Platz); Pair-Verify inkl. unbekanntem Controller und
vertauschter Geräte-Identität; verschlüsselte Rahmen (auch Aufteilung großer Antworten und manipulierte Rahmen); HTTP inkl. chunked und EVENT; Lesen, Schreiben,
Abonnieren, Ereignisse, Abfragen ohne Ereignisse; Ausfall und Wiederverbindung (eine Warnung je Ausfall), neue Adresse per mDNS; Neustart mit gespeicherten
Schlüsseln; Entfernen mit/ohne erreichbares Gerät; Abbildung aller oben genannten Dienste und ihrer Befehle; keine Geheimnisse in Ergebnissen/Logs/Zuständen;
Seiten-Regeln der abgeschotteten Ansicht.

**Nicht gegen echte Geräte geprüft (Annahmen):** Das Test-Gerät ist mit demselben Code und denselben Konstanten gebaut wie der Controller; es beweist die
innere Stimmigkeit, nicht die Verträglichkeit mit echter Firmware. Aus der HAP-Spezifikation bzw. bekannten Controllern angenommen und **noch nicht an echter
Hardware gesehen**: die Darstellung von SRP-Zwischenwerten (A, B, S ohne führende Nullen in Beweis und Schlüssel, k und u aufgefüllt auf 384 Byte), die
HKDF-Texte und Nonces, die UUID-Kennungen der Dienste und Eigenschaften, das Verhalten einzelner Geräte bei Schreibzugriffen (z. B. ob Helligkeit und Ein
gleichzeitig angenommen werden), Wertebereiche und Einheiten. Das Plugin ist deshalb als erste Version (0.1.0) zu behandeln: erst mit einem
unkritischen Gerät ausprobieren.
