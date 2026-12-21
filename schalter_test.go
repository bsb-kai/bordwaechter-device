package main

import (
	"testing"
	"time"
)

// Papier „Bordwächter: Kamera, SIFA und Seekarte“ (2026-12-03): Erkennung, Anzeige und SIFA getrennt, EINE Ruhe.

func an() *bool              { b := true; return &b }
func aus() *bool             { b := false; return &b }
func kmh(v float64) *float64 { return &v }

func engineMit(t *testing.T, setze func(c *Config)) *Engine {
	t.Helper()
	cfg := defaultConfig()
	cfg.GPIO.Backend = "none"
	cfg.SIFA.ReAlarmSec = 15
	setze(cfg)
	return NewEngine(cfg, nil, noopGPIO{})
}

func TestAnzeigeOhneSifa(t *testing.T) {
	e := engineMit(t, func(c *Config) { c.SIFA.An = aus(); c.Detect.Seekarte = an() })
	now := time.Now()
	e.Erkennungen([]string{"obj-1"}, now)
	e.Tick(now.Add(time.Second))
	if s := e.Status(); !s.CameraHazard || s.Horn || s.Lamp {
		t.Fatalf("Anzeige an, SIFA aus: Bild ja, Hupe nein — %+v", s)
	}
}

func TestKameraAlarmOhneAnzeige(t *testing.T) {
	e := engineMit(t, func(c *Config) { c.SIFA.An = an(); c.SIFA.KameraAlarm = an(); c.Detect.Seekarte = aus() })
	now := time.Now()
	e.Erkennungen([]string{"obj-1"}, now)
	e.Tick(now.Add(time.Second))
	if s := e.Status(); s.CameraHazard || !s.Horn || !s.Lamp || !s.KameraErkannt {
		t.Fatalf("Kamera-Alarm an, Anzeige aus: Hupe ja, Bild nein — %+v", s)
	}
}

func TestRuheImHafenFuerAlles(t *testing.T) {
	e := engineMit(t, func(c *Config) {
		c.SIFA.An = an()
		c.SIFA.KameraAlarm = an()
		c.SIFA.KursAlarm = an()
		c.Detect.Seekarte = an()
		c.SIFA.DeadmanOn = true
		c.SIFA.DeadmanSec = 1
		c.SIFA.RuheHafen = an()
		c.SIFA.RuheMinKmh = kmh(1)
	})
	now := time.Now()
	e.bundle = &Bundle{Haefen: []Hafen{{Name: "Friedrichshafen", Lat: 47.65, Lng: 9.48, RadiusM: 300}}}
	e.pos = Position{Valid: true, Lat: 47.65, Lng: 9.48, SpeedKmh: 8, TS: now}
	e.lastDeadmanAck = now.Add(-time.Hour)
	e.Erkennungen([]string{"obj-1"}, now)
	e.Tick(now.Add(time.Second))
	s := e.Status()
	if s.CameraHazard || s.Horn || s.Lamp || s.Ruhe != "im Hafen Friedrichshafen" {
		t.Fatalf("Ruhe im Hafen: kein Bild, keine Hupe, kein Totmann — %+v", s)
	}
	if !s.KameraErkannt {
		t.Fatal("die Erkennung selbst läuft in der Ruhe weiter (geht an KAI)")
	}
}

func TestGleichesObjektWiederholtNeuesSofort(t *testing.T) {
	e := engineMit(t, func(c *Config) { c.SIFA.An = an(); c.SIFA.KameraAlarm = an(); c.Camera.HoldSec = 60 })
	t0 := time.Now()
	e.Erkennungen([]string{"boot-1"}, t0)
	e.Tick(t0)
	if !e.Status().Horn {
		t.Fatal("erstes Objekt: Alarm")
	}
	e.Ack()
	e.Erkennungen([]string{"boot-1"}, t0.Add(5*time.Second))
	e.Tick(t0.Add(5 * time.Second))
	if e.Status().Horn {
		t.Fatal("dasselbe Objekt nach dem Quittieren: erst nach der Wiederholungszeit wieder")
	}
	e.Erkennungen([]string{"boot-1"}, t0.Add(20*time.Second))
	e.Tick(t0.Add(20 * time.Second))
	if !e.Status().Horn {
		t.Fatal("dasselbe Objekt noch im Bild: nach 15 s wieder Alarm")
	}
	e.Ack()
	e.Erkennungen([]string{"boot-1", "person-7"}, t0.Add(22*time.Second))
	e.Tick(t0.Add(22 * time.Second))
	if !e.Status().Horn {
		t.Fatal("neues Objekt: sofort Alarm, auch kurz nach dem Quittieren")
	}
	// alles weg (Haltezeit vorbei): Ruhe
	e.Ack()
	e.Erkennungen(nil, t0.Add(200*time.Second))
	e.Tick(t0.Add(200 * time.Second))
	if s := e.Status(); s.Horn || s.KameraErkannt {
		t.Fatalf("Objekt aus dem Bild: Ruhe — %+v", s)
	}
}

func TestRueckfallAlteAuswahl(t *testing.T) {
	for _, f := range []struct {
		tc                        string
		an, kamera, kurs, totmann bool
	}{
		{"either", true, true, true, false}, {"both", true, true, true, false}, {"gps", true, false, true, false},
		{"camera", true, true, false, false}, {"manuell", true, false, false, true}, {"aus", false, false, false, false},
	} {
		cfg := defaultConfig()
		cfg.SIFA.TriggerCombo = f.tc
		sw := schalterVon(cfg)
		if !sw.Alt || sw.SifaAn != f.an || sw.KameraAlarm != f.kamera || sw.KursAlarm != f.kurs || sw.Totmann != f.totmann {
			t.Fatalf("%s: %+v", f.tc, sw)
		}
	}
	// neue Schalter gesetzt → alte Auswahl zählt nicht mehr
	cfg := defaultConfig()
	cfg.SIFA.TriggerCombo = "aus"
	cfg.SIFA.An = an()
	cfg.SIFA.KursAlarm = an()
	if sw := schalterVon(cfg); sw.Alt || !sw.SifaAn || !sw.KursAlarm {
		t.Fatalf("neue Schalter vor alter Auswahl: %+v", sw)
	}
}

func TestDunkelAmBodensee(t *testing.T) {
	ort := func(s string) time.Time { z, _ := time.Parse(time.RFC3339, s); return z }
	for _, f := range []struct {
		zeit   string
		dunkel bool
	}{
		{"2026-12-03T11:00:00Z", false}, // Mittag
		{"2026-12-03T17:00:00Z", true},  // 18 Uhr Ortszeit
		{"2026-12-03T05:30:00Z", true},  // 06:30 Ortszeit, vor Sonnenaufgang
		{"2026-11-29T18:01:00Z", true},  // 19:01 Uhr Ortszeit (Begegnung ohne Meldung)
	} {
		if d := istDunkel(ort(f.zeit), 47.65, 9.48); d != f.dunkel {
			t.Fatalf("%s: dunkel=%v, erwartet %v", f.zeit, d, f.dunkel)
		}
	}
}

func TestErkennungAusgefallen(t *testing.T) {
	e := engineMit(t, func(c *Config) {})
	t0 := time.Now()
	e.ErkennungStand(true, true, t0)
	e.Tick(t0.Add(30 * time.Second))
	if e.Status().ErkennungAusgefallen {
		t.Fatal("eben noch geantwortet")
	}
	e.ErkennungStand(true, false, t0.Add(3*time.Minute))
	e.Tick(t0.Add(3 * time.Minute))
	if !e.Status().ErkennungAusgefallen {
		t.Fatal("seit 3 Minuten keine Antwort: ausgefallen")
	}
	e.ErkennungStand(false, false, t0.Add(4*time.Minute))
	e.Tick(t0.Add(4 * time.Minute))
	if e.Status().ErkennungAusgefallen {
		t.Fatal("Erkennung aus: kein Hinweis")
	}
}

func TestAktiveObjekte(t *testing.T) {
	ende := 1.0
	ev := []frigateEvent{
		{ID: "a", Label: "boat", TopScore: 0.8, Zones: []string{"wasser"}},
		{ID: "b", Label: "person", TopScore: 0.5},
		{ID: "c", Label: "boat", TopScore: 0.9, EndTime: &ende},
		{ID: "d", Label: "person", TopScore: 0.7},
		{ID: "e", Label: "car", TopScore: 0.9},
	}
	if got := aktiveObjekte(ev, "person,boat", 0.6, false); len(got) != 2 || got[0] != "a" || got[1] != "d" {
		t.Fatalf("aktiv: %v", got)
	}
	if got := aktiveObjekte(ev, "person,boat", 0.6, true); len(got) != 1 || got[0] != "a" {
		t.Fatalf("nur Wasser: %v", got)
	}
	if got := aktiveObjekte(ev, "aus", 0.6, false); len(got) != 0 {
		t.Fatalf("aus: %v", got)
	}
}

// Im Hafenkreis kein Bild an KAI (03.12.: „im Hafenkreis die Bilder nicht schicken“)
func TestBildNurAusserhalbDesHafens(t *testing.T) {
	fall := []struct {
		name          string
		posOk         bool
		alter         int
		hafen         string
		haefenBekannt bool
		soll          bool
	}{
		{"draußen auf dem See", true, 3, "", true, true},
		{"im Hafenkreis Romanshorn", true, 3, "Hafen Romanshorn", true, false},
		{"ohne Position", false, 0, "", true, false},
		{"Position veraltet", true, 600, "", true, false},
		{"keine Hafenkreise bekannt", true, 3, "", false, false},
	}
	for _, f := range fall {
		if got := bildErlaubt(f.posOk, f.alter, f.hafen, f.haefenBekannt); got != f.soll {
			t.Errorf("%s: erwartet %v, bekam %v", f.name, f.soll, got)
		}
	}
}
