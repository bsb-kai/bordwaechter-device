package main

// Firmware-Anstoß nachholen + Diagnose der Firmware-Abrufe (KAI-Bordgerät 0.1.183, 22.12.2026).
//
// Anlass (Produktion, sechs ESP32-C3-Fühler mit Tiefschlaf 30 Min.): „Auf Sensor aufspielen“ in KAI → der Bordwächter lud die
// Firmware und drückte GENAU EINMAL den Knopf „Firmware aktualisieren“ (nicht zurückgehalten). Die Fühler schliefen — der Druck
// ging verloren, und keiner sagte uns, ob die Fühler danach überhaupt beim Bordwächter nach Firmware fragten.
//
// 1. Nachholen: abonniert ein Sensor das Knopf-Thema (<präfix>/button/firmware_aktualisieren/command — der Bordwächter ist selbst
//    der MQTT-Empfänger und sieht das SUBSCRIBE), seine zuletzt gemeldete Firmware (Textwert firmware_stand) ist nicht die
//    angebotene und die angebotene liegt fertig im Bord-Netz bereit, drückt der Bordwächter den Knopf — höchstens einmal je
//    Aufwachen (Abstand fwNachholAbstand) und höchstens fwNachholMax-mal je Version, dann gibt er auf (Protokollzeile).
//    Unbekannter Stand (z. B. nach einem Neustart des Bordwächters) zählt als „nicht die angebotene“ — ein Druck auf einem
//    aktuellen Sensor schadet nicht (er sieht nach und findet nichts Neues).
// 2. Diagnose: jeder Abruf von /fw/<sensor>/manifest.json und firmware.ota.bin landet gedrosselt im Geräteprotokoll (→ KAI):
//    Sensor, IP, Ergebnis, Bytes, Dauer und wie lange nach dem Abonnieren — so sieht man, ob und wann ein Fühler nachfragt.

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	fwKnopfSuffix = "/button/firmware_aktualisieren/command"
	fwStandSuffix = "/text_sensor/firmware_stand/state"
	// höchstens so oft je angebotener Version nachholen (bei 30 Min. Schlaf ≈ 2 Tage), danach aufgeben + Protokollzeile
	fwNachholMax = 96
)

// höchstens einmal je Aufwachen: ein Akku-Fühler ist Sekunden bis eine Minute wach, ein Dauer-Sensor mit wackeliger
// Verbindung soll nicht bei jedem Wiederverbinden gedrückt werden.
var fwNachholAbstand = 10 * time.Minute

type fwNachholStand struct {
	version    string
	versuche   int
	zuletzt    time.Time
	aufgegeben bool
}

// fwStandGemeldet: Sensor meldet seinen Firmware-Stand (Textwert firmware_stand). Aufrufer hält s.mu.
func (s *Sensorik) fwStandGemeldet(d *sensorDef, topic string, payload []byte) {
	if d == nil || topic != d.Praefix+fwStandSuffix {
		return
	}
	v := strings.TrimSpace(string(payload))
	if v == "" {
		return
	}
	if s.fwGemeldet == nil {
		s.fwGemeldet = map[int]string{}
	}
	alt := s.fwGemeldet[d.ID]
	s.fwGemeldet[d.ID] = v
	if alt == v || d.Firmware == nil || v != d.Firmware.Version {
		return
	}
	if st := s.fwNachhol[d.ID]; st != nil && st.version == v && st.versuche > 0 {
		logEvent("info", fmt.Sprintf("Sensor %s läuft jetzt auf der angebotenen Firmware %s (nach %d nachgeholten Anstößen)", d.Name, v, st.versuche))
	}
}

// fwNachholen: entscheidet beim SUBSCRIBE eines Sensors, ob der Knopf „Firmware aktualisieren“ gedrückt werden soll.
// Rückgabe: Thema des Knopfs (leer = nicht drücken).
func (s *Sensorik) fwNachholen(z mqttZugang, filter []string, jetzt time.Time) string {
	s.mu.Lock()
	if z.IP != "" {
		if s.fwAbonniert == nil {
			s.fwAbonniert = map[string]time.Time{}
		}
		s.fwAbonniert[z.IP] = jetzt
	}
	var d *sensorDef
	thema := ""
	for _, f := range filter {
		kand := s.defs[z.SensorID]
		if kand == nil || !darfThema(kand.Praefix, f) {
			kand = s.defFuerThema(f)
		}
		if kand != nil && passt(f, kand.Praefix+fwKnopfSuffix) {
			d, thema = kand, kand.Praefix+fwKnopfSuffix
			break
		}
	}
	if d == nil || d.Firmware == nil || d.Firmware.Version == "" {
		s.mu.Unlock()
		return ""
	}
	angeboten := d.Firmware.Version
	// erst drücken, wenn die angebotene Firmware fertig im Bord-Netz liegt (firmwareHolen hat sie geladen)
	if s.fwStand[d.ID] != angeboten {
		s.mu.Unlock()
		return ""
	}
	gemeldet := s.fwGemeldet[d.ID]
	if gemeldet == angeboten {
		s.mu.Unlock()
		return ""
	}
	if s.fwNachhol == nil {
		s.fwNachhol = map[int]*fwNachholStand{}
	}
	st := s.fwNachhol[d.ID]
	if st == nil || st.version != angeboten {
		st = &fwNachholStand{version: angeboten}
		s.fwNachhol[d.ID] = st
	}
	if st.aufgegeben || (!st.zuletzt.IsZero() && jetzt.Sub(st.zuletzt) < fwNachholAbstand) {
		s.mu.Unlock()
		return ""
	}
	if st.versuche >= fwNachholMax {
		st.aufgegeben = true
		name := d.Name
		s.mu.Unlock()
		logEvent("warn", fmt.Sprintf("Sensor %s: Firmware %s nach %d nachgeholten Anstößen nicht übernommen — Bordwächter drückt nicht mehr (Sensor neu starten oder per USB aufspielen)", name, angeboten, fwNachholMax))
		return ""
	}
	st.versuche++
	st.zuletzt = jetzt
	n, name := st.versuche, d.Name
	s.mu.Unlock()
	if gemeldet == "" {
		gemeldet = "unbekannt"
	}
	fwMelden("nach|"+name, fmt.Sprintf("Firmware-Anstoß nachgeholt für Sensor %s (%s): meldet %s, angeboten %s — Versuch %d", name, z.IP, gemeldet, angeboten, n))
	return thema
}

// fwSeitAbonniert: wie lange das letzte SUBSCRIBE von dieser Adresse her ist (0 = unbekannt bzw. länger als 10 Min.).
func (s *Sensorik) fwSeitAbonniert(ip string, jetzt time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.fwAbonniert[ip]
	if !ok {
		return 0
	}
	if d := jetzt.Sub(t); d >= 0 && d < 10*time.Minute {
		return d
	}
	return 0
}

func (s *Sensorik) nameVonUser(user string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.defs {
		if d.User == user {
			return d.Name
		}
	}
	return ""
}

// ── Diagnose der Abrufe ──────────────────────────────────────────────────────────────────────────────

// fwAbrufWriter: zählt, was beim Sensor ankommt (Status, Bytes, Schreibfehler = Sensor hat abgebrochen bzw. schläft schon).
type fwAbrufWriter struct {
	http.ResponseWriter
	status int
	n      int64
	fehler error
}

func (w *fwAbrufWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *fwAbrufWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	if err != nil && w.fehler == nil {
		w.fehler = err
	}
	return n, err
}

// fwAbrufText: Protokollzeile zu einem Abruf (rein, testbar). groesse < 0 = Datei nicht da.
func fwAbrufText(name, user, ip, datei string, status int, n, groesse int64, fehler error, dauer, seitAbo time.Duration) (ergebnis, text string) {
	wer := name
	if wer == "" {
		wer = user + " (in KAI unbekannt)"
	}
	switch {
	case groesse < 0:
		ergebnis = "nicht da"
	case fehler != nil || ((status == http.StatusOK) && n < groesse):
		ergebnis = "abgebrochen"
	case status == http.StatusPartialContent:
		ergebnis = "Teil"
	case status >= 200 && status < 300:
		ergebnis = "ok"
	default:
		ergebnis = fmt.Sprintf("HTTP %d", status)
	}
	text = fmt.Sprintf("Sensor %s (%s) holt %s: %s", wer, ip, datei, ergebnis)
	if groesse >= 0 {
		text += fmt.Sprintf(", %d von %d Bytes in %s", n, groesse, dauerText(dauer))
	}
	if fehler != nil {
		text += " (" + fehler.Error() + ")"
	}
	if seitAbo > 0 {
		text += fmt.Sprintf(" · %s nach dem Abonnieren", dauerText(seitAbo))
	}
	return ergebnis, text
}

func dauerText(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return strings.Replace(fmt.Sprintf("%.1f s", d.Seconds()), ".", ",", 1)
}

// fwAbrufMelden: Abruf ins Geräteprotokoll — je Sensor, Datei und Ergebnis höchstens einmal je Stunde; die dazwischen
// unterdrückten Abrufe werden mitgezählt („+n weitere seit der letzten Meldung“).
func fwAbrufMelden(r *http.Request, user, datei string, w *fwAbrufWriter, groesse int64, beginn time.Time) {
	jetzt := time.Now()
	ip := r.RemoteAddr
	if h, _, err := net.SplitHostPort(ip); err == nil {
		ip = h
	}
	status := 0
	var n int64
	var fehler error
	if w != nil {
		status, n, fehler = w.status, w.n, w.fehler
	}
	ergebnis, text := fwAbrufText(sensorik.nameVonUser(user), user, ip, datei, status, n, groesse, fehler, jetzt.Sub(beginn), sensorik.fwSeitAbonniert(ip, jetzt))
	fwMelden("abruf|"+user+"|"+datei+"|"+ergebnis, text)
}

var (
	fwMeldMu    sync.Mutex
	fwMeldStand = map[string]*fwMeldung{}
	fwMeldTakt  = time.Hour
)

type fwMeldung struct {
	zuletzt      time.Time
	unterdrueckt int
}

func fwMelden(schluessel, text string) {
	jetzt := time.Now()
	fwMeldMu.Lock()
	m := fwMeldStand[schluessel]
	if m != nil && jetzt.Sub(m.zuletzt) < fwMeldTakt {
		m.unterdrueckt++
		fwMeldMu.Unlock()
		return
	}
	if m == nil {
		m = &fwMeldung{}
		fwMeldStand[schluessel] = m
	}
	if m.unterdrueckt > 0 {
		text += fmt.Sprintf(" (+%d weitere seit der letzten Meldung)", m.unterdrueckt)
	}
	m.zuletzt, m.unterdrueckt = jetzt, 0
	if len(fwMeldStand) > 500 {
		for k, v := range fwMeldStand {
			if jetzt.Sub(v.zuletzt) > 24*time.Hour {
				delete(fwMeldStand, k)
			}
		}
	}
	fwMeldMu.Unlock()
	logEvent("info", text)
}
