package main

// Licht über ein Lunatone-DALI-Gateway im Bord-Netz (MS-BEISPIEL-2, 2026-11-07). Nur der Bordwächter spricht
// mit dem Gateway (keine Anmeldung dort — es bleibt im Bord-Netz). Ablauf:
//  - alle paar Sekunden GET http://<gateway>/devices → Zustand je Leuchte; bei Änderung (sonst minütlich) an KAI,
//  - in derselben Anfrage holt er wartende Schaltbefehle aus KAI ab und quittiert die erledigten,
//  - Lichtplan (Uhrzeit oder Sonnenauf-/-untergang aus der eigenen GPS-Position) läuft am Gerät, auch ohne Netz,
//  - Schlüsselschalter (Web-IO über den MQTT-Empfänger): AUS = Leuchten stromlos → keine Befehle ausführen,
//  - ohne Netz schaltet das Schiffsterminal direkt hier (/api/licht/*, Bedien-Schlüssel aus KAI).

import (
	_ "embed"
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type lichtAktion struct {
	Ziel   string `json:"ziel"` // alle | gruppe | leuchte
	ID     *int   `json:"id,omitempty"`
	An     *bool  `json:"an,omitempty"`
	Lvl    *int   `json:"lvl,omitempty"`
	Kelvin *int   `json:"kelvin,omitempty"`
	RGB    string `json:"rgb,omitempty"`
}
type lichtStimmung struct {
	ID         int           `json:"id"`
	Name       string        `json:"name"`
	ImTerminal bool          `json:"im_terminal"`
	Aktionen   []lichtAktion `json:"aktionen"`
}
type lichtPlanZeile struct {
	ID       int           `json:"id"`
	Tage     string        `json:"tage"`
	Zeit     string        `json:"zeit"`
	Aktionen []lichtAktion `json:"aktionen"`
}
type lichtGruppe struct {
	G          int    `json:"g"`
	Name       string `json:"name"`
	ImTerminal bool   `json:"im_terminal"`
}
type lichtConfig struct {
	Aktiv       bool   `json:"aktiv"`
	Rev         int    `json:"rev"`
	GatewayHost string `json:"gateway_host"`
	PollSek     int    `json:"poll_sek"`
	BedienToken string `json:"bedien_token"`
	Schluessel  *struct {
		Praefix    string `json:"praefix"`
		Schluessel string `json:"schluessel"`
	} `json:"schluessel"`
	Gruppen    []lichtGruppe    `json:"gruppen"`
	Stimmungen []lichtStimmung  `json:"stimmungen"`
	Plan       []lichtPlanZeile `json:"plan"`
	// für die Lichtseite /licht (0.1.113): Leuchtennamen und Reiter wie im Schiffsterminal (kommen aus KAI)
	Leuchten []struct {
		A      int    `json:"a"`
		Name   string `json:"name"`
		NurRgb bool   `json:"nur_rgb"` // reine RGB-Leuchte ohne echten Weißton → Kelvin als RGB-Weißpunkt schalten
	} `json:"leuchten"`
	Reiter []struct {
		Name     string `json:"name"`
		Elemente []struct {
			Art string `json:"art"`
			ID  int    `json:"id"`
		} `json:"elemente"`
	} `json:"reiter"`
}
type leuchteStand struct {
	A            int     `json:"a"`
	Name         string  `json:"name,omitempty"` // am Display vergebener Name (Lunatone /devices „name“)
	An           bool    `json:"an"`
	Lvl          int     `json:"lvl"`
	Typ          []int   `json:"typ"`
	Gruppen      []int   `json:"gruppen"`
	Verfuegbar   bool    `json:"verfuegbar"`
	LampeDefekt  bool    `json:"lampe_defekt"`
	GeraetDefekt bool    `json:"geraet_defekt"`
	Kelvin       *int    `json:"kelvin,omitempty"`
	RGB          *string `json:"rgb,omitempty"`
	lunatoneID   int
}
type lichtQuittung struct {
	ID     int    `json:"id"`
	OK     bool   `json:"ok"`
	Fehler string `json:"fehler,omitempty"`
}

type Licht struct {
	mu        sync.Mutex
	cfg       lichtConfig
	stand     []leuchteStand
	standJSON string
	gemeldet  time.Time
	gateway   map[string]any
	fehler    string
	quittung  []lichtQuittung
	planLauf  map[string]string // planID → Tag, an dem zuletzt ausgeführt
	letzteKAI time.Time
	hc        *http.Client
}

var licht = &Licht{planLauf: map[string]string{}, hc: &http.Client{Timeout: 3 * time.Second}}

func lichtPfad() string { return filepath.Join(filepath.Dir(configPath()), "licht.json") }

func (l *Licht) laden() {
	if b, err := os.ReadFile(lichtPfad()); err == nil {
		var c lichtConfig
		if json.Unmarshal(b, &c) == nil {
			l.mu.Lock()
			l.cfg = c
			l.mu.Unlock()
		}
	}
}
func (l *Licht) sichern() {
	l.mu.Lock()
	b, _ := json.Marshal(l.cfg)
	l.mu.Unlock()
	_ = os.WriteFile(lichtPfad(), b, 0o600) // enthält den Bedien-Schlüssel
}
func (l *Licht) config() lichtConfig { l.mu.Lock(); defer l.mu.Unlock(); return l.cfg }

// ── Gateway ─────────────────────────────────────────────────────────────────────────────────────────

func (l *Licht) gw(pfad string) string {
	h := strings.TrimRight(l.config().GatewayHost, "/")
	if !strings.HasPrefix(h, "http") {
		h = "http://" + h
	}
	return h + pfad
}

// standAusGeraeten: Lunatone-/devices in den kompakten Stand für KAI übersetzen.
func standAusGeraeten(data []byte) ([]leuchteStand, error) {
	var r struct {
		Devices []struct {
			ID        int                        `json:"id"`
			Name      string                     `json:"name"`
			Address   int                        `json:"address"`
			Available bool                       `json:"available"`
			Groups    []int                      `json:"groups"`
			DaliTypes []int                      `json:"daliTypes"`
			Status    map[string]any             `json:"status"`
			Features  map[string]json.RawMessage `json:"features"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	out := []leuchteStand{}
	for _, d := range r.Devices {
		st := func(k string) map[string]any {
			var o map[string]any
			_ = json.Unmarshal(d.Features[k], &o)
			return o
		}
		an, _ := st("switchable")["status"].(bool)
		lvl, _ := st("dimmable")["status"].(float64)
		e := leuchteStand{A: d.Address, Name: strings.TrimSpace(d.Name), Typ: d.DaliTypes, Gruppen: d.Groups, Verfuegbar: d.Available, lunatoneID: d.ID,
			An: an && lvl > 0, Lvl: int(math.Round(lvl))}
		if e.Typ == nil {
			e.Typ = []int{}
		}
		if e.Gruppen == nil {
			e.Gruppen = []int{}
		}
		e.LampeDefekt, _ = d.Status["lampFailure"].(bool)
		e.GeraetDefekt, _ = d.Status["controlGearFailure"].(bool)
		for _, t := range d.DaliTypes {
			if t == 8 { // Farbleuchte: Weißton und Farbe mitmelden
				if k, ok := st("colorKelvin")["status"].(float64); ok {
					ki := int(k)
					e.Kelvin = &ki
				}
				if c, ok := st("colorRGB")["status"].(map[string]any); ok {
					f := func(k string) int { v, _ := c[k].(float64); return int(math.Round(math.Max(0, math.Min(1, v)) * 255)) }
					s := fmt.Sprintf("#%02x%02x%02x", f("r"), f("g"), f("b"))
					e.RGB = &s
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (l *Licht) abfragen() error {
	resp, err := l.hc.Get(l.gw("/devices"))
	if err != nil {
		return fmt.Errorf("Gateway nicht erreichbar")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("Gateway antwortet HTTP %d", resp.StatusCode)
	}
	stand, err := standAusGeraeten(data)
	if err != nil {
		return fmt.Errorf("Gateway-Antwort unlesbar")
	}
	l.mu.Lock()
	l.stand = stand
	l.mu.Unlock()
	return nil
}

func (l *Licht) infoHolen() {
	resp, err := l.hc.Get(l.gw("/info"))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var info map[string]any
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info) == nil {
		g := map[string]any{}
		for _, k := range []string{"name", "version", "descriptor", "device"} {
			if v, ok := info[k]; ok {
				g[k] = v
			}
		}
		// Am Display vergebene Namen von Gruppen/Zonen (falls die Firmware die Abfragen kennt) roh mitschicken
		for pfad, k := range map[string]string{"/zones": "zonen", "/groups": "gruppen"} {
			if r2, err := l.hc.Get(l.gw(pfad)); err == nil {
				var v any
				if r2.StatusCode == 200 && json.NewDecoder(io.LimitReader(r2.Body, 256<<10)).Decode(&v) == nil {
					g[k] = v
				}
				r2.Body.Close()
			}
		}
		l.mu.Lock()
		l.gateway = g
		l.mu.Unlock()
	}
}

func (l *Licht) leuchteID(adresse int) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.stand {
		if s.A == adresse {
			return s.lunatoneID, true
		}
	}
	return 0, false
}

// kelvinZuRGB: Farbtemperatur (Kelvin) → sRGB-Weißpunkt (0..1), Näherung nach Tanner Helland.
// Für reine RGB-Leuchten, die keinen echten Weißton-Kanal haben (warm ~2700 K, neutral ~4000 K, kalt ~6000 K).
func kelvinZuRGB(kelvin int) map[string]float64 {
	t := float64(kelvin) / 100.0
	klemm := func(v float64) float64 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return v
	}
	var r, g, b float64
	if t <= 66 {
		r = 255
		g = klemm(99.4708025861*math.Log(t) - 161.1195681661)
	} else {
		r = klemm(329.698727446 * math.Pow(t-60, -0.1332047592))
		g = klemm(288.1221695283 * math.Pow(t-60, -0.0755148492))
	}
	if t >= 66 {
		b = 255
	} else if t <= 19 {
		b = 0
	} else {
		b = klemm(138.5177312231*math.Log(t-10) - 305.0447927307)
	}
	rnd := func(v float64) float64 { return math.Round(v/255*1000) / 1000 }
	return map[string]float64{"r": rnd(r), "g": rnd(g), "b": rnd(b)}
}

// nurRgbLeuchte: true, wenn die Leuchte mit Adresse a in KAI als „nur RGB" (kein echter Weißton) markiert ist.
func (l *Licht) nurRgbLeuchte(a int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, le := range l.cfg.Leuchten {
		if le.A == a {
			return le.NurRgb
		}
	}
	return false
}

// zielNurRgb: true, wenn das Ziel der Aktion ausschließlich „nur RGB"-Farbleuchten (DALI-Typ 8) betrifft.
// Dann wird ein Kelvin-Befehl als RGB-Weißpunkt geschaltet. Bei gemischten/echten Weißton-Leuchten false.
func (l *Licht) zielNurRgb(a lichtAktion) bool {
	switch a.Ziel {
	case "leuchte":
		return a.ID != nil && l.nurRgbLeuchte(*a.ID)
	case "gruppe", "alle":
		l.mu.Lock()
		stand := l.stand
		l.mu.Unlock()
		n := 0
		for _, s := range stand {
			farbe := false // nur echte Farbleuchten (DALI-Typ 8) zählen
			for _, t := range s.Typ {
				if t == 8 {
					farbe = true
					break
				}
			}
			if !farbe {
				continue
			}
			if a.Ziel == "gruppe" {
				if a.ID == nil {
					return false
				}
				drin := false
				for _, g := range s.Gruppen {
					if g == *a.ID {
						drin = true
						break
					}
				}
				if !drin {
					continue
				}
			}
			if !l.nurRgbLeuchte(s.A) {
				return false
			}
			n++
		}
		return n > 0
	}
	return false
}

// steuerSchritte: eine Aktion in die Lunatone-Aufrufe zerlegen (Pfad + Rumpf).
func (l *Licht) steuerSchritte(a lichtAktion) (string, []map[string]any, error) {
	pfad := ""
	switch a.Ziel {
	case "alle":
		pfad = "/broadcast/control"
	case "gruppe":
		if a.ID == nil || *a.ID < 0 || *a.ID > 15 {
			return "", nil, errors.New("Gruppe fehlt")
		}
		pfad = fmt.Sprintf("/group/%d/control", *a.ID)
	case "leuchte":
		if a.ID == nil {
			return "", nil, errors.New("Adresse fehlt")
		}
		id, ok := l.leuchteID(*a.ID)
		if !ok {
			return "", nil, fmt.Errorf("Leuchte A%d unbekannt", *a.ID)
		}
		pfad = fmt.Sprintf("/device/%d/control", id)
	default:
		return "", nil, errors.New("Ziel unbekannt")
	}
	rumpfe := []map[string]any{}
	if a.An != nil && !*a.An {
		rumpfe = append(rumpfe, map[string]any{"switchable": false})
		return pfad, rumpfe, nil
	}
	if a.RGB != "" && len(a.RGB) == 7 {
		v := func(i int) float64 {
			n, _ := strconv.ParseUint(a.RGB[i:i+2], 16, 8)
			return math.Round(float64(n)/255*1000) / 1000
		}
		rumpfe = append(rumpfe, map[string]any{"colorRGB": map[string]float64{"r": v(1), "g": v(3), "b": v(5)}})
	}
	if a.Kelvin != nil {
		// Reine RGB-Leuchten (in KAI als „nur RGB" markiert) haben keinen echten Weißton-Kanal — ein
		// colorKelvin bliebe unsichtbar, solange sie im Farbmodus stehen. Darum als RGB-Weißpunkt schalten.
		if l.zielNurRgb(a) {
			rumpfe = append(rumpfe, map[string]any{"colorRGB": kelvinZuRGB(*a.Kelvin)})
		} else {
			rumpfe = append(rumpfe, map[string]any{"colorKelvin": *a.Kelvin})
		}
	}
	if a.Lvl != nil {
		if *a.Lvl == 0 {
			rumpfe = append(rumpfe, map[string]any{"switchable": false})
		} else {
			rumpfe = append(rumpfe, map[string]any{"dimmable": *a.Lvl})
		}
	} else if a.An != nil && *a.An {
		rumpfe = append(rumpfe, map[string]any{"gotoLastActive": true})
	}
	return pfad, rumpfe, nil
}

// schluesselAus: true, wenn der Schlüsselschalter gemeldet AUS steht (dann sind die Leuchten stromlos).
func (l *Licht) schluesselZustand() string {
	c := l.config()
	if c.Schluessel == nil {
		return ""
	}
	v, ok := sensorik.WertVon(c.Schluessel.Praefix, c.Schluessel.Schluessel)
	if !ok {
		return ""
	}
	z := ""
	switch x := v.(type) {
	case bool:
		z = map[bool]string{true: "ein", false: "aus"}[x]
	case float64:
		z = map[bool]string{true: "ein", false: "aus"}[x != 0]
	}
	// Sicherung gegen ein hängendes Web-IO (2026-11-07): „aus“ gilt nur, wenn das Gateway auch keine
	// Leuchte mit Strom sieht. Sonst „unklar“ — dann wird NICHT gesperrt.
	if z == "aus" && l.leuchtenMitStrom() {
		return "unklar"
	}
	return z
}

func (l *Licht) leuchtenMitStrom() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.stand {
		if s.Verfuegbar {
			return true
		}
	}
	return false
}

func (l *Licht) ausfuehren(aktionen []lichtAktion) error {
	// Der Schlüsselschalter ist nur eine Information (2026-11-08): auch bei „aus“ wird geschaltet —
	// die Steuerung bleibt an, die Befehle gelten als Voreinstellung für die Leuchten.
	fehler := []string{}
	for _, a := range aktionen {
		pfad, rumpfe, err := l.steuerSchritte(a)
		if err != nil {
			fehler = append(fehler, err.Error())
			continue
		}
		for _, r := range rumpfe {
			b, _ := json.Marshal(r)
			resp, err := l.hc.Post(l.gw(pfad), "application/json", bytes.NewReader(b))
			if err != nil {
				fehler = append(fehler, "Gateway nicht erreichbar")
				break
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode >= 300 {
				fehler = append(fehler, fmt.Sprintf("%s: HTTP %d", pfad, resp.StatusCode))
			}
		}
	}
	go func() { time.Sleep(700 * time.Millisecond); _ = l.abfragen() }()
	if len(fehler) > 0 {
		return errors.New(strings.Join(fehler, "; "))
	}
	return nil
}

// ── Lichtplan ───────────────────────────────────────────────────────────────────────────────────────

// planZeitpunkt: wann eine Planzeile am Tag `tag` (Ortszeit) fällig ist.
func planZeitpunkt(zeit string, tag time.Time, lat, lng float64) (time.Time, bool) {
	loc := tag.Location()
	j, m, d := tag.Date()
	if len(zeit) == 5 && zeit[2] == ':' {
		h, e1 := strconv.Atoi(zeit[:2])
		mi, e2 := strconv.Atoi(zeit[3:])
		if e1 != nil || e2 != nil {
			return time.Time{}, false
		}
		return time.Date(j, m, d, h, mi, 0, 0, loc), true
	}
	if len(zeit) >= 3 && (strings.HasPrefix(zeit, "sa") || strings.HasPrefix(zeit, "su")) {
		off, err := strconv.Atoi(zeit[2:])
		if err != nil {
			return time.Time{}, false
		}
		auf, unter, ok := sonnenzeiten(time.Date(j, m, d, 12, 0, 0, 0, loc), lat, lng)
		if !ok {
			return time.Time{}, false
		}
		t := unter
		if strings.HasPrefix(zeit, "sa") {
			t = auf
		}
		return t.Add(time.Duration(off) * time.Minute).In(loc), true
	}
	return time.Time{}, false
}

// wochentag: 1 = Montag … 7 = Sonntag (wie in KAI).
func wochentag(t time.Time) string {
	w := int(t.Weekday())
	if w == 0 {
		w = 7
	}
	return strconv.Itoa(w)
}

// planFaellig: Zeilen, die jetzt laufen sollen (Zeitpunkt erreicht, höchstens 15 Min. her, heute noch nicht gelaufen).
func planFaellig(plan []lichtPlanZeile, jetzt time.Time, lat, lng float64, gelaufen map[string]string) []lichtPlanZeile {
	tag := jetzt.Format("2006-01-02")
	out := []lichtPlanZeile{}
	for _, p := range plan {
		if !strings.Contains(p.Tage, wochentag(jetzt)) {
			continue
		}
		t, ok := planZeitpunkt(p.Zeit, jetzt, lat, lng)
		if !ok || jetzt.Before(t) || jetzt.Sub(t) > 15*time.Minute {
			continue
		}
		k := strconv.Itoa(p.ID) + "|" + p.Zeit
		if gelaufen[k] == tag {
			continue
		}
		out = append(out, p)
	}
	return out
}

var ortszeit = func() *time.Location {
	if l, err := time.LoadLocation("Europe/Berlin"); err == nil {
		return l
	}
	return time.Local
}()

func (a *App) lichtPlanPruefen() {
	c := licht.config()
	if !c.Aktiv || len(c.Plan) == 0 {
		return
	}
	lat, lng := 47.6, 9.4 // Bodensee, falls kein GPS
	if p := a.eng.CurrentPos(); p.Valid && p.Lat != 0 {
		lat, lng = p.Lat, p.Lng
	}
	jetzt := time.Now().In(ortszeit)
	licht.mu.Lock()
	faellig := planFaellig(c.Plan, jetzt, lat, lng, licht.planLauf)
	for _, p := range faellig {
		licht.planLauf[strconv.Itoa(p.ID)+"|"+p.Zeit] = jetzt.Format("2006-01-02")
	}
	licht.mu.Unlock()
	for _, p := range faellig {
		if err := licht.ausfuehren(p.Aktionen); err != nil {
			logEvent("warn", "Lichtplan "+p.Zeit+": "+err.Error())
		} else {
			logEvent("info", "Lichtplan ausgeführt: "+p.Zeit)
		}
	}
}

// ── KAI ─────────────────────────────────────────────────────────────────────────────────────────────

type lichtAntwort struct {
	Aktiv   bool         `json:"aktiv"`
	Rev     int          `json:"rev"`
	Config  *lichtConfig `json:"config"`
	Befehle []struct {
		ID       int           `json:"id"`
		Aktionen []lichtAktion `json:"aktionen"`
	} `json:"befehle"`
}

// lichtSyncMu serialisiert alle KAI-Abgleiche (langsamer Stand-Loop + schneller Befehls-Loop)
// gegeneinander, damit sich die Quittungen zweier gleichzeitiger POSTs nicht überschneiden.
var lichtSyncMu sync.Mutex

// lichtPost: ein POST an KAI. sendStatus=true hängt den Leuchten-Stand/Fehler an (Statusmeldung),
// fuehreAus=true führt die von KAI zurückgegebenen Schaltbefehle aus. Rückgabe: ob Befehle
// ausgeführt wurden.
func (a *App) lichtPost(k *KaiClient, fehler string, sendStatus, fuehreAus bool) bool {
	l := licht
	l.mu.Lock()
	body := map[string]any{"rev": l.cfg.Rev, "erledigt": l.quittung}
	sj, _ := json.Marshal(l.stand)
	if sendStatus && l.cfg.Aktiv && (string(sj) != l.standJSON || time.Since(l.gemeldet) > 60*time.Second || fehler != l.fehler) {
		if fehler == "" && l.stand != nil {
			body["stand"] = map[string]any{"leuchten": l.stand}
			body["gateway"] = l.gateway
		}
		body["fehler"] = fehler
	}
	quittungen := l.quittung
	l.mu.Unlock()
	data, code, err := k.do("POST", "/api/edge/licht", body)
	if err != nil || code != 200 {
		return false
	}
	var r lichtAntwort
	if json.Unmarshal(data, &r) != nil {
		return false
	}
	l.mu.Lock()
	l.quittung = l.quittung[len(quittungen):]
	if _, ok := body["stand"]; ok {
		l.standJSON = string(sj)
		l.gemeldet = time.Now()
	}
	if _, ok := body["fehler"]; ok {
		l.fehler = fehler
		l.gemeldet = time.Now()
	}
	l.letzteKAI = time.Now()
	neueConfig := r.Config != nil
	if neueConfig {
		l.cfg = *r.Config
	} else {
		l.cfg.Aktiv = r.Aktiv
	}
	l.mu.Unlock()
	if neueConfig {
		l.sichern()
		logEvent("info", fmt.Sprintf("Licht: Einstellungen aus KAI übernommen (Stand %d)", r.Rev))
	}
	if !fuehreAus {
		return false
	}
	for _, b := range r.Befehle {
		e := l.ausfuehren(b.Aktionen)
		q := lichtQuittung{ID: b.ID, OK: e == nil}
		if e != nil {
			q.Fehler = e.Error()
		}
		l.mu.Lock()
		l.quittung = append(l.quittung, q)
		l.mu.Unlock()
	}
	return len(r.Befehle) > 0
}

// lichtSync: ein Abgleich mit KAI (Befehle holen/ausführen; sendStatus zusätzlich Stand melden).
// A (Sofort-Rückmeldung, 2026-11-11): wurde ein Befehl ausgeführt, liest der Bordwächter den
// Gateway-Stand sofort neu und meldet die neue Farbe/Helligkeit gleich zurück — statt erst beim
// nächsten Poll-Takt. Serialisiert über lichtSyncMu, damit langsamer und schneller Loop sich nicht
// in die Quere kommen.
func (a *App) lichtSync(k *KaiClient, fehler string, sendStatus bool) {
	lichtSyncMu.Lock()
	defer lichtSyncMu.Unlock()
	if a.lichtPost(k, fehler, sendStatus, true) {
		time.Sleep(700 * time.Millisecond) // Gateway übernimmt den Befehl, dann frischen Stand holen
		_ = licht.abfragen()
		a.lichtPost(k, "", true, false) // frische Farbe + Quittung sofort an KAI
	}
}

func (a *App) lichtMitKai(k *KaiClient, fehler string) {
	a.lichtSync(k, fehler, true)
}

// lichtBefehlLoop: fragt KAI im kurzen Takt NUR nach Schaltbefehlen (B: schnelle Reaktion,
// 2026-11-11). Der volle Stand-Abgleich läuft weiter im langsameren lichtLoop (poll_sek).
// Zusammen mit der Sofort-Rückmeldung (A) reagiert das Licht so in unter einer Sekunde statt erst
// beim nächsten Poll-Takt. Nur bei aktivem Gateway, sonst kein Leerlauf-Verkehr.
func (a *App) lichtBefehlLoop() {
	time.Sleep(25 * time.Second) // kurz nach dem lichtLoop anlaufen
	for {
		c := licht.config()
		if c.Aktiv && c.GatewayHost != "" {
			if k := a.getKai(); k != nil && a.getCfg().EdgeToken != "" {
				a.lichtSync(k, "", false)
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// lichtLoop: Gateway abfragen, mit KAI abgleichen, Lichtplan prüfen.
func (a *App) lichtLoop() {
	licht.laden()
	time.Sleep(20 * time.Second)
	letzteInfo := time.Time{}
	letzterPlan := time.Time{}
	for {
		c := licht.config()
		fehler := ""
		if c.Aktiv && c.GatewayHost != "" {
			if err := licht.abfragen(); err != nil {
				fehler = err.Error()
			}
			if time.Since(letzteInfo) > 10*time.Minute {
				licht.infoHolen()
				letzteInfo = time.Now()
			}
			if time.Since(letzterPlan) > 20*time.Second {
				a.lichtPlanPruefen()
				letzterPlan = time.Now()
			}
		}
		if k := a.getKai(); k != nil && a.getCfg().EdgeToken != "" {
			a.lichtMitKai(k, fehler)
		}
		pause := c.PollSek
		if pause < 2 {
			pause = 3
		}
		if !c.Aktiv {
			pause = 30 // ohne Licht nur halbminütlich nachfragen, ob es eingeschaltet wurde
		}
		time.Sleep(time.Duration(pause) * time.Second)
	}
}

// ── Bedienung ohne Netz (Schiffsterminal über den KAI-Kiosk, Bedien-Schlüssel aus KAI) ─────────────

func (a *App) lichtDarf(r *http.Request) bool {
	tok := licht.config().BedienToken
	if g := r.URL.Query().Get("token"); tok != "" && g != "" && subtle.ConstantTimeCompare([]byte(g), []byte(tok)) == 1 {
		return true
	}
	return a.authOK(r, true)
}

func (a *App) lichtRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/licht/stand", func(w http.ResponseWriter, r *http.Request) {
		if !a.lichtDarf(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		c := licht.config()
		licht.mu.Lock()
		stand := append([]leuchteStand(nil), licht.stand...)
		licht.mu.Unlock()
		sch := licht.schluesselZustand()
		gruppen := []map[string]any{}
		for _, g := range c.Gruppen {
			if !g.ImTerminal {
				continue
			}
			n, summe, an := 0, 0, 0
			for _, s := range stand {
				for _, x := range s.Gruppen {
					if x == g.G {
						n++
						if s.An {
							an++
							summe += s.Lvl
						}
					}
				}
			}
			lvl := 0
			if an > 0 {
				lvl = summe / an
			}
			gruppen = append(gruppen, map[string]any{"g": g.G, "name": g.Name, "anzahl": n, "an": sch != "aus" && an > 0, "lvl": map[bool]int{true: 0, false: lvl}[sch == "aus"], "stromlos": sch == "aus"})
		}
		stimm := []map[string]any{}
		for _, s := range c.Stimmungen {
			if s.ImTerminal {
				stimm = append(stimm, map[string]any{"id": s.ID, "name": s.Name})
			}
		}
		writeJSON(w, map[string]any{"aktiv": c.Aktiv, "schluessel": sch, "gruppen": gruppen, "stimmungen": stimm, "lokal": true})
	})
	mux.HandleFunc("/api/licht/befehl", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		if !a.lichtDarf(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var b struct {
			StimmungID int           `json:"stimmung_id"`
			Aktionen   []lichtAktion `json:"aktionen"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&b) != nil {
			http.Error(w, "ungültig", 400)
			return
		}
		c := licht.config()
		// An der Geräteseite angemeldet (Lichtseite /licht): alle Gruppen, Leuchten und Stimmungen. Mit dem
		// Bedien-Schlüssel (Schiffsterminal ohne Netz): nur, was in KAI fürs Terminal freigegeben ist.
		seite := a.authOK(r, true)
		erlaubt := map[int]bool{}
		for _, g := range c.Gruppen {
			if g.ImTerminal || seite {
				erlaubt[g.G] = true
			}
		}
		aktionen := b.Aktionen
		if b.StimmungID > 0 {
			aktionen = nil
			for _, s := range c.Stimmungen {
				if s.ID == b.StimmungID && (s.ImTerminal || seite) {
					aktionen = s.Aktionen
				}
			}
			if aktionen == nil {
				http.Error(w, "Stimmung nicht freigegeben", http.StatusForbidden)
				return
			}
		} else {
			for _, x := range aktionen {
				if (x.Ziel == "leuchte" && !seite) || (x.Ziel == "gruppe" && (x.ID == nil || !erlaubt[*x.ID])) || (x.Ziel == "alle" && !seite) {
					http.Error(w, "Gruppe nicht freigegeben", http.StatusForbidden)
					return
				}
			}
		}
		if len(aktionen) == 0 {
			http.Error(w, "keine Aktion", 400)
			return
		}
		if err := licht.ausfuehren(aktionen); err != nil {
			w.WriteHeader(http.StatusConflict)
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if seite {
			logEvent("info", "Licht über die Lichtseite am Gerät geschaltet")
		} else {
			logEvent("info", "Licht ohne Netz vom Schiffsterminal geschaltet")
		}
		writeJSON(w, map[string]any{"ok": true})
	})
}

//go:embed licht.html
var lichtHTML []byte

// Lichtseite am Gerät (2026-11-08): DALI-Leuchten direkt im Bord-Netz schalten — auch ohne KAI/Internet, z. B. zum
// Prüfen vor Ort. Sieht aus wie das Bordlicht im Schiffsterminal (Kacheln, Reiter, Stimmungen). Nur mit Anmeldung an der
// Geräteseite. Belastung: liest nur den ohnehin abgefragten Stand aus dem Speicher; die Seite fragt höchstens alle 3 s.
func (a *App) lichtSeiteRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/licht", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(lichtHTML)
	})
	mux.HandleFunc("/api/licht/seite", func(w http.ResponseWriter, r *http.Request) {
		if !a.authOK(r, true) {
			http.Error(w, "Anmeldung nötig", http.StatusUnauthorized)
			return
		}
		c := licht.config()
		licht.mu.Lock()
		stand := append([]leuchteStand(nil), licht.stand...)
		licht.mu.Unlock()
		sch := licht.schluesselZustand()
		namen := map[int]string{}
		nurRgb := map[int]bool{}
		for _, l := range c.Leuchten {
			namen[l.A] = l.Name
			nurRgb[l.A] = l.NurRgb
		}
		hat := func(t []int, x int) bool {
			for _, v := range t {
				if v == x {
					return true
				}
			}
			return false
		}
		leuchten := []map[string]any{}
		for _, s := range stand {
			n := namen[s.A]
			if n == "" {
				n = s.Name
			}
			if n == "" {
				n = fmt.Sprintf("Leuchte A%d", s.A)
			}
			// gleiche Regeln wie KAI (server/src/routes/bordsensorik.js, Schiffsterminal): an = an UND Helligkeit > 0,
			// Farbe = DALI-Typ 8, Relais = Typ 7
			leuchten = append(leuchten, map[string]any{"a": s.A, "name": n, "an": s.An && s.Lvl > 0 && sch != "aus", "lvl": s.Lvl,
				"farbe": hat(s.Typ, 8), "relais": hat(s.Typ, 7), "nur_rgb": nurRgb[s.A], "rgb": s.RGB, "defekt": s.LampeDefekt || s.GeraetDefekt, "verfuegbar": s.Verfuegbar})
		}
		gruppen := []map[string]any{}
		for _, g := range c.Gruppen {
			// wie gruppenZustand() in KAI: Farbe nur, wenn ALLE Leuchten der Gruppe Farbe können
			n, summe, an, farbe, allrgb := 0, 0, 0, true, true
			var gRGB *string
			for _, s := range stand {
				if hat(s.Gruppen, g.G) {
					n++
					farbe = farbe && hat(s.Typ, 8)
					allrgb = allrgb && nurRgb[s.A]
					if hat(s.Typ, 8) && gRGB == nil {
						gRGB = s.RGB
					}
					if s.An && s.Lvl > 0 {
						an++
						summe += s.Lvl
					}
				}
			}
			lvl := 0
			if an > 0 {
				lvl = summe / an
			}
			gruppen = append(gruppen, map[string]any{"g": g.G, "name": g.Name, "anzahl": n, "an": sch != "aus" && an > 0, "lvl": lvl, "farbe": n > 0 && farbe, "nur_rgb": n > 0 && farbe && allrgb, "rgb": gRGB})
		}
		stimm := []map[string]any{}
		for _, s := range c.Stimmungen {
			stimm = append(stimm, map[string]any{"id": s.ID, "name": s.Name, "im_terminal": s.ImTerminal})
		}
		writeJSON(w, map[string]any{"aktiv": c.Aktiv, "schluessel": sch, "gruppen": gruppen, "leuchten": leuchten,
			"stimmungen": stimm, "reiter": c.Reiter})
	})
}
