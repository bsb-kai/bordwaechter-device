package main

// Router-Telemetrie (mit der GPS-Position des Teltonika) ohne Verbindung zu KAI puffern und nachliefern (2026-12-08,
// MS-BEISPIEL: auf der Überfahrt FN ↔ Romanshorn fehlten immer wieder 2–20 Minuten Positionen, weil sie ohne Netz einfach
// verloren gingen). Jeder Schnappschuss trägt seine Messzeit (UTC); KAI schreibt die Position mit dieser Zeit in die
// Senke. Puffer auf der Platte (<config-dir>/router/puffer.json, höchstens rpMax Schnappschüsse, älteste fallen raus),
// nachgeliefert älteste zuerst in Paketen à rpPaket. Damit ohne Netz weitergelesen wird, merkt sich das Gerät die
// letzte Registerkarte + Adresse aus KAI (router/konfig.json). Ein älteres KAI (ohne „nachgeliefert“ in der Antwort)
// kann nichts nachtragen → Puffer verwerfen.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	rpMax   = 4000 // ~2,7 Tage bei einem Schnappschuss je Minute
	rpPaket = 200
)

type routerSchnapp struct {
	At       string          `json:"at"`
	Readings []routerReading `json:"readings"`
}

type routerPuffer struct {
	mu    sync.Mutex
	liste []routerSchnapp
}

var rPuffer = &routerPuffer{}

func rpOrdner() string { return filepath.Join(filepath.Dir(configPath()), "router") }

// rpAufnehmen (rein): anhängen, höchstens max behalten (älteste fallen raus).
func rpAufnehmen(liste []routerSchnapp, neu routerSchnapp, max int) []routerSchnapp {
	liste = append(liste, neu)
	if max > 0 && len(liste) > max {
		liste = append([]routerSchnapp(nil), liste[len(liste)-max:]...)
	}
	return liste
}

func (p *routerPuffer) anzahl() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.liste) }

func (p *routerPuffer) aufnehmen(s routerSchnapp) {
	p.mu.Lock()
	p.liste = rpAufnehmen(p.liste, s, rpMax)
	p.mu.Unlock()
	p.sichern()
}

func (p *routerPuffer) sichern() {
	p.mu.Lock()
	leer := len(p.liste) == 0
	daten, err := json.Marshal(p.liste)
	p.mu.Unlock()
	if leer {
		_ = os.Remove(filepath.Join(rpOrdner(), "puffer.json"))
		return
	}
	if err != nil {
		return
	}
	_ = os.MkdirAll(rpOrdner(), 0o700)
	tmp := filepath.Join(rpOrdner(), "puffer.json.tmp")
	if os.WriteFile(tmp, daten, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(rpOrdner(), "puffer.json"))
	}
}

func (p *routerPuffer) laden() {
	b, err := os.ReadFile(filepath.Join(rpOrdner(), "puffer.json"))
	if err != nil {
		return
	}
	var alt []routerSchnapp
	if json.Unmarshal(b, &alt) == nil && len(alt) > 0 {
		p.mu.Lock()
		p.liste = append(alt, p.liste...)
		p.mu.Unlock()
		log.Printf("router: %d gepufferte Schnappschüsse von der Platte geladen", len(alt))
	}
}

// senden: Pakete von vorne; nach Bestätigung vorne entfernen. Fehler → Rest bleibt (nächster Takt).
func (p *routerPuffer) senden(k *KaiClient) error {
	for runde := 0; runde < 20; runde++ {
		p.mu.Lock()
		n := len(p.liste)
		if n == 0 {
			p.mu.Unlock()
			break
		}
		if n > rpPaket {
			n = rpPaket
		}
		stueck := append([]routerSchnapp(nil), p.liste[:n]...)
		p.mu.Unlock()
		data, code, err := k.do("POST", "/api/edge/router-telemetry", map[string]any{"schnappschuesse": stueck})
		if err != nil {
			p.sichern()
			return err
		}
		if code != 200 {
			p.sichern()
			return fmt.Errorf("router-telemetry http %d", code)
		}
		var antw struct {
			Nachgeliefert *int `json:"nachgeliefert"`
		}
		_ = json.Unmarshal(data, &antw)
		p.mu.Lock()
		if antw.Nachgeliefert == nil { // älteres KAI kennt das Nachliefern nicht → nichts mehr zu machen
			p.liste = nil
		} else {
			p.liste = p.liste[len(stueck):]
		}
		p.mu.Unlock()
	}
	p.sichern()
	return nil
}

// Letzte Registerkarte + Router-Adresse aus KAI auf der Platte: ohne Netz weiter mit GPS-Registern lesen.
// (tRegDef hat nur kleingeschriebene Felder → eigene Form für JSON)
type rpReg struct {
	Addr    int     `json:"addr"`
	Count   int     `json:"count"`
	Typ     string  `json:"typ"`
	Scale   float64 `json:"scale,omitempty"`
	Measure string  `json:"measure"`
	Label   string  `json:"label,omitempty"`
	Unit    string  `json:"unit,omitempty"`
}
type rpKonfig struct {
	Host string  `json:"host"`
	Port int     `json:"port"`
	Regs []rpReg `json:"regs"`
}

func rpKonfigSichern(kc teltonikaCfg) {
	k := rpKonfig{Host: kc.Host, Port: kc.Port}
	for _, r := range kc.Regs {
		k.Regs = append(k.Regs, rpReg{r.addr, r.count, r.typ, r.scale, r.measure, r.label, r.unit})
	}
	b, err := json.Marshal(k)
	if err != nil {
		return
	}
	_ = os.MkdirAll(rpOrdner(), 0o700)
	tmp := filepath.Join(rpOrdner(), "konfig.json.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(rpOrdner(), "konfig.json"))
	}
}

func rpKonfigLaden() (teltonikaCfg, bool) {
	var k rpKonfig
	b, err := os.ReadFile(filepath.Join(rpOrdner(), "konfig.json"))
	if err != nil || json.Unmarshal(b, &k) != nil {
		return teltonikaCfg{}, false
	}
	kc := teltonikaCfg{Host: k.Host, Port: k.Port}
	for _, r := range k.Regs {
		kc.Regs = append(kc.Regs, tRegDef{addr: r.Addr, count: r.Count, typ: r.Typ, scale: r.Scale, measure: r.Measure, label: r.Label, unit: r.Unit})
	}
	return kc, len(kc.Regs) > 0 || kc.Host != ""
}

// routerMelden: aktuellen Schnappschuss melden; ist der Puffer nicht leer oder klappt es nicht, über den Puffer.
func routerMelden(k *KaiClient, rr []routerReading, jetzt time.Time) {
	s := routerSchnapp{At: jetzt.UTC().Format("2006-01-02T15:04:05.000Z"), Readings: rr}
	if rPuffer.anzahl() == 0 {
		if err := k.PostRouterTelemetryAt(rr, s.At); err == nil {
			return
		} else {
			log.Printf("router: keine Verbindung zu KAI (%v) — puffere", err)
			logEvent("warn", "Router-Telemetrie: keine Verbindung zu KAI — Positionen werden gepuffert und nachgeliefert")
		}
		rPuffer.aufnehmen(s)
		return
	}
	rPuffer.aufnehmen(s)
	vorher := rPuffer.anzahl()
	if err := rPuffer.senden(k); err == nil && rPuffer.anzahl() == 0 {
		logEvent("info", fmt.Sprintf("Router-Telemetrie: Verbindung zu KAI wieder da — %d Schnappschüsse nachgeliefert", vorher))
	}
}
