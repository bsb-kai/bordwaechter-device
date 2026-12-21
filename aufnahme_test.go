package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Aufzeichnung auf Knopfdruck (aufnahme.go, ab 0.1.162).

func TestAufnahmeVorgabenUndGrenzen(t *testing.T) {
	c := defaultConfig()
	e := aufnahmeEinstVon(c)
	if e.Knopf || e.Pin != -1 || e.Dauer != 2*time.Minute || e.Max != 10*time.Minute || e.Vorlauf != 30*time.Second || e.Aufloesung != "854x480" || e.FPS != 10 {
		t.Fatalf("Vorgaben falsch: %+v", e)
	}
	if e.aktiv("sysfs") || e.aktiv("none") {
		t.Fatal("Vorgabe: beide Auslöser aus → kein Mitschnitt")
	}
	// fehlende Werte (z. B. aus KAI 0/leer) = Vorgaben
	c.Aufnahme.DauerMin, c.Aufnahme.MaxMin, c.Aufnahme.VorlaufSek, c.Aufnahme.Aufloesung, c.Aufnahme.FPS = 0, 0, 0, "", 0
	if e2 := aufnahmeEinstVon(c); e2.Dauer != 2*time.Minute || e2.Max != 10*time.Minute || e2.Vorlauf != 30*time.Second || e2.Aufloesung != "854x480" || e2.FPS != 10 {
		t.Fatalf("0/leer muss die Vorgabe sein: %+v", e2)
	}
	c.Aufnahme.DauerMin, c.Aufnahme.MaxMin, c.Aufnahme.Aufloesung = 5, 3, "kaputt"
	if e3 := aufnahmeEinstVon(c); e3.Max != 5*time.Minute || e3.Aufloesung != "854x480" {
		t.Fatalf("Höchstdauer darf nicht unter der Dauer liegen, unlesbare Auflösung = Vorgabe: %+v", e3)
	}
}

func TestAufnahmeNurMitAusloeser(t *testing.T) {
	c := defaultConfig()
	c.Aufnahme.SeekarteKnopf = true
	if !aufnahmeEinstVon(c).aktiv("none") {
		t.Fatal("Knopf auf der Seekarte an → Mitschnitt")
	}
	c.Aufnahme.SeekarteKnopf = false
	c.GPIO.AufnahmePin = 23
	if aufnahmeEinstVon(c).aktiv("none") {
		t.Fatal("Taster ohne GPIO-Hardware zählt nicht")
	}
	if !aufnahmeEinstVon(c).aktiv("sysfs") {
		t.Fatal("Taster mit GPIO → Mitschnitt")
	}
}

func TestAufnahmeDruckVerlaengernHoechstens(t *testing.T) {
	e := aufnahmeEinstVon(defaultConfig())
	jetzt := time.Date(2026, 12, 2, 13, 45, 40, 0, time.UTC)
	pos := Position{Lat: 47.59994, Lng: 9.44518, SpeedKmh: 19.4, Heading: 33, Valid: true}
	l := aufnahmeBeginnen(jetzt, e, "seekarte", &pos)
	if !l.Start.Equal(jetzt.Add(-30*time.Second)) || !l.Ende.Equal(jetzt.Add(2*time.Minute)) {
		t.Fatalf("Start/Ende falsch: %v %v", l.Start, l.Ende)
	}
	if l.Lat == nil || *l.Lat != 47.59994 || l.Kurs == nil || *l.Kurs != 33 {
		t.Fatalf("Position beim Knopf fehlt: %+v", l)
	}
	if len(l.Ref) != 36 || strings.Count(l.Ref, "-") != 4 {
		t.Fatalf("Ref ist keine UUID: %q", l.Ref)
	}
	for i := 0; i < 3; i++ {
		if !l.verlaengern(e) {
			t.Fatalf("Verlängerung %d muss gehen", i+1)
		}
	}
	if !l.Ende.Equal(jetzt.Add(8*time.Minute)) || l.Verlaengert != 3 {
		t.Fatalf("nach 3× +2: bis %v, %d", l.Ende, l.Verlaengert)
	}
	if !l.verlaengern(e) || !l.Ende.Equal(jetzt.Add(10*time.Minute)) {
		t.Fatalf("vierte Verlängerung bis zur Höchstdauer: %v", l.Ende)
	}
	if l.verlaengern(e) || l.kannVerlaengern(e) || l.Verlaengert != 4 {
		t.Fatal("über 10 Minuten hinaus nicht verlängern")
	}
	ohne := aufnahmeBeginnen(jetzt, e, "taster", &Position{Valid: false})
	if ohne.Lat != nil || ohne.Kurs != nil {
		t.Fatal("ohne gültige Position: lat/lng/kurs leer")
	}
	steht := aufnahmeBeginnen(jetzt, e, "taster", &Position{Lat: 47.6, Lng: 9.4, Heading: 120, Valid: true})
	if steht.Kurs != nil || steht.Lat == nil {
		t.Fatal("im Stand kein Kurs, aber Position")
	}
}

func TestAufnahmeRtspOhneTon(t *testing.T) {
	r := aufnahmeRtsp("http://kai:geh%40im@192.168.101.156/axis-cgi/mjpg/video.cgi", "", "854x480", 10)
	if r != "rtsp://kai:geh%40im@192.168.101.156/axis-media/media.amp?resolution=854x480&fps=10&audio=0" {
		t.Fatalf("RTSP falsch: %s", r)
	}
	if aufnahmeRtsp("", "http://192.168.101.156/axis-cgi/jpg/image.cgi", "640x360", 0) != "rtsp://192.168.101.156/axis-media/media.amp?resolution=640x360&fps=10&audio=0" {
		t.Fatal("Rückfall Standbild-Adresse / Vorgabe-Bildrate")
	}
	if aufnahmeRtsp("", "", "854x480", 10) != "" {
		t.Fatal("ohne Kamera-Adresse keine Quelle")
	}
	if a := aufnahmeAufloesungen("854x480"); strings.Join(a, ",") != "854x480,800x450,640x360" {
		t.Fatalf("Rückfall-Reihe: %v", a)
	}
	if a := aufnahmeAufloesungen("1280x720"); a[0] != "1280x720" || len(a) != 4 {
		t.Fatalf("Wunsch zuerst: %v", a)
	}
	args := strings.Join(ffmpegRingArgs("rtsp://x/axis-media/media.amp", "/dev/shm/r"), " ")
	for _, muss := range []string{"-an", "-c:v copy", "-f segment", "-segment_time 10", "-strftime 1", "ring-%Y%m%dT%H%M%S.ts"} {
		if !strings.Contains(args, muss) {
			t.Fatalf("Mitschnitt-Aufruf ohne %q: %s", muss, args)
		}
	}
	z := strings.Join(ffmpegZusammenArgs([]string{"a.ts", "b.ts"}, 12.5, 270, "x.mp4"), " ")
	for _, muss := range []string{"-ss 12.5", "concat:a.ts|b.ts", "-t 270.0", "-c copy", "-an", "+faststart"} {
		if !strings.Contains(z, muss) {
			t.Fatalf("Zusammensetzen ohne %q: %s", muss, z)
		}
	}
	if ss, tt := zuschnitt(20, 270); ss != 13 || tt != 277 {
		t.Fatalf("Zuschnitt mit Puffer: %v %v", ss, tt)
	}
	if ss, tt := zuschnitt(3, 270); ss != 0 || tt != 273 {
		t.Fatalf("Zuschnitt am Anfang: %v %v", ss, tt)
	}
	if strings.Contains(strings.Join(ffmpegZusammenArgs([]string{"a.ts"}, -1, 0, "x.mp4"), " "), "-ss") {
		t.Fatal("Rückfall ohne Zuschnitt")
	}
}

func TestRingStueckeAuswahlUndAufraeumen(t *testing.T) {
	dir := t.TempDir()
	basis := time.Date(2026, 12, 2, 13, 44, 0, 0, time.UTC)
	for i := 0; i < 36; i++ { // 6 Minuten in 10-s-Stücken
		n := filepath.Join(dir, ringPrefix+basis.Add(time.Duration(i)*10*time.Second).Format(ringFormat)+".ts")
		if err := os.WriteFile(n, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "fremd.txt"), []byte("y"), 0o600)
	if ts, ok := ringStueckZeit("ring-20261202T134540.ts"); !ok || !ts.Equal(time.Date(2026, 12, 2, 13, 45, 40, 0, time.UTC)) {
		t.Fatalf("Zeit aus dem Namen: %v %v", ts, ok)
	}
	st := ringLesen(dir)
	if len(st) != 36 {
		t.Fatalf("36 Stücke erwartet, %d", len(st))
	}
	// Knopf 13:45:40, Vorlauf 30 s → ab 13:45:10 (liegt im Stück 13:45:10), Ende 13:47:40
	von, bis := time.Date(2026, 12, 2, 13, 45, 10, 0, time.UTC), time.Date(2026, 12, 2, 13, 47, 40, 0, time.UTC)
	w := stueckeFuer(st, von, bis)
	if len(w) != 16 || !w[0].Start.Equal(von) || !w[len(w)-1].Start.Equal(bis) {
		t.Fatalf("Auswahl falsch: %d Stücke, %v … %v", len(w), w[0].Start, w[len(w)-1].Start)
	}
	// Vorlauf mitten in einem Stück → das Stück davor gehört dazu
	w2 := stueckeFuer(st, von.Add(5*time.Second), bis)
	if !w2[0].Start.Equal(von) {
		t.Fatalf("Stück, in dem der Vorlauf beginnt, fehlt: %v", w2[0].Start)
	}
	// Aufräumen: alles älter als 2 Min. (bezogen auf 13:50) weg, außer was eine laufende Aufnahme ab 13:44:30 braucht
	jetzt := time.Date(2026, 12, 2, 13, 50, 0, 0, time.UTC)
	weg := ringAufraeumen(dir, jetzt, 2*time.Minute, 1<<30, time.Date(2026, 12, 2, 13, 44, 30, 0, time.UTC))
	if weg != 2 { // 13:44:00 und 13:44:10 (enden vor 13:44:30)
		t.Fatalf("2 Stücke erwartet, %d gelöscht", weg)
	}
	weg = ringAufraeumen(dir, jetzt, 2*time.Minute, 1<<30, time.Time{})
	if left := len(ringLesen(dir)); left != 12 || weg != 22 {
		t.Fatalf("ohne Aufnahme: 12 Stücke (13:48 bis 13:49:50) erwartet, %d übrig, %d gelöscht", left, weg)
	}
	ringAufraeumen(dir, jetzt, time.Hour, 5, time.Time{}) // Größenschranke
	if left := len(ringLesen(dir)); left != 5 {
		t.Fatalf("Größenschranke: 5 Stücke erwartet, %d", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "fremd.txt")); err != nil {
		t.Fatal("fremde Dateien bleiben")
	}
}

func TestSpurFuerAufnahme(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 13, 45, 32, 0, time.UTC)
	sp := []spurPunkt{{TS: t0, Lat: 47.59953, Lng: 9.44479, Kmh: 19.4}, {TS: t0.Add(5 * time.Second), Lat: 47.59974, Lng: 9.44498, Kmh: 19.4},
		{TS: t0.Add(10 * time.Second), Lat: 47.59974, Lng: 9.44498, Kmh: 0}}
	out := spurFuerAufnahme(sp)
	if len(out) != 3 || out[0]["t"] != "2026-12-02T13:45:32Z" || out[0]["kurs"] == nil {
		t.Fatalf("Spur falsch: %v", out)
	}
	if k := out[0]["kurs"].(float64); k < 25 || k > 40 {
		t.Fatalf("Kurs nach Nordost erwartet (~33°), %v", k)
	}
	if out[1]["kurs"] != nil || out[2]["kurs"] != nil {
		t.Fatalf("ohne Bewegung kein Kurs: %v %v", out[1]["kurs"], out[2]["kurs"])
	}
	if len(spurFuerAufnahme(nil)) != 0 {
		t.Fatal("leere Spur")
	}
}

// Hochladen in zwei Schritten; gelöscht wird erst nach 200, 404 (altes KAI) behält die Aufnahme.
func TestAufnahmeHochladen(t *testing.T) {
	mitPruefOrdner(t)
	if err := os.MkdirAll(warteOrdner(), 0o700); err != nil {
		t.Fatal(err)
	}
	lat, lng := 47.59994, 9.44518
	m := aufnahmeMeta{Ref: "11111111-2222-4333-8444-555555555555", Start: "2026-12-02T13:45:10Z", Ende: "2026-12-02T13:49:40Z", Knopf: "2026-12-02T13:45:40Z",
		Verlaengert: 1, Ausloeser: "seekarte", Lat: &lat, Lng: &lng, DauerS: 270, Bytes: 5,
		Spur: []map[string]any{{"t": "2026-12-02T13:45:42Z", "lat": lat, "lng": lng, "kmh": 19.4, "kurs": 33.0}}}
	neu := func() {
		if err := m.speichern(); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(warteOrdner(), m.Ref+".mp4"), []byte("MP4!!"), 0o600)
	}
	var gesehen struct {
		meta  map[string]any
		video []byte
		typ   string
		tok   string
	}
	modus := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case modus == "alt":
			http.NotFound(w, r)
		case r.Method == "POST" && r.URL.Path == "/api/edge/aufzeichnung":
			gesehen.tok = r.Header.Get("X-Edge-Token")
			_ = json.NewDecoder(r.Body).Decode(&gesehen.meta)
			_, _ = w.Write([]byte(`{"id":7,"video":` + map[bool]string{true: "true", false: "false"}[modus == "schon"] + `}`))
		case r.Method == "PUT" && r.URL.Path == "/api/edge/aufzeichnung/"+m.Ref+"/video":
			gesehen.typ = r.Header.Get("Content-Type")
			gesehen.video, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.Error(w, "?", 400)
		}
	}))
	defer srv.Close()
	k := newKaiClient(srv.URL, "tok-1")
	hc := &http.Client{Timeout: 5 * time.Second}

	neu()
	if len(warteschlange()) != 1 || warteAnzahl() != 1 {
		t.Fatal("Warteschlange: 1 erwartet")
	}
	if err := aufnahmeSenden(k, warteschlange()[0], hc); err != nil {
		t.Fatal(err)
	}
	if gesehen.tok != "tok-1" || gesehen.meta["ref"] != m.Ref || gesehen.meta["ausloeser"] != "seekarte" || gesehen.meta["dauer_s"].(float64) != 270 ||
		gesehen.meta["kurs"] != nil || len(gesehen.meta["spur"].([]any)) != 1 {
		t.Fatalf("Anmeldung an KAI falsch: %v", gesehen.meta)
	}
	if string(gesehen.video) != "MP4!!" || gesehen.typ != "video/mp4" {
		t.Fatalf("Video falsch: %q %q", gesehen.video, gesehen.typ)
	}
	if warteAnzahl() != 0 {
		t.Fatal("nach 200 lokal gelöscht")
	}

	neu()
	modus = "alt"
	if err := aufnahmeSenden(k, warteschlange()[0], hc); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("altes KAI (404) muss als Fehler kommen: %v", err)
	}
	if warteAnzahl() != 1 {
		t.Fatal("bei 404 bleibt die Aufnahme liegen")
	}
	modus, gesehen.video = "schon", nil
	if err := aufnahmeSenden(k, warteschlange()[0], hc); err != nil || gesehen.video != nil || warteAnzahl() != 0 {
		t.Fatalf("KAI hat das Video schon: nicht erneut senden, lokal löschen (%v, %d)", err, warteAnzahl())
	}
}

// Stopp und Verwerfen während der Aufnahme (ab 0.1.163, 04.12.): Stopp zieht nur das Ende vor (gespeichert ab dem Vorlauf),
// Verwerfen beendet ohne Speichern; beides nur, solange die Aufnahme läuft — danach greift die Automatik (speichern, senden).
func TestAufnahmeStoppUndVerwerfen(t *testing.T) {
	e := aufnahmeEinstVon(defaultConfig())
	jetzt := time.Date(2026, 12, 4, 5, 41, 16, 0, time.UTC)
	l := aufnahmeBeginnen(jetzt, e, "seekarte", nil)
	if !l.stoppen(jetzt.Add(40*time.Second)) || !l.Ende.Equal(jetzt.Add(40*time.Second)) || !l.Gestoppt || l.Verworfen {
		t.Fatalf("Stopp nach 40 s: Ende %v", l.Ende)
	}
	if !l.Start.Equal(jetzt.Add(-30 * time.Second)) {
		t.Fatal("Stopp lässt den Vorlauf stehen")
	}
	if l.stoppen(jetzt.Add(50 * time.Second)) {
		t.Fatal("schon beendet: kein zweiter Stopp")
	}
	if l.verwerfen(jetzt.Add(41 * time.Second)) {
		t.Fatal("nach dem Ende (Stopp) nicht mehr verwerfen — die Aufnahme wird gespeichert")
	}

	v := aufnahmeBeginnen(jetzt, e, "seekarte", nil)
	if !v.verwerfen(jetzt.Add(5*time.Second)) || !v.Verworfen || !v.Ende.Equal(jetzt.Add(5*time.Second)) {
		t.Fatalf("Verwerfen: %+v", v)
	}
	if v.verlaengern(e) || v.stoppen(jetzt.Add(6*time.Second)) {
		t.Fatal("verworfen: weder verlängern noch stoppen")
	}

	abgelaufen := aufnahmeBeginnen(jetzt, e, "seekarte", nil)
	if abgelaufen.verwerfen(jetzt.Add(2*time.Minute)) || abgelaufen.stoppen(jetzt.Add(3*time.Minute)) {
		t.Fatal("Zeit um: Automatik bleibt (kein Verwerfen, kein Stopp)")
	}
}

// Ablauf über die Seekarte: Verwerfen legt nichts in die Warteschlange, Stopp schon (hier ohne Kamera → Fehler beim
// Zusammensetzen, aber der Weg „speichern“ wird genommen); ohne laufende Aufnahme gibt es beides nicht.
func TestAufnahmeVerwerfenNichtsGespeichert(t *testing.T) {
	mitPruefOrdner(t)
	a := &App{cfg: defaultConfig()}
	a.cfg.Aufnahme.SeekarteKnopf = true
	aufn.mu.Lock()
	aufn.bereit, aufn.hinweis, aufn.lauf, aufn.fertig = true, "", nil, nil
	aufn.mu.Unlock()
	if ok, h := a.aufnahmeDruck("verwerfen"); ok || !strings.Contains(h, "schon beendet") {
		t.Fatalf("ohne laufende Aufnahme: %v %q", ok, h)
	}
	if ok, _ := a.aufnahmeDruck("start"); !ok {
		t.Fatal("Start muss gehen")
	}
	if ok, h := a.aufnahmeDruck("verwerfen"); !ok {
		t.Fatalf("Verwerfen: %q", h)
	}
	if z := a.aufnahmeZustand(); z["laeuft"] != false || z["verworfen_vor_s"] == nil {
		t.Fatalf("gleich nach Verwerfen: %v", z)
	}
	bis := time.Now().Add(5 * time.Second)
	for {
		aufn.mu.Lock()
		weg := aufn.lauf == nil && aufn.fertig != nil
		aufn.mu.Unlock()
		if weg || time.Now().After(bis) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	z := a.aufnahmeZustand()
	if z["verworfen_vor_s"] == nil || z["fertig_dauer_s"] != nil || z["speichert"] != false {
		t.Fatalf("nach Verwerfen: %v", z)
	}
	if n := warteAnzahl(); n != 0 {
		t.Fatalf("verworfen, aber %d in der Warteschlange", n)
	}
	if ok, h := a.aufnahmeDruck("stopp"); ok || !strings.Contains(h, "schon beendet") {
		t.Fatalf("Stopp ohne laufende Aufnahme: %v %q", ok, h)
	}
}

// Ohne eingeschalteten Knopf passiert auf der Seekarte nichts (mit verständlichem Hinweis).
func TestAufnahmeKnopfAusHinweis(t *testing.T) {
	mitPruefOrdner(t)
	a := &App{cfg: defaultConfig()}
	if ok, h := a.aufnahmeDruck("start"); ok || !strings.Contains(h, "nicht eingeschaltet") {
		t.Fatalf("Knopf aus: %v %q", ok, h)
	}
	a.cfg.Aufnahme.SeekarteKnopf = true
	aufn.mu.Lock()
	aufn.bereit, aufn.hinweis, aufn.lauf = false, "In KAI ist keine Kamera-Adresse gepflegt.", nil
	aufn.mu.Unlock()
	if ok, h := a.aufnahmeDruck("start"); ok || !strings.Contains(h, "Kamera-Adresse") {
		t.Fatalf("nicht bereit: %v %q", ok, h)
	}
	if z := a.aufnahmeZustand(); z["knopf"] != true || z["bereit"] != false || z["hinweis"] == nil {
		t.Fatalf("Zustand für die Seekarte: %v", z)
	}
}

// Echter Lauf mit ffmpeg (nur mit AUFNAHME_FFMPEG=1, dauert ~25 s): Ringstücke wie am Gerät (Kamera hier ersetzt durch ein
// Testbild 854×480/10 fps in H.264), dann Zusammensetzen mit Zuschnitt → MP4 ohne Ton mit der richtigen Länge.
func TestAufnahmeMitFfmpeg(t *testing.T) {
	if os.Getenv("AUFNAHME_FFMPEG") != "1" {
		t.Skip("nur mit AUFNAHME_FFMPEG=1")
	}
	dir := t.TempDir()
	ring := ffmpegRingArgs("QUELLE", dir)
	i := 0
	for ; ring[i] != "-i"; i++ {
	}
	// Quelle ersetzen: Testbild in Echtzeit, H.264 mit Schlüsselbild alle 3,2 s wie eine AXIS (GOP 32 bei 10 fps)
	rest := []string{}
	for j := i + 2; j < len(ring); j++ { // „-c:v copy“ geht hier nicht (Testbild ist unverpackt) → H.264 wie die Kamera
		if ring[j] == "-c:v" && j+1 < len(ring) && ring[j+1] == "copy" {
			rest = append(rest, "-c:v", "libx264", "-g", "32", "-preset", "ultrafast")
			j++
			continue
		}
		rest = append(rest, ring[j])
	}
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-re", "-f", "lavfi", "-i", "testsrc=size=854x480:rate=10,format=yuv420p",
		"-f", "lavfi", "-i", "sine=frequency=440", "-t", "25"}, rest...)
	cmd := exec.Command("ffmpeg", args...)
	cmd.Env = append(os.Environ(), "TZ=UTC")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Ring: %v %s", err, out)
	}
	st := ringLesen(dir)
	if len(st) < 2 {
		t.Fatalf("zu wenige Stücke: %d", len(st))
	}
	von := st[0].Start.Add(4 * time.Second)
	bis := von.Add(12 * time.Second)
	w := stueckeFuer(st, von, bis)
	pfade := []string{}
	for _, s := range w {
		pfade = append(pfade, s.Pfad)
	}
	ziel := filepath.Join(dir, "x.mp4")
	ss, tt := zuschnitt(von.Sub(w[0].Start).Seconds(), bis.Sub(von).Seconds())
	if out, err := exec.Command("ffmpeg", ffmpegZusammenArgs(pfade, ss, tt, ziel)...).CombinedOutput(); err != nil {
		t.Fatalf("Zusammensetzen: %v %s", err, out)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration:stream=codec_type,width,height", "-of", "json", ziel).Output()
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Streams []struct {
			CodecType     string `json:"codec_type"`
			Width, Height int
		}
		Format struct{ Duration string }
	}
	_ = json.Unmarshal(out, &p)
	if len(p.Streams) != 1 || p.Streams[0].CodecType != "video" || p.Streams[0].Width != 854 {
		t.Fatalf("nur Bild, 854 breit, ohne Ton erwartet: %s", out)
	}
	d, _ := strconv.ParseFloat(p.Format.Duration, 64)
	if d < 12 || d > 12+zuschnittPuffer+3.3 { // die gewünschten 12 s ganz drin, höchstens Puffer + ein Schlüsselbild-Abstand mehr
		t.Fatalf("Länge %v s, erwartet 12 s bis %.1f s", d, 12+zuschnittPuffer+3.3)
	}
}

// 04.12.: „30 sec“ — der Ringspeicher hält nur den Vorlauf (bis 0.1.163 eine Stunde).
func TestRingHaeltNurDenVorlauf(t *testing.T) {
	if h := ringHaltenFuer(30 * time.Second); h != 47*time.Second {
		t.Fatalf("bei 30 s Vorlauf 47 s erwartet, %v", h)
	}
	if h := ringHaltenFuer(30 * time.Second); h >= time.Minute {
		t.Fatalf("Ringspeicher hält zu viel: %v", h)
	}
	// Das Stück, in dem der Vorlauf beginnt, bleibt erhalten — auch wenn ffmpeg es erst nach 12,8 s schneidet
	dir := t.TempDir()
	jetzt := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	for _, sek := range []int{-90, -77, -64, -51, -38, -26, -13, 0} { // Stücke à 12,8 s (Schlüsselbild alle 3,2 s)
		n := jetzt.Add(time.Duration(sek) * time.Second).Format(ringFormat)
		if err := os.WriteFile(filepath.Join(dir, ringPrefix+n+".ts"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ringAufraeumen(dir, jetzt, ringHaltenFuer(30*time.Second), 1<<30, time.Time{})
	st := ringLesen(dir)
	w := stueckeFuer(st, jetzt.Add(-30*time.Second), jetzt)
	if len(w) == 0 || w[0].Start.After(jetzt.Add(-30*time.Second)) {
		t.Fatalf("Vorlauf nicht gedeckt: %v", w)
	}
	if st[0].Start.Before(jetzt.Add(-ringHaltenFuer(30 * time.Second))) {
		t.Fatalf("älteres Bild als nötig behalten: %v", st[0].Start)
	}
}
