package main

import (
	"testing"
	"time"
)

// Router bei GPS ohne Fix automatisch neu starten (gpsneustart.go, 2026-12-03: „er sollte es automatisch machen“).

func TestAutoNeustartVorgaben(t *testing.T) {
	c := defaultConfig()
	e := autoNeustartVon(c)
	if !e.An || e.NachMin != 10 || e.AbstandMin != 120 {
		t.Fatalf("Vorgabe an/10/120 erwartet, bekam %+v", e)
	}
	aus := false
	c.GPS.AutoNeustart, c.GPS.AutoNeustartMin, c.GPS.AutoNeustartAbstandMin = &aus, 20, 240
	if e := autoNeustartVon(c); e.An || e.NachMin != 20 || e.AbstandMin != 240 {
		t.Fatalf("Einstellung aus KAI gilt nicht: %+v", e)
	}
}

func TestAutoNeustartFaellig(t *testing.T) {
	e := autoNeustartEinst{An: true, NachMin: 10, AbstandMin: 120}
	jetzt := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	lang := 5 * time.Hour
	fall := []struct {
		name    string
		e       autoNeustartEinst
		fixOk   bool
		alter   time.Duration
		upOk    bool
		up      time.Duration
		letzter time.Time
		soll    bool
	}{
		{"Fix seit 3 Tagen, Router läuft lange, nie versucht", e, true, 72 * time.Hour, true, lang, time.Time{}, true},
		{"Fix seit 11 Min.", e, true, 11 * time.Minute, true, lang, time.Time{}, true},
		{"Fix seit 6 Min. (nur ohne Position, noch kein Neustart)", e, true, 6 * time.Minute, true, lang, time.Time{}, false},
		{"Fix aktuell", e, true, 20 * time.Second, true, lang, time.Time{}, false},
		{"Fix-Zeit nicht lesbar", e, false, 0, true, lang, time.Time{}, false},
		{"abgeschaltet", autoNeustartEinst{An: false, NachMin: 10, AbstandMin: 120}, true, 72 * time.Hour, true, lang, time.Time{}, false},
		// zweiter Bordwächter am selben Router bzw. gerade von Hand neu gestartet
		{"Router läuft erst 3 Min.", e, true, 72 * time.Hour, true, 3 * time.Minute, time.Time{}, false},
		{"Laufzeit nicht lesbar", e, true, 72 * time.Hour, false, 0, time.Time{}, false},
		{"eigener Versuch vor 30 Min.", e, true, 72 * time.Hour, true, lang, jetzt.Add(-30 * time.Minute), false},
		{"eigener Versuch vor 3 Std.", e, true, 72 * time.Hour, true, lang, jetzt.Add(-3 * time.Hour), true},
	}
	for _, f := range fall {
		got, grund := autoNeustartFaellig(f.e, f.fixOk, f.alter, f.upOk, f.up, f.letzter, jetzt)
		if got != f.soll {
			t.Errorf("%s: erwartet %v, bekam %v (%s)", f.name, f.soll, got, grund)
		}
	}
}

// Ganzer Durchgang gegen einen Prüf-Router: schreibt Register 206 genau einmal, merkt sich den Versuch, wiederholt nicht.
func TestGpsNeustartPruefenSchreibtEinmal(t *testing.T) {
	mitPruefOrdner(t)
	h, p, got := pruefRouter(t, "06")
	fixAlt, upAlt := gpsFixLesen, routerUptimeLesen
	t.Cleanup(func() { gpsFixLesen, routerUptimeLesen = fixAlt, upAlt })
	gpsFixLesen = func(string, int, int, time.Duration) (time.Duration, string, bool) {
		return 48 * time.Hour, "2026-12-01 18:00:00", true
	}
	up := 6 * time.Hour
	routerUptimeLesen = func(string, int, int, time.Duration) (time.Duration, bool) { return up, true }
	e := autoNeustartEinst{An: true, NachMin: 10, AbstandMin: 120}
	jetzt := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	st := gpsNeustartPruefen(e, h, p, 1, jetzt)
	if st == nil || !st.OK || len(*got) != 1 {
		t.Fatalf("erwartet ein Neustart, bekam %+v und %d Aufträge", st, len(*got))
	}
	a := (*got)[0]
	if a[7] != 0x06 || a[8] != 0x00 || a[9] != 0xCE || a[11] != 0x01 {
		t.Fatalf("falscher Auftrag % x", a)
	}
	if s := ladeGpsNeustart(); !s.At.Equal(jetzt) || s.FixSeit != "2026-12-01 18:00:00" {
		t.Fatalf("Versuch nicht gemerkt: %+v", s)
	}
	// eine Minute später: Router meldet noch die alte Laufzeit (startet erst nach ~30 s neu) — trotzdem kein zweiter Auftrag
	if st := gpsNeustartPruefen(e, h, p, 1, jetzt.Add(time.Minute)); st != nil || len(*got) != 1 {
		t.Fatalf("darf nicht wiederholen: %+v, %d Aufträge", st, len(*got))
	}
	// nach dem Neustart läuft der Router kurz, Fix noch nicht da: warten
	up = 20 * time.Minute
	if st := gpsNeustartPruefen(e, h, p, 1, jetzt.Add(3*time.Hour)); st != nil || len(*got) != 1 {
		t.Fatalf("frisch gestarteter Router darf nicht gleich wieder neu starten: %+v", st)
	}
	// Fix bleibt aus, Router läuft wieder lange, Abstand vorbei: nächster Versuch
	up = 3 * time.Hour
	if st := gpsNeustartPruefen(e, h, p, 1, jetzt.Add(3*time.Hour)); st == nil || len(*got) != 2 {
		t.Fatalf("nach dem Abstand muss er es wieder versuchen: %+v, %d Aufträge", st, len(*got))
	}
}

func TestGpsNeustartOhneAdresseNichts(t *testing.T) {
	mitPruefOrdner(t)
	if st := gpsNeustartPruefen(autoNeustartEinst{An: true, NachMin: 10, AbstandMin: 120}, "", 502, 1, time.Now()); st != nil {
		t.Fatalf("ohne Router-Adresse darf nichts passieren: %+v", st)
	}
}
