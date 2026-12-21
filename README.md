# Bordwächter — On-Board-Dienst (Raspberry Pi)

Autonomes Sicherheits-/Assistenzgerät an Bord. Liest die GPS-Position (Teltonika per Modbus,
einfache USB-GPS-Maus per NMEA oder Testquelle), holt aus **KAI** die Fahrrinne + das heutige Bordbuch + Schwellen, rechnet
**lokal in Echtzeit** die Kursabweichung + Pünktlichkeit, schlägt bei Bedarf **Alarm**
(Relais/Hupe/Lampe) mit **SIFA-Quittierung**, meldet Ereignisse/Position an KAI und zeigt alles
über eine kleine **lokale Web-Oberfläche**. Kein Framework, **nur Go-Standardbibliothek** →
ein statisches Binary, wartungsarm.

> ⚠️ Assistenz-/Frühwarnsystem — **kein** Autopilot, **kein** Ersatz für Ausguck, Seekarte und
> amtliche Navigationsmittel. Vor verbindlicher Nutzung Abnahme durch Betreiber/Behörde.

## Bauen

```bash
cd edge/bordwaechter-device
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bordwaechter .   # für Raspberry Pi (64-bit)
```
(Dieses Verzeichnis ist ein eigenständiges Go-Modul und kann 1:1 in ein eigenes GitHub-Repo
`bordwaechter-device` verschoben werden — Releases dann als fertiges Binary.)

## Installieren (auf dem Pi)

```bash
sudo bash install.sh      # Binary nach /usr/local/bin, systemd-Dienst, Config /etc/bordwaechter
```
Danach **http://&lt;pi&gt;:8090** öffnen und eintragen: **KAI-Adresse + Edge-Token** (aus
*KAI → Einstellungen → Schnittstellen → Bordwächter-Geräte*), Schiff, GPS-Quelle, SIFA, GPIO, Kamera.
→ Speichern, läuft.

## KAI-Anbindung (bereits serverseitig vorhanden)

- `GET /api/edge/bundle` — Fahrrinne + heutiges Bordbuch + Schwellen (Token `X-Edge-Token`).
- `POST /api/edge/position` — GPS direkt an KAI (falls HA das nicht liefert).
- `POST /api/edge/event` — Alarm/SIFA/Kamera + optional Snapshot.

## Lokale API (für HACS-Integration / Test)

- `GET /api/status` — kompletter Zustand (Phase, Halt, Soll, Kursabweichung, Alarm, SIFA, Position).
- `GET/POST /api/config` — Einstellungen lesen/speichern.
- `POST /api/ack` — Alarm quittieren / Anwesenheit bestätigen.
- `POST /api/test?out=horn|lamp` — Ausgang kurz testen.
- `POST /api/camera/event?secret=…` — Kamera-Webhook (Mobotix MxMessage).
- `POST /api/position?lat=&lng=&speed_kmh=` — manuelle Testposition.
- `POST /api/aufnahme?aktion=start|plus` — Aufzeichnung auf Knopfdruck starten bzw. um die Dauer verlängern (Knopf auf der
  Seekarte; abgesichert wie `/api/display`: am Gerät ohne, aus dem Netz mit Display-Token). `GET` liefert nur den Zustand.

Alles (außer dem Kamera-Webhook) ist mit dem **UI-Passwort** per Basic-Auth geschützt; die
HACS-Integration nutzt dasselbe Passwort.

## SIFA / Alarm-Logik

- **Ab 0.1.158 getrennte Schalter** (Papier „Bordwächter: Kamera, SIFA und Seekarte“, 2026-12-03; `schalter.go`):
  `sifa.an` (Lampe und Hupe), `deadman_on` (Totmann), `sifa.kamera_alarm` (Alarm bei Kamera-Erkennung), `sifa.kurs_alarm`
  (Alarm bei Kursabweichung), dazu EINE Ruhe für Bild, Kamera-Alarm, Kurs-Alarm und Totmann: `sifa.ruhe_hafen` (im Hafenkreis),
  `sifa.ruhe_min_kmh` (unter X km/h). Fehlen die neuen Felder (älteres KAI), gelten `trigger_combo`, `harbor_off`, `min_kmh`,
  `camera_harbor_off`, `camera_min_kmh` wie bisher. Ob eine Erkennung als Bild auf der Seekarte erscheint, ist `detect.seekarte`
  (unabhängig von der SIFA).
- **Ereignis-SIFA:** Alarm (Hupe/Lampe) → **Quittieren** (Taster) → solange die Ursache besteht, **alle _N_ s erneut** Alarm,
  bis sauber geklärt; ein NEUES Objekt (andere Objektnummer aus Frigate) sofort.
- **Totmann-SIFA (optional):** Anwesenheit muss alle _N_ s bestätigt werden (Vorwarnung → Hupe).
- Ausgänge aus dem Pi (potenzialfreie Relais empfohlen): Hupe, Lampe. Eingang: Quittier-Taster.

## Verdrahtung / galvanische Trennung (Schiff)

Grundsatz: **alles galvanisch trennen, was den Pi verlässt** — Bordnetz (12/24 V), lange
Leitungen, EMV und Spannungsspitzen sind an Bord die Regel. Pins per Config:
`horn_pin` (Vorgabe 17), `lamp_pin` (27), `ack_pin` (22), `sifa_key_pin`, `active_low`.

- **Ausgänge (Hupe, Lampe):** Das Relais trennt bereits die **Last** (potenzialfrei). Zusätzlich
  die Seite **GPIO → Relaisspule** trennen: **opto-isolierte Relaismodule** (Eingang mit PC817)
  verwenden, die **JD-VCC-Brücke entfernen** und die Spulen aus einer **eigenen, isolierten 5 V**
  speisen — erst dann ist der Pi beidseitig getrennt. Ein zusätzlicher diskreter Optokoppler davor
  ist dann überflüssig. `active_low` passend zur Modul-Logik setzen; Freilaufdiode/TVS an der Last.
- **Eingänge (Quittier-Taster, SIFA-Taste): optokoppeln.** Taster schaltet die LED-Seite, der
  Fototransistor zieht den GPIO. Teile: **PC817** (einzeln) bzw. **TLP281** (4-fach SMD); für
  genormte 24-V-Pegel **ISO1212** (isolierter Digitaleingang, IEC 61131). Dazu Entprellung (Software
  + optional RC) und **TVS** gegen Bordnetz-Surges.
- **Empfohlen — Industrie-Pi mit Klemmen-I/O statt Eigenbau-Optokoppler:** fertige Hutschienen-
  Einheiten mit **isolierten Digitaleingängen UND Relais/isolierten Ausgängen auf Schraubklemmen**,
  Weitbereichseingang 9–36 V (Bordnetz direkt), verpolsicher, Watchdog/RTC: **Sfera Labs Iono Pi
  (Max)** (fast maßgeschneidert: Relais + opto-isolierte DI), **Kunbus RevPi Core/Connect + RevPi
  DIO**, alternativ UniPi / Techbase ModBerry / Strato Pi. Die Trennung ist dort ab Werk geprüft;
  bei Iono/RevPi deren Pin-/Treiber-Nummern nutzen (ggf. GPIO-Backend anpassen). Modelle/Preise vor
  Beschaffung am aktuellen Datenblatt prüfen.

## Einstellungen (alle Optionen)

Gerät-seitig editierbar in der **lokalen Oberfläche** (`http://<pi>:8090`, Zahnrad) bzw. direkt in
`config.json`; die schiffs-/schwellenwertbezogenen Werte kommen aus dem **KAI-Bundle**
(*KAI → Einstellungen → Schnittstellen → Bordwächter-Geräte*). Defaults in Klammern.

**Allgemein / KAI-Anbindung**
- `kai_base_url` — KAI-Adresse (z. B. `https://kai.beispiel.de`); das Gerät ruft `<base>/api/edge/…`.
- `edge_token` — je Gerät, aus der KAI-Geräteverwaltung.
- `ship_id` (0 = aus dem Bundle übernehmen).
- `send_position` — GPS direkt an KAI melden (aus lassen, wenn Home Assistant die Position liefert).
- `listen` (`:8090`) — lokale UI/API.
- `ui_password` — Schutz der lokalen Oberfläche (leer = im Bordnetz offen).
- `ha_password` — eigenes Passwort für Home Assistant (leer = nutzt `ui_password`).
- `display_token` — Token der Kiosk-Anzeige (`/anzeige?token=…`); leer = Anzeige aus.
- `bundle_refresh_sec` — wie oft das Bundle (Schiff, Soll-Zeiten, Kurs-Grenzen) von KAI geholt wird.

**GPS** (`gps`)
- `source` — ab 0.1.161 nur noch **Router** (`teltonika`, Vorgabe; ältere `manual`/leer genauso) oder **USB-GPS-Maus** (`nmea`).
  Router = das GPS des Routers (`routergps.go`): dieselben Register wie die
  Router-Diagnose für KAI (Registerkarte aus KAI, sonst Breite 143 / Länge 145 / Tempo 179, float32), Router-Adresse aus KAI bzw.
  `host`; eine über `/api/position` gesetzte Position (nur Test) gilt 2 Minuten vor. An KAI meldet das Gerät die Position dann nur,
  wenn die Router-Diagnose aus ist (sonst doppelt). Die Felder `port`/`unit`/`lat_reg`/`lng_reg`/`speed_reg`/`heading_reg`/`format`/`poll_sec`
  stehen nicht mehr auf der Geräteseite (03.12.: „das versteht doch gar keiner“).
- **Bilder an KAI** (ab 0.1.161, `bildErlaubt` in engine.go): im Hafenkreis und ohne frische Position kein Bild — weder bei der
  Erkennung noch beim Alarm; die Erkennung selbst geht weiter an KAI. KAI löscht Bilder und Erkennungen nach 30 Tagen (`edge-bilder.js`).
- **Modbus** (`teltonika`): `host` / `port` (`502`) / `unit` (`1`) — Verbindung;
  `lat_reg` (`0`) / `lng_reg` (`2`) / `speed_reg` (`-1` = keins) / `heading_reg` (`-1` = keins) —
  Holding-Register; **an der echten Teltonika verifizieren** (Defaults sind Platzhalter);
  `format` — `float32` (Vorgabe) / `int32_1e7` / `int32_1e6`.
- **USB-GPS-Maus** (`nmea`): `device` (`/dev/ttyACM0`) / `baud` (`9600`) — s. eigener Abschnitt unten.
- `poll_sec` (`5`) — Abfrageintervall. Ohne Speed-Register wird die Geschwindigkeit aus der Bewegung abgeleitet.
- `auto_neustart` (an) / `auto_neustart_min` (`10`) / `auto_neustart_abstand_min` (`120`) — ab 0.1.158 (`gpsneustart.go`, 2026-12-03: „er sollte es automatisch machen“): liegt der GPS-Fix des Teltonika (Register 147 gegen Router-Uhr 378) länger als
  `auto_neustart_min` zurück, schreibt der Bordwächter Register 206 = 1 (Neustart) und meldet das an KAI
  (`POST /api/edge/router-auto-neustart`). Nicht, solange der Router (Register 1) noch keinen Mindestabstand läuft oder der eigene
  letzte Versuch (`gps-neustart.json`) kürzer zurückliegt — kein doppelter Neustart bei zwei Bordwächtern am selben Router, keine
  Schleife bei defekter Antenne. Ab 0.1.159 maßgeblich die Router-Adresse (aus KAI bzw. `host`), nicht `source`: in der Produktion
  steht `source` überall auf `manual` (Position über die Router-Diagnose an KAI); nur bei `nmea` (USB-GPS-Maus) nicht.

## Aufzeichnung auf Knopfdruck (ab 0.1.162)

Idee eines Schiffsführers, festgelegt am 03.12.2026 (Papier „Bordwächter: Kamera, SIFA und Seekarte“, Klick-Dummy
https://claude.ai/artifact/HqYFmrXhjMcakZaEaJo5kM). Code: `aufnahme.go`, Prüfungen `aufnahme_test.go`.

- **Auslöser**, je in KAI getrennt einschaltbar, Vorgabe **beide aus** (noch nicht freigegeben): Knopf auf der Seekarte
  (`aufnahme.seekarte_knopf`) und Taster am Steuerstand (`gpio.aufnahme_pin`, -1 = keiner; Polung und Vorspannung wie der
  Quittier-Taster, abgefragt alle 150 ms). **Ohne Auslöser läuft kein Mitschnitt**, der Ringspeicher wird geleert.
- **Ringspeicher:** ffmpeg holt den kleinen RTSP-Strom der AXIS (`/axis-media/media.amp?resolution=854x480&fps=10&audio=0`, Adresse
  aus der Kamera-Adresse in KAI) und schneidet ihn ohne Umrechnen (`-c:v copy`, `-an`) in 10-s-Stücke (MPEG-TS) nach
  `/dev/shm/kai-aufnahme` (Arbeitsspeicher, schont die SD-Karte). Stücke älter als 1 h fallen weg (Sicherung: höchstens 1,5 GB).
  Nimmt die Kamera 854×480 nicht an, versucht das Gerät 800×450 und 640×360 und meldet das im Geräte-Protokoll. Fehlt ffmpeg,
  installiert das Gerät es einmal per apt.
- **Ablauf:** Druck → Aufnahme von Druck − `vorlauf_sek` (30) bis Druck + `dauer_min` (2); jeder weitere Druck („+2 Min.“) verlängert
  um die Dauer bis höchstens Druck + `max_min` (10). Danach die Stücke per `concat` zu einer MP4 (`+faststart`, ohne Ton). ffmpeg
  springt beim Zuschnitt ohne Umrechnen auf das nächste Schlüsselbild — deshalb beginnt der Zuschnitt bis zu 7 s früher.
  Auch im Hafenkreis (Ausnahme von der Bildregel). Position beim Druck und die Spur der Aufnahmezeit (aus der GPS-Quelle des
  Geräts) reisen mit — KAI friert sie ein, `ship_positions` hält dort nur 30 Tage.
- **An KAI:** Warteschlange `<Konfigordner>/aufnahmen/<ref>.json` + `.mp4` (übersteht Neustart). `POST /api/edge/aufzeichnung`
  (`ref, start, ende, knopf, verlaengert, ausloeser, lat, lng, kmh, kurs, dauer_s, bytes, spur`) → `{id, video}`; ist `video`
  falsch, `PUT /api/edge/aufzeichnung/<ref>/video` (`Content-Type: video/mp4`, Rohinhalt). Gelöscht wird erst nach 200; 404
  (KAI kennt Aufzeichnungen noch nicht) → stündlich neu, sonstige Fehler nach 5 Min.
- **Seekarte:** Knopf „● Aufnahme“ unten rechts auf der Karte (nur wenn eingeschaltet), während der Aufnahme „Aufnahme · noch m:ss“
  + „+2 Min.“ und roter Rahmen, danach ~20 s „✓ Aufnahme m:ss gespeichert · wird an KAI gesendet“ — auch in der kleinen Ansicht.
  Zustand in `/api/display` unter `aufnahme`.

## GPS per USB-Maus (günstige Alternative für kleine Boote)

Statt eines Teltonika-Routers reicht eine einfache **USB-GPS-Maus**. Diese Empfänger melden sich
unter Linux als serielles Gerät (`/dev/ttyACM0`, bei manchen `/dev/ttyUSB0`) und senden laufend
NMEA-0183-Sätze (RMC/GGA). Der Bordwächter liest sie direkt — kein Router, kein Bordnetz-Modbus,
kein Zusatzpaket. Ideal für Hobby-/Kleinschiffer: einstecken, in der Konfiguration GPS-Quelle
**„USB-GPS-Maus (NMEA)"** wählen, fertig.

**Empfohlene Hardware** (alle am Pi erprobt, ~15–25 €):
- **VK-162 (u-blox 7, „G-Mouse")** — robuster Standard, Magnetfuß, langes USB-Kabel, meldet sich als
  `/dev/ttyACM0`, 9600 Baud. Amazon.de: <https://www.amazon.de/s?k=VK-162+GPS+Maus> —
  weltweit (`.com`): <https://www.amazon.com/s?k=VK-162+GPS>
- **Diymore / „GPS Maus USB u-blox" (UBX-G7020)** — baugleiche Alternative, oft etwas günstiger.
  Amazon.de: <https://www.amazon.de/s?k=GPS+Maus+USB+u-blox>
- **Budget (NEO-6M USB)** — tut es auch, ältere Chips brauchen länger bis zum ersten Fix und können
  als `/dev/ttyUSB0` erscheinen. Amazon.de: <https://www.amazon.de/s?k=NEO-6M+USB+GPS>

**Einrichten:** Maus einstecken, `ls /dev/ttyACM* /dev/ttyUSB*` zeigt das Gerät. In der Konfiguration
Quelle `nmea`, `device` auf den gefundenen Pfad, `baud` meist `9600` (manche u-blox 38400). Draußen /
am Fenster betreiben — der erste Fix kann 30–60 s dauern; bis dahin meldet der Bordwächter „keine
NMEA-Position". Baudrate wird per `stty` gesetzt, das Gerät als Datei gelesen (CGO aus, kein
serielles Paket nötig).

**SIFA / Alarm** (`sifa`)
- `trigger_combo` — Auslöser: `gps` | `camera` | `both` | `either` (`either`).
- `realarm_sec` (`15`) — Ereignis-SIFA: erneuter Alarm nach Quittieren, solange die Ursache besteht.
- `deadman_on` — Totmann-SIFA aktiv.
- `deadman_sec` (`30`) — Intervall, in dem Anwesenheit bestätigt werden muss.
- `deadman_prewarn_sec` (`5`) — Vorwarnzeit vor dem Totmann-Alarm.

**GPIO** (`gpio`, s. Abschnitt „Verdrahtung")
- `backend` — `sysfs` oder `none` (`none`).
- `horn_pin` (`17`) / `lamp_pin` (`27`) — Ausgänge (Relais).
- `ack_pin` (`22`, `-1` = keiner) — Quittier-Taster (Eingang).
- `sifa_key_pin` (`-1`) — Schlüsselschalter „SIFA an" (Eingang).
- `active_low` — Relais/Ausgang schaltet bei LOW.

**Kamera** (`camera`)
- `enabled` — Kamera-Auswertung aktiv.
- `webhook_secret` — MxMessage ruft `/api/camera/event?secret=…`.
- `snapshot_url` — HTTP-Snapshot, bei Alarm geholt und an KAI gehängt.
- `hold_sec` (`20`) — wie lange ein Kamera-Hinweis als aktiv gilt.

**Netzwerk** (`network`)
- `mode` — `dhcp` (Vorgabe) oder `static`.
- `interface` (`eth0`) / `address` (CIDR) / `gateway` / `dns` (komma-getrennt).

**Serverseitig (KAI-Bundle, wirkt aufs Gerät)**
- Kurs-Grenze je Abschnitt und Basiswert, Hafen-Zone — aus den GPS-Kiosk-Einstellungen.
- „Für die nächste Fahrt Bordbuch anlegen"-Hinweis nach Ankunft (Minuten) — Bundle.
- Schiff, Soll-Zeiten/Reststrecke, Fahrrinnen-Geometrie — Bundle.

## Hinweise / noch zu verifizieren

- **Teltonika-Modbus-Register** (lat/lng + Format) sind **konfigurierbar** und müssen an der
  echten Teltonika verifiziert werden (Defaults sind Platzhalter). Fehlt ein Speed-Register,
  leitet der Dienst die Geschwindigkeit aus der Bewegung ab.
- **GPIO** nutzt sysfs (`/sys/class/gpio`) — dependency-frei; auf aktuellen Pi-OS ggf. durch ein
  gpiochar-Backend ersetzen.
- **Zeitzone des Pi auf `Europe/Berlin` setzen** (`timedatectl set-timezone Europe/Berlin`) — die
  Soll-Zeiten des Bundles sind Ortszeit.
- **SSH + VNC** am Image aktivieren (Fernwartung), Overlay-/Read-only-FS + OS-`unattended-upgrades`
  für wartungsarmen Dauerbetrieb.
- Nicht in dieser Umgebung kompiliert (keine Go-Toolchain vorhanden) — Build per CI/auf dem Pi.

## Komplett-Image (flashen → fertig)

Der Workflow `.github/workflows/image.yml` erzeugt ein **vorkonfiguriertes Raspberry-Pi-Image**, ohne
selbst ein OS zu bauen: Er lädt das **offizielle Raspberry-Pi-OS-Desktop-Image** (SSH + VNC bereits
vorhanden) und legt per Loop-Mount nur noch den Bordwächter-Dienst + ein Erst-Start-Skript hinein
(SSH + VNC an, Hostname `bordwaechter`, Zeitzone Europe/Berlin, Dienst aktiviert). Kein apt/chroot im
Build → keine Debian-Keyring-/Paket-Probleme, baut in wenigen Minuten.

- Bauen: **Actions → image → Run** (Artefakt) oder Tag `img-*` → **Release mit `.img.xz`**.
- Flashen (Raspberry Pi Imager/Etcher), Pi starten — beim ersten Boot richtet sich alles selbst ein
  (SSH, VNC, Hostname, Zeitzone) und startet neu; danach läuft der Dienst.
- **Pro Schiff** nur eine Datei **`bordwaechter.json`** auf die **Boot-Partition** legen (Token/Schiff);
  der Dienst übernimmt sie als `/etc/bordwaechter/config.json`. Alternativ einmal im Web-UI eintragen.
- Standard-Login `pi` / `bordwaechter` (nach dem ersten Start ändern).

## Monitor direkt am Bordwächter-Pi (Geräte-Kiosk)

Der Bordwächter liefert eine Vollbild-Anzeige (`/anzeige` = Pilot, `/seekarte`). Zwei Wege:

- **Anderes Gerät:** im Browser `http://<bordwächter-ip>:8090/anzeige?token=<display_token>` öffnen.
- **Monitor direkt am Pi:** einmalig den Geräte-Kiosk mitinstallieren:
  `sudo bash install.sh --kiosk`
  Danach bootet der Pi in ein Vollbild-Chromium auf die lokale Anzeige (localhost braucht **keinen**
  Token). Startansicht über `display_view` (`pilot`|`seekarte`) in der Konfig-Seite.

## Stopp und Verwerfen während der Aufnahme (ab 0.1.163)

04.12.2026 (MS-BEISPIEL, erste Aufnahme): „Stop, wenn ich meine Aufzeichnung vorher stoppen möchte“ — und Verwerfen für
„aus Versehen gedrückt“. Beide stehen auf der Seekarte nur, solange die Aufnahme läuft (`/api/aufnahme?aktion=stopp|verwerfen`,
`aufnahmeLauf.stoppen/verwerfen` in aufnahme.go). **Stopp** zieht nur das Ende vor, danach derselbe Ablauf (zusammensetzen,
Warteschlange, an KAI). **Verwerfen** erst nach Rückfrage auf der Seekarte („Ja, verwerfen“ / „Nein“): nichts zusammengesetzt,
nichts in der Warteschlange, Anzeige „Aufnahme verworfen · nichts gespeichert“. Bleibt die Rückfrage offen, bis die Zeit um ist,
wird ganz normal gespeichert und gesendet — die Automatik bleibt. In KAI löscht eine Aufnahme nur, wer das Sonderrecht „Daten
endgültig löschen“ hat (mit Grund); KAI merkt sich die Kennung und antwortet einem Gerät, das sie noch einmal sendet, „schon da“.

## Neu laden nach einem Update (ab 0.1.163)

Eine Aktualisierung startet nur den Gerätedienst neu, nicht den Browser am Monitor. Bis 0.1.162 zeigte er deshalb bis zum
nächsten Einschalten die Seekarte/Pilot-Anzeige der alten Fassung (MS-BEISPIEL 04.12.2026: der Knopf „Aufnahme“ fehlte, bis der
Browser neu geladen war). Seit 0.1.163 binden `seekarte.html` und `display.html` `neuladen.js` ein; der Dienst setzt beim
Ausliefern `KAI_SEITE_STAND` = seine Fassung davor (`handleNeuladenJS` in server.go). Die Seite fragt alle 15 s `/api/display`
und lädt neu, sobald dort eine andere Version steht — nicht bei Alarm (Kamera, Totmann/SIFA, Kurs), nicht während einer
Aufnahme, nicht 60 s nach einer Berührung, höchstens einmal je 10 Min. Prüfung: `server/test/bordgeraet-neuladen.test.js`
(läuft in verify.sh) und `neuladen_test.go`.

## Wetter & Pegel in der Anzeige

Pilot- und Seekarten-Ansicht zeigen oben eine Leiste mit **Wetter** (Temperatur, Wind, Regen) und
**Pegel** (cm, Trend ▲/▼ + Rate, Mini-Verlaufslinie). Die Werte kommen aus **denselben Quellen wie
KAI** — Wetter von **Open-Meteo**, Pegel von **PEGELONLINE** —, also identische Zahlen, **ohne Eingriff
ins Pilot-Bundle**; es läuft mit UND ohne KAI-Verbindung. Konfig: *Wetter & Pegel (Anzeige)* (an/aus,
Koordinaten, Pegel-Station/-Name, Intervall). Vorgabe: beides an, Bodensee/Konstanz.

## Tageskilometer

Unter dem Tacho steht **„Heute X,X km"** — die heute gefahrene Strecke des Schiffs, aus der
GPS-Bewegung aufsummiert (GPS-Zittern im Stand und Teleport-Sprünge werden ausgelassen). **Reset um
Mitternacht** (Ortszeit); der Stand wird auf die Platte gesichert (`today_km.json`) und übersteht
einen Neustart mitten am Tag. Auch als Wert `today_km` im Status (→ HA-Sensor „Tageskilometer").
