package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Punkt Hafen Konstanz (Beispiel aus Peters Auftrag), Radius 420 m, hinaus. Nur Platzhalter-Adressen, nie ein echter Token.
var gaKN = gaAusloeser{ID: 7, Name: "Hafen verlassen Konstanz", Lat: 47.660339, Lng: 9.176689, RadiusM: 420, Ausloesen: "hinaus",
	Adresse: "https://abspiel.example/v1/trigger/abc?token=PLATZHALTER&medium_id=240&dauer_sek=75", SperreMin: 10}

// Punkt in d Metern östlich des Mittelpunkts
func gaPos(a gaAusloeser, dm float64, ts time.Time) Position {
	km := haversineKm(a.Lat, a.Lng, a.Lat, a.Lng+0.01)
	return Position{Lat: a.Lat, Lng: a.Lng + 0.01*(dm/1000)/km, Valid: true, TS: ts}
}

// fahre: Positionen im 5-s-Takt; liefert die Auslösungen
func gaFahre(p *gaPruefer, a gaAusloeser, start time.Time, abstaende ...float64) (los []gaAuslosung, gesperrt int, ende time.Time) {
	t := start
	for _, d := range abstaende {
		t = t.Add(5 * time.Second)
		l, g := p.schritt([]gaAusloeser{a}, gaPos(a, d, t), t)
		los = append(los, l...)
		gesperrt += len(g)
	}
	return los, gesperrt, t
}

func TestGaAusfahrtMitBestaetigung(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	// im Hafen, dann hinaus: erst die zweite Position draußen löst aus
	los, _, _ := gaFahre(p, gaKN, t0, 100, 200, 300, 500)
	if len(los) != 0 {
		t.Fatalf("schon bei der ersten Position draußen ausgelöst")
	}
	los, _, _ = gaFahre(p, gaKN, t0.Add(time.Minute), 600)
	if len(los) != 1 || los[0].Richtung != "hinaus" {
		t.Fatalf("Ausfahrt nicht ausgelöst: %+v", los)
	}
}

func TestGaKeinAuslosenBeimStart(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	// Gerät startet draußen: nie „hinaus“, auch wenn es draußen bleibt
	if los, _, _ := gaFahre(p, gaKN, t0, 900, 950, 1000); len(los) != 0 {
		t.Fatalf("beim Start ausgelöst")
	}
}

func TestGaHystereseUndSpringen(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	// am Rand: 410 m drin, 430 m im Rand (Hysterese 21 m), einzelner Ausreißer 600 m → kein Auslösen
	if los, _, _ := gaFahre(p, gaKN, t0, 410, 430, 435, 600, 410, 430); len(los) != 0 {
		t.Fatalf("GPS-Springen am Rand hat ausgelöst: %+v", los)
	}
	if h := gaHysterese(420); h != 21 {
		t.Fatalf("Hysterese 420 m: %v", h)
	}
	if gaHysterese(100) != 10 || gaHysterese(5000) != 30 {
		t.Fatal("Hysterese nicht zwischen 10 und 30 m")
	}
}

func TestGaHineinNurHinein(t *testing.T) {
	ein := gaKN
	ein.ID, ein.Ausloesen, ein.RadiusM = 8, "hinein", 700
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	los, _, _ := gaFahre(p, ein, t0, 2000, 1500, 800, 600, 500)
	if len(los) != 1 || los[0].Richtung != "hinein" {
		t.Fatalf("Einfahrt: %+v", los)
	}
	// wieder hinaus: „hinein“-Auslöser bleibt still
	if los, _, _ := gaFahre(p, ein, t0.Add(time.Hour), 900, 1000); len(los) != 0 {
		t.Fatalf("hinein-Auslöser beim Hinausfahren ausgelöst")
	}
}

func TestGaSperrzeit(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	los, _, t1 := gaFahre(p, gaKN, t0, 100, 600, 600)
	if len(los) != 1 {
		t.Fatalf("erste Ausfahrt: %d", len(los))
	}
	// 2 Min. später wieder rein und raus → gesperrt
	los, g, t2 := gaFahre(p, gaKN, t1.Add(2*time.Minute), 100, 100, 600, 600)
	if len(los) != 0 || g != 1 {
		t.Fatalf("innerhalb der Sperrzeit: los=%d gesperrt=%d", len(los), g)
	}
	// nach 10 Min. wieder
	los, _, _ = gaFahre(p, gaKN, t2.Add(10*time.Minute), 100, 100, 600, 600)
	if len(los) != 1 {
		t.Fatalf("nach der Sperrzeit: %d", len(los))
	}
}

func TestGaAltePositionUndLuecke(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	gaFahre(p, gaKN, t0, 100, 100)
	// Position älter als 300 s → nichts
	alt := gaPos(gaKN, 900, t0.Add(20*time.Second))
	if l, _ := p.schritt([]gaAusloeser{gaKN}, alt, t0.Add(10*time.Minute)); len(l) != 0 {
		t.Fatal("mit alter Position ausgelöst")
	}
	// ungültig → nichts
	if l, _ := p.schritt([]gaAusloeser{gaKN}, Position{}, t0.Add(30*time.Second)); len(l) != 0 {
		t.Fatal("ohne Position ausgelöst")
	}
	// nach 10 Min. Lücke draußen: Zustand neu, kein Auslösen
	if los, _, _ := gaFahre(p, gaKN, t0.Add(11*time.Minute), 900, 900, 900); len(los) != 0 {
		t.Fatalf("nach Lücke ausgelöst: %+v", los)
	}
	// gleiche Position zweimal = einmal gezählt
	p2 := neuGaPruefer()
	ts := t0
	p2.schritt([]gaAusloeser{gaKN}, gaPos(gaKN, 100, ts), ts)
	ts = ts.Add(5 * time.Second)
	p2.schritt([]gaAusloeser{gaKN}, gaPos(gaKN, 600, ts), ts)
	if l, _ := p2.schritt([]gaAusloeser{gaKN}, gaPos(gaKN, 600, ts), ts.Add(time.Second)); len(l) != 0 {
		t.Fatal("dieselbe Position doppelt gezählt")
	}
}

func TestGaGeaenderterAusloeserBeginntNeu(t *testing.T) {
	p := neuGaPruefer()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	gaFahre(p, gaKN, t0, 100, 100)
	neu := gaKN
	neu.RadiusM = 50 // Schiff ist jetzt „draußen“, aber das ist kein Wechsel
	if los, _, _ := gaFahre(p, neu, t0.Add(time.Minute), 100, 100, 100); len(los) != 0 {
		t.Fatalf("geänderter Auslöser hat ausgelöst")
	}
}

func TestGaMaskiere(t *testing.T) {
	f := map[string]string{
		"https://abspiel.example/v1/trigger/abc?token=PLATZHALTER&medium_id=240&dauer_sek=75": "https://abspiel.example/v1/trigger/abc?token=••••&medium_id=240&dauer_sek=75",
		"https://x.example/a?medium=1&api_key=123&Secret=9":                                   "https://x.example/a?medium=1&api_key=••••&Secret=••••",
		"https://nutzer:kennwort@x.example/a":                                                 "https://nutzer:••••@x.example/a",
		`Get "https://x.example/t?token=abc": dial tcp: timeout`:                              `Get "https://x.example/t?token=••••": dial tcp: timeout`,
	}
	for ein, soll := range f {
		if ist := gaMaskiere(ein); ist != soll {
			t.Errorf("%s → %s, soll %s", ein, ist, soll)
		}
	}
}

func TestGaAufrufGenauDieseAdresse(t *testing.T) {
	var pfad, methode string
	anzahl := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anzahl++
		pfad, methode = r.URL.RequestURI(), r.Method
		w.WriteHeader(204)
	}))
	defer srv.Close()
	a := gaKN
	a.Adresse = srv.URL + "/v1/trigger/abc?token=PLATZHALTER&spielplan_id=42&dauer_sek=90"
	x := gaAuslosung{A: a, Richtung: "hinaus", Pos: gaPos(a, 500, time.Now()), At: time.Now()}
	e := gaAusfuehren(&http.Client{Timeout: 2 * time.Second}, x, time.Now)
	if e.Ergebnis != "ok" || e.Status != 204 || e.Versuche != 1 || anzahl != 1 || methode != "GET" {
		t.Fatalf("Ergebnis %+v, Aufrufe %d, Methode %s", e, anzahl, methode)
	}
	if pfad != "/v1/trigger/abc?token=PLATZHALTER&spielplan_id=42&dauer_sek=90" {
		t.Fatalf("Adresse verändert: %s", pfad)
	}
}

func TestGaWiederholenUndVerwerfen(t *testing.T) {
	alt, altS := gaRufen, gaSchlafen
	defer func() { gaRufen, gaSchlafen = alt, altS }()
	uhr := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	jetzt := func() time.Time { return uhr }
	gaSchlafen = func(d time.Duration) { uhr = uhr.Add(d) }
	x := gaAuslosung{A: gaKN, Richtung: "hinaus", At: uhr}
	// zweimal Netzfehler, dann Antwort
	n := 0
	gaRufen = func(*http.Client, string) (int, error) {
		n++
		if n < 3 {
			return 0, errors.New(`Get "` + gaKN.Adresse + `": dial tcp: i/o timeout`)
		}
		return 500, nil
	}
	e := gaAusfuehren(nil, x, jetzt)
	if e.Ergebnis != "fehler" || e.Status != 500 || e.Versuche != 3 {
		t.Fatalf("Wiederholen: %+v", e)
	}
	// immer Netzfehler → verworfen nach höchstens 60 s, Token nie im Fehlertext
	uhr = time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	x.At = uhr
	gaRufen = func(*http.Client, string) (int, error) {
		return 0, errors.New(`Get "` + gaKN.Adresse + `": dial tcp: i/o timeout`)
	}
	e = gaAusfuehren(nil, x, jetzt)
	if e.Ergebnis != "verworfen" || uhr.Sub(x.At) > gaWiederholenBis || e.Versuche < 10 {
		t.Fatalf("Verwerfen: %+v nach %v", e, uhr.Sub(x.At))
	}
	if strings.Contains(e.Fehler, "PLATZHALTER") || !strings.Contains(e.Fehler, "token=••••") {
		t.Fatalf("Token im Fehlertext: %s", e.Fehler)
	}
}

func TestGaDateienUndAntwort(t *testing.T) {
	dir := t.TempDir()
	os.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	defer os.Unsetenv("BORDWAECHTER_CONFIG")
	l := neuGaLauf()
	liste := []gaAusloeser{gaKN}
	// neue Liste aus KAI → gespeichert
	if !l.uebernehmen(gaAntwort{Stand: "s1", Ausloeser: &liste}) {
		t.Fatal("Liste nicht übernommen")
	}
	l.aufnehmen(gaErgebnis{Ref: "7-1", AusloeserID: 7, Ergebnis: "ok"})
	l.aufnehmen(gaErgebnis{Ref: "7-2", AusloeserID: 7, Ergebnis: "ok"})
	l.pruefer.sperre[7] = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	l.sperreSpeichern()
	// Stand stimmt → nichts ändern; angenommene Ergebnisse fallen aus dem Puffer
	if l.uebernehmen(gaAntwort{Stand: "s1", Angenommen: []string{"7-1"}}) {
		t.Fatal("ohne Liste geändert")
	}
	// Neustart: alles aus den Dateien
	l2 := neuGaLauf()
	l2.laden()
	if l2.stand != "s1" || len(l2.liste) != 1 || l2.liste[0].Adresse != gaKN.Adresse {
		t.Fatalf("Auslöser nicht gespeichert: %+v", l2.liste)
	}
	if len(l2.puffer) != 1 || l2.puffer[0].Ref != "7-2" {
		t.Fatalf("Puffer: %+v", l2.puffer)
	}
	if !l2.pruefer.sperre[7].Equal(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)) {
		t.Fatal("Sperrzeit nicht gemerkt")
	}
	// leere Liste aus KAI (alle gelöscht) → leer
	leer := []gaAusloeser{}
	l2.uebernehmen(gaAntwort{Stand: "s2", Ausloeser: &leer})
	if len(l2.liste) != 0 {
		t.Fatal("leere Liste nicht übernommen")
	}
	// Puffer hat eine Obergrenze
	for i := 0; i < gaPufferMax+20; i++ {
		l2.aufnehmen(gaErgebnis{Ref: "x"})
	}
	if len(l2.puffer) != gaPufferMax {
		t.Fatalf("Puffer ohne Grenze: %d", len(l2.puffer))
	}
}
