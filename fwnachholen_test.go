package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 21.12.2026 (Produktion, sechs ESP32-C3-Fühler im Tiefschlaf): der einmalige Knopfdruck bei neuer Firmware ging verloren,
// weil die Fühler schliefen. Der Bordwächter holt ihn nach, sobald der Sensor das Knopf-Thema abonniert.

func nachholSensorik() *Sensorik {
	s := neueSensorik()
	s.defs[13] = &sensorDef{ID: 13, Art: "esphome", Name: "BEISPIEL-FUEHLER-1", User: "bw-fuehler01", Praefix: "bw-fuehler01",
		Firmware: &sensorFirmware{Version: "2026.12.21.1754", Pfad: "/api/edge/firmware/13", Chip: "ESP32-C3"}}
	return s
}

const knopf = "bw-fuehler01/button/firmware_aktualisieren/command"

func TestFirmwareAnstossNachholenRegeln(t *testing.T) {
	t.Setenv("BORDWAECHTER_DEVLOG", filepath.Join(t.TempDir(), "devlog.json"))
	z := mqttZugang{SensorID: 13, Praefix: "bw-fuehler01", IP: "192.168.1.103"}
	t0 := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)

	s := nachholSensorik()
	// angeboten, aber noch nicht fertig im Bord-Netz → nicht drücken
	if th := s.fwNachholen(z, []string{knopf}, t0); th != "" {
		t.Fatal("ohne bereitliegende Firmware gedrückt")
	}
	s.fwStand[13] = "2026.12.21.1754"
	// anderes Thema abonniert → nicht drücken
	if th := s.fwNachholen(z, []string{"bw-fuehler01/switch/x/command"}, t0); th != "" {
		t.Fatal("bei fremdem Thema gedrückt")
	}
	// Stand unbekannt (Neustart des Bordwächters) → drücken
	if th := s.fwNachholen(z, []string{knopf}, t0); th != knopf {
		t.Fatalf("nicht gedrückt (%q)", th)
	}
	// im selben Aufwachen nicht noch einmal
	if th := s.fwNachholen(z, []string{knopf}, t0.Add(20*time.Second)); th != "" {
		t.Fatal("zweimal im selben Aufwachen")
	}
	// Sensor meldet seine alte Firmware, nächstes Aufwachen 30 Min. später → wieder drücken
	s.mu.Lock()
	s.fwStandGemeldet(s.defs[13], "bw-fuehler01/text_sensor/firmware_stand/state", []byte("2026.12.18.0908"))
	s.mu.Unlock()
	if th := s.fwNachholen(z, []string{knopf}, t0.Add(30*time.Minute)); th != knopf {
		t.Fatal("beim nächsten Aufwachen nicht nachgeholt")
	}
	// Wildcard-Abonnement trifft den Knopf ebenso
	if th := s.fwNachholen(z, []string{"bw-fuehler01/button/#"}, t0.Add(60*time.Minute)); th != knopf {
		t.Fatal("Wildcard-Abonnement nicht erkannt")
	}
	// Sensor meldet die angebotene Version → nie mehr drücken, Protokollzeile „läuft jetzt auf …“
	s.mu.Lock()
	s.fwStandGemeldet(s.defs[13], "bw-fuehler01/text_sensor/firmware_stand/state", []byte("2026.12.21.1754\n"))
	s.mu.Unlock()
	if th := s.fwNachholen(z, []string{knopf}, t0.Add(90*time.Minute)); th != "" {
		t.Fatal("trotz aktueller Firmware gedrückt")
	}
	if enthaelt(protokollZeilen(), "läuft jetzt auf der angebotenen Firmware 2026.12.21.1754 (nach 3 nachgeholten Anstößen)") == 0 {
		t.Fatalf("Erfolg nicht protokolliert: %v", protokollZeilen())
	}
	// neue Version angeboten → Zählung beginnt neu
	s.defs[13].Firmware.Version, s.fwStand[13] = "2026.12.22.0800", "2026.12.22.0800"
	if th := s.fwNachholen(z, []string{knopf}, t0.Add(91*time.Minute)); th != knopf {
		t.Fatal("neue Version nicht angestoßen")
	}
}

// Nicht endlos: nach fwNachholMax Versuchen je Version gibt der Bordwächter auf und sagt es.
func TestFirmwareAnstossNachholenGibtAuf(t *testing.T) {
	t.Setenv("BORDWAECHTER_DEVLOG", filepath.Join(t.TempDir(), "devlog.json"))
	s := nachholSensorik()
	s.fwStand[13] = "2026.12.21.1754"
	z := mqttZugang{SensorID: 13, Praefix: "bw-fuehler01"}
	t0 := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	n := 0
	for i := 0; i < fwNachholMax+10; i++ {
		if s.fwNachholen(z, []string{knopf}, t0.Add(time.Duration(i)*30*time.Minute)) != "" {
			n++
		}
	}
	if n != fwNachholMax {
		t.Fatalf("%d Anstöße, erwartet %d", n, fwNachholMax)
	}
	if enthaelt(protokollZeilen(), "nicht übernommen — Bordwächter drückt nicht mehr") != 1 {
		t.Fatalf("Aufgeben nicht genau einmal gemeldet: %v", protokollZeilen())
	}
}

// Ende zu Ende über den echten MQTT-Empfänger: Sensor meldet sich an, abonniert den Knopf → bekommt PRESS. Auch beim
// gemeinsamen Zugang (ohne SensorID) und im Durchreichen-Modus (der Firmware-Stand wird trotzdem erkannt).
func TestFirmwareAnstossUeberMQTT(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BORDWAECHTER_DEVLOG", filepath.Join(dir, "devlog.json"))
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	s := nachholSensorik()
	s.fwStand[13] = "2026.12.21.1754"
	s.durchreichen = true
	b := neuerMQTTBroker(func(u, p string) (mqttZugang, bool) {
		return mqttZugang{Alle: true}, u == "mqttuser" && p == "geheim"
	}, s.eingang)
	s.broker = b
	b.abonniert = func(z mqttZugang, filter []string) {
		if th := s.fwNachholen(z, filter, time.Now()); th != "" {
			b.Senden(th, []byte("PRESS"), false)
		}
	}
	if err := b.Starten("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer b.Stoppen()

	verbinde := func() (net.Conn, *bufio.Reader) {
		c, err := net.Dial("tcp", b.ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(c)
		_, _ = c.Write(mqttConnect("mqttuser", "geheim"))
		if k, p := lesePaket(t, r); k != 0x20 || p[1] != 0 {
			t.Fatalf("Anmeldung abgelehnt: %x %v", k, p)
		}
		return c, r
	}
	abonniere := func(c net.Conn, r *bufio.Reader) {
		_, _ = c.Write(mqttPaket(0x82, append([]byte{0, 1}, append(mqttStr(knopf), 0)...)))
		if k, _ := lesePaket(t, r); k != 0x90 {
			t.Fatalf("SUBACK erwartet, bekam %x", k)
		}
	}

	// 1. Aufwachen: Stand unbekannt → PRESS direkt nach dem SUBACK
	c, r := verbinde()
	abonniere(c, r)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	k, p := lesePaket(t, r)
	if k>>4 != 3 || !strings.HasPrefix(string(p[2:]), knopf) || !strings.HasSuffix(string(p), "PRESS") {
		t.Fatalf("Knopf nicht gedrückt: %x %q", k, p)
	}
	// Sensor meldet (durchgereicht) die angebotene Version
	_, _ = c.Write(mqttPaket(0x30, append(mqttStr("bw-fuehler01/text_sensor/firmware_stand/state"), []byte("2026.12.21.1754")...)))
	time.Sleep(50 * time.Millisecond)
	c.Close()
	s.mu.Lock()
	gemeldet := s.fwGemeldet[13]
	s.mu.Unlock()
	if gemeldet != "2026.12.21.1754" {
		t.Fatalf("Firmware-Stand beim Durchreichen nicht erkannt: %q", gemeldet)
	}

	// 2. Aufwachen (Abstand abgelaufen): aktuell → KEIN Druck
	s.mu.Lock()
	s.fwNachhol[13].zuletzt = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	c, r = verbinde()
	defer c.Close()
	abonniere(c, r)
	_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := r.ReadByte(); err == nil {
		t.Fatal("aktueller Sensor bekam trotzdem eine Nachricht")
	}
}

// Diagnose: jeder Abruf von manifest.json/firmware.ota.bin steht (gedrosselt) im Geräteprotokoll.
func TestFirmwareAbrufProtokoll(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("BORDWAECHTER_DEVLOG", filepath.Join(dir, "devlog.json"))
	logMu.Lock()
	logBuf = nil
	logMu.Unlock()
	fwMeldMu.Lock()
	fwMeldStand = map[string]*fwMeldung{}
	fwMeldMu.Unlock()
	ordner := filepath.Join(sensorOrdner(), "fw", "bw-fuehler01")
	if err := os.MkdirAll(ordner, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ordner, "manifest.json"), []byte(`{"name":"BEISPIEL-FUEHLER-1","version":"2026.12.21.1754"}`), 0o644)
	sensorik.mu.Lock()
	sensorik.defs[13] = &sensorDef{ID: 13, Name: "BEISPIEL-FUEHLER-1", User: "bw-fuehler01", Praefix: "bw-fuehler01"}
	if sensorik.fwAbonniert == nil {
		sensorik.fwAbonniert = map[string]time.Time{}
	}
	sensorik.fwAbonniert["127.0.0.1"] = time.Now().Add(-1300 * time.Millisecond)
	sensorik.mu.Unlock()
	defer func() {
		sensorik.mu.Lock()
		delete(sensorik.defs, 13)
		delete(sensorik.fwAbonniert, "127.0.0.1")
		sensorik.mu.Unlock()
	}()
	mux := http.NewServeMux()
	(&App{}).sensorRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for i := 0; i < 3; i++ {
		r, err := http.Get(srv.URL + "/fw/bw-fuehler01/manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	r, _ := http.Get(srv.URL + "/fw/bw-fuehler01/firmware.ota.bin")
	if r.StatusCode != 404 {
		t.Fatalf("fehlende Datei: Status %d", r.StatusCode)
	}
	r.Body.Close()
	z := protokollZeilen()
	if enthaelt(z, "Sensor BEISPIEL-FUEHLER-1 (127.0.0.1) holt manifest.json: ok, 57 von 57 Bytes in") != 1 {
		t.Fatalf("Manifest-Abruf nicht genau einmal protokolliert: %v", z)
	}
	if enthaelt(z, "nach dem Abonnieren") < 1 {
		t.Fatalf("Abstand zum Abonnieren fehlt: %v", z)
	}
	if enthaelt(z, "Sensor BEISPIEL-FUEHLER-1 (127.0.0.1) holt firmware.ota.bin: nicht da") != 1 {
		t.Fatalf("fehlende Firmware nicht protokolliert: %v", z)
	}
	// nach der Stunde: nächste Meldung zählt die unterdrückten mit
	fwMeldMu.Lock()
	fwMeldStand["abruf|bw-fuehler01|manifest.json|ok"].zuletzt = time.Now().Add(-2 * time.Hour)
	fwMeldMu.Unlock()
	r, _ = http.Get(srv.URL + "/fw/bw-fuehler01/manifest.json")
	r.Body.Close()
	if enthaelt(protokollZeilen(), "(+2 weitere seit der letzten Meldung)") != 1 {
		t.Fatalf("unterdrückte Abrufe nicht mitgezählt: %v", protokollZeilen())
	}
}

func TestFirmwareAbrufText(t *testing.T) {
	e, txt := fwAbrufText("BEISPIEL-FUEHLER-4", "bw-fuehler04", "192.168.1.171", "firmware.ota.bin", 200, 400000, 1003424, errors.New("broken pipe"), 2400*time.Millisecond, 0)
	if e != "abgebrochen" || txt != "Sensor BEISPIEL-FUEHLER-4 (192.168.1.171) holt firmware.ota.bin: abgebrochen, 400000 von 1003424 Bytes in 2,4 s (broken pipe)" {
		t.Fatalf("%s | %s", e, txt)
	}
	if e, _ := fwAbrufText("", "x", "ip", "manifest.json", 200, 10, 10, nil, time.Millisecond, 0); e != "ok" {
		t.Fatal(e)
	}
	if e, _ := fwAbrufText("", "x", "ip", "firmware.ota.bin", 206, 10, 100, nil, time.Millisecond, 0); e != "Teil" {
		t.Fatal(e)
	}
	if _, txt := fwAbrufText("", "x", "ip", "manifest.json", 0, 0, -1, nil, 0, 0); !strings.Contains(txt, "x (in KAI unbekannt)") {
		t.Fatal(txt)
	}
}
