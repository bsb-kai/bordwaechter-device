package main

// Ebenen der Seekarte am Steuerstand (ab 0.1.174, 2026-12-11):
//   • Planquadrate (Kantonspolizei Thurgau, CC BY 4.0) und Seezeichen (OpenStreetMap, ODbL) kommen mit dem Streckennetz aus KAI
//     (GET /api/edge/network, Feld „seekarte“), werden mit network.json gespeichert und sind damit ohne Netz da. Die Seite holt sie über
//     /api/seekarte/ebenen; das Planquadrat, in dem das Schiff gerade ist, rechnet das Gerät selbst und meldet es in /api/display.
//   • „Unsere Schiffe“: /api/seekarte/flotte reicht GET /api/edge/flotte aus KAI durch — nur wenn die Seite fragt (Schalter an),
//     höchstens alle 20 s je Gerät (mehrere Monitore teilen sich den Abruf). Ohne Netz: letzter Stand mit „alt“.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// PQFeld: ein Planquadrat — Nummer (vierstellig) und Ecken [lat, lng].
type PQFeld struct {
	Nr string       `json:"nr"`
	P  [][2]float64 `json:"p"`
}

type seekarteDaten struct {
	Planquadrate struct {
		Felder []PQFeld `json:"felder"`
	} `json:"planquadrate"`
}

var pqCache struct {
	mu     sync.Mutex
	quelle []byte
	felder []PQFeld
}

// pqFelder liest die Planquadrate aus dem gespeicherten Feld „seekarte“ (nur neu, wenn es sich geändert hat).
func pqFelder(raw json.RawMessage) []PQFeld {
	pqCache.mu.Lock()
	defer pqCache.mu.Unlock()
	if len(raw) == 0 {
		return nil
	}
	if string(raw) == string(pqCache.quelle) {
		return pqCache.felder
	}
	var d seekarteDaten
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	pqCache.quelle = append([]byte(nil), raw...)
	pqCache.felder = d.Planquadrate.Felder
	return pqCache.felder
}

// punktImPolygon: Strahlverfahren, Ecken als [lat, lng] (gleiche Regel wie planquadratFuer() in server/src/seekarten-ebenen.js).
func punktImPolygon(p [][2]float64, lat, lng float64) bool {
	drin := false
	for i, j := 0, len(p)-1; i < len(p); j, i = i, i+1 {
		yi, xi := p[i][0], p[i][1]
		yj, xj := p[j][0], p[j][1]
		if (yi > lat) != (yj > lat) && lng < (xj-xi)*(lat-yi)/(yj-yi)+xi {
			drin = !drin
		}
	}
	return drin
}

// planquadratFuer: Nummer des Feldes, in dem der Punkt liegt, sonst "".
func planquadratFuer(felder []PQFeld, lat, lng float64) string {
	for _, f := range felder {
		if len(f.P) >= 3 && punktImPolygon(f.P, lat, lng) {
			return f.Nr
		}
	}
	return ""
}

// netzZusammenfuehren: KAI liefert die Ebenen auch ohne Streckennetz (frische Umgebung) — dann bleiben die gespeicherten Segmente.
func netzZusammenfuehren(alt, neu *NetworkData) *NetworkData {
	if neu == nil {
		return alt
	}
	if len(neu.Segments) == 0 && alt != nil {
		neu.Segments = alt.Segments
	}
	if len(neu.Seekarte) == 0 && alt != nil {
		neu.Seekarte = alt.Seekarte
	}
	return neu
}

// ── Unsere Schiffe ────────────────────────────────────────────────────────────────────────────────────────────────────
type flotteAntwort struct {
	Schiffe json.RawMessage `json:"schiffe"`
	Stand   string          `json:"stand"`
}

var flotteCache struct {
	mu      sync.Mutex
	at      time.Time // letzter Abrufversuch
	okAt    time.Time // letzter gelungener Abruf
	schiffe json.RawMessage
	stand   string
	fehler  string
}

const flotteTakt = 20 * time.Second

func (a *App) flotteHolen() map[string]any {
	flotteCache.mu.Lock()
	defer flotteCache.mu.Unlock()
	if time.Since(flotteCache.at) >= flotteTakt {
		flotteCache.at = time.Now()
		k := a.getKai()
		if k == nil || a.getCfg().EdgeToken == "" {
			flotteCache.fehler = "nicht mit KAI gekoppelt"
		} else if data, code, err := k.do("GET", "/api/edge/flotte", nil); err != nil {
			flotteCache.fehler = "kein Netz"
		} else if code != 200 {
			flotteCache.fehler = fmt.Sprintf("KAI antwortet %d", code)
		} else {
			var r flotteAntwort
			if json.Unmarshal(data, &r) == nil && len(r.Schiffe) > 0 {
				flotteCache.schiffe, flotteCache.stand, flotteCache.fehler = r.Schiffe, r.Stand, ""
				flotteCache.okAt = time.Now()
			} else {
				flotteCache.fehler = "Antwort unlesbar"
			}
		}
	}
	m := map[string]any{"ok": flotteCache.fehler == "", "schiffe": []any{}}
	if flotteCache.schiffe != nil {
		m["schiffe"] = flotteCache.schiffe
		m["stand"] = flotteCache.stand
	}
	if flotteCache.fehler != "" {
		m["fehler"] = flotteCache.fehler
		m["alt"] = flotteCache.schiffe != nil
	}
	return m
}

func (a *App) seekarteRouten(mux *http.ServeMux) {
	mux.HandleFunc("/api/seekarte/ebenen", func(w http.ResponseWriter, r *http.Request) {
		if !a.displayAuthOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		n := a.getNet()
		if n == nil || len(n.Seekarte) == 0 {
			writeJSON(w, map[string]any{"fehlt": true})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(n.Seekarte)
	})
	mux.HandleFunc("/api/seekarte/flotte", func(w http.ResponseWriter, r *http.Request) {
		if !a.displayAuthOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		writeJSON(w, a.flotteHolen())
	})
}
