package main

// GPS-Auslöser für fremde Abspielsysteme (Peter 2026-12-14, ab KAI-Bordgerät 0.1.176).
//
// KAI pflegt je Schiff beliebig viele Auslöser (Administration → Monitoring → GPS-Auslöser): Punkt + Radius, hinein|hinaus,
// eine Adresse, Sperrzeit. Der Bordwächter holt sie über POST /api/edge/gps-ausloeser (mit Stand, nur bei Änderung neu),
// speichert sie in <config-dir>/ausloeser/ausloeser.json (gilt nach Neustart ohne Netz weiter) und prüft JEDE SEKUNDE mit der
// aktuellen Position (dieselbe wie Seekarte und Kurs-Alarm, meist das GPS des Routers), ob das Schiff einen Kreis betritt bzw.
// verlässt. Bei einem echten Wechsel ruft er GENAU EINE Adresse per HTTP GET auf — Zeichen für Zeichen unverändert, ohne
// Kopfzeilen, einmal (bei Netzfehler bis 60 s nach der Auslösung erneut, danach verworfen). Das Ergebnis geht zurück an KAI
// (gepuffert in ausloeser/puffer.json, nachgeliefert, idempotent über ref).
//
// Regeln (rein, getestet in ausloeser_test.go):
//   • nur auf einen WECHSEL reagieren — bestätigt durch gaBestaetigen Positionen hintereinander auf der neuen Seite und mit
//     einem Rand (Hysterese) gegen GPS-Springen am Kreisrand;
//   • beim Start bzw. ohne bekannten Vorzustand NICHT auslösen (erst der Zustand, dann der Wechsel);
//   • ohne frische Position (älter als 300 s, vgl. gpsFixMaxAlter) nichts tun; nach einer Lücke > 300 s ist der Zustand unbekannt;
//   • Sperrzeit je Auslöser (in ausloeser/sperre.json, übersteht Neustart).
// ⚠️ Die Adresse trägt einen Zugangs-Token — im Protokoll nur gaMaskiere() (dieselbe Regel wie maskiereAdresse in KAI).

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	gaPositionMaxAlter   = 300 * time.Second // ohne frischere Position: nichts tun
	gaLueckeNeu          = 300 * time.Second // längere Lücke zwischen zwei Positionen → Zustand unbekannt
	gaBestaetigen        = 2                 // Positionen hintereinander auf der neuen Seite
	gaWiederholenBis     = 60 * time.Second  // Netzfehler: bis so lange nach der Auslösung erneut versuchen
	gaWiederholenAbstand = 5 * time.Second
	gaZeitlimit          = 10 * time.Second
	gaPufferMax          = 500
	gaPaket              = 100
	gaTaktKai            = 60 * time.Second  // Stand in KAI prüfen (Antwort ohne Liste, solange nichts geändert ist)
	gaTaktOhneKai        = 300 * time.Second // KAI kennt die Route noch nicht (404)
)

type gaAusloeser struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	Lat       float64 `json:"lat"`
	Lng       float64 `json:"lng"`
	RadiusM   float64 `json:"radius_m"`
	Ausloesen string  `json:"ausloesen"` // hinein | hinaus
	Adresse   string  `json:"adresse"`
	SperreMin int     `json:"sperre_min"`
}

// sig: was die Kreisprüfung beeinflusst — ändert es sich, beginnt der Zustand dieses Auslösers neu (ohne Auslösen).
func (a gaAusloeser) sig() string {
	return fmt.Sprintf("%.7f|%.7f|%.1f|%s", a.Lat, a.Lng, a.RadiusM, a.Ausloesen)
}

type gaErgebnis struct {
	Ref          string  `json:"ref"`
	AusloeserID  int     `json:"ausloeser_id"`
	Richtung     string  `json:"richtung"`
	AusgeloestAt string  `json:"ausgeloest_at"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
	Status       int     `json:"status,omitempty"`
	Fehler       string  `json:"fehler,omitempty"`
	DauerMs      int64   `json:"dauer_ms"`
	Versuche     int     `json:"versuche"`
	Ergebnis     string  `json:"ergebnis"` // ok | fehler | verworfen
}

// ── Maskierung (wie maskiereAdresse in server/src/gps-ausloeser.js) ──
var (
	gaGeheimParam = regexp.MustCompile(`(?i)([?&;][^=&#;"'\s]*(?:token|key|secret|pass|pwd|auth|sig)[^=&#;"'\s]*=)[^&#;"'\s]*`)
	gaKennwort    = regexp.MustCompile(`(?i)^([a-z][a-z0-9+.-]*://[^/@:?#]+):[^@/?#]*@`)
)

func gaMaskiere(s string) string {
	s = gaGeheimParam.ReplaceAllString(s, "${1}••••")
	return gaKennwort.ReplaceAllString(s, "${1}:••••@")
}

// ── Kreisregel ──
func gaHysterese(r float64) float64 { return math.Min(30, math.Max(10, r*0.05)) }

type gaZustand struct {
	sig      string
	bekannt  bool
	drin     bool
	kandidat int
}

type gaPruefer struct {
	zustand  map[int]*gaZustand
	letzteTS time.Time
	sperre   map[int]time.Time // letzte Auslösung je Auslöser
}

func neuGaPruefer() *gaPruefer {
	return &gaPruefer{zustand: map[int]*gaZustand{}, sperre: map[int]time.Time{}}
}

type gaAuslosung struct {
	A        gaAusloeser
	Richtung string
	Pos      Position
	At       time.Time
}

// schritt: eine Prüfung mit der aktuellen Position. Liefert, was jetzt ausgelöst wird, und was nur wegen der Sperrzeit
// nicht ausgelöst wurde (für das Geräte-Protokoll). Nur NEUE Positionen zählen (die Position kommt alle paar Sekunden,
// geprüft wird jede Sekunde).
func (p *gaPruefer) schritt(liste []gaAusloeser, pos Position, jetzt time.Time) (los, gesperrt []gaAuslosung) {
	if !pos.Valid || pos.TS.IsZero() || jetzt.Sub(pos.TS) > gaPositionMaxAlter {
		return nil, nil
	}
	if !p.letzteTS.IsZero() && !pos.TS.After(p.letzteTS) {
		return nil, nil // dieselbe Position wie eben
	}
	if !p.letzteTS.IsZero() && pos.TS.Sub(p.letzteTS) > gaLueckeNeu {
		for _, z := range p.zustand {
			z.bekannt, z.kandidat = false, 0
		}
	}
	p.letzteTS = pos.TS
	gesehen := map[int]bool{}
	for _, a := range liste {
		gesehen[a.ID] = true
		z := p.zustand[a.ID]
		if z == nil || z.sig != a.sig() {
			z = &gaZustand{sig: a.sig()}
			p.zustand[a.ID] = z
		}
		d := haversineKm(pos.Lat, pos.Lng, a.Lat, a.Lng) * 1000
		var drin bool
		switch {
		case d <= a.RadiusM:
			drin = true
		case d > a.RadiusM+gaHysterese(a.RadiusM):
			drin = false
		default:
			continue // im Rand: keine Aussage, nichts ändern
		}
		if !z.bekannt {
			z.bekannt, z.drin, z.kandidat = true, drin, 0 // Start: nur Zustand merken, nie auslösen
			continue
		}
		if drin == z.drin {
			z.kandidat = 0
			continue
		}
		z.kandidat++
		if z.kandidat < gaBestaetigen {
			continue
		}
		z.drin, z.kandidat = drin, 0
		richtung := "hinaus"
		if drin {
			richtung = "hinein"
		}
		if richtung != a.Ausloesen {
			continue
		}
		x := gaAuslosung{A: a, Richtung: richtung, Pos: pos, At: jetzt}
		if t, ok := p.sperre[a.ID]; ok && a.SperreMin > 0 && jetzt.Sub(t) < time.Duration(a.SperreMin)*time.Minute {
			gesperrt = append(gesperrt, x)
			continue
		}
		p.sperre[a.ID] = jetzt
		los = append(los, x)
	}
	for id := range p.zustand {
		if !gesehen[id] {
			delete(p.zustand, id)
		}
	}
	return los, gesperrt
}

// ── Aufruf ──
// gaRufen: HTTP GET genau auf die Adresse. Variable, damit Tests einen Aufruf vortäuschen können.
var gaRufen = func(hc *http.Client, adresse string) (int, error) {
	req, err := http.NewRequest(http.MethodGet, adresse, nil)
	if err != nil {
		return 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, nil
}

var gaSchlafen = time.Sleep

// gaAusfuehren: ruft die Adresse auf; bei Netzfehler erneut bis gaWiederholenBis nach der Auslösung, danach verworfen.
// Eine HTTP-Antwort (auch 4xx/5xx) gilt als Antwort — kein zweiter Aufruf.
func gaAusfuehren(hc *http.Client, x gaAuslosung, jetzt func() time.Time) gaErgebnis {
	e := gaErgebnis{
		Ref: fmt.Sprintf("%d-%d", x.A.ID, x.At.UnixMilli()), AusloeserID: x.A.ID, Richtung: x.Richtung,
		AusgeloestAt: x.At.UTC().Format(time.RFC3339), Lat: x.Pos.Lat, Lng: x.Pos.Lng,
	}
	for {
		e.Versuche++
		t0 := jetzt()
		status, err := gaRufen(hc, x.A.Adresse)
		e.DauerMs = jetzt().Sub(t0).Milliseconds()
		if err == nil {
			e.Status = status
			if status >= 200 && status < 300 {
				e.Ergebnis = "ok"
			} else {
				e.Ergebnis = "fehler"
			}
			return e
		}
		e.Fehler = gaMaskiere(err.Error())
		if len(e.Fehler) > 280 {
			e.Fehler = e.Fehler[:280]
		}
		if jetzt().Add(gaWiederholenAbstand).Sub(x.At) > gaWiederholenBis {
			e.Ergebnis = "verworfen"
			return e
		}
		gaSchlafen(gaWiederholenAbstand)
	}
}

// ── Dateien ──
func gaOrdner() string { return filepath.Join(filepath.Dir(configPath()), "ausloeser") }

func gaSchreiben(name string, v any) {
	daten, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = os.MkdirAll(gaOrdner(), 0o700)
	tmp := filepath.Join(gaOrdner(), name+".tmp")
	if os.WriteFile(tmp, daten, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(gaOrdner(), name))
	}
}
func gaLesen(name string, v any) bool {
	b, err := os.ReadFile(filepath.Join(gaOrdner(), name))
	return err == nil && json.Unmarshal(b, v) == nil
}

type gaDatei struct {
	Stand     string        `json:"stand"`
	Ausloeser []gaAusloeser `json:"ausloeser"`
}

// ── Lauf ──
type gaLauf struct {
	mu      sync.Mutex
	liste   []gaAusloeser
	stand   string
	puffer  []gaErgebnis
	pruefer *gaPruefer
	weck    chan struct{}
	hc      *http.Client
}

func neuGaLauf() *gaLauf {
	return &gaLauf{pruefer: neuGaPruefer(), weck: make(chan struct{}, 1), hc: &http.Client{Timeout: gaZeitlimit}}
}

func (l *gaLauf) laden() {
	var d gaDatei
	if gaLesen("ausloeser.json", &d) {
		l.liste, l.stand = d.Ausloeser, d.Stand
	}
	var s map[string]string
	if gaLesen("sperre.json", &s) {
		for k, v := range s {
			id, err1 := strconv.Atoi(k)
			t, err2 := time.Parse(time.RFC3339, v)
			if err1 == nil && err2 == nil {
				l.pruefer.sperre[id] = t
			}
		}
	}
	_ = gaLesen("puffer.json", &l.puffer)
}

func (l *gaLauf) sperreSpeichern() {
	s := map[string]string{}
	for id, t := range l.pruefer.sperre {
		s[strconv.Itoa(id)] = t.UTC().Format(time.RFC3339)
	}
	gaSchreiben("sperre.json", s)
}

// aufnehmen: Ergebnis in den Puffer (älteste fallen über gaPufferMax heraus) und KAI-Meldung anstoßen.
func (l *gaLauf) aufnehmen(e gaErgebnis) {
	l.mu.Lock()
	l.puffer = append(l.puffer, e)
	if len(l.puffer) > gaPufferMax {
		l.puffer = l.puffer[len(l.puffer)-gaPufferMax:]
	}
	p := append([]gaErgebnis{}, l.puffer...)
	l.mu.Unlock()
	gaSchreiben("puffer.json", p)
	select {
	case l.weck <- struct{}{}:
	default:
	}
}

type gaAntwort struct {
	Stand      string         `json:"stand"`
	Ausloeser  *[]gaAusloeser `json:"ausloeser"` // nil = Stand stimmt, nichts ändern
	Angenommen []string       `json:"angenommen"`
}

// uebernehmen: Antwort aus KAI anwenden (rein bis auf das Speichern; getestet).
func (l *gaLauf) uebernehmen(a gaAntwort) (geaendert bool) {
	l.mu.Lock()
	if len(a.Angenommen) > 0 {
		weg := map[string]bool{}
		for _, r := range a.Angenommen {
			weg[r] = true
		}
		rest := l.puffer[:0:0]
		for _, e := range l.puffer {
			if !weg[e.Ref] {
				rest = append(rest, e)
			}
		}
		l.puffer = rest
	}
	p := append([]gaErgebnis{}, l.puffer...)
	if a.Ausloeser != nil {
		l.liste, l.stand, geaendert = *a.Ausloeser, a.Stand, true
	}
	d := gaDatei{Stand: l.stand, Ausloeser: l.liste}
	l.mu.Unlock()
	if len(a.Angenommen) > 0 {
		gaSchreiben("puffer.json", p)
	}
	if geaendert {
		gaSchreiben("ausloeser.json", d)
	}
	return geaendert
}

func (l *gaLauf) melden(k *KaiClient) (int, error) {
	l.mu.Lock()
	n := len(l.puffer)
	if n > gaPaket {
		n = gaPaket
	}
	erg := append([]gaErgebnis{}, l.puffer[:n]...)
	stand := l.stand
	l.mu.Unlock()
	data, code, err := k.do("POST", "/api/edge/gps-ausloeser", map[string]any{"stand": stand, "ergebnisse": erg})
	if err != nil || code != 200 {
		return code, err
	}
	var a gaAntwort
	if err := json.Unmarshal(data, &a); err != nil {
		return code, err
	}
	if l.uebernehmen(a) {
		l.mu.Lock()
		anz := len(l.liste)
		l.mu.Unlock()
		logEvent("info", fmt.Sprintf("GPS-Auslöser aus KAI übernommen: %d aktiv", anz))
	}
	return code, nil
}

func (l *gaLauf) kaiLoop(a *App) {
	for {
		warte := gaTaktKai
		if k := a.getKai(); k != nil && a.getCfg().EdgeToken != "" {
			if code, _ := l.melden(k); code == 404 {
				warte = gaTaktOhneKai // älteres KAI ohne GPS-Auslöser
			}
		}
		select {
		case <-l.weck:
			time.Sleep(2 * time.Second) // mehrere Ergebnisse kurz hintereinander gemeinsam melden
		case <-time.After(warte):
		}
	}
}

func (a *App) ausloeserLoop() {
	if !istBordwaechterRolle(a.getCfg().Rolle) {
		return
	}
	l := neuGaLauf()
	l.laden()
	go l.kaiLoop(a)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for range t.C {
		l.mu.Lock()
		liste := l.liste
		l.mu.Unlock()
		if len(liste) == 0 {
			continue
		}
		los, gesperrt := l.pruefer.schritt(liste, a.eng.CurrentPos(), time.Now())
		for _, x := range gesperrt {
			logEvent("info", fmt.Sprintf("GPS-Auslöser „%s“ (%s): Sperrzeit läuft noch, nicht ausgelöst", x.A.Name, x.Richtung))
		}
		if len(los) == 0 {
			continue
		}
		l.sperreSpeichern()
		for _, x := range los {
			go func(x gaAuslosung) {
				e := gaAusfuehren(l.hc, x, time.Now)
				text := e.Ergebnis
				if e.Status > 0 {
					text += fmt.Sprintf(", HTTP %d", e.Status)
				}
				if e.Fehler != "" {
					text += ", " + e.Fehler
				}
				log.Printf("gps-ausloeser: „%s“ (%s) → %s · %s (%d ms, %d Versuche)", x.A.Name, x.Richtung, gaMaskiere(x.A.Adresse), text, e.DauerMs, e.Versuche)
				level := "info"
				if e.Ergebnis != "ok" {
					level = "warn"
				}
				logEvent(level, fmt.Sprintf("GPS-Auslöser „%s“ (%s): %s", x.A.Name, x.Richtung, text))
				l.aufnehmen(e)
			}(x)
		}
	}
}
