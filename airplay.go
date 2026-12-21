package main

// AirPlay-Empfänger aus KAI (Festlegung 2026-11-12, Konzept/Klick-Dummy mit abgestimmt):
//   - Rolle Bildschirm  → Bild spiegeln über uxplay
//   - Rolle Bordmusik   → Ton vom iPad über shairport-sync
// Aus KAI kommt nur, OB der Empfänger läuft, OB eine PIN nötig ist und wie er HEISST (Schiff + Rolle).
// Bild/Ton gehen direkt vom iPad ans Gerät, nie über KAI. Alles standardmäßig AUS — ein Flotten-Update
// ändert nichts, bis es je Gerät in KAI eingeschaltet wird.
//
// Einrichten (Befehl "airplay_setup"): das Werkzeug je Rolle installieren (wie bei der Objekterkennung
// installiert das Gerät selbst, niemand tippt an Bord etwas). Anwenden (beim Start + nach jedem
// Config-Abgleich): den Empfänger starten/stoppen, mit Name und PIN. Der Stand reist mit dem Herzschlag.
//
// Ab 0.1.135 (Klick-Dummy „Medienplayer-Bedienung v4“, 2026-11-16): der Empfänger läuft nur noch, solange in
// KAI (Medienplayer bzw. Schiffsterminal) AirPlay als QUELLE gewählt ist — „erlaubt“ allein reicht nicht mehr. KAI
// meldet den Soll-Zustand mit Herzschlag und Auftrags-Nachfrage (airplay_soll + airplay_bis). Ende nur über die
// beim Einschalten gewählte Dauer, „AirPlay beenden“ oder „Zurück zum Zeitplan“ — kein stiller Rückfall ohne
// Verbindung (der letzte Stand wird gespeichert). Ältere KAI ohne Angabe: wie bisher, solange erlaubt.
// Prüfrunde 1 (2026-11-17): fehlt die Angabe in einer späteren Antwort, wird der gespeicherte Stand verworfen
// (er gilt nicht ewig weiter); „Zurück zum Zeitplan“/„AirPlay beenden“ an Bord OHNE Verbindung zu KAI schaltet
// den Empfänger hier aus, bis KAI neu steuert (andere Steuerung oder AirPlay nicht mehr gewählt).
//
// ⚠️ AUF ECHTER HARDWARE ZU PRÜFEN/ABSTIMMEN (wie damals Frigate auf der MS-Beispiel):
//   (1) Bild-Übergabe: uxplay muss sich vor den Kiosk-Browser legen, wenn ein iPad verbindet, und ihn
//       danach wieder freigeben. Die Display-Umgebung (Wayland/X) hängt am Geräte-Image.
//   (2) PIN beim Bildschirm: uxplay zeigt eine PIN NICHT am Schirm, sondern nur in seinem Protokoll (2026-12-07,
//       Friedrichshafen: „PIN würde angezeigt, steht aber nichts auf dem Bildschirm“). Ab 0.1.165 bekommt uxplay die feste
//       vierstellige PIN aus KAI (`-pin nnnn`, uxplay ab 1.67); KAI zeigt sie dort, wo AirPlay eingeschaltet wird. Bei der
//       Bordmusik ist die PIN ein Passwort (shairport-sync).
//   (4) Ab 0.1.165: uxplay im Vollbild (`-fs`, vorher nur ein kleines Fenster) mit höchstens 30 Bildern/s und der
//       Auflösung des angeschlossenen Monitors (`-s BxH`, höchstens 1920×1080, hochkant gedreht = vertauscht) — das iPhone
//       schickt sein Bild dann passend statt 1920×1080 in ein kleines Fenster zu skalieren (Vorgabe: „sehr stark verpixelt“); die Bordmusik
//       spielt AirPlay mit der Lautstärke aus KAI (airplay_vol, Zeitplan/Regler, nie über der Obergrenze) — das iPhone
//       regelt nur darunter. Vorher stand der Ausgang während AirPlay auf 100 %.
//   (3) Ton bei der Bordmusik: shairport-sync muss denselben Ausgang wie die geplante Bordmusik nutzen
//       und diese beim Einspielen pausieren (Ducking) — am Gerät festzulegen.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const airplayUnit = "/etc/systemd/system/bordwaechter-airplay.service"
const airplayAudioUnit = "/etc/systemd/system/bordwaechter-airplay-audio.service"

type airplayStand struct {
	Phase    string `json:"phase"`    // "" | laeuft | fertig | fehler
	Meldung  string `json:"meldung"`  // Fehlertext
	Werkzeug string `json:"werkzeug"` // uxplay | shairport-sync
	Am       string `json:"am"`
	Soll     *bool  `json:"soll,omitempty"`      // zuletzt aus KAI: AirPlay als Quelle gewählt (nil = nie gemeldet)
	Bis      string `json:"bis,omitempty"`       // Ende der gewählten Dauer (RFC 3339), leer = bis beendet
	Ref      string `json:"ref,omitempty"`       // Steuerung in KAI, zu der Soll/Bis gehören
	LokalAus bool   `json:"lokal_aus,omitempty"` // an Bord ohne KAI beendet — gilt, bis KAI neu steuert
	LokalRef string `json:"lokal_ref,omitempty"` // Steuerung in KAI, die an Bord beendet wurde
	Vol      *int   `json:"vol,omitempty"`       // Lautstärke aus KAI für AirPlay-Bordmusik (0–100, nil = keine Angabe)
}

var (
	airplayMu   sync.Mutex
	airplayLauf bool
	// airplayMelden: vom Herzschlag aufgerufen (nur in der Rolle Bildschirm/Bordmusik gesetzt).
	airplayMelden func() map[string]any

	apSollMu   sync.Mutex
	apSoll     *bool     // nil = KAI meldet keinen Soll-Zustand → läuft, solange erlaubt (wie vor 0.1.135)
	apBis      time.Time // Ende der gewählten Dauer; leer = bis beendet
	apRef      string    // Steuerung in KAI, zu der apSoll gehört
	apLokalAus bool      // an Bord ohne KAI beendet („Zurück zum Zeitplan“/„AirPlay beenden“)
	apLokalRef string    // … und zwar diese Steuerung aus KAI
	apAktiv    *bool     // zuletzt angewandt: Empfänger an/aus (nil = noch nie angewandt)
	apAnwMu    sync.Mutex
	apVol      *int // Lautstärke aus KAI für AirPlay-Bordmusik (0–100), nil = keine Angabe (ältere KAI → wie bisher 100 %)
	apVolAusg  *int // zuletzt am Ausgang gesetzte AirPlay-Lautstärke (nil = Ausgang steht auf 100 %)
)

// airplayGewaehlt: ist AirPlay in KAI als Quelle gewählt (und die gewählte Dauer noch nicht um)?
func airplayGewaehlt(jetzt time.Time) bool {
	apSollMu.Lock()
	defer apSollMu.Unlock()
	if apLokalAus {
		return false
	}
	if apSoll == nil {
		return true
	}
	return *apSoll && (apBis.IsZero() || jetzt.Before(apBis))
}

// airplaySollLaden: den zuletzt aus KAI gemeldeten Stand beim Start übernehmen (gilt auch ohne Netz weiter).
func airplaySollLaden() {
	s := ladeAirplayStand()
	apSollMu.Lock()
	defer apSollMu.Unlock()
	apSoll, apRef = s.Soll, s.Ref
	apLokalAus, apLokalRef = s.LokalAus && s.Soll != nil, s.LokalRef
	apVol = s.Vol
	apBis = time.Time{}
	if t, err := time.Parse(time.RFC3339, s.Bis); err == nil {
		apBis = t
	}
}

// airplaySollSpeichern: den aktuellen Soll-Stand (samt „an Bord beendet“) in airplay.json festhalten.
// Aufruf ohne apSollMu.
func airplaySollSpeichern() {
	apSollMu.Lock()
	soll, bis, ref, la, lr, vol := apSoll, apBis, apRef, apLokalAus, apLokalRef, apVol
	apSollMu.Unlock()
	airplayStandAendern(func(s *airplayStand) {
		s.Soll, s.Ref, s.LokalAus, s.LokalRef, s.Vol = soll, ref, la, lr, vol
		s.Bis = ""
		if !bis.IsZero() {
			s.Bis = bis.UTC().Format(time.RFC3339)
		}
	})
}

// airplayLokalAus: an Bord ohne Verbindung zu KAI „Zurück zum Zeitplan“ bzw. „AirPlay beenden“ (oder eine andere
// Quelle) gewählt → Empfänger aus, bis KAI neu steuert. Ohne gewähltes AirPlay ändert sich nichts.
func (a *App) airplayLokalAus() {
	if !airplayLokalAusMerken() {
		return
	}
	airplaySollSpeichern()
	logEvent("info", "AirPlay an Bord beendet (ohne KAI) — Empfänger aus, bis KAI neu steuert")
	a.airplayPruefen()
}

// airplayLokalAusMerken (rein, testbar): true = AirPlay war gewählt und ist jetzt an Bord beendet.
func airplayLokalAusMerken() bool {
	apSollMu.Lock()
	defer apSollMu.Unlock()
	if apSoll == nil || !*apSoll || apLokalAus {
		return false
	}
	apLokalAus, apLokalRef = true, apRef
	return true
}

func airplayLokalBeendet() bool {
	apSollMu.Lock()
	defer apSollMu.Unlock()
	return apLokalAus
}

// airplayLokalRef: welche Steuerung aus KAI an Bord beendet wurde — KAI hebt sie damit nach dem Wiederverbinden auf.
func airplayLokalRef() string {
	apSollMu.Lock()
	defer apSollMu.Unlock()
	if !apLokalAus {
		return ""
	}
	return apLokalRef
}

// airplaySollSetzen: Soll-Zustand aus Herzschlag/Auftrags-Nachfrage übernehmen und, wenn sich der wirksame
// Zustand ändert, den Empfänger an- bzw. abschalten. Fehlt die Angabe (nil, ältere KAI), wird der gespeicherte
// Stand verworfen — er darf nicht ewig weiter gelten. Ein an Bord beendetes AirPlay bleibt aus, bis KAI neu
// steuert: AirPlay nicht mehr gewählt oder eine andere Steuerung (ref).
func (a *App) airplaySollSetzen(soll *bool, bis, ref string, vol *int) {
	if !istMedienRolle(a.getCfg().Rolle) {
		return
	}
	neu := airplaySollUebernehmen(soll, bis, ref)
	if airplayVolUebernehmen(vol) {
		neu = true
		a.airplayLautstaerkePruefen()
	}
	if neu {
		airplaySollSpeichern()
	}
	a.airplayPruefen()
}

// airplayVolUebernehmen (rein, testbar): Lautstärke aus KAI (0–100) übernehmen; true = geändert. nil (ältere KAI) =
// keine Angabe: der Ausgang bleibt während AirPlay wie bisher auf 100 %.
func airplayVolUebernehmen(vol *int) bool {
	var v *int
	if vol != nil {
		x := *vol
		if x < 0 {
			x = 0
		}
		if x > 100 {
			x = 100
		}
		v = &x
	}
	apSollMu.Lock()
	defer apSollMu.Unlock()
	gleich := (apVol == nil && v == nil) || (apVol != nil && v != nil && *apVol == *v)
	apVol = v
	return !gleich
}

// airplayLokaleLautstaerke: an Bord „Lautstärke“ gewählt (Schiffsterminal ohne Netz bzw. Bedienseite) — läuft gerade
// AirPlay-Bordmusik, gilt der Wert sofort für den Ausgang. Steht die Verbindung, schickt KAI mit dem nächsten Abgleich
// (≤ 10 s) seinen Wert; das Schiffsterminal geht online ohnehin über KAI.
func (a *App) airplayLokaleLautstaerke(v any) {
	n, ok := lautstaerkeAus(v)
	if !ok || a.getCfg().Rolle != "audio" {
		return
	}
	if airplayVolUebernehmen(&n) {
		airplaySollSpeichern()
		a.airplayLautstaerkePruefen()
	}
}

// lautstaerkeAus (rein, testbar): Wert eines Bedien-Befehls (Zahl oder Text) als 0–100.
func lautstaerkeAus(v any) (int, bool) {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case string:
		p, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
		f = p
	default:
		return 0, false
	}
	if f != f { // NaN
		return 0, false
	}
	n := int(f + 0.5)
	if n < 0 {
		n = 0
	}
	if n > 100 {
		n = 100
	}
	return n, true
}

// airplayAusgangWert (rein, testbar): Wert für „wpctl set-volume“ während AirPlay-Bordmusik — die Lautstärke aus KAI in
// Prozent, ohne Angabe 100 %.
func airplayAusgangWert(vol *int) string {
	if vol == nil {
		return "100%"
	}
	return strconv.Itoa(*vol) + "%"
}

// airplayLautstaerkePruefen: läuft AirPlay-Bordmusik gerade, den Ausgang auf die Lautstärke aus KAI stellen (das iPhone
// regelt nur darunter). Wirkt beim nächsten Abgleich nach einer Änderung in KAI (≤ 10 s).
func (a *App) airplayLautstaerkePruefen() {
	cfg := a.getCfg()
	if cfg.Rolle != "audio" {
		return
	}
	apSollMu.Lock()
	aktiv := apAktiv != nil && *apAktiv
	vol := apVol
	apSollMu.Unlock()
	if aktiv {
		go airplayAusgangSetzen(vol)
	}
}

// airplayAusgangSetzen: Standard-Ausgang (PipeWire) auf die AirPlay-Lautstärke stellen; vol nil = 100 % (wie vor 0.1.165).
func airplayAusgangSetzen(vol *int) {
	u := desktopUser()
	if exec.Command("pgrep", "-u", strconv.Itoa(u.uid), "-x", "pipewire").Run() != nil {
		return
	}
	w := airplayAusgangWert(vol)
	if _, err := alsNutzer(u, "wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", w); err != nil {
		logEvent("warn", "AirPlay (Bordmusik): Lautstärke "+w+" nicht gesetzt: "+err.Error())
		return
	}
	apSollMu.Lock()
	if vol == nil {
		apVolAusg = nil
	} else {
		x := *vol
		apVolAusg = &x
	}
	apSollMu.Unlock()
	logEvent("info", "AirPlay (Bordmusik): Ausgang auf "+w+" (Lautstärke aus KAI)")
}

// airplayAusgangZurueck: nach dem Ende von AirPlay den Ausgang wieder auf 100 % — die eigene Bordmusik regelt ihre
// Lautstärke selbst im Player (Zeitplan, Regler, Obergrenze).
func airplayAusgangZurueck() {
	apSollMu.Lock()
	gesetzt := apVolAusg != nil
	apSollMu.Unlock()
	if !gesetzt {
		return
	}
	u := desktopUser()
	if _, err := alsNutzer(u, "wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", "1.0"); err == nil {
		apSollMu.Lock()
		apVolAusg = nil
		apSollMu.Unlock()
		logEvent("info", "AirPlay (Bordmusik) beendet: Ausgang wieder auf 100 %")
	}
}

// airplaySollUebernehmen (rein, testbar): neuen Soll-Stand übernehmen; true = geändert (speichern).
func airplaySollUebernehmen(soll *bool, bis, ref string) bool {
	apSollMu.Lock()
	defer apSollMu.Unlock()
	if soll == nil {
		neu := apSoll != nil || apLokalAus
		apSoll, apBis, apRef, apLokalAus, apLokalRef = nil, time.Time{}, "", false, ""
		return neu
	}
	var t time.Time
	if p, err := time.Parse(time.RFC3339, bis); err == nil {
		t = p
	}
	v := *soll
	lokalWeg := apLokalAus && (!v || ref != apLokalRef)
	if lokalWeg {
		apLokalAus, apLokalRef = false, ""
	}
	neu := apSoll == nil || *apSoll != v || !apBis.Equal(t) || apRef != ref || lokalWeg
	apSoll, apBis, apRef = &v, t, ref
	return neu
}

// airplayPruefen: Empfänger an/aus schalten, wenn der wirksame Zustand (erlaubt UND gewählt) vom zuletzt
// angewandten abweicht — auch, wenn die gewählte Dauer ohne Verbindung zu KAI abläuft.
func (a *App) airplayPruefen() {
	cfg := a.getCfg()
	if !istMedienRolle(cfg.Rolle) {
		return
	}
	// wie airplayAnwenden: erlaubt UND installiert UND gewählt — sonst stieße jede Nachfrage ein neues Anwenden an,
	// solange das Werkzeug fehlt (Prüfrunde 1)
	soll := cfg.Airplay.An && airplayBinaer(cfg.Rolle) && airplayGewaehlt(time.Now())
	apSollMu.Lock()
	anders := apAktiv == nil || *apAktiv != soll
	apSollMu.Unlock()
	if anders {
		go a.airplayAnwenden()
	}
}

func airplayPfad() string {
	if _, err := os.Stat("/etc/bordwaechter"); err == nil {
		return "/etc/bordwaechter/airplay.json"
	}
	return "airplay.json"
}

func ladeAirplayStand() airplayStand {
	var s airplayStand
	if b, err := os.ReadFile(airplayPfad()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// airplayStandAendern: airplay.json frisch lesen, ändern, schreiben — unter einer gemeinsamen Sperre. Sonst schrieb
// die minutenlange Einrichtung einen zu Beginn gelesenen Stand zurück und überschrieb Soll/Ref/„an Bord beendet“,
// die der Herzschlag inzwischen gespeichert hatte (Prüfrunde 2, L4).
var apDateiMu sync.Mutex

func airplayStandAendern(f func(*airplayStand)) {
	apDateiMu.Lock()
	defer apDateiMu.Unlock()
	s := ladeAirplayStand()
	f(&s)
	speichereAirplayStand(s)
}

func speichereAirplayStand(s airplayStand) {
	s.Am = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(s)
	_ = os.WriteFile(airplayPfad(), b, 0o600)
}

// airplayWerkzeug: Programm je Rolle. Bildschirm = Bild (uxplay), Bordmusik = Ton (shairport-sync).
func airplayWerkzeug(rolle string) string {
	if rolle == "audio" {
		return "shairport-sync"
	}
	return "uxplay"
}

// airplayDienst: Name des systemd-Dienstes je Rolle (uxplay als eigener Dienst, shairport-sync bringt seinen mit).
func airplayDienst(rolle string) string {
	if rolle == "audio" {
		return "bordwaechter-airplay-audio" // shairport-sync in der Desktop-Sitzung (PipeWire), nicht der Paket-Systemdienst
	}
	return "bordwaechter-airplay"
}

func airplayBinaer(rolle string) bool {
	_, err := exec.LookPath(airplayWerkzeug(rolle))
	return err == nil
}

func dienstLaeuft(dienst string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", dienst).Run() == nil
}

// airplayEinrichten (Befehl "airplay_setup"): Werkzeug je Rolle + avahi (mDNS) installieren, danach anwenden.
func (a *App) airplayEinrichten() {
	airplayMu.Lock()
	if airplayLauf {
		airplayMu.Unlock()
		return
	}
	airplayLauf = true
	airplayMu.Unlock()
	defer func() { airplayMu.Lock(); airplayLauf = false; airplayMu.Unlock() }()

	cfg := a.getCfg()
	if !istMedienRolle(cfg.Rolle) {
		logEvent("warn", "AirPlay einrichten nur in der Rolle Bildschirm/Bordmusik möglich")
		return
	}
	wz := airplayWerkzeug(cfg.Rolle)
	airplayStandAendern(func(s *airplayStand) { s.Phase, s.Werkzeug, s.Meldung = "laeuft", wz, wz+" installieren" })
	logEvent("info", "AirPlay einrichten: "+wz+" + avahi installieren")

	if err := lauf(10*time.Minute, "apt-get", "update"); err != nil {
		airplayStandAendern(func(s *airplayStand) { s.Phase, s.Meldung = "fehler", err.Error() })
		logEvent("error", "AirPlay: apt-get update fehlgeschlagen: "+err.Error())
		return
	}
	if err := lauf(30*time.Minute, "apt-get", "install", "-y", "avahi-daemon", wz); err != nil {
		airplayStandAendern(func(s *airplayStand) { s.Phase, s.Meldung = "fehler", err.Error() })
		logEvent("error", "AirPlay: Installation fehlgeschlagen: "+err.Error())
		return
	}
	airplayStandAendern(func(s *airplayStand) { s.Phase, s.Meldung = "fertig", "" })
	uxVerMu.Lock()
	uxVerAt = time.Time{} // Fassung neu lesen (frisch installiert)
	uxVerMu.Unlock()
	logEvent("info", "AirPlay: "+wz+" installiert")
	a.airplayAnwenden()
}

// airplayAnwenden: Empfänger je Rolle + Einstellung starten/stoppen. Beim Start, nach jedem Config-Abgleich und
// wenn sich die Wahl in KAI (AirPlay als Quelle) ändert.
func (a *App) airplayAnwenden() {
	apAnwMu.Lock()
	defer apAnwMu.Unlock()
	cfg := a.getCfg()
	if !istMedienRolle(cfg.Rolle) {
		return
	}
	dienst := airplayDienst(cfg.Rolle)
	ap := cfg.Airplay
	an := ap.An && airplayBinaer(cfg.Rolle) && airplayGewaehlt(time.Now())
	apSollMu.Lock()
	apAktiv = &an
	apSollMu.Unlock()
	// Nicht erlaubt, nicht gewählt oder noch nicht installiert → Empfänger stoppen (schadet nicht, wenn es ihn nicht gibt).
	if !an {
		_ = lauf(30*time.Second, "systemctl", "disable", "--now", dienst)
		if cfg.Rolle == "audio" {
			_ = lauf(30*time.Second, "systemctl", "disable", "--now", "shairport-sync") // auch den alten Paket-Systemdienst aus
			airplayAusgangZurueck()
		}
		return
	}
	name := strings.TrimSpace(ap.Name)
	if name == "" {
		name = "KAI-Bordgerät"
	}
	var err error
	if cfg.Rolle == "audio" {
		err = airplayShairport(name, ap.PinVerlangen, ap.Pin, cfg.MedienTon)
		if err == nil {
			apSollMu.Lock()
			vol := apVol
			apSollMu.Unlock()
			airplayAusgangSetzen(vol) // nach tonVorbereiten (100 %): Ausgang auf die Lautstärke aus KAI
		}
	} else {
		err = airplayUxplay(name, ap.PinVerlangen, ap.Pin, uxplayAufloesung(monitorModus(), cfg.DisplayRotate))
	}
	if err != nil {
		airplayStandAendern(func(s *airplayStand) { s.Phase, s.Meldung = "fehler", err.Error() })
		logEvent("error", "AirPlay anwenden fehlgeschlagen: "+err.Error())
		return
	}
	// ein früherer Fehler (z. B. PIN fehlte) ist behoben → nicht weiter als Fehler melden
	airplayStandAendern(func(s *airplayStand) {
		if s.Phase == "fehler" {
			s.Phase, s.Meldung = "fertig", ""
		}
	})
}

// uxplayVersion: installierte uxplay-Fassung („1.71.1“) aus „uxplay -h“, leer = unbekannt (10 Minuten zwischengespeichert,
// damit der Herzschlag nicht jedes Mal das Programm startet).
var (
	uxVerMu  sync.Mutex
	uxVerWas string
	uxVerAt  time.Time
)

func uxplayVersion() string {
	uxVerMu.Lock()
	defer uxVerMu.Unlock()
	if !uxVerAt.IsZero() && time.Since(uxVerAt) < 10*time.Minute {
		return uxVerWas
	}
	out, _ := exec.Command("uxplay", "-h").CombinedOutput()
	uxVerWas, uxVerAt = uxplayVersionAus(string(out)), time.Now()
	return uxVerWas
}

var uxVerMuster = regexp.MustCompile(`(?i)uxplay[ -]?v?(\d+)\.(\d+)(?:\.(\d+))?`)

// uxplayVersionAus (rein, testbar): Fassung aus der Hilfe-Ausgabe von uxplay.
func uxplayVersionAus(s string) string {
	m := uxVerMuster.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	v := m[1] + "." + m[2]
	if m[3] != "" {
		v += "." + m[3]
	}
	return v
}

// versionAbMin (rein): ist v (z. B. „1.71.1“) mindestens min („1.67“)? Unbekannt (leer) → true (aktuelle Images haben 1.71).
func versionAbMin(v, min string) bool {
	if v == "" {
		return true
	}
	a, b := strings.Split(v, "."), strings.Split(min, ".")
	for i := 0; i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x, _ = strconv.Atoi(a[i])
		}
		y, _ = strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return true
}

var pinVierstellig = regexp.MustCompile(`^\d{4}$`)

var modusMuster = regexp.MustCompile(`^(\d{3,5})x(\d{3,5})`)
var aufloesungGenau = regexp.MustCompile(`^\d{3,5}x\d{3,5}$`)

// monitorModus: bevorzugte Auflösung des angeschlossenen Monitors („1920x1080“) — erste Zeile von
// /sys/class/drm/card*-*/modes eines verbundenen Ausgangs; leer = kein Monitor bzw. unbekannt.
func monitorModus() string {
	files, _ := filepath.Glob("/sys/class/drm/card*-*/status")
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || strings.TrimSpace(string(b)) != "connected" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(f), "modes")); err == nil {
			if z := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)[0]; modusMuster.MatchString(z) {
				return z
			}
		}
	}
	return ""
}

// uxplayAufloesung (rein, testbar): die Auflösung, die uxplay beim iPhone anfragt (`-s BxH`). Aus dem Monitor-Modus,
// höchstens 1920×1080 (4K bräuchte H.265, das Gerät dekodiert H.264 in Software — ein 4K-Fernseher skaliert selbst hoch),
// beim hochkant gedrehten Monitor (left/right) vertauscht. Leer = uxplay-Vorgabe (1920×1080).
func uxplayAufloesung(modus, drehung string) string {
	m := modusMuster.FindStringSubmatch(strings.TrimSpace(modus))
	if m == nil {
		return ""
	}
	w, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	if w <= 0 || h <= 0 {
		return ""
	}
	if w > 1920 || h > 1080 { // auf 1920×1080 einpassen, Seitenverhältnis bleibt
		f := minF(1920/float64(w), 1080/float64(h))
		w, h = int(float64(w)*f)/2*2, int(float64(h)*f)/2*2
	}
	if drehung == "left" || drehung == "right" {
		w, h = h, w
	}
	return strconv.Itoa(w) + "x" + strconv.Itoa(h)
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// uxplayArgs (rein, testbar): Aufruf für uxplay. Vollbild (`-fs`; vorher erschien nur ein kleines Fenster), höchstens
// 30 Bilder/s (`-fps 30`), Auflösung des Monitors (`-s BxH`, s. uxplayAufloesung; leer = uxplay-Vorgabe). Mit PIN: die feste vierstellige PIN aus KAI (`-pin nnnn`, uxplay ab 1.67) — uxplay zeigt eine
// PIN nicht am Schirm, sondern nur in seinem Protokoll; deshalb steht sie in KAI, wo AirPlay eingeschaltet wird. Ohne
// gültige PIN oder mit zu alter Fassung startet der Empfänger NICHT (Fehler) — nie stillschweigend ohne PIN.
func uxplayArgs(name string, pinVerlangen bool, pin, version, aufloesung string) (string, error) {
	args := "-n " + schlangeArg(name) + " -fs -fps 30"
	if aufloesungGenau.MatchString(aufloesung) {
		args += " -s " + aufloesung
	}
	if !pinVerlangen {
		return args, nil
	}
	if !versionAbMin(version, "1.67") {
		return "", fmt.Errorf("uxplay %s kann keine feste PIN (ab 1.67) — in KAI „PIN verlangen“ abschalten oder das Gerät neu aufsetzen", version)
	}
	pin = strings.TrimSpace(pin)
	if !pinVierstellig.MatchString(pin) {
		return "", fmt.Errorf("für den Bildschirm braucht AirPlay eine vierstellige PIN — in KAI unter Schiffe & Landestellen → Gerät → AirPlay eintragen")
	}
	return args + " -pin " + pin, nil
}

// airplayUxplay: uxplay als systemd-Dienst in der Desktop-Sitzung (Wayland) des Auto-Login-Nutzers.
// ⚠️ Display-Umgebung je Image zu prüfen (s. Kopf).
func airplayUxplay(name string, pinVerlangen bool, pin, aufloesung string) error {
	u := desktopUser()
	rt := "/run/user/" + strconv.Itoa(u.uid)
	args, err := uxplayArgs(name, pinVerlangen, pin, uxplayVersion(), aufloesung)
	if err != nil {
		// nicht mit dem alten Aufruf weiterlaufen lassen (z. B. ohne PIN, obwohl PIN verlangt ist)
		_ = lauf(30*time.Second, "systemctl", "disable", "--now", "bordwaechter-airplay")
		return err
	}
	unit := "[Unit]\n" +
		"Description=KAI AirPlay-Empfaenger (uxplay)\n" +
		"After=graphical.target network-online.target\n" +
		"[Service]\n" +
		"User=" + u.name + "\n" +
		"Environment=XDG_RUNTIME_DIR=" + rt + "\n" +
		"Environment=WAYLAND_DISPLAY=wayland-0\n" +
		"Environment=DBUS_SESSION_BUS_ADDRESS=unix:path=" + rt + "/bus\n" +
		"ExecStart=/usr/bin/uxplay " + args + "\n" +
		"Restart=always\nRestartSec=5\n" +
		"[Install]\nWantedBy=graphical.target\n"
	if err := os.WriteFile(airplayUnit, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("Dienst schreiben: %w", err)
	}
	_ = lauf(30*time.Second, "systemctl", "daemon-reload")
	if err := lauf(30*time.Second, "systemctl", "enable", "--now", "bordwaechter-airplay"); err != nil {
		return err
	}
	// Bei Änderung neu starten, damit Name/PIN wirken.
	_ = lauf(30*time.Second, "systemctl", "restart", "bordwaechter-airplay")
	logEvent("info", "AirPlay (Bildschirm): uxplay läuft als „"+name+"“")
	return nil
}

// airplayShairport: shairport-sync in der DESKTOP-SITZUNG über PipeWire — denselben Weg wie die normale
// Bordmusik (Chromium → PipeWire-Pulse). Der Paket-Systemdienst spielte auf den ALSA-Standard (oft HDMI) und
// war auf der ELA still (live geprüft Friedrichshafen 2026-11-16: iPad verbindet, aber kein Ton). Wir legen
// den Ausgang auf dieselbe Standard-Senke wie die Bordmusik (tonVorbereiten: „analog"/„hdmi" laut KAI) und
// starten shairport als Desktop-Nutzer mit output_backend „pa".
func airplayShairport(name string, pinVerlangen bool, pin, ton string) error {
	if ton == "" {
		ton = "analog"
	}
	tonVorbereiten(ton) // Standard-PipeWire-Senke wählen (analog/HDMI), entstummen, laut stellen
	pw := ""
	if pinVerlangen && pin != "" {
		pw = "  password = " + shairportStr(pin) + ";\n"
	}
	conf := "// von KAI geschrieben (AirPlay-Einstellung des Bordgeraets) -- nicht von Hand aendern\n" +
		"general =\n{\n" +
		"  name = " + shairportStr(name) + ";\n" +
		"  output_backend = \"pa\";\n" + // über PipeWire-Pulse an die Standard-Senke der Desktop-Sitzung
		pw +
		"};\n"
	if err := os.WriteFile("/etc/shairport-sync.conf", []byte(conf), 0o644); err != nil {
		return fmt.Errorf("shairport-sync.conf schreiben: %w", err)
	}
	// Alten Paket-Systemdienst (ALSA-Standard) abschalten — wir fahren shairport in der Sitzung.
	_ = lauf(30*time.Second, "systemctl", "disable", "--now", "shairport-sync")
	u := desktopUser()
	rt := "/run/user/" + strconv.Itoa(u.uid)
	unit := "[Unit]\n" +
		"Description=KAI AirPlay-Empfaenger (shairport-sync, Bordmusik)\n" +
		"After=network-online.target\n" +
		"[Service]\n" +
		"User=" + u.name + "\n" +
		"Environment=XDG_RUNTIME_DIR=" + rt + "\n" +
		"Environment=DBUS_SESSION_BUS_ADDRESS=unix:path=" + rt + "/bus\n" +
		"ExecStart=/usr/bin/shairport-sync -c /etc/shairport-sync.conf\n" +
		"Restart=always\nRestartSec=5\n" +
		"[Install]\nWantedBy=multi-user.target\n"
	if err := os.WriteFile(airplayAudioUnit, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("Dienst schreiben: %w", err)
	}
	_ = lauf(30*time.Second, "systemctl", "daemon-reload")
	if err := lauf(30*time.Second, "systemctl", "enable", "--now", "bordwaechter-airplay-audio"); err != nil {
		return err
	}
	_ = lauf(30*time.Second, "systemctl", "restart", "bordwaechter-airplay-audio")
	logEvent("info", "AirPlay (Bordmusik): shairport-sync (PipeWire/"+ton+") läuft als „"+name+"“")
	return nil
}

// schlangeArg: ein Argument für die ExecStart-Zeile in Anführungszeichen (systemd-tauglich, keine Shell).
func schlangeArg(s string) string {
	return "\"" + strings.ReplaceAll(s, "\"", "'") + "\""
}

// shairportStr: Zeichenkette für die shairport-sync-Konfig (eigene Anführungszeichen, Backslash/Quote entschärft).
func shairportStr(s string) string {
	s = strings.ReplaceAll(s, "\\", "")
	s = strings.ReplaceAll(s, "\"", "'")
	return "\"" + s + "\""
}

// airplayZustand: Stand für den Herzschlag (installiert/läuft/Name/Werkzeug + Phase/Meldung aus der Einrichtung).
func (a *App) airplayZustand() map[string]any {
	cfg := a.getCfg()
	if !istMedienRolle(cfg.Rolle) {
		return nil
	}
	s := ladeAirplayStand()
	wz := airplayWerkzeug(cfg.Rolle)
	return map[string]any{
		"installiert": airplayBinaer(cfg.Rolle),
		"laeuft":      dienstLaeuft(airplayDienst(cfg.Rolle)),
		"aktiv":       false, // ob gerade ein iPad verbunden ist, meldet die erste Fassung noch nicht
		"werkzeug":    wz,
		"name":        strings.TrimSpace(cfg.Airplay.Name),
		"gewaehlt":    airplayGewaehlt(time.Now()), // in KAI als Quelle gewählt (ab 0.1.135)
		"lokal_aus":   airplayLokalBeendet(),       // an Bord ohne KAI beendet (bis KAI neu steuert)
		"lokal_ref":   airplayLokalRef(),           // … und zwar diese Steuerung (KAI hebt sie auf)
		"phase":       s.Phase,
		"meldung":     s.Meldung,
		"version":     airplayWerkzeugVersion(cfg.Rolle), // ab 0.1.165: z. B. uxplay 1.71.1 (PIN ab 1.67)
	}
}

// airplayWerkzeugVersion: Fassung des Empfängers für KAI — nur uxplay (dort hängt die PIN daran), sonst leer.
func airplayWerkzeugVersion(rolle string) string {
	if rolle == "audio" || !airplayBinaer(rolle) {
		return ""
	}
	return uxplayVersion()
}
