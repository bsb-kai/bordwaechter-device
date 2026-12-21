package main

import (
	"testing"
	"time"
)

func TestGateHafenUndSpeed(t *testing.T) {
	// EINE Ruhe für Bild, Kamera-Alarm, Kurs und Totmann (2026-12-03)
	sw := schalter{RuheHafen: true, RuheMinKmh: 5}
	h := []Hafen{{Name: "Friedrichshafen", Lat: 47.65, Lng: 9.48, RadiusM: 300}}
	var g gateState
	im := Position{Valid: true, Lat: 47.65, Lng: 9.48, SpeedKmh: 2}
	r := g.update(sw, h, im, true)
	if r.ruhe != "im Hafen Friedrichshafen" || r.hafen != "Friedrichshafen" {
		t.Fatalf("im Hafen langsam: %+v", r)
	}
	// knapp außerhalb (≈ 310 m) → Hysterese: noch drin
	knapp := Position{Valid: true, Lat: 47.65 + 0.00279, Lng: 9.48, SpeedKmh: 20}
	if r = g.update(sw, h, knapp, true); r.ruhe != "im Hafen Friedrichshafen" {
		t.Fatalf("Hysterese: %+v", r)
	}
	draussen := Position{Valid: true, Lat: 47.66, Lng: 9.48, SpeedKmh: 20}
	if r = g.update(sw, h, draussen, true); r.ruhe != "" {
		t.Fatalf("draußen schnell: %+v", r)
	}
	langsamDraussen := Position{Valid: true, Lat: 47.66, Lng: 9.48, SpeedKmh: 3}
	if r = g.update(sw, h, langsamDraussen, true); r.ruhe != "unter 5 km/h" {
		t.Fatalf("draußen langsam: %+v", r)
	}
	// ohne frische Position: scharf (fail-safe)
	if r = g.update(sw, h, im, false); r.ruhe != "" {
		t.Fatalf("ohne Position: %+v", r)
	}
	// Ruhe im Hafen aus → im Hafen scharf
	var g2 gateState
	if r = g2.update(schalter{}, h, im, true); r.ruhe != "" || r.hafen != "Friedrichshafen" {
		t.Fatalf("ohne Ruhe: %+v", r)
	}
}

func TestSifaRuhtKeineHupe(t *testing.T) {
	cfg := defaultConfig()
	cfg.SIFA.TriggerCombo = "manuell"
	cfg.SIFA.DeadmanSec = 1
	cfg.SIFA.HarborOff = true
	e := NewEngine(cfg, nil, noopGPIO{})
	e.bundle = &Bundle{Haefen: []Hafen{{Name: "Konstanz", Lat: 47.66, Lng: 9.18, RadiusM: 300}}}
	now := time.Now()
	e.pos = Position{Valid: true, Lat: 47.66, Lng: 9.18, TS: now}
	e.lastDeadmanAck = now.Add(-time.Hour)
	e.Tick(now)
	if st := e.Status(); st.Horn || st.Lamp || st.SifaRuht == "" {
		t.Fatalf("im Hafen darf nichts tuten: %+v", st)
	}
}
