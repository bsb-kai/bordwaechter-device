package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Echte Zähler der MF-BEISPIEL (Prod 08.12.2026): Land FN, Gastro, Land RO — Land RO antwortet ohne Landanschluss nicht.
func bwTestConfig() *smConfig {
	return &smConfig{Enabled: true, Host: "192.168.102.10", Meters: []smMeter{
		{Name: "Land FN", Slave: 1, Registers: []smRegister{
			{EntityID: "sensor.mf_friedrichshafen_land_fn_wirkenergie", Measure: "wirkenergie", Unit: "kWh"},
			{EntityID: "sensor.mf_friedrichshafen_land_fn_wirkleistung", Measure: "wirkleistung", Unit: "kW"},
		}},
		{Name: "Gastro", Slave: 2, Registers: []smRegister{
			{EntityID: "sensor.mf_friedrichshafen_gastro_wirkleistung", Measure: "wirkleistung", Unit: "kW"},
		}},
		{Name: "Land RO", Slave: 3, Registers: []smRegister{
			{EntityID: "sensor.mf_friedrichshafen_land_ro_wirkleistung", Measure: "wirkleistung", Unit: "kW"},
		}},
	}}
}

func TestBordwerteSmartmeterLetzterWertMitZaehler(t *testing.T) {
	bwSmMu.Lock()
	bwSmWerte = map[string]bwSmWert{}
	bwSmMu.Unlock()
	jetzt := time.Date(2026, 12, 8, 5, 43, 0, 0, time.UTC)
	smLetzteMerken(bwTestConfig(), []smReading{
		{EntityID: "sensor.mf_friedrichshafen_gastro_wirkleistung", Unit: "kW", Value: 0.106},
		{EntityID: "sensor.mf_friedrichshafen_land_fn_wirkleistung", Unit: "kW", Value: 11.759},
		{EntityID: "sensor.mf_friedrichshafen_land_fn_wirkenergie", Unit: "kWh", Value: 53201.72},
		{EntityID: "sensor.unbekannt", Unit: "kW", Value: 1},
	}, jetzt)
	sm := bwSmartmeter()
	if len(sm) != 3 {
		t.Fatalf("erwartet 3 Werte (unbekannte Messstelle weg), war %d: %+v", len(sm), sm)
	}
	// Reihenfolge wie in der Einrichtung
	if sm[0].Zaehler != "Land FN" || sm[0].Messgroesse != "wirkenergie" || sm[2].Zaehler != "Gastro" {
		t.Fatalf("Reihenfolge/Zuordnung falsch: %+v", sm)
	}
	if sm[1].Wert != 11.759 || sm[1].At != "2026-12-08T05:43:00Z" {
		t.Fatalf("Wert/Zeit falsch: %+v", sm[1])
	}
	// ein späterer Durchgang ohne Land FN behält dessen letzten Stand
	smLetzteMerken(bwTestConfig(), []smReading{{EntityID: "sensor.mf_friedrichshafen_gastro_wirkleistung", Value: 0.2}}, jetzt.Add(time.Minute))
	if len(bwSmartmeter()) != 3 {
		t.Fatal("letzter Stand eines stummen Zählers darf nicht verschwinden")
	}
	smLetzteMerken(nil, []smReading{{EntityID: "x"}}, jetzt) // ohne Einrichtung: nichts
}

func TestBordwerteTemperaturNurMitKennzeichenAusKai(t *testing.T) {
	max := 26.0
	s := &Sensorik{defs: map[int]*sensorDef{
		7: {ID: 7, Name: "Raum Salon", Ort: "Hauptdeck", FristMin: 15, Werte: []sensorWertDef{
			{Schluessel: "temperatur", Name: "Temperatur", Einheit: "°C", Max: &max, Temperatur: true},
			{Schluessel: "feuchte", Name: "Feuchte", Einheit: "%"},
		}},
		3: {ID: 3, Name: "Kühlung", Werte: []sensorWertDef{{Schluessel: "temperatur", Temperatur: true}}},
	}, status: map[int]*sensorStatus{}}
	at := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	s.mu.Lock()
	s.merke("7|temperatur", 21.5, at)
	s.merke("7|feuchte", 40.0, at)
	s.merke("3|temperatur", math.NaN(), at)
	s.mu.Unlock()
	tt := s.temperaturen()
	if len(tt) != 2 {
		t.Fatalf("nur gekennzeichnete Temperaturen, war %+v", tt)
	}
	if tt[0].SensorID != 3 || tt[0].Wert != nil {
		t.Fatalf("nach ID sortiert; „nan“ ist kein Wert: %+v", tt[0])
	}
	if tt[1].Ort != "Hauptdeck" || tt[1].Wert == nil || *tt[1].Wert != 21.5 || tt[1].At != "2026-12-08T06:00:00Z" || tt[1].Max == nil || tt[1].FristMin != 15 {
		t.Fatalf("Temperatur falsch: %+v", tt[1])
	}
}

func TestBordwerteBatterieNurWennEingerichtet(t *testing.T) {
	z := &mkZustand{}
	if z.bordBild() != nil {
		t.Fatal("ohne Einrichtung und Werte keine Batterie")
	}
	z.mu.Lock()
	z.eingerichtet = true
	z.zuletztMerken([]mkWert{{M: "ladestand", Wert: 100}, {M: "leistung", Wert: -250}}, time.Date(2026, 12, 7, 18, 53, 0, 0, time.UTC))
	z.mu.Unlock()
	b := z.bordBild()
	if b == nil || !b.Eingerichtet || b.Werte["ladestand"].Wert != 100 || b.Werte["leistung"].At != "2026-12-07T18:53:00Z" {
		t.Fatalf("Batterie falsch: %+v", b)
	}
}

func TestBordwerteBrauchtSchluessel(t *testing.T) {
	dir := t.TempDir()
	os.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	defer os.Unsetenv("BORDWAECHTER_CONFIG")
	bordTok, bordTokGeladen = "", false
	a := &App{cfg: defaultConfig()}
	rec := httptest.NewRecorder()
	a.handleBordWerte(rec, httptest.NewRequest("GET", "/api/bord/werte?token=x", nil))
	if rec.Code != 403 {
		t.Fatalf("ohne Schlüssel aus KAI muss gesperrt sein, war %d", rec.Code)
	}
	setBordToken("abc123")
	rec = httptest.NewRecorder()
	a.handleBordWerte(rec, httptest.NewRequest("GET", "/api/bord/werte?token=abc123", nil))
	if rec.Code != 200 {
		t.Fatalf("mit Schlüssel erwartet 200, war %d", rec.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["quelle"] != "bordwaechter" || out["version"] != version {
		t.Fatalf("Kopf falsch: %v", out)
	}
	if _, ok := out["smartmeter"].([]any); !ok {
		t.Fatalf("smartmeter muss eine Liste sein (auch leer): %v", out["smartmeter"])
	}
	if _, ok := out["temperaturen"].([]any); !ok {
		t.Fatalf("temperaturen muss eine Liste sein (auch leer): %v", out["temperaturen"])
	}
}
