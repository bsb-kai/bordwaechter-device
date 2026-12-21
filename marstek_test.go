package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func ip(n int) *int   { return &n }
func bp(b bool) *bool { return &b }

func TestMkUmrechnen(t *testing.T) {
	faelle := []struct {
		m    string
		roh  uint16
		wert float64
		ok   bool
	}{
		{"ladestand", 1000, 100, true}, {"ladestand", 863, 86.3, true}, {"ladestand", 1001, 0, false},
		{"leistung", uint16(0xFFFF - 349), -350, true}, {"leistung", 1200, 1200, true},
		{"spannung", 5312, 53.12, true},
		{"temperatur", 253, 25.3, true}, {"temperatur", uint16(0xFFFF - 49), -5, true},
		{"betriebsart", 1, 1, true}, {"betriebsart", 3, 0, false},
		{"max_ladeleistung", 2500, 2500, true},
		{"notstrom", 0, 1, true}, {"notstrom", 1, 0, true}, {"notstrom", 7, 0, false},
		{"unbekannt", 1, 0, false},
	}
	for _, f := range faelle {
		w, ok := mkUmrechnen(f.m, f.roh)
		if ok != f.ok || (ok && (w-f.wert) > 1e-9 || (ok && (f.wert-w) > 1e-9)) {
			t.Errorf("%s %d: %v %v, erwartet %v %v", f.m, f.roh, w, ok, f.wert, f.ok)
		}
	}
}

func TestMkLiesStummUndEinzelfehler(t *testing.T) {
	// erstes Register antwortet nicht → ganzer Durchgang aus
	w, f := mkLies(func(int) ([]uint16, error) { return nil, errors.New("i/o timeout") }, "")
	if w != nil || f == "" {
		t.Fatalf("stumm: %v %q", w, f)
	}
	// Ausnahme bei einem Register → nur dieses fehlt
	w, f = mkLies(func(reg int) ([]uint16, error) {
		if reg == mkRegTemperatur {
			return nil, modbusAusnahme{fc: 0x83, code: 2}
		}
		return []uint16{1}, nil
	}, "2026-12-08T10:00:00.000Z")
	if len(w) != 7 || f == "" {
		t.Fatalf("einzeln: %d %q", len(w), f)
	}
	for _, x := range w {
		if x.M == "temperatur" || x.At != "2026-12-08T10:00:00.000Z" {
			t.Fatalf("falscher Wert %+v", x)
		}
	}
}

func TestMkPruefen(t *testing.T) {
	gut := []struct {
		art string
		d   mkBefehlDaten
	}{
		{"neustart", mkBefehlDaten{}}, {"beenden", mkBefehlDaten{}},
		{"einstellen", mkBefehlDaten{Betriebsart: ip(1)}}, {"einstellen", mkBefehlDaten{Notstrom: bp(false)}},
		{"erzwingen", mkBefehlDaten{Was: "laden", Watt: 1000, DauerMin: 60, BisProzent: ip(80)}},
		{"erzwingen", mkBefehlDaten{Was: "entladen", Watt: 2500, DauerMin: 240}},
	}
	for _, g := range gut {
		if err := mkPruefen(g.art, g.d); err != nil {
			t.Errorf("%s %+v: %v", g.art, g.d, err)
		}
	}
	schlecht := []struct {
		art string
		d   mkBefehlDaten
	}{
		{"einstellen", mkBefehlDaten{}}, {"einstellen", mkBefehlDaten{Betriebsart: ip(3)}}, {"einstellen", mkBefehlDaten{MaxLadeleistung: ip(2600)}},
		{"erzwingen", mkBefehlDaten{Was: "laden", Watt: 0, DauerMin: 60}}, {"erzwingen", mkBefehlDaten{Was: "x", Watt: 10, DauerMin: 60}},
		{"erzwingen", mkBefehlDaten{Was: "laden", Watt: 10, DauerMin: 241}}, {"erzwingen", mkBefehlDaten{Was: "laden", Watt: 10, DauerMin: 15, BisProzent: ip(5)}},
		{"formatieren", mkBefehlDaten{}},
	}
	for _, s := range schlecht {
		if mkPruefen(s.art, s.d) == nil {
			t.Errorf("%s %+v: Fehler erwartet", s.art, s.d)
		}
	}
}

func TestMkSchritte(t *testing.T) {
	regs := func(s []mkSchritt) [][2]int {
		var o [][2]int
		for _, x := range s {
			o = append(o, [2]int{x.Reg, int(x.Wert)})
		}
		return o
	}
	if g := regs(mkSchritte("erzwingen", mkBefehlDaten{Was: "laden", Watt: 1000, DauerMin: 60, BisProzent: ip(80)})); !reflect.DeepEqual(g, [][2]int{{42000, 21930}, {42011, 80}, {42020, 1000}, {42010, 1}}) {
		t.Errorf("laden: %v", g)
	}
	if g := regs(mkSchritte("erzwingen", mkBefehlDaten{Was: "laden", Watt: 500, DauerMin: 15})); g[1] != [2]int{42011, 100} {
		t.Errorf("laden ohne Ziel: %v", g)
	}
	if g := regs(mkSchritte("erzwingen", mkBefehlDaten{Was: "entladen", Watt: 800, DauerMin: 30})); !reflect.DeepEqual(g, [][2]int{{42000, 21930}, {42011, 12}, {42021, 800}, {42010, 2}}) {
		t.Errorf("entladen: %v", g)
	}
	if g := regs(mkSchritte("einstellen", mkBefehlDaten{Betriebsart: ip(2), MaxEntladeleistung: ip(1500), Notstrom: bp(true)})); !reflect.DeepEqual(g, [][2]int{{43000, 2}, {44003, 1500}, {41200, 0}}) {
		t.Errorf("einstellen: %v", g)
	}
	if g := regs(mkSchritte("neustart", mkBefehlDaten{})); !reflect.DeepEqual(g, [][2]int{{41000, 21930}}) {
		t.Errorf("neustart: %v", g)
	}
	if g := regs(mkStoppSchritte(true)); !reflect.DeepEqual(g, [][2]int{{42010, 0}, {42000, 21947}}) {
		t.Errorf("stopp: %v", g)
	}
	if g := regs(mkStoppSchritte(false)); !reflect.DeepEqual(g, [][2]int{{42000, 21947}}) {
		t.Errorf("stopp ohne Lauf: %v", g)
	}
}

func TestMkAbgelaufen(t *testing.T) {
	j := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if mkAbgelaufen(nil, j) {
		t.Error("nil")
	}
	if mkAbgelaufen(&mkZwang{BisAt: "2026-12-08T10:00:01Z"}, j) || !mkAbgelaufen(&mkZwang{BisAt: "2026-12-08T10:00:00Z"}, j) || !mkAbgelaufen(&mkZwang{BisAt: "kaputt"}, j) {
		t.Error("Grenze/kaputt")
	}
}

func TestMkAufnehmen(t *testing.T) {
	j := time.Now()
	w, ok := mkAufnehmen(nil, []mkWert{{M: "ladestand", Wert: 50}}, true, j.Add(-time.Minute), j, 5*time.Minute, 10)
	if ok || len(w) != 0 {
		t.Fatal("offline innerhalb des Intervalls darf nichts aufnehmen")
	}
	w, _ = mkAufnehmen(make([]mkWert, 9), []mkWert{{}, {}}, false, time.Time{}, j, 5*time.Minute, 10)
	if len(w) != 10 {
		t.Fatalf("Obergrenze: %d", len(w))
	}
}

// Ablauf am Gerät: Erzwingen schreibt Register + Datei; nach Ablauf schaltet das Gerät selbst zurück, auch nach einem
// Neustart (Datei wieder geladen) und ohne KAI. Einstellen meldet den gelesenen Ist-Wert zurück.
func TestMkErzwingenUndAblauf(t *testing.T) {
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	regs := map[int]uint16{}
	var geschrieben [][2]int
	altS, altL := mkSchreibe, mkLeseReg1
	defer func() { mkSchreibe, mkLeseReg1 = altS, altL }()
	mkSchreibe = func(host string, port, unit, reg int, wert uint16) error {
		if host != "192.168.102.200" || port != 502 || unit != 1 {
			t.Fatalf("Adresse %s:%d/%d", host, port, unit)
		}
		geschrieben = append(geschrieben, [2]int{reg, int(wert)})
		regs[reg] = wert
		return nil
	}
	mkLeseReg1 = func(_ string, _, _, reg int) ([]uint16, error) { return []uint16{regs[reg]}, nil }
	cfg := &mkConfig{Aktiv: true, Host: "192.168.102.200", Port: 502, Unit: 1}
	z := &mkZustand{}
	daten, _ := json.Marshal(mkBefehlDaten{Was: "laden", Watt: 1000, DauerMin: 30})
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	e := z.erledige(mkBefehl{ID: 7, Art: "erzwingen", Daten: daten}, cfg, start)
	if !e.Ok || z.zwang == nil || z.zwang.BisAt != "2026-12-08T10:30:00Z" || regs[42010] != 1 || regs[42000] != 21930 {
		t.Fatalf("erzwingen: %+v %+v %v", e, z.zwang, regs)
	}
	// „Neustart“ des Geräts: Zustand von der Platte
	z2 := &mkZustand{}
	z2.laden()
	if z2.zwang == nil || z2.zwang.BefehlID != 7 {
		t.Fatalf("zwang.json nicht geladen: %+v", z2.zwang)
	}
	z2.ablaufPruefen(start.Add(29 * time.Minute))
	if z2.zwang == nil {
		t.Fatal("zu früh beendet")
	}
	geschrieben = nil
	z2.ablaufPruefen(start.Add(30 * time.Minute))
	if z2.zwang != nil || !reflect.DeepEqual(geschrieben, [][2]int{{42010, 0}, {42000, 21947}}) {
		t.Fatalf("Ablauf: %+v %v", z2.zwang, geschrieben)
	}
	z3 := &mkZustand{}
	z3.laden()
	if z3.zwang != nil {
		t.Fatal("zwang.json nach Ablauf nicht gelöscht")
	}
	// Einstellen: Ist-Wert zurück; weicht er ab → Fehler mit Werten
	d2, _ := json.Marshal(mkBefehlDaten{Betriebsart: ip(1)})
	e = z3.erledige(mkBefehl{ID: 8, Art: "einstellen", Daten: d2}, cfg, start)
	if !e.Ok || e.Antwort["text"] != "übernommen" {
		t.Fatalf("einstellen: %+v", e)
	}
	mkLeseReg1 = func(_ string, _, _, reg int) ([]uint16, error) { return []uint16{0}, nil }
	e = z3.erledige(mkBefehl{ID: 9, Art: "einstellen", Daten: d2}, cfg, start)
	if e.Ok || e.Fehler == "" {
		t.Fatalf("Abweichung nicht gemeldet: %+v", e)
	}
	// ungültig → abgelehnt, nichts geschrieben
	geschrieben = nil
	d3, _ := json.Marshal(mkBefehlDaten{Was: "laden", Watt: 9999, DauerMin: 30})
	if e = z3.erledige(mkBefehl{ID: 10, Art: "erzwingen", Daten: d3}, cfg, start); e.Ok || len(geschrieben) != 0 {
		t.Fatalf("ungültig: %+v %v", e, geschrieben)
	}
	// Neustart: keine Bestätigung zählt als ausgeführt
	mkSchreibe = func(_ string, _, _, _ int, _ uint16) error { return keineBestaetigung{errors.New("EOF")} }
	if e = z3.erledige(mkBefehl{ID: 11, Art: "neustart"}, cfg, start); !e.Ok {
		t.Fatalf("neustart: %+v", e)
	}
}

func TestMkErzwingenFehlerSchaltetZurueck(t *testing.T) {
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	var geschrieben [][2]int
	altS := mkSchreibe
	defer func() { mkSchreibe = altS }()
	mkSchreibe = func(_ string, _, _, reg int, wert uint16) error {
		geschrieben = append(geschrieben, [2]int{reg, int(wert)})
		if reg == mkRegLadenW {
			return modbusAusnahme{fc: 0x86, code: 2}
		}
		return nil
	}
	z := &mkZustand{}
	daten, _ := json.Marshal(mkBefehlDaten{Was: "laden", Watt: 1000, DauerMin: 30})
	e := z.erledige(mkBefehl{ID: 1, Art: "erzwingen", Daten: daten}, &mkConfig{Host: "192.168.102.200"}, time.Now())
	if e.Ok || z.zwang != nil {
		t.Fatalf("%+v", e)
	}
	n := len(geschrieben)
	if n < 2 || geschrieben[n-2] != [2]int{42010, 0} || geschrieben[n-1] != [2]int{42000, 21947} {
		t.Fatalf("nicht zurückgeschaltet: %v", geschrieben)
	}
}
