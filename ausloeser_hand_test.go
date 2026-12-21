package main

// Auslöser von Hand am Schiffsterminal (ab 0.1.181, Peter 2026-12-21). Nur Platzhalter-Adressen, nie ein echter Token.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func gaHandLauf(t *testing.T) (*gaLauf, *int32, *string) {
	t.Helper()
	dir := t.TempDir()
	os.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	t.Cleanup(func() { os.Unsetenv("BORDWAECHTER_CONFIG") })
	var aufrufe int32
	var zuletzt string
	alt := gaRufen
	gaRufen = func(_ *http.Client, adresse string) (int, error) {
		atomic.AddInt32(&aufrufe, 1)
		zuletzt = adresse
		return 200, nil
	}
	t.Cleanup(func() { gaRufen = alt })
	l := neuGaLauf()
	liste := []gaAusloeser{gaKN}
	l.uebernehmen(gaAntwort{Stand: "s1", Ausloeser: &liste})
	return l, &aufrufe, &zuletzt
}

func TestGaHandAuftragAusKaiGenauEinmal(t *testing.T) {
	l, aufrufe, adr := gaHandLauf(t)
	auftraege := []gaHandAuftrag{{Ref: "hand-7-1", AusloeserID: 7, Von: "Bode, Peter · Schiffsterminal"}}
	neu := l.neueAuftraege(auftraege)
	if len(neu) != 1 {
		t.Fatalf("Auftrag nicht übernommen: %+v", neu)
	}
	// derselbe Auftrag noch einmal (z. B. Antwort doppelt) → nicht noch einmal ausführen
	if len(l.neueAuftraege(auftraege)) != 0 {
		t.Fatal("Auftrag doppelt ausgeführt")
	}
	l.handLos(neu[0])
	if atomic.LoadInt32(aufrufe) != 1 || *adr != gaKN.Adresse {
		t.Fatalf("Adresse nicht genau einmal unverändert aufgerufen: %d %q", *aufrufe, *adr)
	}
	if len(l.puffer) != 1 {
		t.Fatalf("Ergebnis fehlt im Puffer: %+v", l.puffer)
	}
	e := l.puffer[0]
	if e.Ref != "hand-7-1" || e.Art != "hand" || e.Von != "Bode, Peter · Schiffsterminal" || e.Ergebnis != "ok" || e.Name != gaKN.Name {
		t.Fatalf("Ergebnis falsch: %+v", e)
	}
	// Sperrzeit neu gesetzt (eine GPS-Auslösung gleich danach wäre gesperrt)
	if _, ok := l.pruefer.sperre[7]; !ok {
		t.Fatal("Sperrzeit nicht gesetzt")
	}
}

func TestGaHandOhneSperrzeit(t *testing.T) {
	l, aufrufe, _ := gaHandLauf(t)
	l.pruefer.sperre[7] = time.Now() // eben erst per GPS ausgelöst
	l.handAusfuehren(gaKN, "", "Schiffsterminal (ohne Netz)")
	if atomic.LoadInt32(aufrufe) != 1 {
		t.Fatal("Hand-Auslösung darf nicht an der Sperrzeit scheitern")
	}
}

func TestGaHandUnbekannterAusloeser(t *testing.T) {
	l, aufrufe, _ := gaHandLauf(t)
	l.handLos(gaHandAuftrag{Ref: "hand-99-1", AusloeserID: 99, Von: "x"})
	if atomic.LoadInt32(aufrufe) != 0 {
		t.Fatal("unbekannter Auslöser aufgerufen")
	}
	if len(l.puffer) != 1 || l.puffer[0].Ergebnis != "fehler" || l.puffer[0].Ref != "hand-99-1" {
		t.Fatalf("Fehler nicht an KAI gemeldet: %+v", l.puffer)
	}
}

func TestGaBordSichtOhneAdresse(t *testing.T) {
	l, _, _ := gaHandLauf(t)
	jetzt := time.Now().UTC()
	l.aufnehmen(gaErgebnis{Ref: "7-1", AusloeserID: 7, Name: gaKN.Name, AusgeloestAt: jetzt.Add(-30 * time.Hour).Format(time.RFC3339), Ergebnis: "ok"})
	l.aufnehmen(gaErgebnis{Ref: "7-2", AusloeserID: 7, Name: gaKN.Name, AusgeloestAt: jetzt.Add(-5 * time.Minute).Format(time.RFC3339), Ergebnis: "ok", Art: "hand", Von: "x"})
	sicht := l.bordSicht(jetzt)
	b, _ := json.Marshal(sicht)
	if strings.Contains(string(b), "PLATZHALTER") || strings.Contains(string(b), "abspiel.example") {
		t.Fatalf("Adresse/Token in der Bord-Sicht: %s", b)
	}
	heute := sicht["heute"].([]map[string]any)
	if len(heute) != 1 || heute[0]["art"] != "hand" {
		t.Fatalf("nur die letzten 24 h, neueste zuerst: %+v", heute)
	}
	k := sicht["ausloeser"].([]gaBordKnopf)
	if len(k) != 1 || k[0].Zuletzt == nil || k[0].Zuletzt.Art != "hand" {
		t.Fatalf("zuletzt fehlt: %+v", k)
	}
	// Neustart: der Verlauf ist gespeichert
	l2 := neuGaLauf()
	l2.laden()
	if len(l2.verlauf) != 2 {
		t.Fatalf("Verlauf nicht gespeichert: %d", len(l2.verlauf))
	}
}

func TestGaBordAusloesenHTTP(t *testing.T) {
	l, aufrufe, _ := gaHandLauf(t)
	rec := httptest.NewRecorder()
	l.bordAusloesen(rec, httptest.NewRequest("POST", "/api/bord/ausloeser?id=7", nil))
	if rec.Code != 200 || atomic.LoadInt32(aufrufe) != 1 {
		t.Fatalf("nicht ausgelöst: %d %s", rec.Code, rec.Body.String())
	}
	var a struct {
		OK       bool       `json:"ok"`
		Ergebnis gaErgebnis `json:"ergebnis"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &a)
	if !a.OK || a.Ergebnis.Art != "hand" || a.Ergebnis.Von != "Schiffsterminal (ohne Netz)" {
		t.Fatalf("Antwort: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "PLATZHALTER") {
		t.Fatal("Token in der Antwort")
	}
	rec = httptest.NewRecorder()
	l.bordAusloesen(rec, httptest.NewRequest("POST", "/api/bord/ausloeser?id=99", nil))
	if rec.Code != 404 {
		t.Fatalf("unbekannter Auslöser: %d", rec.Code)
	}
}

func TestGaBordAusloeserNurMitSchluessel(t *testing.T) {
	a := &App{cfg: &Config{Rolle: "bordwaechter"}}
	rec := httptest.NewRecorder()
	a.handleBordAusloeser(rec, httptest.NewRequest("GET", "/api/bord/ausloeser?token=falsch", nil))
	if rec.Code != 403 {
		t.Fatalf("ohne Schlüssel: %d", rec.Code)
	}
}

// melden: kündigt „hand“ an, führt die Aufträge aus KAI aus; älteres KAI (ohne ausloesen) → nichts.
func TestGaMeldenHolAuftraege(t *testing.T) {
	l, aufrufe, _ := gaHandLauf(t)
	var body map[string]any
	mitAuftrag := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		if mitAuftrag {
			_, _ = w.Write([]byte(`{"stand":"s1","angenommen":[],"ausloesen":[{"ref":"hand-7-9","ausloeser_id":7,"von":"KAI"}]}`))
		} else {
			_, _ = w.Write([]byte(`{"stand":"s1","angenommen":[]}`))
		}
	}))
	defer srv.Close()
	k := newKaiClient(srv.URL, "x")
	if _, err := l.melden(k); err != nil {
		t.Fatal(err)
	}
	if kann, _ := body["kann"].([]any); len(kann) != 1 || kann[0] != "hand" {
		t.Fatalf("kann fehlt: %+v", body)
	}
	for i := 0; i < 50 && atomic.LoadInt32(aufrufe) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(aufrufe) != 1 {
		t.Fatal("Auftrag aus KAI nicht ausgeführt")
	}
	mitAuftrag = false
	if _, err := l.melden(k); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if atomic.LoadInt32(aufrufe) != 1 {
		t.Fatal("ohne Auftrag ausgelöst")
	}
}
