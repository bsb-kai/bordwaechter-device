package main

import (
	"testing"
	"time"
)

func merkeAirplay(t *testing.T) {
	alt, altBis, altRef, altLA, altLR := apSoll, apBis, apRef, apLokalAus, apLokalRef
	t.Cleanup(func() { apSoll, apBis, apRef, apLokalAus, apLokalRef = alt, altBis, altRef, altLA, altLR })
	apSoll, apBis, apRef, apLokalAus, apLokalRef = nil, time.Time{}, "", false, ""
}

func zeiger(b bool) *bool { return &b }

// AirPlay-Empfänger nur, solange in KAI als Quelle gewählt (Dummy Medienplayer-Bedienung v4, ab 0.1.135).
func TestAirplayGewaehlt(t *testing.T) {
	merkeAirplay(t)
	jetzt := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

	if !airplayGewaehlt(jetzt) {
		t.Fatal("ältere KAI ohne Soll-Angabe: Empfänger läuft wie bisher, solange erlaubt")
	}
	apSoll = zeiger(false)
	if airplayGewaehlt(jetzt) {
		t.Fatal("nicht als Quelle gewählt: Empfänger aus")
	}
	apSoll, apBis = zeiger(true), time.Time{}
	if !airplayGewaehlt(jetzt) {
		t.Fatal("gewählt ohne Ende (bis „Zurück zum Zeitplan“): an")
	}
	apBis = jetzt.Add(30 * time.Minute)
	if !airplayGewaehlt(jetzt) {
		t.Fatal("gewählte Dauer noch nicht um: an — auch ohne Verbindung kein Rückfall")
	}
	if airplayGewaehlt(jetzt.Add(31 * time.Minute)) {
		t.Fatal("gewählte Dauer abgelaufen: aus")
	}
}

// Prüfrunde 1, Punkt 8: fehlt die Angabe in einer späteren Antwort, gilt der gespeicherte Stand nicht ewig weiter.
func TestAirplaySollFehltVerwirft(t *testing.T) {
	merkeAirplay(t)
	jetzt := time.Now()
	if !airplaySollUebernehmen(zeiger(false), "", "") {
		t.Fatal("erster Stand aus KAI muss gespeichert werden")
	}
	if airplayGewaehlt(jetzt) {
		t.Fatal("KAI: nicht gewählt → aus")
	}
	if airplaySollUebernehmen(zeiger(false), "", "") {
		t.Fatal("unveränderter Stand: nichts zu speichern")
	}
	if !airplaySollUebernehmen(nil, "", "") {
		t.Fatal("Antwort ohne Angabe: gespeicherten Stand verwerfen (und speichern)")
	}
	if apSoll != nil {
		t.Fatal("gespeicherter Soll-Stand muss weg sein")
	}
	if !airplayGewaehlt(jetzt) {
		t.Fatal("ohne Angabe wie ältere KAI: läuft, solange erlaubt")
	}
	if airplaySollUebernehmen(nil, "", "") {
		t.Fatal("wiederholt ohne Angabe: nichts mehr zu speichern")
	}
}

// Prüfrunde 1, Punkt 3: „Zurück zum Zeitplan“/„AirPlay beenden“ an Bord ohne Verbindung zu KAI.
func TestAirplayLokalAus(t *testing.T) {
	merkeAirplay(t)
	jetzt := time.Now()
	if airplayLokalAusMerken() {
		t.Fatal("ohne gewähltes AirPlay gibt es nichts zu beenden")
	}
	airplaySollUebernehmen(zeiger(true), "", "41")
	if !airplayGewaehlt(jetzt) {
		t.Fatal("in KAI gewählt: an")
	}
	if !airplayLokalAusMerken() {
		t.Fatal("an Bord beendet: muss gemerkt werden")
	}
	if airplayGewaehlt(jetzt) {
		t.Fatal("an Bord beendet: Empfänger aus, obwohl KAI (noch) gewählt meldet")
	}
	// KAI meldet weiter dieselbe Steuerung (z. B. nach Wiederverbindung) → bleibt aus
	airplaySollUebernehmen(zeiger(true), "", "41")
	if airplayGewaehlt(jetzt) {
		t.Fatal("gleiche Steuerung aus KAI: bleibt aus, bis KAI neu steuert")
	}
	// KAI steuert neu (andere Steuerung) → gilt wieder
	if !airplaySollUebernehmen(zeiger(true), "", "42") {
		t.Fatal("neue Steuerung: speichern")
	}
	if !airplayGewaehlt(jetzt) {
		t.Fatal("neu in KAI gewählt: an")
	}
	// erneut an Bord beendet, danach hebt KAI auf → Merker weg, aus bleibt aus
	airplayLokalAusMerken()
	airplaySollUebernehmen(zeiger(false), "", "")
	if apLokalAus {
		t.Fatal("KAI hat aufgehoben: der Merker „an Bord beendet“ ist erledigt")
	}
	if airplayGewaehlt(jetzt) {
		t.Fatal("aufgehoben: aus")
	}
}

func TestBeendetAirplay(t *testing.T) {
	for _, f := range []struct {
		b    medienBefehl
		soll bool
	}{
		{medienBefehl{Art: "zeitplan"}, true},
		{medienBefehl{Art: "steuerung", Paused: true}, true},
		{medienBefehl{Art: "steuerung", Playlist: 3}, true},
		{medienBefehl{Art: "befehl", Cmd: "lautstaerke"}, false},
		{medienBefehl{Art: "befehl", Cmd: "vor"}, false},
		{medienBefehl{Art: "ereignis", Ereignis: 2}, false},
	} {
		if beendetAirplay(f.b) != f.soll {
			t.Fatalf("%+v: erwartet %v", f.b, f.soll)
		}
	}
}

// Ab 0.1.165 (2026-12-07, Friedrichshafen): uxplay im Vollbild, feste PIN aus KAI statt einer nur im Protokoll
// stehenden Zufalls-PIN; ohne gültige PIN bzw. mit zu alter Fassung startet der Empfänger NICHT (nie still ohne PIN).
func TestUxplayArgs(t *testing.T) {
	a, err := uxplayArgs("Friedrichshafen – Bildschirm", false, "", "1.71.1", "")
	if err != nil || a != `-n "Friedrichshafen – Bildschirm" -fs -fps 30` {
		t.Fatalf("ohne PIN: %q %v", a, err)
	}
	a, err = uxplayArgs("Friedrichshafen – Bildschirm", true, " 4711 ", "1.71.1", "")
	if err != nil || a != `-n "Friedrichshafen – Bildschirm" -fs -fps 30 -pin 4711` {
		t.Fatalf("mit PIN: %q %v", a, err)
	}
	if _, err = uxplayArgs("X", true, "", "1.71.1", ""); err == nil {
		t.Fatal("PIN verlangt, aber keine PIN → Fehler erwartet")
	}
	if _, err = uxplayArgs("X", true, "123456", "1.71.1", ""); err == nil {
		t.Fatal("sechsstellige PIN → Fehler erwartet (uxplay nimmt nur vier Ziffern)")
	}
	if _, err = uxplayArgs("X", true, "4711", "1.62", ""); err == nil {
		t.Fatal("uxplay 1.62 kann keine feste PIN → Fehler erwartet")
	}
	if a, err = uxplayArgs("X", true, "4711", "", ""); err != nil || a != `-n "X" -fs -fps 30 -pin 4711` {
		t.Fatalf("Fassung unbekannt → wie aktuell: %q %v", a, err)
	}
}

func TestUxplayVersion(t *testing.T) {
	for _, f := range []struct{ in, soll string }{
		{"UxPlay 1.71.1: An open-source AirPlay mirroring server.\n", "1.71.1"},
		{"uxplay-1.62 (Debian)", "1.62"},
		{"UxPlay v1.68.3 ...", "1.68.3"},
		{"bash: uxplay: Kommando nicht gefunden", ""},
	} {
		if v := uxplayVersionAus(f.in); v != f.soll {
			t.Fatalf("%q → %q, erwartet %q", f.in, v, f.soll)
		}
	}
	for _, f := range []struct {
		v, min string
		soll   bool
	}{{"1.71.1", "1.67", true}, {"1.67", "1.67", true}, {"1.66.9", "1.67", false}, {"1.62", "1.67", false}, {"2.0", "1.67", true}, {"", "1.67", true}} {
		if versionAbMin(f.v, f.min) != f.soll {
			t.Fatalf("versionAbMin(%q, %q) != %v", f.v, f.min, f.soll)
		}
	}
}

// Lautstärke aus KAI für AirPlay-Bordmusik: begrenzt auf 0–100, nil = ältere KAI (Ausgang wie bisher 100 %).
func TestAirplayLautstaerke(t *testing.T) {
	alt := apVol
	t.Cleanup(func() { apVol = alt })
	apVol = nil
	v := func(i int) *int { return &i }
	if !airplayVolUebernehmen(v(40)) || apVol == nil || *apVol != 40 {
		t.Fatal("40 % übernehmen")
	}
	if airplayVolUebernehmen(v(40)) {
		t.Fatal("gleicher Wert = keine Änderung")
	}
	if !airplayVolUebernehmen(v(150)) || *apVol != 100 {
		t.Fatal("über 100 → 100")
	}
	if !airplayVolUebernehmen(v(-5)) || *apVol != 0 {
		t.Fatal("unter 0 → 0")
	}
	if !airplayVolUebernehmen(nil) || apVol != nil {
		t.Fatal("ohne Angabe (ältere KAI) → nil")
	}
	if airplayAusgangWert(nil) != "100%" || airplayAusgangWert(v(35)) != "35%" {
		t.Fatal("wpctl-Wert")
	}
}

// Ab 0.1.165: uxplay fragt die Auflösung des Monitors an (2026-12-07: „kleiner Bildschirmausschnitt … sehr stark
// verpixelt“) — höchstens 1920×1080, hochkant gedreht vertauscht, ohne Monitor die uxplay-Vorgabe.
func TestUxplayAufloesung(t *testing.T) {
	for _, f := range []struct{ modus, dreh, soll string }{
		{"1920x1080", "normal", "1920x1080"},
		{"1280x1024", "", "1280x1024"},
		{"1280x1024", "left", "1024x1280"},
		{"1920x1080", "right", "1080x1920"},
		{"1920x1080", "inverted", "1920x1080"},
		{"3840x2160", "normal", "1920x1080"},
		{"2560x1440", "normal", "1920x1080"},
		{"3840x2160", "left", "1080x1920"},
		{"1366x768", "normal", "1366x768"},
		{"1920x1080i", "normal", "1920x1080"},
		{"", "normal", ""},
		{"kaputt", "normal", ""},
	} {
		if g := uxplayAufloesung(f.modus, f.dreh); g != f.soll {
			t.Fatalf("%q/%q: %q, erwartet %q", f.modus, f.dreh, g, f.soll)
		}
	}
	a, err := uxplayArgs("X", true, "4711", "1.71.1", "1024x1280")
	if err != nil || a != `-n "X" -fs -fps 30 -s 1024x1280 -pin 4711` {
		t.Fatalf("mit Auflösung: %q %v", a, err)
	}
	if a, _ = uxplayArgs("X", false, "", "1.71.1", "1024x1280; rm"); a != `-n "X" -fs -fps 30` {
		t.Fatalf("ungültige Auflösung: %q", a)
	}
}

// Lautstärke eines Bedien-Befehls an Bord (Zahl oder Text) für AirPlay-Bordmusik.
func TestLautstaerkeAus(t *testing.T) {
	for _, f := range []struct {
		v    any
		soll int
		ok   bool
	}{{float64(40), 40, true}, {"55", 55, true}, {float64(140), 100, true}, {float64(-3), 0, true}, {"x", 0, false}, {nil, 0, false}} {
		n, ok := lautstaerkeAus(f.v)
		if ok != f.ok || (ok && n != f.soll) {
			t.Fatalf("%v: %d %v", f.v, n, ok)
		}
	}
	if airplayAusgangWert(nil) != "100%" {
		t.Fatal("ohne Angabe aus KAI: 100 %")
	}
	v := 35
	if airplayAusgangWert(&v) != "35%" {
		t.Fatal("Lautstärke aus KAI: 35 %")
	}
}
