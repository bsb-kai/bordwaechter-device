package main

// KAI-Adresse aus der Ferne umstellen (ab KAI-Bordgerät 0.1.179; 2026-12-19: die Testumgebung zieht von
// https://kai.beispiel.de/test auf https://kai-test.beispiel.de — die Geräte sollen umziehen, ohne dass jemand an Bord/vor Ort ist).
// Gilt für alle Rollen (Bordwächter, Bildschirm, Bordmusik, Anzeigerwächter).
// KAI setzt unter Monitoring → Schiffe & Landestellen → Gerät → „KAI-Adresse“ eine neue Adresse; die Herzschlag-Antwort
// trägt sie (`kai_adresse_neu` + Stempel `kai_adresse_neu_at`). Regel (gleich gebaut wie im KAI-Kiosk, kaiadresse.go dort):
//   1. <neu>/api/ping muss 200 liefern (10 s) — sonst bleibt alles, Protokollzeile, neuer Versuch frühestens nach 10 Min.
//   2. Adresse in der Konfiguration ersetzen, alte als Rückfall merken (kai-adresse.json neben der config.json), sofort ein
//      Herzschlag über die neue Adresse. Alle Wege zu KAI (Herzschlag, Telemetrie, Sensoren, Anzeiger-Telegramme …) nehmen
//      den neuen KaiClient; Bildschirm/Bordmusik: Chromium-Freigabe für die neue Herkunft, Abspielseite neu öffnen.
//   3. Nimmt die neue Adresse den Schlüssel 10 Min. lang nicht an (401/403 bzw. kein 200), zurück zur alten Adresse und
//      „zurückgefallen“ an KAI melden. Dieselbe Adresse mit demselben Stempel wird nicht erneut versucht — erst, wenn KAI sie
//      neu setzt (neuer Stempel) oder eine andere vorgibt.
// Der Herzschlag nennt die eigene Adresse (`kai_adresse.aktuell`); daran erkennt KAI die gelungene Umstellung.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	adresseProbezeit   = 10 * time.Minute // so lange darf die neue Adresse den Schlüssel ablehnen, dann Rückfall
	adressePingAbstand = 10 * time.Minute // nach fehlgeschlagenem Ping frühestens dann erneut prüfen
)

type adresseRueckfall struct {
	URL   string    `json:"url"`
	KaiAt string    `json:"kai_at"`
	At    time.Time `json:"at"`
	Grund string    `json:"grund"`
}

// kaiAdresseStand: alles, was das Gerät zur Umstellung weiß (Datei kai-adresse.json, übersteht einen Neustart).
type kaiAdresseStand struct {
	Alt             string            `json:"alt,omitempty"`    // Rückfall-Adresse (vor der Umstellung)
	Neu             string            `json:"neu,omitempty"`    // umgestellt auf (leer = keine Umstellung offen)
	KaiAt           string            `json:"kai_at,omitempty"` // Stempel aus KAI zur Umstellung
	UmgestelltAt    time.Time         `json:"umgestellt_at,omitempty"`
	Bestaetigt      bool              `json:"bestaetigt"` // die neue Adresse hat den Schlüssel angenommen (200)
	ErsterFehler    time.Time         `json:"erster_fehler,omitempty"`
	LetzterFehler   string            `json:"letzter_fehler,omitempty"`
	VersuchtURL     string            `json:"versucht_url,omitempty"` // zuletzt umgestellt auf …
	VersuchtKaiAt   string            `json:"versucht_kai_at,omitempty"`
	PingFehlerURL   string            `json:"ping_fehler_url,omitempty"`
	PingFehlerAt    time.Time         `json:"ping_fehler_at,omitempty"`
	Zurueckgefallen *adresseRueckfall `json:"zurueckgefallen,omitempty"`
}

// adresseNorm: Adresse ohne Leerzeichen und ohne Schrägstrich am Ende (Vergleich und Speichern). Rein.
func adresseNorm(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }

// adresseGueltig: https://…, http nur für 127.0.0.1/localhost (Prüfungen); ohne Anmeldedaten, ?… und #…. Rein.
func adresseGueltig(s string) bool {
	u, err := url.Parse(adresseNorm(s))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	h := u.Hostname()
	return u.Scheme == "https" || (u.Scheme == "http" && (h == "127.0.0.1" || h == "localhost"))
}

// adresseSollVersuchen: soll das Gerät die von KAI vorgegebene Adresse jetzt prüfen und umstellen? Rein, testbar.
func adresseSollVersuchen(st *kaiAdresseStand, aktuell, neu, kaiAt string, jetzt time.Time) bool {
	neu = adresseNorm(neu)
	if neu == "" || !adresseGueltig(neu) || neu == adresseNorm(aktuell) {
		return false
	}
	if st.VersuchtURL == neu && st.VersuchtKaiAt == kaiAt {
		return false // genau diese Vorgabe lief schon (umgestellt oder zurückgefallen) — erst ein neuer Stempel aus KAI
	}
	if st.PingFehlerURL == neu && jetzt.Sub(st.PingFehlerAt) < adressePingAbstand {
		return false
	}
	return true
}

// adressePingFehler: die neue Adresse antwortete nicht mit 200 — nichts umstellen, später erneut. Rein.
func adressePingFehler(st *kaiAdresseStand, neu string, jetzt time.Time) {
	st.PingFehlerURL, st.PingFehlerAt = adresseNorm(neu), jetzt
}

// adresseUmgestellt: Ping war gut — Stand für die Probezeit. Rein.
func adresseUmgestellt(st *kaiAdresseStand, alt, neu, kaiAt string, jetzt time.Time) {
	st.Alt, st.Neu, st.KaiAt = adresseNorm(alt), adresseNorm(neu), kaiAt
	st.UmgestelltAt, st.Bestaetigt, st.ErsterFehler, st.LetzterFehler = jetzt, false, time.Time{}, ""
	st.VersuchtURL, st.VersuchtKaiAt = adresseNorm(neu), kaiAt
	st.PingFehlerURL, st.PingFehlerAt = "", time.Time{}
	st.Zurueckgefallen = nil
}

// adresseNachHerzschlag: Ergebnis eines Herzschlags in der Probezeit verbuchen (code 0 = keine Antwort). true = zurück
// zur alten Adresse (10 Min. ohne Annahme). Nach der ersten Annahme (200) gelten Ausfälle als normaler Ausfall. Rein.
func adresseNachHerzschlag(st *kaiAdresseStand, code int, fehler string, jetzt time.Time) bool {
	if st.Neu == "" || st.Bestaetigt {
		return false
	}
	if code == 200 {
		st.Bestaetigt, st.ErsterFehler, st.LetzterFehler = true, time.Time{}, ""
		return false
	}
	if fehler == "" {
		fehler = fmt.Sprintf("KAI antwortet %d", code)
		if code == 401 || code == 403 {
			fehler += " (Schlüssel nicht angenommen)"
		}
	}
	st.LetzterFehler = fehler
	if st.ErsterFehler.IsZero() {
		st.ErsterFehler = jetzt
	}
	return jetzt.Sub(st.ErsterFehler) >= adresseProbezeit && st.Alt != ""
}

// adresseZurueck: Rückfall eintragen; liefert die alte Adresse. Rein.
func adresseZurueck(st *kaiAdresseStand, jetzt time.Time) string {
	alt := st.Alt
	st.Zurueckgefallen = &adresseRueckfall{URL: st.Neu, KaiAt: st.KaiAt, At: jetzt, Grund: st.LetzterFehler}
	st.Alt, st.Neu, st.KaiAt, st.Bestaetigt, st.ErsterFehler = "", "", "", false, time.Time{}
	return alt
}

// adresseMeldung: Block `kai_adresse` im Herzschlag. Rein.
func adresseMeldung(st *kaiAdresseStand, aktuell string) map[string]any {
	m := map[string]any{"aktuell": adresseNorm(aktuell)}
	if st.Alt != "" {
		m["vorher"] = st.Alt
	}
	if !st.UmgestelltAt.IsZero() {
		m["umgestellt_at"] = st.UmgestelltAt.UTC().Format(time.RFC3339)
	}
	if z := st.Zurueckgefallen; z != nil {
		m["zurueckgefallen"] = map[string]any{"url": z.URL, "kai_at": z.KaiAt, "at": z.At.UTC().Format(time.RFC3339), "grund": z.Grund}
	}
	return m
}

// ---------------------------------------------------------------------------------------------
// Datei und Ablauf am Gerät
// ---------------------------------------------------------------------------------------------

var (
	adrMu      sync.Mutex
	adrStand   kaiAdresseStand
	adrGeladen bool
	adrLaeuft  sync.Mutex // höchstens eine Prüfung/Umstellung zur Zeit
)

func adressePfad() string { return filepath.Join(filepath.Dir(configPath()), "kai-adresse.json") }

// adresseLesen: Kopie des Stands (beim ersten Aufruf aus der Datei).
func adresseLesen() kaiAdresseStand {
	adrMu.Lock()
	defer adrMu.Unlock()
	if !adrGeladen {
		adrGeladen = true
		if b, err := os.ReadFile(adressePfad()); err == nil {
			_ = json.Unmarshal(b, &adrStand)
		}
	}
	return adrStand
}

func adresseSchreiben(st kaiAdresseStand) {
	adrMu.Lock()
	adrStand, adrGeladen = st, true
	adrMu.Unlock()
	if b, err := json.MarshalIndent(st, "", "  "); err == nil {
		_ = os.WriteFile(adressePfad(), b, 0o600)
	}
}

// kaiAdresseMeldung: Block `kai_adresse` im Herzschlag (kai.go Hello).
func kaiAdresseMeldung(aktuell string) map[string]any {
	st := adresseLesen()
	return adresseMeldung(&st, aktuell)
}

// adressePing: GET <neu>/api/ping, nur 200 zählt. In Prüfungen ersetzt.
var adressePing = func(neu string) error {
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(adresseNorm(neu) + "/api/ping")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("antwortet %d", resp.StatusCode)
	}
	return nil
}

// Sofort-Herzschlag (heartbeatLoop wartet sonst 60 s).
var herzschlagJetzt = make(chan struct{}, 1)

func herzschlagAnstossen() {
	select {
	case herzschlagJetzt <- struct{}{}:
	default:
	}
}

// browserNeuFuerAdresse: Bildschirm/Bordmusik mit Monitor — Kiosk-Browser beenden; anzeigeNachholen (bordmusikLoop, 15 s)
// startet ihn mit der Abspielseite der neuen Adresse neu. Bordmusik ohne Monitor merkt die neue Adresse selbst
// (bordmusikZiel ≠ ziel). In Prüfungen ersetzt.
var browserNeuFuerAdresse = func(c *Config) {
	if !istMedienRolle(c.Rolle) {
		return // Bordwächter/Anzeigerwächter: der Browser zeigt nur lokale Seiten (127.0.0.1:8090)
	}
	writeChromiumPolicy() // „Zugriff aufs lokale Netz“ für die neue KAI-Herkunft
	if browserLaeuft() {
		_ = exec.Command("pkill", "-f", "chromi.*--kiosk").Run()
		anzeigeVersucht = time.Time{}
	}
}

// adresseEinsetzen: KAI-Adresse in der Konfiguration ersetzen; neuer KaiClient für alle Wege zu KAI.
func (a *App) adresseEinsetzen(u string) error {
	a.mu.Lock()
	n := *a.cfg
	a.mu.Unlock()
	n.KaiBaseURL = adresseNorm(u)
	if err := saveConfig(&n); err != nil {
		return err
	}
	a.mu.Lock()
	a.cfg = &n
	a.kai = newKaiClient(n.KaiBaseURL, n.EdgeToken)
	a.mu.Unlock()
	if a.eng != nil {
		a.eng.SetConfig(&n, a.getKai())
	}
	go browserNeuFuerAdresse(&n)
	return nil
}

// kaiAdresseVorgabe: Herzschlag-Antwort trägt eine neue Adresse (bzw. keine → ein alter Rückfall-Vermerk wird verworfen).
func (a *App) kaiAdresseVorgabe(neu, kaiAt string) {
	if strings.TrimSpace(neu) == "" {
		if st := adresseLesen(); st.Zurueckgefallen != nil {
			st.Zurueckgefallen = nil
			adresseSchreiben(st)
		}
		return
	}
	if !adrLaeuft.TryLock() {
		return
	}
	defer adrLaeuft.Unlock()
	st := adresseLesen()
	aktuell := a.getCfg().KaiBaseURL
	jetzt := time.Now()
	if !adresseSollVersuchen(&st, aktuell, neu, kaiAt, jetzt) {
		return
	}
	if err := adressePing(neu); err != nil {
		adressePingFehler(&st, neu, jetzt)
		adresseSchreiben(st)
		logEvent("warn", fmt.Sprintf("KAI-Adresse aus KAI: %s nicht erreichbar (/api/ping: %v) — Adresse bleibt %s, neuer Versuch frühestens in 10 Min.", adresseNorm(neu), err, adresseNorm(aktuell)))
		return
	}
	adresseUmgestellt(&st, aktuell, neu, kaiAt, jetzt)
	adresseSchreiben(st)
	if err := a.adresseEinsetzen(neu); err != nil {
		logEvent("error", "KAI-Adresse aus KAI nicht gespeichert: "+err.Error())
		return
	}
	logEvent("info", fmt.Sprintf("KAI-Adresse aus KAI umgestellt: %s → %s (Rückfall auf die alte, wenn die neue den Schlüssel 10 Min. lang nicht annimmt)", adresseNorm(aktuell), adresseNorm(neu)))
	herzschlagAnstossen()
}

// kaiAdresseErgebnis: nach jedem Herzschlag (code 0 = keine Antwort). In der Probezeit ggf. zurück zur alten Adresse.
func (a *App) kaiAdresseErgebnis(code int, fehler string) {
	st := adresseLesen()
	if st.Neu == "" || st.Bestaetigt {
		return
	}
	zurueck := adresseNachHerzschlag(&st, code, fehler, time.Now())
	if !zurueck {
		adresseSchreiben(st)
		if st.Bestaetigt {
			logEvent("info", "KAI-Adresse "+st.Neu+": Schlüssel angenommen — Umstellung abgeschlossen")
		}
		return
	}
	neu, grund := st.Neu, st.LetzterFehler
	alt := adresseZurueck(&st, time.Now())
	adresseSchreiben(st)
	if err := a.adresseEinsetzen(alt); err != nil {
		logEvent("error", "Rückfall auf die alte KAI-Adresse nicht gespeichert: "+err.Error())
		return
	}
	logEvent("warn", fmt.Sprintf("KAI-Adresse: %s nimmt den Schlüssel seit 10 Min. nicht an (%s) — zurück auf %s", neu, grund, alt))
	herzschlagAnstossen()
}

// adresseVonHand: KAI-Adresse auf der Geräteseite bzw. beim Koppeln geändert — eine offene Umstellung gilt nicht mehr
// (sonst fiele das Gerät später auf eine Adresse zurück, die jemand bewusst verlassen hat).
func adresseVonHand() {
	st := adresseLesen()
	if st.Neu == "" && st.Alt == "" && st.Zurueckgefallen == nil {
		return
	}
	st.Alt, st.Neu, st.KaiAt, st.Bestaetigt, st.ErsterFehler, st.Zurueckgefallen = "", "", "", false, time.Time{}, nil
	adresseSchreiben(st)
}

// adresseFuerSeite: Anzeige auf der Geräteseite.
func adresseFuerSeite() map[string]any {
	st := adresseLesen()
	m := map[string]any{}
	if !st.UmgestelltAt.IsZero() {
		m["umgestellt_at"] = st.UmgestelltAt.Format(time.RFC3339)
		m["probezeit"] = st.Neu != "" && !st.Bestaetigt
		m["vorher"] = st.Alt
	}
	if z := st.Zurueckgefallen; z != nil {
		m["zurueckgefallen"] = map[string]any{"url": z.URL, "at": z.At.Format(time.RFC3339), "grund": z.Grund}
	}
	return m
}
