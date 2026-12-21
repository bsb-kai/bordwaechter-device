package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"math"
	"sync"
	"time"
)

type Status struct {
	Ship                 string       `json:"ship"`
	Reg                  string       `json:"registration_number"`
	ShipID               int          `json:"ship_id"`
	Phase                string       `json:"phase"` // none | vor_abfahrt | unterwegs | beendet
	From                 string       `json:"from"`
	To                   string       `json:"to"`
	Soll                 string       `json:"soll"`
	Abfahrt              string       `json:"abfahrt"`
	WartenMin            int          `json:"warten_min"`
	RestMin              int          `json:"rest_min"`
	RemainKm             float64      `json:"remain_km"`
	IstKmh               float64      `json:"ist_kmh"`
	TodayKm              float64      `json:"today_km"` // heute gefahrene Strecke (aus GPS-Bewegung, Reset um Mitternacht)
	SollKmh              float64      `json:"soll_kmh"`
	Verdict              string       `json:"verdict"`          // ok | faster | slower | ankunft | angekommen | late | ausfahrt | einfahrt | none
	Zone                 string       `json:"zone"`             // ausfahrt | frei | einfahrt (nur mit Fahrprofil aus KAI)
	ProfilQuelle         string       `json:"profil_quelle"`    // schiff | alle | "" (ohne Fahrprofil: bisherige Rechnung)
	PrognoseText         string       `json:"prognose_text"`    // Kachel „Prognose“ — Wortlaut wie KAI, die Seiten zeigen nur an
	PrognoseTon          string       `json:"prognose_ton"`     // ok | early | late | dim
	BufferMin            *int         `json:"buffer_min"`       // Puffer zur Soll-Ankunft (+ früh / − spät), nil = keine Hochrechnung
	RestzeitMin          *int         `json:"restzeit_min"`     // Fahrzeit bis zum Ziel nach Fahrprofil (Ist-Ankunft = jetzt + Restzeit), nil = keine Hochrechnung
	UeberfaelligMin      int          `json:"ueberfaellig_min"` // Soll-Abfahrt vorbei, Schiff wartet am Steg: seit N min (−1 = nein)
	DiffKmh              float64      `json:"diff_kmh"`
	DelayMin             int          `json:"delay_min"`
	OffCourseM           float64      `json:"off_course_m"`
	OffLimitM            float64      `json:"off_course_limit_m"` // „Grenze" (streckenadaptiv) für die Anzeige
	OffState             string       `json:"off_state"`          // ok | warn | alarm | unknown
	MaxKmh               float64      `json:"max_kmh"`
	Alarm                bool         `json:"alarm"`
	AlarmState           string       `json:"alarm_state"` // normal | alarm | acked
	SifaDeadman          bool         `json:"sifa_deadman_active"`
	SifaActive           bool         `json:"sifa_active"`        // Totmann läuft in diesem Modus
	SifaCountdownSec     int          `json:"sifa_countdown_sec"` // Sekunden bis zur nächsten Aufforderung (Lampe), 0 = jetzt
	AckLevelHigh         bool         `json:"ack_level_high"`     // aktueller Pegel des Quittier-Eingangs (Diagnose)
	AckPressed           bool         `json:"ack_pressed"`        // interpretiert (ack_active_low beachtet)
	Lat                  float64      `json:"lat"`
	Lng                  float64      `json:"lng"`
	Heading              float64      `json:"heading"` // Kurs über Grund (°), aus der Bewegung abgeleitet
	FromLat              float64      `json:"from_lat"`
	FromLng              float64      `json:"from_lng"`
	ToLat                float64      `json:"to_lat"`
	ToLng                float64      `json:"to_lng"`
	RouteGeom            [][2]float64 `json:"route_geom"`         // [lon,lat] des aktuellen Legs (für die Karte)
	RouteGeomReverse     [][2]float64 `json:"route_geom_reverse"` // Gegenrichtung (blasse Linie)
	PosAgeSec            int          `json:"pos_age_sec"`
	PosValid             bool         `json:"pos_valid"`
	CameraHazard         bool         `json:"camera_hazard"`         // Bild auf der Seekarte zeigen (Erkennung + Anzeige an + keine Ruhe)
	KameraErkannt        bool         `json:"kamera_erkannt"`        // gerade eine Person/ein Boot im Bild (auch in der Ruhe)
	KameraDunkel         bool         `json:"kamera_dunkel"`         // zwischen Sonnenuntergang und -aufgang an der Position: Erkennung eingeschränkt
	ErkennungAusgefallen bool         `json:"erkennung_ausgefallen"` // Erkennung an, aber seit über 2 Min. keine Antwort von Frigate
	Ruhe                 string       `json:"ruhe"`                  // Grund der Ruhe ("" = scharf)
	ImHafen              string       `json:"im_hafen"`              // Name des Hafens, in dessen Kreis das Schiff liegt ("" = draußen)
	SifaRuht             string       `json:"sifa_ruht"`             // Grund, warum SIFA stumm ist ("" = scharf)
	KameraRuht           string       `json:"kamera_ruht"`           // Grund, warum der Kamera-Alarm stumm ist ("" = scharf)
	CamConfigured        bool         `json:"cam_configured"`        // Snapshot-URL hinterlegt → Live-Bild möglich
	StreamConfigured     bool         `json:"stream_configured"`     // Livestream-URL (MJPEG) hinterlegt → flüssiger Stream möglich
	HatBordbuch          bool         `json:"hat_bordbuch"`
	BundleAgeSec         int          `json:"bundle_age_sec"`
	Hint                 string       `json:"hint"`
	BordbuchStand        int          `json:"bordbuch_stand"`    // höchste Nummer der heutigen Bordbücher aus KAI (0 = unbekannt); Seekarte löscht damit ihre Wegpunkte bei neuer Schicht
	ReiseKmh             float64      `json:"reise_kmh"`         // Reisetempo laut Fahrprofil (aktuelle Fahrt, sonst irgendeine des Tages; 0 = keins) — Fahrzeit auf der Seekarte im Stand
	NextLogbookHint      bool         `json:"next_logbook_hint"` // am Ziel + kein weiteres Leg → Bordbuch für nächste Fahrt
	Nachlauf             bool         `json:"nachlauf"`          // Soll-Ankunft vorbei, Schiff noch nicht angekommen → diese Fahrt bleibt (ab 0.1.152)
	Horn                 bool         `json:"horn"`
	Lamp                 bool         `json:"lamp"`
	Version              string       `json:"version"`
	UpdatedAt            string       `json:"updated_at"`
}

type Engine struct {
	mu   sync.Mutex
	cfg  *Config
	kai  *KaiClient
	gpio GPIO

	bundle      *Bundle
	bundleAt    time.Time
	pos         Position
	lastPos     Position
	lastHeading float64      // zuletzt abgeleiteter Kurs (wird bei Stillstand gehalten)
	tempi       []tempoProbe // Geschwindigkeiten der letzten Minute (Ø für das Fahrprofil)
	spur        []spurPunkt  // Positionen der letzten Stunden („Ankunft abwarten“: hat seit der Soll-Abfahrt am Ziel gestanden)
	todayKm     float64      // heute aufsummierte Fahrstrecke
	todayDate   string       // Ortstag (YYYY-MM-DD), zu dem todayKm zählt

	// Ereignis-SIFA
	alarmState string // normal | alarm | acked
	lastAck    time.Time
	// Totmann-SIFA
	lastDeadmanAck time.Time
	ackBlinkUntil  time.Time // kurze Lampen-Bestätigung bei vorbeugendem Quittieren
	// Kamera
	camHazardUntil time.Time
	camObjekte     map[string]time.Time // Frigate-Nummern der gerade erkannten Objekte (zuletzt gesehen)
	camNeu         bool                 // seit dem letzten Takt kam ein NEUES Objekt dazu → Alarm auch nach dem Quittieren sofort
	erkennungOK    time.Time            // zuletzt erfolgreich bei der Erkennung (Frigate) nachgefragt
	erkennungAn    bool                 // Erkennung eingeschaltet (sonst kein Hinweis „ausgefallen“)
	prevAck        bool
	// SIFA-Protokoll für KAI (2026-10-24): Hupe/Lampe/Quittierung sind kurze Signale, die eine Momentaufnahme
	// alle 10 s fast nie trifft — deshalb „zuletzt“ + Anzahl heute. Testschalter und die kurze
	// Quittier-Bestätigung zählen nicht.
	prot          sifaProt
	prevCamHazard bool
	// Hafenkreis / Mindestgeschwindigkeit (mit Hysterese, damit es an der Grenze nicht flattert)
	gate gateState

	// Test-Puls (Hupe/Lampe kurz schalten)
	testHornUntil time.Time
	testLampUntil time.Time
	sensorLampe   bool // Grenzwert eines Sensors mit „Lampe an Bord“ verletzt (sensoren.go)

	status Status
}

// SetSensorLampe: Sensoralarm (Grenzwert mit „Lampe an Bord“) hält die Lampe an, bis der Wert zurück ist.
func (e *Engine) SetSensorLampe(an bool) {
	e.mu.Lock()
	e.sensorLampe = an
	e.mu.Unlock()
}

// TestPulse: Ausgang für ein paar Sekunden erzwingen (Test-Knopf in der UI).
func (e *Engine) TestPulse(kind string, sec int) {
	e.mu.Lock()
	until := time.Now().Add(time.Duration(sec) * time.Second)
	switch kind {
	case "horn":
		e.testHornUntil = until
	case "lamp":
		e.testLampUntil = until
	}
	e.mu.Unlock()
}

func NewEngine(cfg *Config, kai *KaiClient, gpio GPIO) *Engine {
	return &Engine{cfg: cfg, kai: kai, gpio: gpio, alarmState: "normal", lastDeadmanAck: time.Now()}
}

func (e *Engine) SetConfig(cfg *Config, kai *KaiClient) {
	e.mu.Lock()
	e.cfg = cfg
	e.kai = kai
	gpio := e.gpio
	e.mu.Unlock()
	// Polung/Eingangs-Bias ohne Neustart übernehmen (Backend-Wechsel selbst bleibt neustartpflichtig).
	if sg, ok := gpio.(*sysfsGPIO); ok {
		sg.update(cfg.GPIO.ActiveLow, cfg.GPIO.InputBias)
	}
}

func (e *Engine) SetBundle(b *Bundle) {
	e.mu.Lock()
	e.bundle = b
	e.bundleAt = time.Now()
	e.mu.Unlock()
}

// rolloverTodayLocked setzt den Tageszähler zurück, wenn ein neuer Ortstag begonnen hat.
func (e *Engine) rolloverTodayLocked(now time.Time) {
	d := now.Local().Format("2006-01-02")
	if e.todayDate != d {
		e.todayDate = d
		e.todayKm = 0
	}
}

// TodayKm liefert Tag + Stand für die Persistenz (App schreibt sie auf Platte).
func (e *Engine) TodayKm() (string, float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.todayDate, e.todayKm
}

// SeedTodayKm übernimmt einen gespeicherten Stand beim Start — nur wenn er zum heutigen Ortstag gehört.
func (e *Engine) SeedTodayKm(date string, km float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if date == time.Now().Local().Format("2006-01-02") && km > 0 {
		e.todayDate = date
		e.todayKm = km
	}
}

func (e *Engine) SetPosition(p Position) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Tageskilometer: plausiblen Weg zwischen zwei gültigen Fixes aufsummieren (vor der Speed-Ableitung,
	// da e.lastPos gleich überschrieben wird). GPS-Zittern im Stand (<4 m) und Teleport-Sprünge
	// (abgeleitete Geschwindigkeit > 120 km/h) werden ausgelassen.
	if p.Valid && e.lastPos.Valid {
		e.rolloverTodayLocked(p.TS)
		d := haversineKm(e.lastPos.Lat, e.lastPos.Lng, p.Lat, p.Lng)
		dt := p.TS.Sub(e.lastPos.TS).Hours()
		if d > 0.004 && dt > 0 && d/dt < 120 {
			e.todayKm += d
		}
	}
	// Fehlt eine Geschwindigkeit, aus der Bewegung ableiten (robuster als unsicheres Speed-Register).
	if p.SpeedKmh == 0 && e.lastPos.Valid && p.Valid {
		dt := p.TS.Sub(e.lastPos.TS).Hours()
		if dt > 0 && dt < 0.2 { // nur plausible kurze Abstände
			d := haversineKm(e.lastPos.Lat, e.lastPos.Lng, p.Lat, p.Lng)
			p.SpeedKmh = d / dt
		}
	}
	// Kurs: Teltonika hat KEIN Heading-Register → aus der Bewegung ableiten (Peilung). Bei zu wenig
	// Bewegung (GPS-Zittern im Stand) den zuletzt bekannten Kurs halten statt wild zu springen.
	if e.cfg != nil && e.cfg.GPS.HeadingReg < 0 && e.lastPos.Valid && p.Valid {
		if haversineKm(e.lastPos.Lat, e.lastPos.Lng, p.Lat, p.Lng) > 0.004 { // > ~4 m
			p.Heading = bearingDeg(e.lastPos.Lat, e.lastPos.Lng, p.Lat, p.Lng)
			e.lastHeading = p.Heading
		} else {
			p.Heading = e.lastHeading
		}
	}
	if p.Valid {
		e.lastPos = p
		// Ø der letzten Minute (Fahrprofil: gleitendes Reisetempo auf der freien Strecke)
		e.tempi = append(e.tempi, tempoProbe{ts: p.TS, kmh: p.SpeedKmh})
		i := 0
		for i < len(e.tempi) && p.TS.Sub(e.tempi[i].ts) > 60*time.Second {
			i++
		}
		e.tempi = e.tempi[i:]
		e.spurMerkenLocked(p)
	}
	e.pos = p
}

// Spur für „Ankunft abwarten“ (ab 0.1.152): höchstens alle spurTakt eine Position — sofort, wenn das Schiff vom Fahren
// ins Stehen wechselt (oder umgekehrt), damit ein kurzes Anlegen nicht zwischen zwei Proben fällt. spurDauer reicht für
// die längste Fahrt plus die Höchstdauer nach der Soll-Ankunft; ältere Punkte fallen heraus. Nur im Speicher: nach einem
// Neustart beginnt sie leer (dann entscheidet die aktuelle Position und der Kurs).
const (
	spurTakt  = 5 * time.Second
	spurDauer = 4 * time.Hour
)

func (e *Engine) spurMerkenLocked(p Position) {
	steht := p.SpeedKmh <= nachlaufStandKmh
	if n := len(e.spur); n > 0 {
		last := e.spur[n-1]
		if !p.TS.After(last.TS) {
			return // gleiche oder ältere Zeit (Quelle wiederholt sich) — nichts Neues
		}
		if p.TS.Sub(last.TS) < spurTakt && steht == (last.Kmh <= nachlaufStandKmh) {
			return
		}
	}
	e.spur = append(e.spur, spurPunkt{TS: p.TS, Lat: p.Lat, Lng: p.Lng, Kmh: p.SpeedKmh})
	i := 0
	for i < len(e.spur) && p.TS.Sub(e.spur[i].TS) > spurDauer {
		i++
	}
	e.spur = e.spur[i:] // wie tempi: append legt bei vollem Speicher neu an und nimmt nur den Rest mit
}

type tempoProbe struct {
	ts  time.Time
	kmh float64
}

// mittelLocked: Ø-Geschwindigkeit der Proben aus der letzten Minute vor now (ok=false ohne Probe).
func (e *Engine) mittelLocked(now time.Time) (float64, bool) {
	s, n := 0.0, 0
	for _, t := range e.tempi {
		if d := now.Sub(t.ts); d <= 60*time.Second && d >= -5*time.Second {
			s += t.kmh
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return s / float64(n), true
}

// CurrentPos: die zuletzt gesetzte, mit abgeleiteter Geschwindigkeit ANGEREICHERTE Position.
// Wichtig fürs Posten an KAI — die rohe Position aus der Quelle trägt oft Speed 0.
func (e *Engine) CurrentPos() Position {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pos
}

// LeseEingang: Pegel eines GPIO-Eingangs (true = HIGH) — für den Aufnahme-Taster (aufnahme.go).
func (e *Engine) LeseEingang(pin int) (bool, error) {
	e.mu.Lock()
	g := e.gpio
	e.mu.Unlock()
	if g == nil {
		return false, nil
	}
	return g.ReadInput(pin)
}

// SpurZwischen: Positionen der Spur im Zeitraum [von, bis] (Kopie) — für die Aufnahme (aufnahme.go).
func (e *Engine) SpurZwischen(von, bis time.Time) []spurPunkt {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []spurPunkt
	for _, p := range e.spur {
		if !p.TS.Before(von) && !p.TS.After(bis) {
			out = append(out, p)
		}
	}
	return out
}

func (e *Engine) CameraHazard() {
	e.mu.Lock()
	hold := e.cfg.Camera.HoldSec
	if hold <= 0 {
		hold = 20
	}
	e.camHazardUntil = time.Now().Add(time.Duration(hold) * time.Second)
	e.mu.Unlock()
}

// Erkennungen: die Erkennung meldet bei jeder Abfrage die Nummern der Objekte, die gerade im Bild sind (Personen und Boote,
// Mindestsicherheit, Wasserfläche). Solange eins da ist, gilt die Kamera als „erkannt“ (Haltezeit überbrückt Lücken).
// Eine NEUE Nummer heißt neues Objekt → der Kamera-Alarm kommt sofort, auch wenn der vorige quittiert ist (03.12.:
// „ein neues Schiff … muss natürlich dann dementsprechend eine neue Alarmierung auslösen“).
func (e *Engine) Erkennungen(ids []string, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	hold := e.cfg.Camera.HoldSec
	if hold <= 0 {
		hold = 20
	}
	if e.camObjekte == nil {
		e.camObjekte = map[string]time.Time{}
	}
	for id, zuletzt := range e.camObjekte {
		if now.Sub(zuletzt) > time.Duration(hold)*time.Second {
			delete(e.camObjekte, id)
		}
	}
	for _, id := range ids {
		if _, da := e.camObjekte[id]; !da {
			e.camNeu = true
		}
		e.camObjekte[id] = now
	}
	if len(ids) > 0 {
		e.camHazardUntil = now.Add(time.Duration(hold) * time.Second)
	}
}

// ErkennungStand: die Erkennung meldet, ob die Abfrage geklappt hat (für „Kamera-Erkennung ausgefallen“ auf der Seekarte).
func (e *Engine) ErkennungStand(an, ok bool, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.erkennungAn = an
	if ok {
		e.erkennungOK = now
	}
}

// Ack: quittiert einen laufenden Ereignis-Alarm UND bestätigt Anwesenheit (Totmann).
func (e *Engine) Ack() {
	e.mu.Lock()
	now := time.Now()
	e.lastDeadmanAck = now
	e.prot.quittiert(now)
	if e.alarmState == "alarm" || e.alarmState == "acked" {
		e.alarmState = "acked"
		e.lastAck = now
	} else {
		// Vorbeugendes Quittieren (kein aktiver Ereignis-Alarm): kurze Lampen-Bestätigung „registriert".
		e.ackBlinkUntil = now.Add(400 * time.Millisecond)
	}
	e.mu.Unlock()
}

type sifaProt struct {
	tag                               string
	hupeZuletzt, lampeZuletzt         time.Time
	quittZuletzt                      time.Time
	alarmGrund                        string
	hupeHeute, lampeHeute, quittHeute int
	prevHupe, prevLampe               bool
}

func (p *sifaProt) rollover(now time.Time) {
	if d := now.Local().Format("2006-01-02"); p.tag != d {
		p.tag, p.hupeHeute, p.lampeHeute, p.quittHeute = d, 0, 0, 0
	}
}

// signale wertet die echten (nicht Test-)Ausgänge aus und zählt steigende Flanken.
func (p *sifaProt) signale(now time.Time, hupe, lampe bool, grund string) {
	p.rollover(now)
	if hupe && !p.prevHupe {
		p.hupeZuletzt, p.alarmGrund = now, grund
		p.hupeHeute++
	}
	if lampe && !p.prevLampe {
		p.lampeZuletzt = now
		p.lampeHeute++
	}
	p.prevHupe, p.prevLampe = hupe, lampe
}

func (p *sifaProt) quittiert(now time.Time) {
	p.rollover(now)
	p.quittZuletzt = now
	p.quittHeute++
}

func zeitOderLeer(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// SifaProtokoll: wann zuletzt Hupe/Lampe/Quittierung, letzter Alarm samt Grund, Anzahl heute.
func (e *Engine) SifaProtokoll() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.prot.rollover(time.Now())
	p := e.prot
	return map[string]any{
		"hupe_zuletzt": zeitOderLeer(p.hupeZuletzt), "lampe_zuletzt": zeitOderLeer(p.lampeZuletzt),
		"quittiert_zuletzt": zeitOderLeer(p.quittZuletzt), "last_alarm_at": zeitOderLeer(p.hupeZuletzt),
		"alarm_grund": p.alarmGrund, "hupe_heute": p.hupeHeute, "lampe_heute": p.lampeHeute, "quittiert_heute": p.quittHeute,
	}
}

func hhmmToMin(s string) int {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil {
		return -1
	}
	return h*60 + m
}

// nachlaufHalten: Eingaben für ankunftAbwarten (fahrprofil.go) aus Abschnitt + Position + Spur zusammenstellen — wie
// KAI (kiosk-gps.js nachlaufPruefen): Reststrecke und Richtung der Fahrrinne an der Projektion, Abstand zum Ende der
// Linie, „seit der Soll-Abfahrt am Ziel gestanden“ aus der Spur im Speicher.
func nachlaufHalten(b *Bundle, l Leg, pos Position, now time.Time, nowMin, dep, ueber, maxMin float64) bool {
	pr := projectOntoPolyline(l.Geometry, pos.Lat, pos.Lng)
	if !pr.OK {
		return false
	}
	radiusKm := b.Thresholds.ArrivalRadiusM / 1000
	if radiusKm <= 0 {
		radiusKm = 0.15
	}
	hafenKm := b.Thresholds.OffCoursePortM / 1000
	if hafenKm <= 0 {
		hafenKm = 0.5
	}
	a, z := l.Geometry[pr.Segment], l.Geometry[pr.Segment+1]
	ende := l.Geometry[len(l.Geometry)-1]
	e := nachlaufEingabe{
		UeberSollMin: ueber, MaxMin: maxMin, Frisch: true,
		RemainKm: pr.RemainKm, RemainOK: true, IstKmh: pos.SpeedKmh, IstOK: true, RadiusKm: radiusKm,
		// Kurs am Gerät: aus der Bewegung (Teltonika ohne Kurs-Register) — erst ab nachlaufWegKmh zählt er ohnehin
		Heading: pos.Heading, HeadingOK: pos.SpeedKmh > nachlaufWegKmh,
		LinienKurs: bearingDeg(a[1], a[0], z[1], z[0]), LinienKursOK: true,
		ZielAbstandKm: haversineKm(pos.Lat, pos.Lng, ende[1], ende[0]), ZielAbstandOK: true, HafenKm: hafenKm,
	}
	if ok, _ := ankunftAbwarten(e); !ok {
		return false
	}
	ab := now.Add(-time.Duration((nowMin - dep) * float64(time.Minute))) // Soll-Abfahrt dieses Abschnitts
	e.WarAmZiel = amZielGewesen(pos.Spur, l.Geometry, ab, radiusKm)
	ok, _ := ankunftAbwarten(e)
	return ok
}

// computeAdvisory: Phase/nächster Halt/Kursabweichung/Empfehlung aus Bundle + Position (reine Rechnung).
func computeAdvisory(b *Bundle, pos Position, now time.Time, tolDefault float64) Status {
	var st Status
	st.OffState = "unknown"
	st.Verdict = "none"
	st.Phase = "none"
	st.WartenMin, st.RestMin = -1, -1
	st.UeberfaelligMin = -1
	st.PrognoseText, st.PrognoseTon = "—", "dim"
	if b == nil {
		st.Hint = "kein Bundle"
		return st
	}
	st.Ship = b.Ship.Name
	st.Reg = b.Ship.RegistrationNumber
	st.ShipID = b.Ship.ID
	st.HatBordbuch = b.HatBordbuch
	st.BordbuchStand, st.ReiseKmh = bordbuchStand(b), reiseKmhAus(b)
	tol := b.Thresholds.ToleranceKmh
	if tol <= 0 {
		tol = tolDefault
	}
	if !b.HatBordbuch || len(b.Legs) == 0 {
		st.Hint = "kein Bordbuch für heute"
		return st
	}
	nowMin := float64(now.Hour()*60+now.Minute()) + float64(now.Second())/60

	// offene Abschnitte
	type cand struct {
		leg  Leg
		dep  int
		arr  int
		rang float64
	}
	// "Offen" ZEITbasiert, nicht über l.Done: RMS-Bordbücher haben die Ist-Ankunft je Leg vorbefüllt
	// (= Soll), sonst gälten alle Legs sofort als erreicht → den ganzen Tag "Dienst beendet".
	lateGrace := b.Thresholds.LateGraceMin
	if lateGrace <= 0 {
		lateGrace = 120
	}
	var offen, running, upcoming []cand
	for _, l := range b.Legs {
		dep, arr := hhmmToMin(l.Dep), hhmmToMin(l.Arr)
		if arr >= 0 && float64(arr) < nowMin-lateGrace {
			continue // Soll-Ankunft liegt deutlich zurück → erledigt
		}
		c := cand{leg: l, dep: dep, arr: arr}
		if dep >= 0 {
			c.rang = absf(float64(dep) - nowMin)
		} else {
			c.rang = 1e9
		}
		offen = append(offen, c)
		if dep >= 0 && arr >= 0 && float64(dep) <= nowMin && nowMin <= float64(arr) {
			running = append(running, c)
		} else if dep >= 0 && float64(dep) > nowMin {
			upcoming = append(upcoming, c)
		}
	}
	// Ankunft abwarten (ab 0.1.152, wie KAI kiosk-gps.js): ist die Soll-Ankunft eines Abschnitts vorbei, das Schiff laut
	// frischer Position aber noch nicht angekommen, bleibt dieser Abschnitt der laufende — vor allen anderen. Bis 0.1.151
	// sprang die Anzeige zur Soll-Ankunft auf die nächste Abfahrt, auch wenn das Schiff noch einfuhr. Mehrere: die
	// früheste Soll-Ankunft. Ohne frische Position: nach der Uhr.
	nachlaufMax := nachlaufMaxMinVorgabe
	if b.Thresholds.NachlaufMaxMin != nil && *b.Thresholds.NachlaufMaxMin >= 0 {
		nachlaufMax = *b.Thresholds.NachlaufMaxMin
	}
	posLiveVorab := pos.Valid && now.Sub(pos.TS).Seconds() <= posStaleSec(b)
	var nachlauf *cand
	if posLiveVorab && nachlaufMax > 0 {
		for _, l := range b.Legs {
			dep, arr := hhmmToMin(l.Dep), hhmmToMin(l.Arr)
			if dep < 0 || arr < 0 || float64(dep) > nowMin || len(l.Geometry) < 2 {
				continue
			}
			arrAbs := arr
			if arr < dep {
				arrAbs += 1440
			}
			ueber := nowMin - float64(arrAbs)
			if !(ueber > 0 && ueber <= nachlaufMax) {
				continue
			}
			if nachlaufHalten(b, l, pos, now, nowMin, float64(dep), ueber, nachlaufMax) && (nachlauf == nil || arrAbs < nachlauf.arr) {
				nachlauf = &cand{leg: l, dep: dep, arr: arrAbs}
			}
		}
	}
	if len(offen) == 0 && nachlauf == nil {
		st.Phase = "beendet"
		st.Hint = "Dienst beendet — alle Halte erreicht"
		return st
	}
	pool := offen
	if len(running) > 0 {
		pool = running
	} else if len(upcoming) > 0 {
		pool = upcoming
	}
	var best cand
	if nachlauf != nil {
		best = *nachlauf
		best.arr = hhmmToMin(best.leg.Arr) // Rechnung unten wie bisher (Mitternacht dort)
		st.Nachlauf = true
	} else {
		best = pool[0]
		for _, c := range pool {
			if c.rang < best.rang {
				best = c
			}
		}
	}
	leg := best.leg
	st.From, st.To = leg.From, leg.To
	st.Soll = leg.Arr
	st.Abfahrt = leg.Dep
	// Route + Start/Ziel für die Karte (gilt auch „vor Abfahrt").
	if len(leg.Geometry) >= 2 {
		st.RouteGeom = leg.Geometry
		st.RouteGeomReverse = leg.GeometryReverse
		a := leg.Geometry[0]
		z := leg.Geometry[len(leg.Geometry)-1]
		st.FromLng, st.FromLat = a[0], a[1]
		st.ToLng, st.ToLat = z[0], z[1]
	}

	phase := "unterwegs"
	if best.dep >= 0 && float64(best.dep) > nowMin {
		phase = "vor_abfahrt"
	}
	st.Phase = phase

	if phase == "vor_abfahrt" {
		if best.dep >= 0 {
			st.WartenMin = int(float64(best.dep) - nowMin + 0.5)
		}
		// Reststrecke auch VOR der Abfahrt zeigen (wie der KAI-Kiosk) — Projektion der Position auf die Route.
		posStaleS := b.Thresholds.PosStaleS
		if posStaleS <= 0 {
			posStaleS = 300
		}
		if pos.Valid && now.Sub(pos.TS).Seconds() <= posStaleS && len(leg.Geometry) >= 2 {
			if pr := projectOntoPolyline(leg.Geometry, pos.Lat, pos.Lng); pr.OK {
				st.RemainKm = round2(pr.RemainKm)
			}
		}
		st.Hint = "Abfahrt " + leg.Dep
		return st
	}

	// unterwegs
	// Mitternachts-Leg nur, wenn die Ankunft vor der Abfahrt DESSELBEN Legs liegt (nicht bloß, weil
	// die Soll-Zeit schon vorbei ist) — sonst würde eine vergangene Ankunft um 24 h nach vorn gerechnet.
	arr := best.arr
	if arr >= 0 && best.dep >= 0 && arr < best.dep {
		arr += 1440
	}
	if arr >= 0 {
		rm := float64(arr) - nowMin
		if rm <= 0 {
			st.RestMin = 0 // Soll-Ankunft vorbei (Ankunft abwarten, ab 0.1.152): 0 statt „1 min“ — die Verspätung zeigt die Prognose
		} else {
			if rm < 0.5 {
				rm = 0.5
			}
			st.RestMin = int(rm + 0.5)
		}
	}
	portZoneKm := b.Thresholds.OffCoursePortM / 1000
	if portZoneKm <= 0 {
		portZoneKm = 0.5
	}
	maneuverKmh := b.Thresholds.ManeuverKmh
	if maneuverKmh <= 0 {
		maneuverKmh = 8
	}
	// Kurs-Ampel ZONENBASIERT (wie Server, mit dem Nutzer festgelegt): in Hafennähe eng, auf offener
	// See weit. Werte aus dem Bundle (KAI-Einstellungen), Code-Defaults nur als Notnagel (fabrikneues,
	// nie-online-Gerät). Löst das frühere spread×Faktor ab.
	hafenRadiusM := b.Thresholds.HafenRadiusM
	if hafenRadiusM <= 0 {
		hafenRadiusM = 300
	}
	hafenOrange := b.Thresholds.HafenOrangeM
	if hafenOrange <= 0 {
		hafenOrange = 30
	}
	hafenRot := b.Thresholds.HafenRotM
	if hafenRot <= 0 {
		hafenRot = 50
	}
	seeOrange := b.Thresholds.SeeOrangeM
	if seeOrange <= 0 {
		seeOrange = 700
	}
	seeRot := b.Thresholds.SeeRotM
	if seeRot <= 0 {
		seeRot = 1050
	}
	st.OffLimitM = float64(int(seeOrange + 0.5)) // Vorbelegung; in der Hafen-Zone unten überschrieben
	// Position-Veraltung: ein altes Signal (Ausfall) erzeugt KEINE Live-Bewertung mehr —
	// sonst 0,0 km/h + „Schneller" aus altem Stillstand. Nur eine frische Position gilt als live.
	posStaleS := b.Thresholds.PosStaleS
	if posStaleS <= 0 {
		posStaleS = 300
	}
	posLive := pos.Valid && now.Sub(pos.TS).Seconds() <= posStaleS
	if pos.Valid && !posLive {
		st.Hint = "Position veraltet — keine aktuelle Geschwindigkeit"
	}
	arrivalRadiusKm := b.Thresholds.ArrivalRadiusM / 1000
	if arrivalRadiusKm <= 0 {
		arrivalRadiusKm = 0.15
	}
	remainKnown := false
	if posLive && len(leg.Geometry) >= 2 {
		pr := projectOntoPolyline(leg.Geometry, pos.Lat, pos.Lng)
		if pr.OK {
			st.RemainKm = round2(pr.RemainKm)
			remainKnown = true
			st.OffCourseM = float64(int(pr.DistToLineKm*1000 + 0.5))
			// Zone nach Abstand zum nächsten Hafen (Anfang/Ende der Linie = Anlegestellen):
			// in der Zone eng (hafenOrange/Rot), draußen weit (seeOrange/Rot). Grenze = Beginn Orange.
			a := leg.Geometry[0]
			z := leg.Geometry[len(leg.Geometry)-1]
			distHarborM := haversineKm(pos.Lat, pos.Lng, a[1], a[0]) * 1000
			if d2 := haversineKm(pos.Lat, pos.Lng, z[1], z[0]) * 1000; d2 < distHarborM {
				distHarborM = d2
			}
			orange, rot := seeOrange, seeRot
			if distHarborM <= hafenRadiusM {
				orange, rot = hafenOrange, hafenRot
			}
			st.OffLimitM = float64(int(orange + 0.5))
			// Beim An-/Ablegen fächert das Schiff neben die Fahrrinne (manövriert am Steg, die gelernte
			// Linie endet nicht am Anleger) — dort KEIN Kurs-Alarm, sonst Dauer-Fehlalarm bei JEDER
			// Ankunft, der die Crew gegen den echten Alarm abstumpft. Wie der Server (kiosk-gps.js).
			beimAnlegen := st.RemainKm <= arrivalRadiusKm ||
				(pos.SpeedKmh < maneuverKmh && haversineKm(pos.Lat, pos.Lng, a[1], a[0]) <= portZoneKm)
			if beimAnlegen {
				st.OffState = "unknown"
			} else if st.OffCourseM < orange {
				st.OffState = "ok"
			} else if st.OffCourseM < rot {
				st.OffState = "warn"
			} else {
				st.OffState = "alarm"
			}
		}
	}
	if posLive {
		st.IstKmh = round1(pos.SpeedKmh)
	}
	// Überfällige Abfahrt: steht das Schiff noch am Abfahrtssteg (langsamer als Manövertempo, nah am Anfang der
	// Fahrrinne) und die Soll-Abfahrt ist vorbei → keine Aufhol-Geschwindigkeit und KEINE Hochrechnung aus dem
	// Stillstand (bis 0.1.150 stieg die Kachel „Prognose“ dort auf „7419 min zu spät“, gemeldet von der MS-BEISPIEL),
	// sondern „Abfahrt überfällig seit N min“ — wie KAI.
	wartetAbfahrt := false
	if posLive && len(leg.Geometry) >= 2 && best.dep >= 0 && float64(best.dep) <= nowMin && pos.SpeedKmh < maneuverKmh {
		a := leg.Geometry[0]
		if haversineKm(pos.Lat, pos.Lng, a[1], a[0]) <= portZoneKm {
			wartetAbfahrt = true
			ueber := nowMin - float64(best.dep)
			st.UeberfaelligMin = int(math.Floor(ueber))
			st.Hint = ueberfaelligText(ueber) + " (Soll " + leg.Dep + ") — Schiff wartet am Steg"
		}
	}
	maxKmh := b.Thresholds.MaxKmh
	if maxKmh <= 0 {
		maxKmh = 40
	}
	st.MaxKmh = maxKmh
	// EIN Rechenweg wie KAI (fahrprofil.go): ohne Fahrprofil im Bundle die bisherige Rechnung (volle Fahrt bis zum
	// Steg), mit Profil die Hafenzonen mit ihrem gelernten Tempo. Sicherungen: praktisch am Ziel → „Am Ziel“/„Gleich
	// am Ziel“; auch mit dem Höchsttempo nicht pünktlich → „Zu spät“ + Verspätung statt absurder km/h.
	if remainKnown {
		lengthKm := 0.0
		if leg.LengthKm != nil {
			lengthKm = *leg.LengthKm
		}
		rest := 0.0
		restRoh, restRohOK := 0.0, false
		if arr >= 0 {
			restRoh, restRohOK = float64(arr)-nowMin, true
			rest = math.Max(0.5, restRoh)
		}
		bew := tempoBewertung(tempoEingabe{
			RemainKm: st.RemainKm, RestMin: rest, RestMinRoh: restRoh, RestMinRohOK: restRohOK,
			IstKmh: pos.SpeedKmh, IstOK: posLive, MittelKmh: pos.MittelKmh, MittelOK: posLive && pos.MittelOK,
			Wartet: wartetAbfahrt, Profil: leg.Profil, LengthKm: lengthKm, Tol: tol, MaxKmh: maxKmh,
			RampeM: b.Thresholds.ProfilRampeM, AnkunftRadiusKm: arrivalRadiusKm,
		})
		st.Verdict = bew.Verdict
		st.Zone = bew.Zone
		if bew.Profil {
			if leg.Profil.ReiseKmh > 0 {
				st.ReiseKmh = leg.Profil.ReiseKmh
			}
			st.ProfilQuelle = leg.Profil.Quelle
			if st.ProfilQuelle == "" {
				st.ProfilQuelle = "schiff"
			}
			st.MaxKmh = bew.VMax
		}
		if bew.SollOK {
			st.SollKmh = round1(bew.SollKmh)
		}
		if bew.DiffOK {
			st.DiffKmh = round1(-bew.Diff) // Gerät zeigt Ist − Soll (+ = zu schnell), wie bisher
		}
		if bew.DelayOK {
			st.DelayMin = bew.DelayMin
		}
		if bew.BufferOK {
			v := int(jsRound(bew.BufferMin))
			st.BufferMin = &v
		}
		// Ist-Ankunft auf der Seekarte (Papier „Bordwächter: Kamera, SIFA und Seekarte“, ab 0.1.158): dieselbe Hochrechnung wie die Prognose
		if bew.RestzeitOK {
			v := int(jsRound(bew.RestzeitMin))
			st.RestzeitMin = &v
		}
		ueberOK := st.UeberfaelligMin >= 0
		st.PrognoseText, st.PrognoseTon = prognoseAnzeige(bew.Verdict, bew.BufferMin, bew.BufferOK, nowMin-float64(best.dep), ueberOK)
	}
	// Nach Ankunft am LETZTEN Halt (kein weiteres Leg) nach hintMin Minuten: Bordbuch für nächste Fahrt.
	hintMin := b.Thresholds.NextLogbookHintMin
	if hintMin <= 0 {
		hintMin = 5
	}
	if st.Verdict == "angekommen" && len(upcoming) == 0 && best.arr >= 0 && nowMin >= float64(best.arr)+hintMin {
		st.NextLogbookHint = true
	}
	return st
}

// Tick: Status neu rechnen, SIFA-Zustandsmaschine fahren, Ausgänge setzen, Ereignisse melden.
func (e *Engine) Tick(now time.Time) {
	e.mu.Lock()
	cfg := e.cfg
	b := e.bundle
	pos := e.pos
	kai := e.kai

	pos.MittelKmh, pos.MittelOK = e.mittelLocked(now)
	pa := pos
	pa.Spur = e.spur // nur für die Rechnung unter der Sperre (die Ereignis-Goroutinen unten bekommen sie nicht mit)
	st := computeAdvisory(b, pa, now, 1.5)
	if pos.Valid {
		st.PosValid = true
		st.Lat, st.Lng = pos.Lat, pos.Lng
		st.Heading = pos.Heading
		st.PosAgeSec = int(now.Sub(pos.TS).Seconds())
	}
	if !e.bundleAt.IsZero() {
		st.BundleAgeSec = int(now.Sub(e.bundleAt).Seconds())
	}
	// Erkennung, Anzeige und SIFA getrennt (Papier „Bordwächter: Kamera, SIFA und Seekarte“, 2026-12-03, schalter.go).
	sw := schalterVon(cfg)
	camErkannt := now.Before(e.camHazardUntil)
	st.KameraErkannt = camErkannt
	st.CamConfigured = cfg.Camera.SnapshotURL != ""
	st.StreamConfigured = cfg.Camera.StreamURL != ""

	// Ruhe: Hafenkreis + Mindestgeschwindigkeit — EINE Regel für Bild, Kamera-Alarm, Kurs und Totmann.
	posFresh := pos.Valid && now.Sub(pos.TS) <= time.Duration(posStaleSec(b))*time.Second
	var haefen []Hafen
	if b != nil {
		haefen = b.Haefen
	}
	g := e.gate.update(sw, haefen, pos, posFresh)
	st.ImHafen, st.Ruhe = g.hafen, g.ruhe
	st.SifaRuht, st.KameraRuht = g.ruhe, g.ruhe // ältere Anzeigen lesen diese beiden Felder

	// Bild auf der Seekarte: eigener Schalter, außer in der Ruhe — hängt nicht mehr an der SIFA.
	st.CameraHazard = camErkannt && sw.Anzeige && g.ruhe == ""
	// Dunkelheit / Ausfall der Erkennung (Hinweis unten links auf der Seekarte und in KAI)
	if e.erkennungAn {
		st.ErkennungAusgefallen = e.erkennungOK.IsZero() && now.Sub(detectStart) > 3*time.Minute || !e.erkennungOK.IsZero() && now.Sub(e.erkennungOK) > 2*time.Minute
		if posFresh && !st.ErkennungAusgefallen {
			st.KameraDunkel = istDunkel(now, pos.Lat, pos.Lng)
		}
	}

	scharf := sw.SifaAn && g.ruhe == ""
	camHazard := scharf && sw.KameraAlarm && camErkannt
	offAlarm := scharf && sw.KursAlarm && st.OffState == "alarm"
	cause := camHazard || offAlarm
	neuesObjekt := camHazard && e.camNeu
	e.camNeu = false

	reAlarm := cfg.SIFA.ReAlarmSec
	if reAlarm <= 0 {
		reAlarm = 15
	}
	eventRising, eventCleared := false, false
	if cause {
		switch e.alarmState {
		case "normal":
			e.alarmState = "alarm"
			eventRising = true
		case "acked":
			if neuesObjekt {
				e.alarmState = "alarm" // neues Objekt → sofort, nicht erst nach der Wiederholungszeit
				eventRising = true
			} else if now.Sub(e.lastAck) >= time.Duration(reAlarm)*time.Second {
				e.alarmState = "alarm" // Wiederholung, solange dasselbe Objekt erkannt bzw. das Schiff neben dem Kurs ist
			}
		}
	} else if e.alarmState != "normal" {
		e.alarmState = "normal"
		eventCleared = true
	}
	// Ereignis-Alarm: Lampe UND Hupe zusammen bei "alarm". Quittieren → "acked" → BEIDES aus
	// (Nutzervorgabe). Besteht die Ursache weiter, kommt nach ReAlarmSec wieder "alarm" → erneut beides.
	eventHorn := e.alarmState == "alarm"
	eventLamp := e.alarmState == "alarm"

	// Totmann-SIFA (auch erzwungen im Auslöser-Modus "manuell" — dann IST der Totmann die SIFA)
	deadmanHorn, deadmanLamp := false, false
	if g.ruhe != "" || !sw.SifaAn {
		e.lastDeadmanAck = now // ruht → beim Scharfwerden beginnt das Intervall frisch (nicht sofort Hupe)
	} else if sw.Totmann {
		sec := cfg.SIFA.DeadmanSec
		if sec <= 0 {
			sec = 30
		}
		pre := cfg.SIFA.DeadmanPrewarnSec
		if pre <= 0 {
			pre = 3
		}
		elapsed := now.Sub(e.lastDeadmanAck).Seconds()
		// Nutzervorgabe: nach Ablauf der Gesamtzeit zuerst die grüne Lampe (Frist zum Quittieren),
		// erst „Vorlauf" Sekunden SPÄTER die Hupe. Quittieren setzt die Gesamtzeit zurück → Zyklus
		// beginnt von vorn (Lampe … Hupe … quittieren …).
		if elapsed >= float64(sec) {
			deadmanLamp = true
		}
		if elapsed >= float64(sec+pre) {
			deadmanHorn = true
		}
		st.SifaDeadman = deadmanHorn
		st.SifaActive = true
		rem := float64(sec) - elapsed // Zeit bis zur Lampe/Aufforderung
		if rem < 0 {
			rem = 0
		}
		st.SifaCountdownSec = int(rem + 0.999) // aufrunden, damit „noch 1 s" nicht zu früh 0 wird
	}

	horn := eventHorn || deadmanHorn || now.Before(e.testHornUntil)
	lamp := eventLamp || deadmanLamp || now.Before(e.testLampUntil) || now.Before(e.ackBlinkUntil) || e.sensorLampe
	st.Alarm = eventHorn
	st.AlarmState = e.alarmState
	st.Horn, st.Lamp = horn, lamp
	grund := "Ereignis"
	if deadmanHorn && !eventHorn {
		grund = "Totmann nicht quittiert"
	}
	e.prot.signale(now, eventHorn || deadmanHorn, eventLamp || deadmanLamp, grund)
	st.Version = version
	st.UpdatedAt = now.Format(time.RFC3339)
	e.rolloverTodayLocked(now)
	st.TodayKm = round1(e.todayKm)
	e.status = st
	gpio := e.gpio
	hornPin, lampPin := cfg.GPIO.HornPin, cfg.GPIO.LampPin
	ackPin := cfg.GPIO.AckPin
	ackActiveLow := cfg.GPIO.AckActiveLow
	// Snapshot-Bedarf (nur beim Aufsteigen + Kamera)
	// Im Hafenkreis kein Bild an KAI (03.12.: „im Hafenkreis die Bilder nicht schicken“) — auch nicht beim Alarm
	wantSnapshot := eventRising && cfg.Camera.Enabled && cfg.Camera.SnapshotURL != "" &&
		bildErlaubt(st.PosValid, st.PosAgeSec, st.ImHafen, b != nil && len(b.Haefen) > 0)
	snapURL := cfg.Camera.SnapshotURL
	reasonDetail := alarmReason(st, camHazard)
	e.mu.Unlock()

	// Ausgänge setzen
	gpio.SetOutput(hornPin, horn)
	gpio.SetOutput(lampPin, lamp)

	// Quittier-Taster (Flanke in den „gedrückt"-Zustand)
	if ackPin >= 0 {
		raw, _ := gpio.ReadInput(ackPin) // true = HIGH
		pressed := raw
		if ackActiveLow {
			pressed = !raw // Taster gegen GND: gedrückt = LOW
		}
		if pressed && !e.prevAck {
			e.Ack()
		}
		e.prevAck = pressed
		// Live-Diagnose: aktuellen Eingangspegel in den Status spiegeln (zum Mitlesen in der Oberfläche).
		e.mu.Lock()
		e.status.AckLevelHigh = raw
		e.status.AckPressed = pressed
		e.mu.Unlock()
	}

	// Ereignisse an KAI (best effort, asynchron)
	if kai != nil {
		if eventRising {
			snap := ""
			if wantSnapshot {
				snap = fetchSnapshotB64(snapURL)
			}
			go func(p Position, off float64, d, sn string) {
				if err := kai.PostEvent("alarm", "alarm", d, p, off, sn); err != nil {
					log.Printf("edge-event (alarm): %v", err)
				}
			}(pos, st.OffCourseM, reasonDetail, snap)
		} else if eventCleared {
			go func(p Position) {
				if err := kai.PostEvent("status", "ok", "Kurs wieder geklärt", p, 0, ""); err != nil {
					log.Printf("edge-event (clear): %v", err)
				}
			}(pos)
		}
	}
}

func alarmReason(st Status, cam bool) string {
	parts := []string{}
	if st.OffState == "alarm" {
		parts = append(parts, fmt.Sprintf("Kursabweichung %.0f m", st.OffCourseM))
	}
	if cam {
		parts = append(parts, "Kamera-Hinweis")
	}
	if len(parts) == 0 {
		return "Alarm"
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += " + " + p
	}
	return out
}

// bildErlaubt (rein, testbar): Bilder an KAI nur außerhalb jedes Hafenkreises (2026-12-03: „die einzige Entscheidung … ist,
// dass wir im Hafenkreis die Bilder nicht schicken“). Ohne frische Position oder ohne bekannte Hafenkreise lässt sich der Hafen
// nicht ausschließen → kein Bild. Die Erkennung selbst (Art, Uhrzeit, Position) geht weiter an KAI, nur ohne Bild.
func bildErlaubt(posValid bool, posAgeSec int, imHafen string, haefenBekannt bool) bool {
	return posValid && posAgeSec <= 120 && imHafen == "" && haefenBekannt
}

// BildErlaubt: dieselbe Regel mit dem aktuellen Stand (für die Erkennung in detect.go).
func (e *Engine) BildErlaubt() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return bildErlaubt(e.status.PosValid, e.status.PosAgeSec, e.status.ImHafen, e.bundle != nil && len(e.bundle.Haefen) > 0)
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func fetchSnapshotB64(u string) string {
	resp, err := cameraGet(u) // Basic (Mobotix) ODER Digest (AXIS)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	return base64.StdEncoding.EncodeToString(b)
}

func absf(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
func round1(x float64) float64 { return float64(int(x*10+signhalf(x))) / 10 }
func round2(x float64) float64 { return float64(int(x*100+signhalf(x))) / 100 }
func signhalf(x float64) float64 {
	if x < 0 {
		return -0.5
	}
	return 0.5
}

// bordbuchStand: höchste Bordbuch-Nummer des Tages aus KAI (0 = KAI schickt keine). Die Seekarte merkt sie sich beim
// ersten Wegpunkt; kommt ein neueres Bordbuch (neue Schicht), löscht sie die Wegpunkte (10.12.).
func bordbuchStand(b *Bundle) int {
	m := 0
	for _, id := range b.Bordbuecher {
		if id > m {
			m = id
		}
	}
	return m
}

// reiseKmhAus: Reisetempo der ersten Fahrt des Tages mit Fahrprofil (Rückfall, wenn die laufende Fahrt keins hat).
func reiseKmhAus(b *Bundle) float64 {
	for _, l := range b.Legs {
		if l.Profil != nil && l.Profil.ReiseKmh > 0 {
			return l.Profil.ReiseKmh
		}
	}
	return 0
}
