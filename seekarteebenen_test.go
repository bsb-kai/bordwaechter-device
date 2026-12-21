package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// Planquadrate aus der Datei, die KAI ausliefert (server/src/planquadrate-bodensee.json) — gleiche Regel wie in KAI.
func ladePQ(t *testing.T) []PQFeld {
	data, err := os.ReadFile("../../server/src/planquadrate-bodensee.json")
	if err != nil {
		t.Skip("planquadrate-bodensee.json nicht gefunden")
	}
	raw, _ := json.Marshal(map[string]any{"planquadrate": json.RawMessage(data)})
	f := pqFelder(raw)
	if len(f) != 206 {
		t.Fatalf("206 Felder erwartet, %d", len(f))
	}
	return f
}

func TestPlanquadratFuer(t *testing.T) {
	f := ladePQ(t)
	if nr := planquadratFuer(f, 47.627, 9.381); nr != "2876" {
		t.Fatalf("Feld 2876 erwartet, %q", nr)
	}
	if nr := planquadratFuer(f, 48.5, 9.381); nr != "" {
		t.Fatalf("außerhalb: leer erwartet, %q", nr)
	}
	for _, x := range f {
		if len(x.Nr) != 4 {
			t.Fatalf("Nummer nicht vierstellig: %q", x.Nr)
		}
	}
}

func TestPunktImPolygon(t *testing.T) {
	q := [][2]float64{{0, 0}, {0, 1}, {1, 1}, {1, 0}}
	if !punktImPolygon(q, .5, .5) || punktImPolygon(q, 1.5, .5) || punktImPolygon(q, .5, -0.1) {
		t.Fatal("Quadrat falsch geprüft")
	}
}

func TestNetzZusammenfuehren(t *testing.T) {
	alt := &NetworkData{Segments: []NetSegment{{From: "A", To: "B"}}, Seekarte: json.RawMessage(`{"x":1}`)}
	n := netzZusammenfuehren(alt, &NetworkData{Seekarte: json.RawMessage(`{"x":2}`)})
	if len(n.Segments) != 1 || string(n.Seekarte) != `{"x":2}` {
		t.Fatalf("Segmente bleiben, Ebenen neu: %+v", n)
	}
	n = netzZusammenfuehren(alt, &NetworkData{Segments: []NetSegment{{From: "C"}}})
	if string(n.Seekarte) != `{"x":1}` || n.Segments[0].From != "C" {
		t.Fatalf("Ebenen bleiben, Segmente neu: %+v", n)
	}
}

func TestFlotteDurchreichen(t *testing.T) {
	aufrufe := 0
	kai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aufrufe++
		if r.URL.Path != "/api/edge/flotte" || r.Header.Get("X-Edge-Token") != "tok" {
			http.Error(w, "nein", 401)
			return
		}
		_, _ = w.Write([]byte(`{"schiffe":[{"ship_id":2,"name":"MS-BEISPIEL-7","lat":47.6,"lng":9.4,"kurs":90,"kmh":20,"zeit":"2026-12-11T07:00:00Z"}],"stand":"2026-12-11T07:00:10Z"}`))
	}))
	defer kai.Close()
	a := &App{cfg: &Config{EdgeToken: "tok"}, kai: newKaiClient(kai.URL, "tok")}
	flotteCache.at, flotteCache.schiffe, flotteCache.fehler = flotteCache.at.AddDate(-1, 0, 0), nil, ""
	m := a.flotteHolen()
	if m["ok"] != true || aufrufe != 1 {
		t.Fatalf("erster Abruf: %+v (%d)", m, aufrufe)
	}
	_ = a.flotteHolen() // innerhalb von 20 s: kein zweiter Abruf bei KAI
	if aufrufe != 1 {
		t.Fatalf("Takt 20 s nicht eingehalten: %d Abrufe", aufrufe)
	}
	kai.Close() // ohne Netz: letzter Stand mit „alt“
	flotteCache.at = flotteCache.at.AddDate(0, 0, -1)
	m = a.flotteHolen()
	if m["ok"] != false || m["alt"] != true || m["schiffe"] == nil {
		t.Fatalf("ohne Netz: letzter Stand mit alt erwartet: %+v", m)
	}
}
