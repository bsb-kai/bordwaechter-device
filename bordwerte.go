package main

// Bordwerte fürs Schiffsterminal ohne Netz (2026-12-08, Klick-Dummy „Bordwerte am Schiffsterminal“ Fassung 1):
// das Terminal zeigt unter „Bordwerte“ Temperaturen der Decks, Strom (Smartmeter) und Batterie (Marstek) des eigenen Schiffs.
// Mit Netz kommt alles aus KAI. Ohne Netz fragt die KAI-Seite den KAI-Kiosk auf demselben Gerät (localhost), der reicht die
// Frage an diesen Dienst im Bord-Netz weiter — gleicher Weg wie Bordlicht. Zugriff nur mit dem Lese-Schlüssel aus KAI
// (bord_token, wie GET /api/bord/position). Geliefert wird nur, was der Bordwächter selbst zuletzt gelesen hat — ohne
// Verlauf, ohne Bewertung (grün/gelb/rot rechnet die Seite mit denselben Regeln wie KAI: client/src/bordwerte.js).

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"
)

// bwSmWert: letzter Wert einer Messstelle eines Smartmeter-Zählers.
type bwSmWert struct {
	Zaehler     string  `json:"zaehler"`
	Messgroesse string  `json:"messgroesse"`
	Einheit     string  `json:"einheit,omitempty"`
	Wert        float64 `json:"wert"`
	At          string  `json:"at"`
	reihe       int     // Reihenfolge wie in der Einrichtung (Zähler, dann Register)
}

var (
	bwSmMu    sync.Mutex
	bwSmWerte = map[string]bwSmWert{} // entity_id → letzter Wert
)

// smLetzteMerken: die eben gelesenen Smartmeter-Werte als „letzter Stand“ festhalten. Zähler und Messgröße kommen aus der
// Einrichtung (entity_id → Zähler/Register), die Uhrzeit vom Gerät (die Messzeit fehlt, solange die Uhr nicht abgeglichen ist).
func smLetzteMerken(sc *smConfig, werte []smReading, jetzt time.Time) {
	if sc == nil || len(werte) == 0 {
		return
	}
	type ziel struct {
		zaehler, messgroesse string
		reihe                int
	}
	zuordnung := map[string]ziel{}
	n := 0
	for _, m := range sc.Meters {
		for _, r := range m.Registers {
			zuordnung[r.EntityID] = ziel{m.Name, r.Measure, n}
			n++
		}
	}
	at := jetzt.UTC().Format(time.RFC3339)
	bwSmMu.Lock()
	defer bwSmMu.Unlock()
	for _, w := range werte {
		z, ok := zuordnung[w.EntityID]
		if !ok || z.messgroesse == "" {
			continue
		}
		bwSmWerte[w.EntityID] = bwSmWert{Zaehler: z.zaehler, Messgroesse: z.messgroesse, Einheit: w.Unit, Wert: w.Value, At: at, reihe: z.reihe}
	}
}

func bwSmartmeter() []bwSmWert {
	bwSmMu.Lock()
	out := make([]bwSmWert, 0, len(bwSmWerte))
	for _, w := range bwSmWerte {
		out = append(out, w)
	}
	bwSmMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].reihe < out[j].reihe })
	return out
}

// bwTemperatur: letzter Wert einer Temperatur der Decks (Messwert mit „temperatur“ aus KAI).
type bwTemperatur struct {
	SensorID   int      `json:"sensor_id"`
	Sensor     string   `json:"sensor"`
	Ort        string   `json:"ort,omitempty"`
	Schluessel string   `json:"schluessel"`
	WertName   string   `json:"wert_name,omitempty"`
	Einheit    string   `json:"einheit,omitempty"`
	Wert       *float64 `json:"wert"`
	At         string   `json:"at,omitempty"`
	Min        *float64 `json:"min"`
	Max        *float64 `json:"max"`
	FristMin   int      `json:"frist_min,omitempty"`
}

// temperaturen: alle von KAI als Temperatur gekennzeichneten Werte der Sensoren, mit letztem Wert (falls schon gemeldet).
func (s *Sensorik) temperaturen() []bwTemperatur {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int, 0, len(s.defs))
	for id := range s.defs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := []bwTemperatur{}
	for _, id := range ids {
		d := s.defs[id]
		for _, w := range d.Werte {
			if !w.Temperatur {
				continue
			}
			t := bwTemperatur{SensorID: d.ID, Sensor: d.Name, Ort: d.Ort, Schluessel: w.Schluessel, WertName: w.Name, Einheit: w.Einheit, Min: w.Min, Max: w.Max, FristMin: d.FristMin}
			k := fmt.Sprintf("%d|%s", d.ID, w.Schluessel)
			if v, ok := s.aktuell[k]; ok {
				if f, ok := bwZahl(v); ok {
					t.Wert = &f
					if at, ok := s.aktuellAt[k]; ok && !at.IsZero() {
						t.At = at.UTC().Format(time.RFC3339)
					}
				}
			}
			out = append(out, t)
		}
	}
	return out
}

// bwZahl: nur endliche Zahlen sind Temperaturen (ein/aus, Text, „nan“ nicht).
func bwZahl(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	}
	return 0, false
}

// bwBatterie: Einrichtung + letzter Wert je Messgröße.
type bwBatterie struct {
	Eingerichtet bool              `json:"eingerichtet"`
	Werte        map[string]mkWert `json:"werte"`
}

func (z *mkZustand) bordBild() *bwBatterie {
	z.mu.Lock()
	defer z.mu.Unlock()
	if !z.eingerichtet && len(z.zuletzt) == 0 {
		return nil
	}
	b := &bwBatterie{Eingerichtet: z.eingerichtet, Werte: map[string]mkWert{}}
	for k, w := range z.zuletzt {
		b.Werte[k] = w
	}
	return b
}

// bordWerteAntwort (rein): was das Terminal bekommt.
func bordWerteAntwort(sm []bwSmWert, temp []bwTemperatur, bat *bwBatterie, jetzt time.Time) map[string]any {
	if sm == nil {
		sm = []bwSmWert{}
	}
	if temp == nil {
		temp = []bwTemperatur{}
	}
	out := map[string]any{
		"quelle": "bordwaechter", "version": version, "stand": jetzt.UTC().Format(time.RFC3339),
		"smartmeter": sm, "temperaturen": temp, "batterie": nil,
	}
	if bat != nil {
		out["batterie"] = bat
	}
	return out
}

// bordTokenPasst: Lese-Schlüssel aus KAI (bord_token) — ohne Schlüssel ist alles gesperrt.
func bordTokenPasst(r *http.Request) bool {
	tok := getBordToken()
	gegeben := r.URL.Query().Get("token")
	return tok != "" && subtle.ConstantTimeCompare([]byte(gegeben), []byte(tok)) == 1
}

func (a *App) handleBordWerte(w http.ResponseWriter, r *http.Request) {
	if !bordTokenPasst(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, bordWerteAntwort(bwSmartmeter(), sensorik.temperaturen(), mkStand.bordBild(), time.Now()))
}
