package main

// Aufzeichnung auf Knopfdruck (ab 0.1.162; 2026-12-03, Idee eines Schiffsführers — Papier „Bordwächter: Kamera, SIFA und
// Seekarte“, Klick-Dummy https://claude.ai/artifact/HqYFmrXhjMcakZaEaJo5kM).
//
// Festgelegt: Auslöser = Knopf auf der Seekarte und/oder Taster am Steuerstand, je in KAI getrennt einschaltbar, Vorgabe beide AUS
// (noch nicht freigegeben). 2 Minuten je Druck, „+2 Min.“ verlängert, höchstens 10 Minuten, 30 Sekunden Vorlauf, 854×480 mit
// 10 Bildern je Sekunde, OHNE Ton, auch im Hafenkreis (Ausnahme von der Bildregel). Die Aufnahme geht an KAI zum Bordbuch und
// bleibt dort dauerhaft; ohne Netz lädt das Gerät sie nach.
//
// Wie es arbeitet:
//   - Ringspeicher: Solange ein Auslöser eingeschaltet ist und eine Kamera-Adresse in KAI steht, schneidet ffmpeg den kleinen
//     RTSP-Strom der AXIS ohne Umrechnen (-c copy, -an) in 10-s-Stücke (MPEG-TS) in den Arbeitsspeicher (/dev/shm, schont die
//     SD-Karte). Gehalten wird nur, was der Vorlauf braucht (ringHaltenFuer: Vorlauf + ein Stück + Zuschnitt-Puffer, bei 30 s
//     Vorlauf 47 s; ab 0.1.164 — vorher eine Stunde, 04.12.: „30 sec“). Ohne Auslöser läuft NICHTS mit und der Ringspeicher
//     wird geleert.
//   - Knopf: merkt sich Zeitpunkt, Position und Auslöser; Ende = Druck + 2 Min., jeder weitere Druck +2 Min. bis höchstens
//     Druck + 10 Min. Danach werden die Stücke von [Druck − Vorlauf, Ende] zu einer MP4 (+faststart) zusammengesetzt.
//   - Warteschlange im Konfigordner (übersteht Neustart): <ref>.json + <ref>.mp4. Hochladen an KAI in zwei Schritten
//     (POST /api/edge/aufzeichnung, PUT …/<ref>/video); gelöscht wird erst nach 200. 404/Netzfehler → später erneut.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- Einstellungen ----------

type aufnahmeEinst struct {
	Knopf      bool // Knopf auf der Seekarte
	Pin        int  // Taster am Steuerstand (GPIO-Eingang), -1 = keiner
	ActiveLow  bool // wie der Quittier-Taster
	Dauer      time.Duration
	Max        time.Duration
	Vorlauf    time.Duration
	Aufloesung string // „854x480“
	FPS        int
}

// aufnahmeEinstVon: Einstellungen mit Vorgaben (fehlend/0 = Vorgabe) und sinnvollen Grenzen. Rein, testbar.
func aufnahmeEinstVon(c *Config) aufnahmeEinst {
	a := c.Aufnahme
	e := aufnahmeEinst{Knopf: a.SeekarteKnopf, Pin: c.GPIO.AufnahmePin, ActiveLow: c.GPIO.AckActiveLow,
		Dauer: 2 * time.Minute, Max: 10 * time.Minute, Vorlauf: 30 * time.Second, Aufloesung: "854x480", FPS: 10}
	if a.DauerMin > 0 {
		e.Dauer = time.Duration(minInt(a.DauerMin, 30)) * time.Minute
	}
	if a.MaxMin > 0 {
		e.Max = time.Duration(minInt(a.MaxMin, 60)) * time.Minute
	}
	if e.Max < e.Dauer {
		e.Max = e.Dauer
	}
	if a.VorlaufSek > 0 {
		e.Vorlauf = time.Duration(minInt(a.VorlaufSek, 300)) * time.Second
	}
	if w, h, ok := aufloesungLesen(a.Aufloesung); ok {
		e.Aufloesung = fmt.Sprintf("%dx%d", w, h)
	}
	if a.FPS > 0 {
		e.FPS = minInt(a.FPS, 30)
	}
	return e
}

// istBordwaechterRolle: die Aufnahme gibt es nur am Bordwächter (nicht an Bildschirm, Bordmusik, Anzeigerwächter).
func istBordwaechterRolle(r string) bool { return !istMedienRolle(r) && !istAnzeigerRolle(r) }

// aktiv: ist überhaupt ein Auslöser eingeschaltet? Nur dann läuft der Ringspeicher. Der Taster zählt nur mit echtem GPIO.
func (e aufnahmeEinst) aktiv(gpioBackend string) bool {
	return e.Knopf || (e.Pin >= 0 && gpioBackend == "sysfs")
}

func aufloesungLesen(s string) (int, int, bool) {
	p := strings.Split(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", "")), "x")
	if len(p) != 2 {
		return 0, 0, false
	}
	w, e1 := strconv.Atoi(p[0])
	h, e2 := strconv.Atoi(p[1])
	if e1 != nil || e2 != nil || w < 160 || h < 90 || w > 3840 || h > 2160 {
		return 0, 0, false
	}
	return w, h, true
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// aufnahmeAufloesungen: gewünschte Auflösung zuerst, danach die übliche AXIS-Reihe (nicht jede AXIS kennt 854×480 — dann
// nimmt das Gerät die nächstkleinere, die die Kamera annimmt, und meldet es im Protokoll).
func aufnahmeAufloesungen(wunsch string) []string {
	out := []string{wunsch}
	for _, r := range []string{"854x480", "800x450", "640x360"} {
		if r != wunsch {
			out = append(out, r)
		}
	}
	return out
}

// aufnahmeRtsp: RTSP-Strom der AXIS aus der Kamera-Adresse in KAI (wie rtspAusKamera), aber mit Auflösung/Bildrate der Aufnahme
// und ohne Ton (audio=0). Rein, testbar.
func aufnahmeRtsp(stream, snapshot, aufloesung string, fps int) string {
	w, h, ok := aufloesungLesen(aufloesung)
	if !ok {
		w, h = 854, 480
	}
	if fps <= 0 {
		fps = 10
	}
	for _, roh := range []string{stream, snapshot} {
		u, err := url.Parse(strings.TrimSpace(roh))
		if err != nil || u.Host == "" {
			continue
		}
		r := url.URL{Scheme: "rtsp", Host: u.Hostname(), Path: "/axis-media/media.amp", RawQuery: fmt.Sprintf("resolution=%dx%d&fps=%d&audio=0", w, h, fps)}
		if u.User != nil {
			r.User = u.User
		}
		return r.String()
	}
	return ""
}

// ---------- Ablauf einer Aufnahme (rein, testbar) ----------

type aufnahmeLauf struct {
	Ref         string
	Knopf       time.Time // erster Druck
	Start       time.Time // Knopf − Vorlauf
	Ende        time.Time
	Verlaengert int
	Ausloeser   string // seekarte | taster
	Lat, Lng    *float64
	Kmh, Kurs   *float64
	Gestoppt    bool // „Stopp“ auf der Seekarte: Ende vorgezogen, gespeichert und gesendet wie sonst (ab 0.1.163)
	Verworfen   bool // „Verwerfen“ auf der Seekarte: nichts gespeichert, nichts an KAI (ab 0.1.163)
}

func aufnahmeBeginnen(jetzt time.Time, e aufnahmeEinst, ausloeser string, pos *Position) *aufnahmeLauf {
	l := &aufnahmeLauf{Ref: neueRef(), Knopf: jetzt, Start: jetzt.Add(-e.Vorlauf), Ende: jetzt.Add(e.Dauer), Ausloeser: ausloeser}
	if pos != nil && pos.Valid {
		lat, lng, kmh := pos.Lat, pos.Lng, pos.SpeedKmh
		l.Lat, l.Lng, l.Kmh = &lat, &lng, &kmh
		if pos.SpeedKmh > 0.5 { // im Stand ist der Kurs nur der zuletzt gehaltene Wert
			k := math.Mod(pos.Heading+360, 360)
			l.Kurs = &k
		}
	}
	return l
}

// verlaengern: +Dauer, höchstens bis Knopf + Max. true, wenn die Aufnahme dadurch länger wird.
func (l *aufnahmeLauf) verlaengern(e aufnahmeEinst) bool {
	if l.Verworfen {
		return false
	}
	grenze := l.Knopf.Add(e.Max)
	neu := l.Ende.Add(e.Dauer)
	if neu.After(grenze) {
		neu = grenze
	}
	if !neu.After(l.Ende) {
		return false
	}
	l.Ende = neu
	l.Verlaengert++
	return true
}

func (l *aufnahmeLauf) kannVerlaengern(e aufnahmeEinst) bool {
	return l.Ende.Before(l.Knopf.Add(e.Max))
}

// stoppen: „Stopp“ während der Aufnahme (2026-12-04: „Stop, wenn ich meine Aufzeichnung vorher stoppen möchte“) — das Ende
// rückt auf jetzt, danach läuft derselbe Ablauf wie nach Ablauf der Zeit: zusammensetzen, speichern, an KAI senden. Gespeichert
// wird ab dem Vorlauf. true, wenn das Ende dadurch früher liegt. Rein, testbar.
func (l *aufnahmeLauf) stoppen(jetzt time.Time) bool {
	if l.Verworfen || !jetzt.Before(l.Ende) {
		return false
	}
	if jetzt.Before(l.Knopf) {
		jetzt = l.Knopf
	}
	l.Ende = jetzt
	l.Gestoppt = true
	return true
}

// verwerfen: „Verwerfen“ (nach Rückfrage auf der Seekarte) — die Aufnahme endet sofort, es wird nichts gespeichert und nichts an
// KAI gesendet (versehentlich gedrückt). Nur solange sie läuft; ist die Zeit um, wird sie gespeichert und gesendet wie immer.
// Rein, testbar.
func (l *aufnahmeLauf) verwerfen(jetzt time.Time) bool {
	if l.Verworfen || !jetzt.Before(l.Ende) {
		return false
	}
	l.Verworfen = true
	l.Ende = jetzt
	return true
}

func neueRef() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ---------- Ringspeicher ----------

const (
	ringStueck  = 10 * time.Second
	ringMaxByte = int64(1500) << 20 // Sicherung, falls die Kamera viel mehr liefert als erwartet
	ringPrefix  = "ring-"
	ringFormat  = "20060102T150405" // UTC, so schreibt ffmpeg mit TZ=UTC und -strftime
)

func ringOrdner() string {
	if p := os.Getenv("BORDWAECHTER_RING"); p != "" {
		return p
	}
	if st, err := os.Stat("/dev/shm"); err == nil && st.IsDir() {
		return "/dev/shm/kai-aufnahme"
	}
	return filepath.Join(os.TempDir(), "kai-aufnahme")
}

type ringStueckT struct {
	Pfad  string
	Start time.Time
	Bytes int64
}

// ringHaltenFuer: so lange bleibt Kamerabild im Ringspeicher — nur, was der Vorlauf braucht (04.12.: „30 sec“; bis 0.1.163
// hielt das Gerät eine Stunde). Das Stück, in dem der Vorlauf beginnt, wird ganz gebraucht (ffmpeg schneidet an Schlüsselbildern,
// ein Stück ist 10 s oder etwas länger), dazu der Zuschnitt-Puffer. Bei 30 s Vorlauf also 47 s. Rein, testbar.
func ringHaltenFuer(vorlauf time.Duration) time.Duration {
	if vorlauf < 0 {
		vorlauf = 0
	}
	return vorlauf + ringStueck + time.Duration(zuschnittPuffer*float64(time.Second))
}

// ringStueckZeit: Startzeit aus dem Dateinamen ring-20261203T192730.ts (UTC). Rein, testbar.
func ringStueckZeit(name string) (time.Time, bool) {
	n := filepath.Base(name)
	if !strings.HasPrefix(n, ringPrefix) || !strings.HasSuffix(n, ".ts") {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(ringFormat, strings.TrimSuffix(strings.TrimPrefix(n, ringPrefix), ".ts"), time.UTC)
	return t, err == nil
}

func ringLesen(dir string) []ringStueckT {
	es, _ := os.ReadDir(dir)
	var out []ringStueckT
	for _, e := range es {
		t, ok := ringStueckZeit(e.Name())
		if !ok {
			continue
		}
		var n int64
		if fi, err := e.Info(); err == nil {
			n = fi.Size()
		}
		out = append(out, ringStueckT{Pfad: filepath.Join(dir, e.Name()), Start: t, Bytes: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// stueckeFuer: alle Stücke, die [von, bis] berühren, in Reihenfolge. Rein, testbar.
func stueckeFuer(st []ringStueckT, von, bis time.Time) []ringStueckT {
	var out []ringStueckT
	for i, s := range st {
		// Ende eines Stücks = Beginn des nächsten (ffmpeg schneidet an Schlüsselbildern, die Länge schwankt etwas)
		ende := s.Start.Add(ringStueck)
		if i+1 < len(st) {
			ende = st[i+1].Start
		}
		if s.Start.After(bis) || !ende.After(von) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// ringAufraeumen: Stücke älter als halten weg (außer ab behaltenAb, solange eine Aufnahme sie braucht), und höchstens maxByte
// insgesamt (älteste zuerst). Liefert die Zahl gelöschter Stücke.
func ringAufraeumen(dir string, jetzt time.Time, halten time.Duration, maxByte int64, behaltenAb time.Time) int {
	st := ringLesen(dir)
	weg := 0
	var summe int64
	for _, s := range st {
		summe += s.Bytes
	}
	for _, s := range st {
		braucht := !behaltenAb.IsZero() && !s.Start.Add(ringStueck).Before(behaltenAb)
		zuAlt := jetzt.Sub(s.Start) > halten
		zuViel := summe > maxByte
		if braucht || (!zuAlt && !zuViel) {
			continue
		}
		if os.Remove(s.Pfad) == nil {
			weg++
			summe -= s.Bytes
		}
	}
	return weg
}

// ---------- Zustand am Gerät ----------

type aufnahmeFertig struct {
	At        time.Time
	DauerS    int
	Ref       string
	Gesendet  bool
	Fehler    string
	Verworfen bool
}

type aufnahmeDienst struct {
	mu             sync.Mutex
	lauf           *aufnahmeLauf
	speichert      int
	fertig         *aufnahmeFertig
	hinweis        string // warum der Ringspeicher (noch) nicht bereit ist
	bereit         bool
	aufl           string // tatsächlich genutzte Auflösung
	ffmpegOK       bool
	install        time.Time // letzter Installationsversuch
	installLaeuft  bool
	hochladenJetzt chan struct{}
}

var aufn = &aufnahmeDienst{hochladenJetzt: make(chan struct{}, 1)}

// aufnahmeZustand: was die Seekarte braucht (/api/display → aufnahme).
func (a *App) aufnahmeZustand() map[string]any {
	cfg := a.getCfg()
	e := aufnahmeEinstVon(cfg)
	aufn.mu.Lock()
	defer aufn.mu.Unlock()
	jetzt := time.Now()
	z := map[string]any{"knopf": e.Knopf, "taster": e.Pin >= 0 && cfg.GPIO.Backend == "sysfs", "bereit": aufn.bereit,
		"laeuft": false, "speichert": aufn.speichert > 0, "wartet": warteAnzahl(), "aufloesung": aufn.aufl}
	if aufn.hinweis != "" && !aufn.bereit {
		z["hinweis"] = aufn.hinweis
	}
	if l := aufn.lauf; l != nil && l.Verworfen {
		z["verworfen_vor_s"] = 0 // gerade verworfen, aufnahmeBeenden räumt binnen einer Sekunde auf
	} else if l != nil {
		rest := int(math.Ceil(l.Ende.Sub(jetzt).Seconds()))
		if rest < 0 {
			rest = 0
		}
		z["laeuft"], z["rest_s"], z["verlaengert"], z["kann_verlaengern"] = true, rest, l.Verlaengert, l.kannVerlaengern(e)
		z["seit_s"] = int(jetzt.Sub(l.Knopf).Seconds())
	}
	if f := aufn.fertig; f != nil && f.Verworfen && jetzt.Sub(f.At) < 30*time.Second {
		z["verworfen_vor_s"] = int(jetzt.Sub(f.At).Seconds())
	} else if f != nil && jetzt.Sub(f.At) < 30*time.Second {
		z["fertig_dauer_s"], z["fertig_vor_s"], z["fertig_gesendet"] = f.DauerS, int(jetzt.Sub(f.At).Seconds()), f.Gesendet
		if f.Fehler != "" {
			z["fertig_fehler"] = f.Fehler
		}
	}
	return z
}

// aufnahmeDruck: Knopf auf der Seekarte („start“ / „plus“ / „stopp“ / „verwerfen“) oder Taster („taster“ = starten bzw.
// verlängern). Stopp und Verwerfen nur, solange die Aufnahme läuft (ab 0.1.163); danach wird sie gespeichert und gesendet.
// Liefert einen Hinweis, wenn nichts passiert ist.
func (a *App) aufnahmeDruck(aktion string) (bool, string) {
	return a.aufnahmeDruckVon(aktion, "seekarte")
}

// aufnahmeDruckVon: wie aufnahmeDruck, quelle = wo gedrückt wurde: „seekarte“ (Monitor des Bordwächters) oder „kiosk“
// (Knopf in der KAI-Seekarte am Schiffsterminal, über den KAI-Kiosk im Schiffsnetz, ab 0.1.168). Es gibt immer nur EINE
// Aufnahme — der Monitor zeigt sie, egal wo gedrückt wurde. Der Taster bleibt „taster“.
func (a *App) aufnahmeDruckVon(aktion, quelle string) (bool, string) {
	if quelle != "kiosk" {
		quelle = "seekarte"
	}
	cfg := a.getCfg()
	e := aufnahmeEinstVon(cfg)
	if aktion == "taster" {
		if e.Pin < 0 {
			return false, "Kein Taster eingestellt."
		}
	} else if !e.Knopf {
		return false, "Der Knopf auf der Seekarte ist in KAI nicht eingeschaltet."
	}
	aufn.mu.Lock()
	defer aufn.mu.Unlock()
	if aktion == "stopp" || aktion == "verwerfen" {
		l := aufn.lauf
		if l == nil {
			return false, "Die Aufnahme ist schon beendet und wird gespeichert."
		}
		jetzt := time.Now()
		if aktion == "stopp" {
			if !l.stoppen(jetzt) {
				return false, "Die Aufnahme ist schon beendet und wird gespeichert."
			}
			logEvent("info", fmt.Sprintf("Aufnahme vorzeitig beendet (Stopp: %s) um %s — wird gespeichert und an KAI gesendet", ausloeserText(quelle), jetzt.Local().Format("15:04:05")))
			return true, ""
		}
		if !l.verwerfen(jetzt) {
			return false, "Die Aufnahme ist schon beendet und wird gespeichert."
		}
		logEvent("info", "Aufnahme verworfen (Verwerfen: "+ausloeserText(quelle)+") — nichts gespeichert, nichts an KAI gesendet")
		return true, ""
	}
	if l := aufn.lauf; l != nil {
		if aktion == "start" {
			return false, "" // läuft schon (doppelt getippt)
		}
		if !l.verlaengern(e) {
			return false, fmt.Sprintf("Höchstens %d Minuten je Aufnahme.", int(e.Max.Minutes()))
		}
		logEvent("info", fmt.Sprintf("Aufnahme verlängert bis %s (%s)", l.Ende.Local().Format("15:04:05"), ausloeserText(l.Ausloeser)))
		return true, ""
	}
	if aktion == "plus" {
		return false, ""
	}
	if !aufn.bereit {
		h := aufn.hinweis
		if h == "" {
			h = "Die Aufnahme ist noch nicht bereit."
		}
		return false, h
	}
	ausloeser := quelle
	if aktion == "taster" {
		ausloeser = "taster"
	}
	var pos *Position
	if a.eng != nil {
		st := a.eng.Status()
		if st.PosValid && st.PosAgeSec <= 120 {
			p := a.eng.CurrentPos()
			pos = &p
		}
	}
	l := aufnahmeBeginnen(time.Now(), e, ausloeser, pos)
	aufn.lauf = l
	aufn.fertig = nil
	logEvent("info", fmt.Sprintf("Aufnahme gestartet (%s), läuft bis %s", ausloeserText(ausloeser), l.Ende.Local().Format("15:04:05")))
	go a.aufnahmeBeenden(l)
	return true, ""
}

func ausloeserText(s string) string {
	if s == "taster" {
		return "Taster am Steuerstand"
	}
	if s == "kiosk" {
		return "Knopf am Schiffsterminal"
	}
	return "Knopf auf der Seekarte"
}

// aufnahmeBeenden: wartet das (ggf. verlängerte) Ende ab, setzt die Aufnahme zusammen und legt sie in die Warteschlange.
func (a *App) aufnahmeBeenden(l *aufnahmeLauf) {
	for {
		aufn.mu.Lock()
		ende := l.Ende
		aufn.mu.Unlock()
		if !time.Now().Before(ende) {
			break
		}
		time.Sleep(time.Second)
	}
	aufn.mu.Lock()
	if aufn.lauf == l {
		aufn.lauf = nil
	}
	if l.Verworfen { // nach „Verwerfen“: nichts zusammensetzen, nichts in die Warteschlange
		aufn.fertig = &aufnahmeFertig{At: time.Now(), Ref: l.Ref, Verworfen: true}
		aufn.mu.Unlock()
		return
	}
	aufn.speichert++
	start, ende := l.Start, l.Ende
	aufn.mu.Unlock()

	dauer := int(ende.Sub(start).Seconds())
	fehler := ""
	datei, bytes, err := a.aufnahmeZusammensetzen(l)
	if err != nil {
		fehler = err.Error()
		logEvent("error", "Aufnahme konnte nicht gespeichert werden: "+fehler)
	} else {
		var spur []map[string]any
		if a.eng != nil {
			spur = spurFuerAufnahme(a.eng.SpurZwischen(start, ende))
		}
		meta := aufnahmeMeta{Ref: l.Ref, Start: utcZ(start), Ende: utcZ(ende), Knopf: utcZ(l.Knopf), Verlaengert: l.Verlaengert,
			Ausloeser: l.Ausloeser, Lat: l.Lat, Lng: l.Lng, Kmh: l.Kmh, Kurs: l.Kurs, DauerS: dauer, Bytes: bytes, Spur: spur, Datei: filepath.Base(datei)}
		if err := meta.speichern(); err != nil {
			fehler = err.Error()
			logEvent("error", "Aufnahme: Warteschlange nicht beschreibbar: "+fehler)
		} else {
			logEvent("info", fmt.Sprintf("Aufnahme gespeichert: %d:%02d Min., %.1f MB — wird an KAI gesendet", dauer/60, dauer%60, float64(bytes)/1e6))
		}
	}
	aufn.mu.Lock()
	aufn.speichert--
	aufn.fertig = &aufnahmeFertig{At: time.Now(), DauerS: dauer, Ref: l.Ref, Fehler: fehler}
	aufn.mu.Unlock()
	select {
	case aufn.hochladenJetzt <- struct{}{}:
	default:
	}
}

func utcZ(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// spurFuerAufnahme: Positionen der Aufnahmezeit für KAI (KAI friert sie ein — ship_positions hält nur 30 Tage).
// Kurs aus zwei aufeinanderfolgenden Punkten, nur wenn das Schiff sich bewegt hat. Rein, testbar.
func spurFuerAufnahme(sp []spurPunkt) []map[string]any {
	out := make([]map[string]any, 0, len(sp))
	for i, p := range sp {
		m := map[string]any{"t": utcZ(p.TS), "lat": p.Lat, "lng": p.Lng, "kmh": math.Round(p.Kmh*10) / 10, "kurs": nil}
		var a, b *spurPunkt
		if i+1 < len(sp) {
			a, b = &sp[i], &sp[i+1]
		} else if i > 0 {
			a, b = &sp[i-1], &sp[i]
		}
		if a != nil && haversineKm(a.Lat, a.Lng, b.Lat, b.Lng) > 0.005 {
			m["kurs"] = math.Round(bearingDeg(a.Lat, a.Lng, b.Lat, b.Lng))
		}
		out = append(out, m)
	}
	return out
}

// aufnahmeZusammensetzen: Stücke des Ringspeichers → MP4 in der Warteschlange. Wartet, bis das Stück mit dem Ende
// abgeschlossen ist (ein neueres liegt vor), höchstens 40 s.
func (a *App) aufnahmeZusammensetzen(l *aufnahmeLauf) (string, int64, error) {
	dir := ringOrdner()
	for i := 0; i < 40; i++ {
		st := ringLesen(dir)
		if n := len(st); n > 0 && st[n-1].Start.After(l.Ende) {
			break
		}
		time.Sleep(time.Second)
	}
	st := stueckeFuer(ringLesen(dir), l.Start, l.Ende)
	if len(st) == 0 {
		return "", 0, fmt.Errorf("im Ringspeicher liegt für die Zeit kein Kamerabild")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return "", 0, fmt.Errorf("ffmpeg fehlt")
	}
	if err := os.MkdirAll(warteOrdner(), 0o700); err != nil {
		return "", 0, err
	}
	pfade := make([]string, len(st))
	for i, s := range st {
		pfade[i] = s.Pfad
	}
	ziel := filepath.Join(warteOrdner(), l.Ref+".mp4")
	teil := ziel + ".part"
	versatz, dauer := zuschnitt(l.Start.Sub(st[0].Start).Seconds(), l.Ende.Sub(l.Start).Seconds())
	args := ffmpegZusammenArgs(pfade, versatz, dauer, teil)
	if err := lauf(3*time.Minute, "ffmpeg", args...); err != nil {
		// Rückfall ohne Zuschnitt (ganze Stücke) — lieber ein paar Sekunden mehr als gar keine Aufnahme
		if err2 := lauf(3*time.Minute, "ffmpeg", ffmpegZusammenArgs(pfade, -1, 0, teil)...); err2 != nil {
			_ = os.Remove(teil)
			return "", 0, fmt.Errorf("ffmpeg: %v", err)
		}
	}
	if err := os.Rename(teil, ziel); err != nil { // neuer Name, nie an Ort und Stelle überschrieben
		return "", 0, err
	}
	fi, err := os.Stat(ziel)
	if err != nil {
		return "", 0, err
	}
	return ziel, fi.Size(), nil
}

// zuschnittPuffer: ffmpeg springt beim Zuschnitt ohne Umrechnen auf das NÄCHSTE Schlüsselbild (am Testbild nachgestellt: aus 4,0 s
// wurden 6,4 s). Deshalb beginnt der Zuschnitt bis zu 7 s früher (AXIS: Schlüsselbild alle 3,2 s, manche Einstellungen 6,2 s) —
// lieber ein paar Sekunden mehr Vorlauf als einer, der fehlt.
const zuschnittPuffer = 7.0

// zuschnitt: Beginn (Sekunden ab dem ersten Stück) und Länge für ffmpeg. Rein, testbar.
func zuschnitt(versatz, dauer float64) (float64, float64) {
	if versatz < 0 {
		versatz = 0
	}
	ss := versatz - zuschnittPuffer
	if ss < 0 {
		ss = 0
	}
	return ss, dauer + (versatz - ss)
}

// ffmpegZusammenArgs: Stücke per concat (MPEG-TS lässt sich aneinanderhängen) ohne Umrechnen in eine MP4, ohne Ton.
// versatz < 0 = ohne Zuschnitt. Rein, testbar.
func ffmpegZusammenArgs(pfade []string, versatz, dauer float64, ziel string) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	if versatz > 0 {
		args = append(args, "-ss", strconv.FormatFloat(versatz, 'f', 1, 64))
	}
	args = append(args, "-i", "concat:"+strings.Join(pfade, "|"))
	if versatz >= 0 && dauer > 0 {
		args = append(args, "-t", strconv.FormatFloat(dauer, 'f', 1, 64))
	}
	return append(args, "-map", "0:v:0", "-c", "copy", "-an", "-avoid_negative_ts", "make_zero", "-movflags", "+faststart", "-f", "mp4", ziel)
}

// ffmpegRingArgs: der laufende Mitschnitt in 10-s-Stücke. Rein, testbar.
func ffmpegRingArgs(rtsp, dir string) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-rtsp_transport", "tcp", "-timeout", "15000000",
		"-i", rtsp, "-map", "0:v:0", "-an", "-c:v", "copy", "-f", "segment", "-segment_time", strconv.Itoa(int(ringStueck.Seconds())),
		"-segment_format", "mpegts", "-strftime", "1", filepath.Join(dir, ringPrefix+"%Y%m%dT%H%M%S.ts")}
}

// ---------- Ringspeicher-Dienst ----------

// aufnahmeRingLoop hält den Mitschnitt am Laufen, solange ein Auslöser eingeschaltet ist (sonst: nichts, Ringspeicher leer).
func (a *App) aufnahmeRingLoop() {
	var (
		cmd       *exec.Cmd
		fertig    chan error
		quelle    string
		gestartet time.Time
		versuch   int // Index in aufnahmeAufloesungen
		pauseBis  time.Time
		meldung   = map[string]time.Time{}
	)
	melde := func(level, text string) { // dieselbe Zeile höchstens alle 30 Min.
		if t, ok := meldung[text]; ok && time.Since(t) < 30*time.Minute {
			return
		}
		meldung[text] = time.Now()
		logEvent(level, text)
	}
	stopp := func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			<-fertig
		}
		cmd, fertig = nil, nil
	}
	setze := func(bereit bool, hinweis, aufl string) {
		aufn.mu.Lock()
		aufn.bereit, aufn.hinweis, aufn.aufl = bereit, hinweis, aufl
		aufn.mu.Unlock()
	}
	dir := ringOrdner()
	for {
		cfg := a.getCfg()
		e := aufnahmeEinstVon(cfg)
		aufls := aufnahmeAufloesungen(e.Aufloesung)
		if versuch >= len(aufls) {
			versuch = 0
		}
		rtsp := aufnahmeRtsp(cfg.Camera.StreamURL, cfg.Camera.SnapshotURL, aufls[versuch], e.FPS)
		switch {
		case !e.aktiv(cfg.GPIO.Backend):
			if cmd != nil {
				stopp()
				logEvent("info", "Aufnahme auf Knopfdruck ausgeschaltet — Mitschnitt beendet, Ringspeicher geleert")
			}
			_ = os.RemoveAll(dir)
			setze(false, "Die Aufnahme ist in KAI nicht eingeschaltet.", "")
			quelle, versuch = "", 0
		case rtsp == "":
			stopp()
			_ = os.RemoveAll(dir)
			setze(false, "In KAI ist keine Kamera-Adresse gepflegt.", "")
		case !a.ffmpegDa():
			setze(false, "Die Aufnahme wird vorbereitet (ffmpeg wird installiert).", "")
		case time.Now().Before(pauseBis):
			// nach einem Fehlschlag kurz warten
		default:
			if cmd != nil && rtsp != quelle {
				stopp() // Kamera-Adresse, Auflösung oder Bildrate in KAI geändert
			}
			if cmd == nil {
				_ = os.MkdirAll(dir, 0o700)
				c := exec.Command("ffmpeg", ffmpegRingArgs(rtsp, dir)...)
				c.Env = append(os.Environ(), "TZ=UTC")
				var stderr bytes.Buffer
				c.Stderr = &stderr
				if err := c.Start(); err != nil {
					setze(false, "Mitschnitt startet nicht: "+err.Error(), "")
					pauseBis = time.Now().Add(time.Minute)
					break
				}
				cmd, quelle, gestartet = c, rtsp, time.Now()
				fertig = make(chan error, 1)
				go func(c *exec.Cmd, ch chan error, buf *bytes.Buffer) {
					err := c.Wait()
					if err != nil && buf.Len() > 0 {
						t := strings.TrimSpace(buf.String())
						if len(t) > 300 {
							t = t[len(t)-300:]
						}
						err = fmt.Errorf("%v: %s", err, t)
					}
					ch <- err
				}(c, fertig, &stderr)
			}
			select {
			case err := <-fertig: // ffmpeg beendet
				cmd, fertig = nil, nil
				st := ringLesen(dir)
				neues := len(st) > 0 && st[len(st)-1].Start.After(gestartet.Add(-2*time.Second))
				if time.Since(gestartet) < 30*time.Second && !neues {
					melde("warn", fmt.Sprintf("Aufnahme: Kamera liefert %s nicht (%v)", aufls[versuch], err))
					versuch++
					if versuch >= len(aufls) {
						versuch = 0
						pauseBis = time.Now().Add(time.Minute)
						setze(false, "Der Kamera-Strom für die Aufnahme ist nicht erreichbar.", "")
					}
				} else {
					melde("warn", fmt.Sprintf("Aufnahme: Mitschnitt neu gestartet (%v)", err))
					pauseBis = time.Now().Add(5 * time.Second)
				}
			default:
			}
			if cmd != nil {
				st := ringLesen(dir)
				frisch := len(st) > 0 && time.Since(st[len(st)-1].Start) < 3*ringStueck
				if !frisch && time.Since(gestartet) > 45*time.Second {
					melde("warn", "Aufnahme: seit 30 s kein neues Kamerabild — Mitschnitt wird neu gestartet")
					stopp()
					break
				}
				if frisch {
					if aufls[versuch] != e.Aufloesung {
						melde("info", fmt.Sprintf("Aufnahme: die Kamera nimmt %s nicht an, aufgenommen wird mit %s", e.Aufloesung, aufls[versuch]))
					}
					setze(true, "", aufls[versuch])
				} else {
					setze(false, "Die Aufnahme startet gerade.", "")
				}
			}
		}
		aufn.mu.Lock()
		var behalten time.Time
		if aufn.lauf != nil {
			behalten = aufn.lauf.Start
		}
		aufn.mu.Unlock()
		ringAufraeumen(dir, time.Now(), ringHaltenFuer(e.Vorlauf), ringMaxByte, behalten)
		time.Sleep(3 * time.Second)
	}
}

// ffmpegDa: ffmpeg vorhanden? Sonst einmal (höchstens stündlich) über apt installieren — wie Docker bei der Objekterkennung.
func (a *App) ffmpegDa() bool {
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		return true
	}
	aufn.mu.Lock()
	if aufn.installLaeuft || time.Since(aufn.install) < time.Hour {
		aufn.mu.Unlock()
		return false
	}
	aufn.installLaeuft, aufn.install = true, time.Now()
	aufn.mu.Unlock()
	go func() {
		defer func() { aufn.mu.Lock(); aufn.installLaeuft = false; aufn.mu.Unlock() }()
		logEvent("info", "Aufnahme: ffmpeg wird installiert")
		_ = lauf(10*time.Minute, "apt-get", "update")
		if err := lauf(30*time.Minute, "apt-get", "install", "-y", "--no-install-recommends", "ffmpeg"); err != nil {
			logEvent("error", "Aufnahme: ffmpeg ließ sich nicht installieren: "+err.Error())
			return
		}
		logEvent("info", "Aufnahme: ffmpeg installiert")
	}()
	return false
}

// aufnahmeTasterLoop: Taster am Steuerstand (Flanke in den „gedrückt“-Zustand), alle 150 ms — kurze Drücke gehen nicht verloren.
func (a *App) aufnahmeTasterLoop() {
	vorher := false
	for {
		cfg := a.getCfg()
		e := aufnahmeEinstVon(cfg)
		if e.Pin < 0 || cfg.GPIO.Backend != "sysfs" || a.eng == nil {
			vorher = false
			time.Sleep(2 * time.Second)
			continue
		}
		raw, err := a.eng.LeseEingang(e.Pin)
		gedrueckt := raw
		if e.ActiveLow {
			gedrueckt = !raw
		}
		if err == nil && gedrueckt && !vorher {
			if ok, h := a.aufnahmeDruck("taster"); !ok && h != "" {
				logEvent("info", "Aufnahme-Taster: "+h)
			}
		}
		if err == nil {
			vorher = gedrueckt
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// ---------- Warteschlange + Hochladen ----------

func warteOrdner() string { return filepath.Join(filepath.Dir(configPath()), "aufnahmen") }

type aufnahmeMeta struct {
	Ref         string           `json:"ref"`
	Start       string           `json:"start"`
	Ende        string           `json:"ende"`
	Knopf       string           `json:"knopf"`
	Verlaengert int              `json:"verlaengert"`
	Ausloeser   string           `json:"ausloeser"`
	Lat         *float64         `json:"lat"`
	Lng         *float64         `json:"lng"`
	Kmh         *float64         `json:"kmh"`
	Kurs        *float64         `json:"kurs"`
	DauerS      int              `json:"dauer_s"`
	Bytes       int64            `json:"bytes"`
	Spur        []map[string]any `json:"spur,omitempty"`
	Datei       string           `json:"-"`
}

func (m aufnahmeMeta) speichern() error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	p := filepath.Join(warteOrdner(), m.Ref+".json")
	if err := os.WriteFile(p+".part", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".part", p)
}

// warteschlange: wartende Aufnahmen, älteste zuerst (nach Knopf-Zeit).
func warteschlange() []aufnahmeMeta {
	es, _ := os.ReadDir(warteOrdner())
	var out []aufnahmeMeta
	for _, e := range es {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(warteOrdner(), e.Name()))
		var m aufnahmeMeta
		if err != nil || json.Unmarshal(b, &m) != nil || m.Ref == "" {
			continue
		}
		m.Datei = m.Ref + ".mp4"
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Knopf < out[j].Knopf })
	return out
}

func warteAnzahl() int {
	n := 0
	es, _ := os.ReadDir(warteOrdner())
	for _, e := range es {
		if strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

func aufnahmeLoeschen(ref string) {
	_ = os.Remove(filepath.Join(warteOrdner(), ref+".mp4"))
	_ = os.Remove(filepath.Join(warteOrdner(), ref+".json"))
}

// aufnahmeSenden: eine Aufnahme an KAI. Liefert nil, wenn sie dort ist (dann lokal gelöscht), sonst den Grund.
func aufnahmeSenden(k *KaiClient, m aufnahmeMeta, hc *http.Client) error {
	data, code, err := k.do("POST", "/api/edge/aufzeichnung", m)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("KAI antwortet %d auf die Anmeldung der Aufnahme", code)
	}
	var r struct {
		ID    int  `json:"id"`
		Video bool `json:"video"`
	}
	_ = json.Unmarshal(data, &r)
	if !r.Video {
		f, err := os.Open(filepath.Join(warteOrdner(), m.Datei))
		if err != nil {
			return fmt.Errorf("Videodatei fehlt: %v", err)
		}
		defer f.Close()
		fi, _ := f.Stat()
		req, err := http.NewRequest("PUT", k.base+"/api/edge/aufzeichnung/"+url.PathEscape(m.Ref)+"/video", f)
		if err != nil {
			return err
		}
		req.ContentLength = fi.Size()
		req.Header.Set("X-Edge-Token", k.token)
		req.Header.Set("Content-Type", "video/mp4")
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("KAI antwortet %d auf das Video: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}
	aufnahmeLoeschen(m.Ref)
	return nil
}

// aufnahmeHochladenLoop: Warteschlange an KAI, sofort nach einer neuen Aufnahme und sonst minütlich; nach einem Fehler je
// Aufnahme 5 Min. Pause (bei 404 = KAI kennt Aufzeichnungen noch nicht: eine Stunde).
func (a *App) aufnahmeHochladenLoop() {
	hc := &http.Client{Timeout: 10 * time.Minute}
	pause := map[string]time.Time{}
	gemeldet := map[string]time.Time{}
	for {
		select {
		case <-aufn.hochladenJetzt:
		case <-time.After(time.Minute):
		}
		k := a.getKai()
		if k == nil || a.getCfg().EdgeToken == "" {
			continue
		}
		for _, m := range warteschlange() {
			if time.Now().Before(pause[m.Ref]) {
				continue
			}
			if err := aufnahmeSenden(k, m, hc); err != nil {
				warte := 5 * time.Minute
				if strings.Contains(err.Error(), "antwortet 404") {
					warte = time.Hour
				}
				pause[m.Ref] = time.Now().Add(warte)
				if t, ok := gemeldet[m.Ref]; !ok || time.Since(t) > time.Hour {
					gemeldet[m.Ref] = time.Now()
					logEvent("warn", "Aufnahme noch nicht an KAI übertragen ("+err.Error()+") — neuer Versuch später")
				}
				continue
			}
			delete(pause, m.Ref)
			delete(gemeldet, m.Ref)
			logEvent("info", fmt.Sprintf("Aufnahme an KAI übertragen (%d:%02d Min., %.1f MB)", m.DauerS/60, m.DauerS%60, float64(m.Bytes)/1e6))
			aufn.mu.Lock()
			if aufn.fertig != nil && aufn.fertig.Ref == m.Ref {
				aufn.fertig.Gesendet = true
			}
			aufn.mu.Unlock()
		}
	}
}

// ---------- lokaler Endpunkt für die Seekarte ----------

func (a *App) handleAufnahme(w http.ResponseWriter, r *http.Request) {
	if !a.displayAuthOK(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, map[string]any{"aufnahme": a.aufnahmeZustand()})
		return
	}
	aktion := r.URL.Query().Get("aktion")
	switch aktion {
	case "plus", "stopp", "verwerfen":
	default:
		aktion = "start"
	}
	ok, hinweis := a.aufnahmeDruck(aktion)
	writeJSON(w, map[string]any{"ok": ok, "hinweis": hinweis, "aufnahme": a.aufnahmeZustand()})
}

// ---------- Schiffsterminal (KAI-Kiosk im Schiffsnetz, ab 0.1.168) ----------

// handleBordAufnahme: GET/POST /api/bord/aufnahme?token=<bord_token>[&aktion=start|plus|stopp|verwerfen] — dieselben Aktionen und
// derselbe Stand wie der Knopf auf der Seekarte am Monitor, für die KAI-Seekarte am Schiffsterminal (2026-12-08: „es sollte
// nicht einer, der an Land das Ding bedient, einfach etwas aufzeichnen können“). Aufgerufen NUR vom KAI-Kiosk an Bord (der die
// KAI-Seite auf localhost bedient); KAI selbst hat keinen Weg hierher. Schlüssel = Lese-Schlüssel aus dem Herzschlag (bord_token).
// Nur am Bordwächter und nur, wenn der Knopf-Auslöser in KAI eingeschaltet ist (sonst 403, Stand lesen bleibt erlaubt).
func (a *App) handleBordAufnahme(w http.ResponseWriter, r *http.Request) {
	if !bordTokenPasst(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	cfg := a.getCfg()
	if !istBordwaechterRolle(cfg.Rolle) {
		http.Error(w, "keine Aufnahme an diesem Gerät", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, map[string]any{"aufnahme": a.aufnahmeZustand()})
		return
	}
	if !aufnahmeEinstVon(cfg).Knopf {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		writeJSON(w, map[string]any{"ok": false, "hinweis": "Der Knopf auf der Seekarte ist in KAI nicht eingeschaltet.", "aufnahme": a.aufnahmeZustand()})
		return
	}
	aktion := r.URL.Query().Get("aktion")
	switch aktion {
	case "start", "plus", "stopp", "verwerfen":
	default:
		http.Error(w, "aktion: start, plus, stopp oder verwerfen", http.StatusBadRequest)
		return
	}
	ok, hinweis := a.aufnahmeDruckVon(aktion, "kiosk")
	writeJSON(w, map[string]any{"ok": ok, "hinweis": hinweis, "aufnahme": a.aufnahmeZustand()})
}
