package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Gleiche Regel wie im KAI-Kiosk (edge/kai-kiosk/kaiadresse_test.go): Ping ok/fehlt, Rückfall bei 401, kein Endlosversuch.
func TestAdresseRegel(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	st := &kaiAdresseStand{}
	alt, neu := "https://kai.beispiel.de/test", "https://kai-test.beispiel.de"
	if !adresseSollVersuchen(st, alt, neu, "s1", t0) || adresseSollVersuchen(st, neu+"/", neu, "s1", t0) {
		t.Fatal("Vorgabe-Erkennung falsch")
	}
	if adresseSollVersuchen(st, alt, "http://kai-test.beispiel.de", "s1", t0) {
		t.Fatal("http außer localhost nicht erlaubt")
	}
	adressePingFehler(st, neu, t0)
	if adresseSollVersuchen(st, alt, neu, "s1", t0.Add(time.Minute)) || !adresseSollVersuchen(st, alt, neu, "s1", t0.Add(10*time.Minute)) {
		t.Fatal("Ping-Pause falsch")
	}
	adresseUmgestellt(st, alt, neu, "s1", t0)
	if adresseNachHerzschlag(st, 403, "", t0.Add(time.Minute)) {
		t.Fatal("zu früh zurück")
	}
	if !adresseNachHerzschlag(st, 401, "", t0.Add(11*time.Minute)) {
		t.Fatal("Rückfall erwartet")
	}
	if adresseZurueck(st, t0) != alt || st.Zurueckgefallen == nil {
		t.Fatal("Rückfall falsch")
	}
	if adresseSollVersuchen(st, alt, neu, "s1", t0.Add(time.Hour)) {
		t.Fatal("kein Endlosversuch mit gleichem Stempel")
	}
	if !adresseSollVersuchen(st, alt, neu, "s2", t0.Add(time.Hour)) {
		t.Fatal("neuer Stempel aus KAI → neuer Versuch")
	}
}

// Ablauf: Herzschlag-Antwort trägt die neue Adresse → Ping → umgestellt (neuer KaiClient), 401 über 10 Min. → zurück.
func TestAdresseAblaufBordgeraet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(dir, "config.json"))
	adrMu.Lock()
	adrStand, adrGeladen = kaiAdresseStand{}, false
	adrMu.Unlock()
	altPing, altBrowser := adressePing, browserNeuFuerAdresse
	var neustarts int32
	browserNeuFuerAdresse = func(*Config) { atomic.AddInt32(&neustarts, 1) }
	t.Cleanup(func() { adressePing, browserNeuFuerAdresse = altPing, altBrowser })

	var gemeldet atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			w.Write([]byte(`{"ok":true}`))
		case "/api/edge/hello":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if ka, ok := b["kai_adresse"].(map[string]any); ok {
				gemeldet.Store(ka["aktuell"])
			}
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"Ungültiger Edge-Token"}`))
		}
	}))
	defer srv.Close()

	alt := "https://kai.beispiel.de/test"
	cfg := defaultConfig()
	cfg.KaiBaseURL, cfg.EdgeToken, cfg.Rolle = alt, "tok", "bildschirm"
	a := &App{cfg: cfg, kai: newKaiClient(alt, "tok")}

	adressePing = func(string) error { return errors.New("connection refused") }
	a.kaiAdresseVorgabe(srv.URL, "s1")
	if a.getCfg().KaiBaseURL != alt {
		t.Fatal("ohne Ping keine Umstellung")
	}
	adressePing = altPing
	st := adresseLesen()
	st.PingFehlerURL = ""
	adresseSchreiben(st)

	a.kaiAdresseVorgabe(srv.URL, "s1")
	if a.getCfg().KaiBaseURL != srv.URL || a.getKai().base != srv.URL {
		t.Fatalf("nicht umgestellt: cfg %s, kai %s", a.getCfg().KaiBaseURL, a.getKai().base)
	}
	time.Sleep(50 * time.Millisecond)
	if atomic.LoadInt32(&neustarts) != 1 {
		t.Fatal("Abspielseite nicht neu geöffnet")
	}
	// Herzschlag über die neue Adresse: meldet die eigene Adresse, KAI antwortet 401
	hr, err := a.getKai().Hello(version, "bildschirm", nil, "", 0, nil, nil)
	if err != nil || hr.Status != 401 {
		t.Fatalf("Hello: %v %+v", err, hr)
	}
	if g, _ := gemeldet.Load().(string); g != srv.URL {
		t.Fatalf("eigene Adresse nicht gemeldet: %q", g)
	}
	a.kaiAdresseErgebnis(hr.Status, "")
	if a.getCfg().KaiBaseURL != srv.URL {
		t.Fatal("erster 401 darf noch nicht zurückfallen")
	}
	// 10 Min. später: zurück
	st = adresseLesen()
	st.ErsterFehler = time.Now().Add(-11 * time.Minute)
	adresseSchreiben(st)
	a.kaiAdresseErgebnis(401, "")
	if a.getCfg().KaiBaseURL != alt {
		t.Fatalf("nicht zurückgefallen: %s", a.getCfg().KaiBaseURL)
	}
	m := kaiAdresseMeldung(alt)
	z, _ := m["zurueckgefallen"].(map[string]any)
	if z == nil || z["url"] != srv.URL || z["kai_at"] != "s1" || !strings.Contains(z["grund"].(string), "401") {
		t.Fatalf("Rückfall-Meldung: %v", m)
	}
	// dieselbe Vorgabe erneut: nichts
	a.kaiAdresseVorgabe(srv.URL, "s1")
	if a.getCfg().KaiBaseURL != alt {
		t.Fatal("kein erneuter Versuch mit demselben Stempel")
	}
}
