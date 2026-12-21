package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMedienStartZiel(t *testing.T) {
	if medienStartZiel(&Config{KaiBaseURL: "https://kai.beispiel.de/test"}) != "" {
		t.Error("Bordwächter öffnet keine Abspielseite")
	}
	got := medienStartZiel(&Config{KaiBaseURL: "https://kai.beispiel.de/test", Rolle: "bildschirm", MedienPfad: "kiosk/medien/3?token=a"})
	if got != "https://kai.beispiel.de/test/kiosk/medien/3?token=a" {
		t.Errorf("Abspielseite falsch: %s", got)
	}
	if kaiHerkunft("https://kai.beispiel.de/test/") != "https://kai.beispiel.de" {
		t.Error("Herkunft für die Chromium-Freigabe")
	}
	if rolleFuerKai("") != "bordwaechter" || rolleFuerKai("audio") != "audio" {
		t.Error("Art im Herzschlag")
	}
}

func TestMedienPositionVomBordwaechter(t *testing.T) {
	bw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/bord/position" || r.URL.Query().Get("token") != "geheim" {
			http.Error(w, "forbidden", 403)
			return
		}
		_, _ = w.Write([]byte(`{"valid":true,"lat":47.65,"lng":9.48}`))
	}))
	defer bw.Close()
	a := &App{cfg: &Config{Rolle: "bildschirm", Bordwaechter: bw.URL, BordwaechterToken: "geheim"}}
	hol := func(remote string) (*httptest.ResponseRecorder, map[string]any) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/medien/position", nil)
		req.RemoteAddr = remote
		a.handleMedienPosition(rec, req)
		var p map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		return rec, p
	}
	rec, p := hol("127.0.0.1:5555")
	if p["valid"] != true || p["lat"] != 47.65 {
		t.Fatalf("Position erwartet: %s", rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Private-Network") != "true" {
		t.Error("Freigabe-Kopf fürs lokale Netz fehlt")
	}
	if rec, _ = hol("192.168.10.50:5555"); rec.Code != 403 {
		t.Fatalf("aus dem Netz muss gesperrt sein, war %d", rec.Code)
	}
	a.cfg = &Config{Rolle: "bildschirm"}
	if _, p = hol("127.0.0.1:5555"); p["valid"] != false {
		t.Fatal("ohne Bordwächter keine Position")
	}
}

func TestHerzschlagUebernimmtAbspielseiteUndBordwaechter(t *testing.T) {
	os.Setenv("BORDWAECHTER_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	defer os.Unsetenv("BORDWAECHTER_CONFIG")
	a := &App{cfg: &Config{Rolle: "audio", MedienPfad: "kiosk/medien/4?token=x"}}
	hr := &HelloResp{Rolle: "audio"}
	hr.Medien = &MedienInfo{Pfad: "kiosk/medien/4?token=y"}
	hr.Bordwaechter = &struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}{URL: "http://192.168.10.20:8090", Token: "t1"}
	a.medienAusHerzschlag(hr)
	c := a.getCfg()
	if c.MedienPfad != "kiosk/medien/4?token=y" || c.Bordwaechter != "http://192.168.10.20:8090" || c.BordwaechterToken != "t1" {
		t.Fatalf("nicht übernommen: %+v", c)
	}
	a.medienAusHerzschlag(&HelloResp{Rolle: "audio"}) // KAI kennt gerade keinen Bordwächter → letzten behalten
	if a.getCfg().Bordwaechter == "" {
		t.Fatal("letzter bekannter Bordwächter darf nicht verloren gehen")
	}
	bwg := &App{cfg: &Config{}}
	bwg.medienAusHerzschlag(&HelloResp{Rolle: "bordwaechter"})
	if bwg.getCfg().Rolle != "" {
		t.Fatal("ein Bordwächter bleibt Bordwächter")
	}
}

func TestBordmusikArgs(t *testing.T) {
	a := bordmusikArgs("https://kai.beispiel.de/test/kiosk/medien/6?token=x", "/home/pi/.config/bordwaechter-bordmusik")
	hat := func(s string) bool {
		for _, x := range a {
			if x == s {
				return true
			}
		}
		return false
	}
	if !hat("--headless=new") || !hat("--autoplay-policy=no-user-gesture-required") || a[len(a)-1] != "https://kai.beispiel.de/test/kiosk/medien/6?token=x" {
		t.Fatalf("Bordmusik ohne Monitor braucht unsichtbaren Browser mit Autoplay und die Abspielseite zuletzt: %v", a)
	}
}

func TestSenkenUndAuswahl(t *testing.T) {
	st := `PipeWire 'pipewire-0' [1.4.2, pi@kai, cookie:123]
 └─ Clients:
        33. WirePlumber

Audio
 ├─ Devices:
 │      49. Built-in Audio                      [alsa]
 │      50. Built-in Audio                      [alsa]
 │
 ├─ Sinks:
 │  *   56. Built-in Audio Digital Stereo (HDMI) [vol: 0.40]
 │      57. Built-in Audio Stereo               [vol: 1.00 MUTED]
 │
 ├─ Sources:
 │      60. Mikrofon                            [vol: 1.00]
 │
 └─ Streams:

Video
 ├─ Devices:
`
	l := senken(st)
	if len(l) != 2 || l[0].ID != "56" || !l[0].Standard || l[1].Name != "Built-in Audio Stereo" {
		t.Fatalf("Tonausgänge falsch gelesen: %+v", l)
	}
	if passendeSenke(l, "analog") != "57" || passendeSenke(l, "hdmi") != "56" {
		t.Fatal("Ausgang laut KAI falsch gewählt")
	}
}

// Selbstprüfung Bordmusik (0.1.136): Browser lief, Abspielseite meldete sich nie (MS-BEISPIEL-4, MS-BEISPIEL-3).
func TestBordmusikWachhund(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	if bordmusikHaengt(true, t0, time.Time{}, true, t0.Add(60*time.Second)) {
		t.Fatal("vor Ablauf der 90 s darf nichts passieren")
	}
	if !bordmusikHaengt(true, t0, time.Time{}, true, t0.Add(91*time.Second)) {
		t.Fatal("ohne jede Meldung nach 90 s muss neu gestartet werden")
	}
	if bordmusikHaengt(true, t0, t0.Add(80*time.Second), true, t0.Add(100*time.Second)) {
		t.Fatal("Seite meldet sich — kein Neustart")
	}
	if bordmusikHaengt(true, t0, time.Time{}, false, t0.Add(10*time.Minute)) {
		t.Fatal("ohne Verbindung zu KAI hilft ein Neustart nicht")
	}
	if !bordmusikHaengt(true, t0, t0.Add(20*time.Second), true, t0.Add(5*time.Minute)) {
		t.Fatal("Seite hat sich gemeldet, schweigt aber seit Minuten — Neustart")
	}
	if bordmusikAndererModus("sitzung", true) != "unsichtbar" || bordmusikAndererModus("unsichtbar", true) != "sitzung" || bordmusikAndererModus("unsichtbar", false) != "unsichtbar" {
		t.Fatal("Wechsel der Betriebsart falsch")
	}
	if bordmusikWachhundAbstand(0) != 0 || bordmusikWachhundAbstand(2) != 0 || bordmusikWachhundAbstand(3) != 10*time.Minute {
		t.Fatal("Abstand nach erfolglosen Wechseln falsch")
	}
}

// 0.1.178 (Befund 16.12.): täglicher Hänger nach 22,77 h — die Seite lief vorher, also erst DIESELBE Betriebsart mit
// demselben Profil (Speicher mit den Offline-Titeln bleibt); frisches Profil erst ab dem dritten erfolglosen Neustart in Folge.
func TestBordmusikWachhundPlan(t *testing.T) {
	pruefe := func(modus string, sitzungDa, warDa bool, wechsel int, neu string, frisch bool) {
		t.Helper()
		if n, f := bordmusikWachhundPlan(modus, sitzungDa, warDa, wechsel); n != neu || f != frisch {
			t.Fatalf("Plan(%s, sitzung=%v, warDa=%v, wechsel=%d) = %s/%v, erwartet %s/%v", modus, sitzungDa, warDa, wechsel, n, f, neu, frisch)
		}
	}
	pruefe("sitzung", true, true, 0, "sitzung", false)       // Hänger nach langer Laufzeit: gleiche Betriebsart, Profil bleibt
	pruefe("unsichtbar", true, true, 0, "unsichtbar", false) // ebenso unsichtbar
	pruefe("sitzung", false, true, 0, "unsichtbar", false)   // Sitzung inzwischen weg
	pruefe("sitzung", true, false, 1, "unsichtbar", false)   // gleicher Neustart half nicht → andere Betriebsart, Profil bleibt
	pruefe("unsichtbar", true, false, 2, "sitzung", true)    // auch die andere schwieg → frisches Profil
	pruefe("sitzung", true, false, 0, "unsichtbar", false)   // nach dem Start nie gemeldet: wie bisher die andere Betriebsart
	// Ablauf wie am Gerät: Hänger → gleiche Betriebsart; schweigt sie → andere; schweigt die → frisches Profil
	modus, wechsel, frischBei := "sitzung", 0, -1
	for i := 0; i < 3; i++ {
		neu, frisch := bordmusikWachhundPlan(modus, true, i == 0, wechsel)
		if frisch && frischBei < 0 {
			frischBei = i
		}
		modus, wechsel = neu, wechsel+1
	}
	if frischBei != 2 {
		t.Fatalf("frisches Profil erst beim dritten Neustart in Folge, war bei %d", frischBei)
	}
}

// 0.1.137: veraltete Chromium-Profilsperre (anderer Rechnername nach dem Koppeln) wird vor dem Start entfernt.
func TestProfilEntsperren(t *testing.T) {
	dir := t.TempDir()
	_ = os.Symlink("alterName-1234", filepath.Join(dir, "SingletonLock"))
	_ = os.WriteFile(filepath.Join(dir, "SingletonCookie"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Preferences"), []byte("{}"), 0o644)
	profilEntsperren(dir)
	if _, err := os.Lstat(filepath.Join(dir, "SingletonLock")); err == nil {
		t.Fatal("SingletonLock muss weg sein")
	}
	if _, err := os.Stat(filepath.Join(dir, "SingletonCookie")); err == nil {
		t.Fatal("SingletonCookie muss weg sein")
	}
	if _, err := os.Stat(filepath.Join(dir, "Preferences")); err != nil {
		t.Fatal("übrige Profildateien bleiben")
	}
}
