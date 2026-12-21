package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Config: alle Einstellungen des Bordgeräts. Wird als JSON gespeichert und über die lokale
// Web-Oberfläche gepflegt. Bewusst flach + mit Defaults, damit "installieren → eintragen → läuft".
type Config struct {
	KaiBaseURL    string `json:"kai_base_url"`   // z. B. https://kai.beispiel.de  (Gerät ruft <base>/api/edge/… )
	EdgeToken     string `json:"edge_token"`     // je Gerät, aus KAI-Verwaltung
	ReportScan    bool   `json:"report_scan"`    // Netz-Scan (Geräte-Lebenszeichen → Asset Manager): ja/nein; nutzt den Edge-Token
	ShipID        int    `json:"ship_id"`        // optional; 0 = aus dem Bundle übernehmen
	SendPosition  bool   `json:"send_position"`  // GPS direkt an KAI melden (aus, falls HA das liefert)
	Listen        string `json:"listen"`         // lokale UI/API, z. B. ":8090"
	UIPassword    string `json:"ui_password"`    // Schutz der lokalen Oberfläche (leer = offen im Bordnetz)
	HAPassword    string `json:"ha_password"`    // eigenes Passwort für Home Assistant (leer = HA nutzt UIPassword)
	Hostname      string `json:"hostname"`       // Gerätename (hostnamectl + /etc/hosts); Gerät danach als <hostname>.local erreichbar
	SSHPassword   string `json:"ssh_password"`   // Passwort des SSH-Benutzers "pi" (leer = unverändert; kommt aus KAI)
	VNCPassword   string `json:"vnc_password"`   // Passwort für den VNC-Fernzugriff (leer = unverändert)
	DisplayToken  string `json:"display_token"`  // Token für die Kiosk-Anzeige (/anzeige?token=…), leer = Anzeige aus
	DisplayView   string `json:"display_view"`   // Startansicht des Geräte-Kiosks: "pilot" | "seekarte"
	DisplayRotate string `json:"display_rotate"` // Bildschirmdrehung des Monitors: "normal"|"left"|"right"|"inverted"
	// Seekarte im Hochformat: "kompakt" (oben kleiner, mehr Karte) | "gross" (bisherige Darstellung). Gepflegt in KAI
	// (Anzeige am Monitor), nicht am Monitor selbst (2026-11-26: „Voreinstellung … und keiner kann es verändern“).
	DisplaySize string `json:"display_size"`
	// Standalone-/Offline-Navigation OHNE KAI: Ziel aus dem gespeicherten Streckennetz wählen.
	// Nur dann zeigt die Seekarte das Ziel-Auswahlfeld. Wer KAI nutzt, bekommt die Route automatisch
	// aus dem Bundle und braucht das nicht. Vorgabe: aus.
	Standalone bool `json:"standalone"`

	GPS struct {
		Source     string `json:"source"` // "teltonika" | "nmea" (USB-GPS-Maus) | "manual"
		Device     string `json:"device"` // nur "nmea": serielles Gerät, z. B. /dev/ttyACM0 oder /dev/ttyUSB0
		Baud       int    `json:"baud"`   // nur "nmea": Baudrate (Vorgabe 9600)
		Host       string `json:"host"`
		Port       int    `json:"port"`
		Unit       int    `json:"unit"`    // Modbus-Unit-ID
		LatReg     int    `json:"lat_reg"` // Holding-Register (konfigurierbar, an echter Teltonika verifizieren)
		LngReg     int    `json:"lng_reg"`
		SpeedReg   int    `json:"speed_reg"`   // -1 = nicht vorhanden
		HeadingReg int    `json:"heading_reg"` // -1 = nicht vorhanden
		Format     string `json:"format"`      // "float32" | "int32_1e7" | "int32_1e6"
		PollSec    int    `json:"poll_sec"`
		// Router bei GPS ohne Fix automatisch neu starten (gpsneustart.go, ab 0.1.158, 2026-12-03). nil = an.
		AutoNeustart           *bool `json:"auto_neustart,omitempty"`
		AutoNeustartMin        int   `json:"auto_neustart_min,omitempty"`         // nach … Min. ohne Fix (0 = Vorgabe 10)
		AutoNeustartAbstandMin int   `json:"auto_neustart_abstand_min,omitempty"` // frühestens wieder nach … Min. (0 = Vorgabe 120)
	} `json:"gps"`

	SIFA struct {
		TriggerCombo      string `json:"trigger_combo"` // "gps" | "camera" | "both" | "either"
		ReAlarmSec        int    `json:"realarm_sec"`   // Ereignis-SIFA: Wiederholung nach Quittieren, solange Ursache besteht
		DeadmanOn         bool   `json:"deadman_on"`    // allgemeine SIFA (Totmann)
		DeadmanSec        int    `json:"deadman_sec"`
		DeadmanPrewarnSec int    `json:"deadman_prewarn_sec"` // Sek. NACH der grünen Lampe bis zur Hupe (Frist zum Quittieren)
		// Scharf erst draußen (Nutzervorgabe 2026-10-22): SIFA und Kamera-Alarm je getrennt im Hafenkreis
		// (Radius je Hafen aus KAI) und/oder unter einer Mindestgeschwindigkeit stumm. Bild/rote Anzeige
		// bleiben, ein Kamera-Ereignis geht weiter an KAI — nur Hupe und Lampe bleiben aus.
		HarborOff       bool    `json:"harbor_off"`        // SIFA (Totmann + Kurs-Alarm) im Hafen aus
		MinKmh          float64 `json:"min_kmh"`           // SIFA unter X km/h aus (0 = immer scharf)
		CameraHarborOff bool    `json:"camera_harbor_off"` // Kamera-Alarm im Hafen aus
		CameraMinKmh    float64 `json:"camera_min_kmh"`    // Kamera-Alarm unter X km/h aus (0 = immer scharf)
		// Getrennte Schalter (Papier „Bordwächter: Kamera, SIFA und Seekarte“, 2026-12-03, ab 0.1.158). Kommen aus KAI;
		// fehlen sie (älteres KAI), gelten die alten Felder oben (schalterVon in schalter.go).
		An          *bool    `json:"an,omitempty"`           // SIFA (Lampe und Hupe) an/aus
		KameraAlarm *bool    `json:"kamera_alarm,omitempty"` // Alarm bei Kamera-Erkennung (Personen und Boote)
		KursAlarm   *bool    `json:"kurs_alarm,omitempty"`   // Alarm bei Kursabweichung
		RuheHafen   *bool    `json:"ruhe_hafen,omitempty"`   // Ruhe im Hafenkreis: kein Bild, kein Kamera-/Kurs-Alarm, kein Totmann
		RuheMinKmh  *float64 `json:"ruhe_min_kmh,omitempty"` // dieselbe Ruhe unter X km/h (0 = aus)
	} `json:"sifa"`

	GPIO struct {
		Backend      string `json:"backend"` // "sysfs" | "none"
		HornPin      int    `json:"horn_pin"`
		LampPin      int    `json:"lamp_pin"`
		AckPin       int    `json:"ack_pin"`        // Quittier-Taster (Eingang), -1 = keiner
		AckActiveLow bool   `json:"ack_active_low"` // Taster schaltet gegen GND → gedrückt = LOW (statt gegen 3,3V)
		SifaKeyPin   int    `json:"sifa_key_pin"`   // Schlüsselschalter "SIFA an" (Eingang), -1 = keiner
		AufnahmePin  int    `json:"aufnahme_pin"`   // Taster „Aufnahme“ am Steuerstand (Eingang), -1 = keiner (aufnahme.go, ab 0.1.162)
		ActiveLow    bool   `json:"active_low"`     // Relais schaltet bei LOW
		// Eingangs-Vorspannung (Bias) für Taster/Schalter. Leer = alt (sysfs, Chip-Default = Pull-Down).
		// "pullup" = interner Pull-up übers character device (Taster gegen GND: Ruhe HIGH, gedrückt LOW).
		// "pulldown"/"disabled" analog. Pull-up ist der richtige Wert für einen Taster gegen GND.
		InputBias string `json:"input_bias"`
	} `json:"gpio"`

	Camera struct {
		Enabled       bool   `json:"enabled"`
		WebhookSecret string `json:"webhook_secret"` // MxMessage ruft /api/camera/event?secret=… auf
		SnapshotURL   string `json:"snapshot_url"`   // HTTP-Snapshot (bei Alarm geholt, an KAI gehängt)
		StreamURL     string `json:"stream_url"`     // MJPEG-Livestream (flüssiges Live-Bild, AXIS /axis-cgi/mjpg/video.cgi)
		HoldSec       int    `json:"hold_sec"`       // wie lange ein Kamera-Hinweis als aktiv gilt
	} `json:"camera"`

	Detect struct {
		Enabled    bool    `json:"enabled"`     // Objekterkennung (Frigate) ein/aus — ein Image, Feature zuschaltbar
		FrigateURL string  `json:"frigate_url"` // lokal laufendes Frigate, z. B. http://127.0.0.1:5000
		Labels     string  `json:"labels"`      // Komma-getrennt, z. B. "person,boat"
		MinScore   float64 `json:"min_score"`   // Mindest-Score 0..1, darunter wird nicht gemeldet
		PollSec    int     `json:"poll_sec"`    // Abfrageintervall der Frigate-API
		// Welche Erkennungen als KAMERA-HINWEIS für die SIFA zählen ("" = nur melden, kein Alarm;
		// "person" | "boat" | "person,boat"). Dann gelten Auslöser-Stufe (Kamera / GPS und Kamera / GPS oder
		// Kamera) und die Ruhe im Hafen genauso wie beim Ereignis der AXIS-Kamera.
		AlarmLabels string `json:"alarm_labels"`
		// Auflösung, mit der Frigate das Kamerabild auswertet ("1280x720" | "1920x1080" | "3840x2160").
		// Mehr Bildpunkte = größere Reichweite, aber mehr Rechenlast (der Pi 5 entpackt H.264 per Prozessor).
		Aufloesung string `json:"aufloesung"`
		// Wasserfläche: gemeldet/alarmiert wird nur, was mit der Unterkante darin liegt. Horizont = Prozent der
		// Bildhöhe von oben (darüber Himmel/Land), Unten = Prozent von unten ausnehmen (Bug/Deck). Beide 0 = Vollbild.
		HorizontProzent int `json:"horizont_prozent"`
		UntenProzent    int `json:"unten_prozent"`
		// Erkennung als Bild auf der Seekarte zeigen (außer in der Ruhe) — eigener Schalter, hängt nicht an der SIFA (ab 0.1.158)
		Seekarte *bool `json:"seekarte,omitempty"`
	} `json:"detect"`

	// Aufzeichnung auf Knopfdruck (aufnahme.go, ab 0.1.162; 2026-12-03). Aus KAI gepflegt, Vorgabe: Knopf aus, kein Taster
	// (noch nicht freigegeben). Ohne Auslöser läuft kein Mitschnitt. 0/leer = Vorgabe (2 Min., höchstens 10, 30 s, 854x480, 10/s).
	Aufnahme struct {
		SeekarteKnopf bool   `json:"seekarte_knopf"` // Knopf auf der Seekarte
		DauerMin      int    `json:"dauer_min"`      // je Druck
		MaxMin        int    `json:"max_min"`        // höchstens je Aufnahme (ab dem ersten Druck)
		VorlaufSek    int    `json:"vorlauf_sek"`    // vor dem Druck
		Aufloesung    string `json:"aufloesung"`     // z. B. "854x480"
		FPS           int    `json:"fps"`            // Bilder je Sekunde
	} `json:"aufnahme"`

	// AirPlay-Empfänger (nur Rolle Bildschirm/Bordmusik, aus KAI gepflegt): Bildschirm spiegelt Bild über
	// uxplay, Bordmusik nimmt Ton über shairport-sync. Aus KAI kommt nur, ob/PIN/Name — das Bild/der Ton
	// geht direkt vom iPad ans Gerät. Vorgabe: aus (ein Flotten-Update ändert nichts).
	Airplay struct {
		An           bool   `json:"an"`            // Empfänger sichtbar/aktiv
		PinVerlangen bool   `json:"pin_verlangen"` // PIN zum Verbinden nötig (Bildschirm empfohlen, Bordmusik oft aus)
		Pin          string `json:"pin"`           // 4–8 Ziffern (nur wenn PinVerlangen)
		Name         string `json:"name"`          // Anzeigename am Apple-Gerät (aus Schiff + Rolle vorbelegt)
		AutoEndeMin  int    `json:"auto_ende_min"` // entfällt (KAI pflegt es seit 2026-11-16 nicht mehr, nie ausgewertet)
	} `json:"airplay"`

	// Wetter + Pegel in der Anzeige. Werte kommen aus denselben öffentlichen Quellen wie KAI
	// (Open-Meteo / PEGELONLINE) → identische Zahlen, ohne Eingriff ins Pilot-Bundle; läuft mit
	// UND ohne KAI-Verbindung. Vorgabe: beides an, Bodensee/Konstanz.
	Info struct {
		Weather    bool   `json:"weather"` // Wetter anzeigen
		Pegel      bool   `json:"pegel"`   // Pegel anzeigen
		Lat        string `json:"lat"`     // Wetter-Koordinaten (Vorgabe Bodensee/Konstanz)
		Lng        string `json:"lng"`
		PegelUUID  string `json:"pegel_uuid"`  // PEGELONLINE-Stations-UUID (Vorgabe Konstanz)
		PegelLabel string `json:"pegel_label"` // Anzeigename der Station
		PollSec    int    `json:"poll_sec"`    // Abrufintervall
	} `json:"info"`

	// Netzwerk: DHCP (Vorgabe) oder feste IP. Wird als NetworkManager-Keyfile geschrieben und
	// wirkt nach einem Neustart des Geräts — ohne Shell/nmcli (reines Datei-Schreiben).
	Network struct {
		Mode      string `json:"mode"`      // "dhcp" | "static"
		Interface string `json:"interface"` // z. B. "eth0"
		Address   string `json:"address"`   // CIDR, z. B. "192.168.1.50/24"
		Gateway   string `json:"gateway"`   // z. B. "192.168.1.1"
		DNS       string `json:"dns"`       // Komma-getrennt, z. B. "192.168.1.1,1.1.1.1"
	} `json:"network"`

	BundleRefreshSec int `json:"bundle_refresh_sec"`

	// Stand der zuletzt aus KAI übernommenen Einstellungen (0 = noch nie). Siehe kaiconfig.go.
	KaiConfigRev int `json:"kai_config_rev"`

	// Rolle (2026-10-24): leer = Bordwächter; "bildschirm"/"audio" = Bildschirm bzw. Bordmusik; "anzeigerwaechter" =
	// Anzeigerwächter (2026-11-22, anzeiger.go). Kommt beim
	// Koppeln aus KAI, ebenso Abspielseite und Adresse/Lese-Schlüssel des Bordwächters desselben Schiffs.
	Rolle             string `json:"rolle"`
	MedienPfad        string `json:"medien_pfad"`
	MedienTon         string `json:"medien_ton,omitempty"` // Tonausgang aus KAI: hdmi | analog | aus
	Bordwaechter      string `json:"bordwaechter"`
	BordwaechterToken string `json:"bordwaechter_token"`
}

func defaultConfig() *Config {
	c := &Config{
		KaiBaseURL:       "https://kai.beispiel.de",
		Listen:           ":8090",
		SendPosition:     true,
		BundleRefreshSec: 300,
		// KEIN Standard-SSH-Passwort mehr (ab 0.1.109): der frühere feste Wert stand im öffentlichen
		// Quelltext. Das Passwort kommt von KAI (ein Passwort für alle Bordgeräte, mit dem Herzschlag)
		// oder wird vor der Kopplung auf der Geräteseite gesetzt.
	}
	c.GPS.Source = "manual"
	c.GPS.Device = "/dev/ttyACM0"
	c.GPS.Baud = 9600
	c.GPS.Port = 502
	c.GPS.Unit = 1
	c.GPS.LatReg, c.GPS.LngReg = 0, 2
	c.GPS.SpeedReg, c.GPS.HeadingReg = -1, -1
	c.GPS.Format = "float32"
	c.GPS.PollSec = 5
	// Router bei GPS ohne Fix automatisch neu starten (gpsneustart.go): Vorgaben hier eintragen, damit das Gerät sie an KAI meldet
	// (sonst stünde dort „unbekannt – steht nur im Gerät“, bis jemand sie in KAI setzt)
	autoAn := true
	c.GPS.AutoNeustart = &autoAn
	c.GPS.AutoNeustartMin, c.GPS.AutoNeustartAbstandMin = 10, 120
	c.SIFA.TriggerCombo = "either"
	c.SIFA.ReAlarmSec = 15
	c.SIFA.DeadmanSec = 30
	c.SIFA.DeadmanPrewarnSec = 3
	c.GPIO.Backend = "none"
	c.GPIO.HornPin, c.GPIO.LampPin = 17, 27
	c.GPIO.AckPin, c.GPIO.SifaKeyPin = 22, -1
	c.GPIO.AufnahmePin = -1 // Taster für die Aufnahme: keiner (Vorgabe, noch nicht freigegeben)
	// Aufnahme-Vorgaben eintragen, damit das Gerät sie an KAI meldet (sonst stünde dort „noch nicht vom Gerät gemeldet“)
	c.Aufnahme.DauerMin, c.Aufnahme.MaxMin, c.Aufnahme.VorlaufSek = 2, 10, 30
	c.Aufnahme.Aufloesung, c.Aufnahme.FPS = "854x480", 10
	c.Camera.HoldSec = 20
	c.DisplayView = "pilot"
	c.DisplayRotate = "normal"
	c.DisplaySize = "kompakt"
	c.Hostname = "bordwaechter"
	c.Detect.FrigateURL = "http://127.0.0.1:5000"
	c.Detect.Labels = "person,boat"
	c.Detect.MinScore = 0.6
	c.Detect.PollSec = 3
	c.Detect.Aufloesung = "1280x720" // 1080p ließ den Pi der MS-Beispiel hängen (2026-11-02) — erst nach Prüfung höher
	c.Info.Weather = true
	c.Info.Pegel = true
	c.Info.Lat = "47.66"
	c.Info.Lng = "9.18"
	c.Info.PegelUUID = "aa9179c1-17ef-4c61-a48a-74193fa7bfdf" // Konstanz
	c.Info.PegelLabel = "Konstanz"
	c.Info.PollSec = 600
	c.Network.Mode = "dhcp"
	c.Network.Interface = "eth0"
	return c
}

func configPath() string {
	if p := os.Getenv("BORDWAECHTER_CONFIG"); p != "" {
		return p
	}
	if _, err := os.Stat("/etc/bordwaechter"); err == nil {
		return "/etc/bordwaechter/config.json"
	}
	return "config.json"
}

var cfgMu sync.Mutex

func loadConfig() *Config {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := defaultConfig()
	b, err := os.ReadFile(configPath())
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, c) // unbekannte/fehlende Felder behalten die Defaults
	return c
}

func saveConfig(c *Config) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	p := configPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Bundle-Persistenz: das zuletzt von KAI geholte Bundle auf die Platte schreiben und beim Start laden.
// So gelten nach einem Offline-Neustart weiter die KAI-Werte (statt der Code-Defaults). Siehe main.go.
func bundlePath() string {
	if p := os.Getenv("BORDWAECHTER_BUNDLE"); p != "" {
		return p
	}
	if _, err := os.Stat("/etc/bordwaechter"); err == nil {
		return "/etc/bordwaechter/bundle.json"
	}
	return "bundle.json"
}

func saveBundle(b *Bundle) {
	data, err := json.Marshal(b)
	if err != nil {
		return
	}
	p := bundlePath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func loadBundle() *Bundle {
	data, err := os.ReadFile(bundlePath())
	if err != nil {
		return nil
	}
	var b Bundle
	if json.Unmarshal(data, &b) != nil {
		return nil
	}
	return &b
}

// Tageskilometer-Persistenz: Tag + Stand auf die Platte, damit ein Neustart mitten am Tag den
// Zähler nicht verliert. Gilt nur, wenn der gespeicherte Tag dem heutigen Ortstag entspricht.
type todayKmFile struct {
	Date string  `json:"date"`
	Km   float64 `json:"km"`
}

func kmPath() string {
	if p := os.Getenv("BORDWAECHTER_KM"); p != "" {
		return p
	}
	if _, err := os.Stat("/etc/bordwaechter"); err == nil {
		return "/etc/bordwaechter/today_km.json"
	}
	return "today_km.json"
}

func saveTodayKm(date string, km float64) {
	data, err := json.Marshal(todayKmFile{Date: date, Km: km})
	if err != nil {
		return
	}
	p := kmPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func loadTodayKm() (string, float64) {
	data, err := os.ReadFile(kmPath())
	if err != nil {
		return "", 0
	}
	var f todayKmFile
	if json.Unmarshal(data, &f) != nil {
		return "", 0
	}
	return f.Date, f.Km
}
