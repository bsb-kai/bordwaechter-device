package main

// Batteriespeicher Marstek Venus E v3 (ab KAI-Bordgerät 0.1.167, Peter 2026-12-08, Klick-Dummy „Batteriespeicher (Marstek)“
// Fassung 2; MF-FRIEDRICHSHAFEN, Batterie 192.168.82.200, Unit 1). Nur aktiv, wenn KAI eine Einrichtung liefert
// (POST /api/edge/batterie → config.aktiv) — ältere KAI kennen die Route nicht (404), dann tut das Gerät nichts.
//
//   • Lesen im eingestellten Takt (Vorgabe 30 s), Werte in eine Warteschlange (Platte, übersteht Neustart), nachgeliefert
//     wie beim Smartmeter: online jeder Satz, ohne Netz nur alle 5 Min. einer; Messzeit erst, wenn die Uhr abgeglichen ist.
//   • Befehle aus KAI kommen mit der Antwort derselben Meldung (alle 10 s): Einstellungen schreiben (danach Ist-Wert lesen
//     und zurückmelden), Laden/Entladen erzwingen, Erzwingen beenden, Neustart.
//   • Erzwingen: das GERÄT beendet es selbst nach Ablauf — auch ohne Verbindung zu KAI. Der Ablauf liegt in einer Datei
//     (übersteht einen Neustart); danach Standby (42010 = 0) und Fernsteuerung aus (42000 = 21947).
//
// Register laut HA-Integration ViperRNMC/marstek_venus_modbus (MIT), main ce18f577, components.py / select.py / switch.py /
// button.py / number.py / README (Spalte e_v3) — dieselbe Tabelle steht in server/src/batteriespeicher.js:
//   34002 Ladestand ×0,1 %       30001 Batterieleistung W (int16)   30100 Spannung ×0,01 V   35000 Temperatur innen ×0,1 °C
//   43000 Betriebsart 0/1/2      44002/44003 höchste Lade-/Entladeleistung W (0–2500)      41200 Notstrom (0 = an, 1 = aus)
//   42000 RS485-Steuerung (an 21930, aus 21947)   42010 Erzwingen (0 Standby, 1 Laden, 2 Entladen)
//   42011 Laden/Entladen bis % (12–100)   42020/42021 Lade-/Entladeleistung beim Erzwingen W (0–2500)   41000 Neustart (21930)
// ⚠️ Lade-/Entlade-Abschaltung (44000/44001) steht in der Quelle nur für Venus E v1/v2 — für v3 hier bewusst NICHT.
// Gelesen wird mit Function Code 0x03 (wie die Diagnose 0.1.166, die den Ladestand am 07.12.2026 so gelesen hat).

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type mkConfig struct {
	Aktiv   bool   `json:"aktiv"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Unit    int    `json:"unit"`
	TaktSek int    `json:"takt_sek"`
	Modell  string `json:"modell"`
	Mac     string `json:"mac,omitempty"` // ab 0.1.177: Adresse per MAC wiederfinden (macsuche.go); ältere KAI schicken keine
}
type mkWert struct {
	M    string  `json:"m"`
	Wert float64 `json:"wert"`
	At   string  `json:"at,omitempty"`
}
type mkBefehl struct {
	ID    int             `json:"id"`
	Art   string          `json:"art"`
	Daten json.RawMessage `json:"daten"`
}
type mkBefehlDaten struct {
	Betriebsart        *int   `json:"betriebsart"`
	MaxLadeleistung    *int   `json:"max_ladeleistung"`
	MaxEntladeleistung *int   `json:"max_entladeleistung"`
	Notstrom           *bool  `json:"notstrom"`
	Was                string `json:"was"`
	Watt               int    `json:"watt"`
	BisProzent         *int   `json:"bis_prozent"`
	DauerMin           int    `json:"dauer_min"`
}
type mkErledigt struct {
	ID      int            `json:"id"`
	Ok      bool           `json:"ok"`
	Fehler  string         `json:"fehler,omitempty"`
	Antwort map[string]any `json:"antwort,omitempty"`
}

// mkZwang: laufendes Erzwingen (Datei mk/zwang.json) — samt Adresse, damit das Ende auch ohne KAI geschrieben werden kann.
type mkZwang struct {
	BefehlID   int    `json:"befehl_id"`
	Was        string `json:"was"`
	Watt       int    `json:"watt"`
	BisProzent *int   `json:"bis_prozent,omitempty"`
	BisAt      string `json:"bis_at"` // RFC 3339 (UTC)
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Unit       int    `json:"unit"`
}
type mkAntwort struct {
	Config  *mkConfig  `json:"config"`
	Befehle []mkBefehl `json:"befehle"`
}

// Register (s. Kopf). Lesetabelle: Messgröße → Register, Umrechnung.
const (
	mkRegLadestand   = 34002
	mkRegLeistung    = 30001
	mkRegSpannung    = 30100
	mkRegTemperatur  = 35000
	mkRegBetriebsart = 43000
	mkRegMaxLaden    = 44002
	mkRegMaxEntladen = 44003
	mkRegNotstrom    = 41200
	mkRegRS485       = 42000
	mkRegErzwingen   = 42010
	mkRegBisSoc      = 42011
	mkRegLadenW      = 42020
	mkRegEntladenW   = 42021
	mkRegNeustart    = 41000

	mkRS485An      = 21930
	mkRS485Aus     = 21947
	mkNeustartWert = 21930
	mkLeistungMax  = 2500
	mkSocMin       = 12
)

const mkFehlerStumm = "Batterie antwortet nicht: "

type mkLeseReg struct {
	M   string
	Reg int
}

var mkLesen = []mkLeseReg{
	{"ladestand", mkRegLadestand}, {"leistung", mkRegLeistung}, {"spannung", mkRegSpannung}, {"temperatur", mkRegTemperatur},
	{"betriebsart", mkRegBetriebsart}, {"max_ladeleistung", mkRegMaxLaden}, {"max_entladeleistung", mkRegMaxEntladen}, {"notstrom", mkRegNotstrom},
}

// mkUmrechnen (rein): Rohwert eines Registers → Wert für KAI. false = Wert unbrauchbar (nicht melden).
func mkUmrechnen(m string, roh uint16) (float64, bool) {
	switch m {
	case "ladestand":
		v := float64(roh) / 10
		return v, v <= 100
	case "leistung":
		return float64(int16(roh)), true
	case "spannung":
		return float64(roh) / 100, true
	case "temperatur":
		return float64(int16(roh)) / 10, true
	case "betriebsart":
		return float64(roh), roh <= 2
	case "max_ladeleistung", "max_entladeleistung":
		return float64(roh), true
	case "notstrom": // switch.py: command_on = 0, command_off = 1 → an KAI 1 = an, 0 = aus
		if roh == 0 {
			return 1, true
		}
		if roh == 1 {
			return 0, true
		}
		return 0, false
	}
	return 0, false
}

// mkLies liest alle Register. Antwortet schon das erste nicht (Zeitüberschreitung/keine Verbindung), werden die übrigen in
// diesem Durchgang ausgelassen (wie beim Smartmeter: ein stummes Gerät soll den Takt nicht dehnen). Rückgabe: Werte, Fehlertext.
func mkLies(lies func(reg int) ([]uint16, error), stempel string) ([]mkWert, string) {
	var out []mkWert
	var fehler string
	for i, r := range mkLesen {
		regs, err := lies(r.Reg)
		if err != nil {
			if i == 0 && smKeineAntwort(err) {
				return nil, mkFehlerStumm + err.Error()
			}
			if fehler == "" {
				fehler = fmt.Sprintf("Register %d: %v", r.Reg, err)
			}
			continue
		}
		if len(regs) < 1 {
			continue
		}
		if v, ok := mkUmrechnen(r.M, regs[0]); ok {
			out = append(out, mkWert{M: r.M, Wert: v, At: stempel})
		}
	}
	return out, fehler
}

// mkSchritt: ein Register schreiben; Pruefen = danach lesen und vergleichen (Einstellungen → „übernommen“).
type mkSchritt struct {
	Reg     int
	Wert    uint16
	Feld    string // für die Rückmeldung (leer bei Steuerbefehlen)
	Pruefen bool
}

// mkPruefen (rein): Befehl gegen die Bereiche der Quelle prüfen — KAI prüft auch, das Gerät schreibt trotzdem nur Gültiges.
func mkPruefen(art string, d mkBefehlDaten) error {
	switch art {
	case "neustart", "beenden":
		return nil
	case "einstellen":
		n := 0
		if d.Betriebsart != nil {
			if *d.Betriebsart < 0 || *d.Betriebsart > 2 {
				return errors.New("Betriebsart ungültig")
			}
			n++
		}
		for _, p := range []*int{d.MaxLadeleistung, d.MaxEntladeleistung} {
			if p != nil {
				if *p < 0 || *p > mkLeistungMax {
					return fmt.Errorf("Leistung außerhalb 0–%d W", mkLeistungMax)
				}
				n++
			}
		}
		if d.Notstrom != nil {
			n++
		}
		if n == 0 {
			return errors.New("kein Wert gesetzt")
		}
		return nil
	case "erzwingen":
		if d.Was != "laden" && d.Was != "entladen" {
			return errors.New("laden oder entladen?")
		}
		if d.Watt < 1 || d.Watt > mkLeistungMax {
			return fmt.Errorf("Leistung außerhalb 1–%d W", mkLeistungMax)
		}
		if d.DauerMin < 1 || d.DauerMin > 240 {
			return errors.New("Dauer außerhalb 1–240 Min.")
		}
		if d.BisProzent != nil && (*d.BisProzent < mkSocMin || *d.BisProzent > 100) {
			return fmt.Errorf("Laden bis außerhalb %d–100 %%", mkSocMin)
		}
		return nil
	}
	return errors.New("unbekannte Befehlsart " + art)
}

// mkSchritte (rein): welche Register in welcher Reihenfolge geschrieben werden.
func mkSchritte(art string, d mkBefehlDaten) []mkSchritt {
	switch art {
	case "einstellen":
		var s []mkSchritt
		if d.Betriebsart != nil {
			s = append(s, mkSchritt{mkRegBetriebsart, uint16(*d.Betriebsart), "betriebsart", true})
		}
		if d.MaxLadeleistung != nil {
			s = append(s, mkSchritt{mkRegMaxLaden, uint16(*d.MaxLadeleistung), "max_ladeleistung", true})
		}
		if d.MaxEntladeleistung != nil {
			s = append(s, mkSchritt{mkRegMaxEntladen, uint16(*d.MaxEntladeleistung), "max_entladeleistung", true})
		}
		if d.Notstrom != nil {
			w := uint16(1)
			if *d.Notstrom {
				w = 0
			}
			s = append(s, mkSchritt{mkRegNotstrom, w, "notstrom", true})
		}
		return s
	case "erzwingen":
		// Fernsteuerung an (sonst nimmt die Batterie 42000–42999 nicht an, README), Ziel-Ladestand, Leistung, dann los.
		// Ohne „Laden bis“: 100 % (die Lade-Abschaltung der Batterie greift ohnehin). Entladen: 12 % — der kleinste Wert der
		// Quelle (number.py charge_to_soc 12–100); die Entlade-Abschaltung der Batterie greift vorher.
		bis, reg, modus := 100, mkRegLadenW, uint16(1)
		if d.BisProzent != nil {
			bis = *d.BisProzent
		}
		if d.Was == "entladen" {
			bis, reg, modus = mkSocMin, mkRegEntladenW, 2
		}
		return []mkSchritt{{mkRegRS485, mkRS485An, "", false}, {mkRegBisSoc, uint16(bis), "", false}, {reg, uint16(d.Watt), "", false}, {mkRegErzwingen, modus, "", false}}
	case "neustart":
		return []mkSchritt{{mkRegNeustart, mkNeustartWert, "", false}}
	}
	return nil
}

// mkStoppSchritte: Erzwingen beenden — Standby, dann Fernsteuerung aus. Lief nichts: nur die Fernsteuerung aus.
func mkStoppSchritte(lief bool) []mkSchritt {
	if !lief {
		return []mkSchritt{{mkRegRS485, mkRS485Aus, "", false}}
	}
	return []mkSchritt{{mkRegErzwingen, 0, "", false}, {mkRegRS485, mkRS485Aus, "", false}}
}

// mkAbgelaufen (rein): ist das Erzwingen vorbei? Unlesbares Ende gilt als vorbei (lieber zurück in die Betriebsart).
func mkAbgelaufen(z *mkZwang, jetzt time.Time) bool {
	if z == nil {
		return false
	}
	t, err := time.Parse(time.RFC3339, z.BisAt)
	return err != nil || !jetzt.Before(t)
}

// ── austauschbar für Tests ──
// Eine offen gehaltene Verbindung (modbus_sitzung.go): der Marstek lehnt schnell folgende neue Verbindungen ab.
var mkLeseReg1 = func(host string, port, unit, reg int) ([]uint16, error) {
	return sitzungLesen(host, port, unit, reg, 1, 4*time.Second)
}
var mkSchreibe = func(host string, port, unit, reg int, wert uint16) error {
	return sitzungSchreiben(host, port, unit, reg, wert, 4*time.Second)
}

// mkAusfuehren schreibt die Schritte; bei Pruefen danach lesen und vergleichen. Rückgabe: Rückmeldung je Feld, Fehler.
// Neustart: keine Bestätigung (die Batterie startet schon neu) gilt als ausgeführt.
func mkAusfuehren(host string, port, unit int, schritte []mkSchritt, neustart bool) (map[string]any, error) {
	werte := map[string]any{}
	abweichend := 0
	for _, s := range schritte {
		err := mkSchreibe(host, port, unit, s.Reg, s.Wert)
		var kb keineBestaetigung
		if err != nil && !(neustart && errors.As(err, &kb)) {
			return werte, fmt.Errorf("Register %d: %v", s.Reg, err)
		}
		if s.Pruefen {
			ist, lerr := mkLeseReg1(host, port, unit, s.Reg)
			if lerr != nil || len(ist) < 1 {
				werte[s.Feld] = map[string]any{"soll": s.Wert, "ist": nil}
				abweichend++
				continue
			}
			werte[s.Feld] = map[string]any{"soll": s.Wert, "ist": ist[0]}
			if ist[0] != s.Wert {
				abweichend++
			}
		}
	}
	if abweichend > 0 {
		return werte, fmt.Errorf("%d Wert(e) nach dem Schreiben anders gelesen", abweichend)
	}
	return werte, nil
}

// ── Zustand auf der Platte ──
func mkOrdner() string { return filepath.Join(filepath.Dir(configPath()), "batterie") }

func mkDateiSchreiben(name string, v any) {
	daten, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = os.MkdirAll(mkOrdner(), 0o700)
	tmp := filepath.Join(mkOrdner(), name+".tmp")
	if os.WriteFile(tmp, daten, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(mkOrdner(), name))
	}
}
func mkDateiLesen(name string, v any) bool {
	b, err := os.ReadFile(filepath.Join(mkOrdner(), name))
	return err == nil && json.Unmarshal(b, v) == nil
}
func mkDateiWeg(name string) { _ = os.Remove(filepath.Join(mkOrdner(), name)) }

const (
	mkPufferMax   = 50000 // ≈ 7 Tage bei 8 Werten alle 5 Min. ohne Netz
	mkPaket       = 500
	mkOfflineIv   = 300 * time.Second
	mkTaktAktiv   = 10 * time.Second // Befehle zügig abholen (KAI verwirft nicht abgeholte nach 2 Min.)
	mkTaktAus     = 60 * time.Second
	mkTaktOhneKai = 300 * time.Second // KAI kennt die Batterie noch nicht (404)
)

type mkZustand struct {
	mu       sync.Mutex
	werte    []mkWert
	erledigt []mkErledigt
	offline  bool
	letzte   time.Time // letzte Aufnahme in die Warteschlange
	zwang    *mkZwang
	fehler   string
	gelesen  time.Time
	// Bordwerte am Schiffsterminal ohne Netz (GET /api/bord/werte): letzter gelesener Wert je Messgröße (Zeit vom Gerät)
	// und ob die Batterie eingerichtet ist (Einrichtung aus KAI, auch die zuletzt gemerkte)
	zuletzt      map[string]mkWert
	eingerichtet bool
	// Gerät per MAC wiederfinden (0.1.177): neue Adresse, bis KAI sie übernommen hat; MAC zur funktionierenden Adresse (Lernen)
	fund   *macFund
	macIst string
}

var mkStand = &mkZustand{}

// mkAufnehmen (rein): wie smAufnehmen — online jeder Satz, offline nur alle `intervall`, höchstens `max` Werte.
func mkAufnehmen(warte, neu []mkWert, offline bool, letzte, jetzt time.Time, intervall time.Duration, max int) ([]mkWert, bool) {
	if len(neu) == 0 {
		return warte, false
	}
	if offline && !letzte.IsZero() && jetzt.Sub(letzte) < intervall {
		return warte, false
	}
	warte = append(warte, neu...)
	if max > 0 && len(warte) > max {
		warte = append([]mkWert(nil), warte[len(warte)-max:]...)
	}
	return warte, true
}

// zuletztMerken: letzten Wert je Messgröße mit der Uhrzeit des Geräts festhalten (Aufrufer hält z.mu).
func (z *mkZustand) zuletztMerken(werte []mkWert, jetzt time.Time) {
	if z.zuletzt == nil {
		z.zuletzt = map[string]mkWert{}
	}
	at := jetzt.UTC().Format(time.RFC3339)
	for _, w := range werte {
		z.zuletzt[w.M] = mkWert{M: w.M, Wert: w.Wert, At: at}
	}
}

func (z *mkZustand) laden() {
	var w []mkWert
	if mkDateiLesen("puffer.json", &w) && len(w) > 0 {
		z.werte = append(w, z.werte...)
		z.offline = true
	}
	var e []mkErledigt
	if mkDateiLesen("erledigt.json", &e) {
		z.erledigt = append(e, z.erledigt...)
	}
	var zw mkZwang
	if mkDateiLesen("zwang.json", &zw) && zw.BisAt != "" {
		z.zwang = &zw
	}
	var f macFund
	if mkDateiLesen("adresse.json", &f) && f.Neu != "" {
		z.fund = &f
	}
}

// mkKonfigMitFund (rein): Einrichtung aus KAI mit einer noch nicht bestätigten, per MAC gefundenen Adresse zusammenführen.
//   - KAI nennt schon die neue Adresse → übernommen, Fund erledigt.
//   - KAI nennt noch die alte Adresse und dieselbe MAC → KAI hat die Meldung noch nicht verarbeitet: neue Adresse behalten.
//   - sonst (Adresse/MAC in KAI geändert, oder ein KAI ohne MAC-Suche) → KAI gilt, Fund verworfen.
func mkKonfigMitFund(kai mkConfig, f *macFund) (mkConfig, *macFund) {
	if f == nil {
		return kai, nil
	}
	if kai.Host == f.Neu {
		return kai, nil
	}
	if kai.Host == f.Alt && macNorm(kai.Mac) != "" && macNorm(kai.Mac) == f.Mac {
		kai.Host = f.Neu
		return kai, f
	}
	return kai, nil
}

// mkAdresseSuchen: nach „Batterie antwortet nicht“ die Batterie über ihre MAC suchen (gedrosselt, macsuche.go). Gefunden →
// neue Adresse merken (Datei, übersteht Neustart), laufendes Erzwingen mitziehen, an KAI melden. Rückgabe: neue Adresse.
func (z *mkZustand) adresseSuchen(cfg *mkConfig, fehler string, s *macSucher, jetzt time.Time) string {
	if cfg.Mac == "" || !strings.HasPrefix(fehler, mkFehlerStumm) {
		return ""
	}
	neu, _ := s.suche("batterie", cfg.Mac, cfg.Host, jetzt)
	if neu == "" {
		return ""
	}
	f := &macFund{Alt: cfg.Host, Neu: neu, Mac: macNorm(cfg.Mac), At: jetzt.UTC().Format(time.RFC3339)}
	cfg.Host = neu
	z.mu.Lock()
	z.fund = f
	if z.zwang != nil && z.zwang.Host == f.Alt {
		z.zwang.Host = neu
		mkDateiSchreiben("zwang.json", z.zwang)
	}
	z.mu.Unlock()
	mkDateiSchreiben("adresse.json", f)
	mkDateiSchreiben("konfig.json", *cfg)
	logEvent("info", fmt.Sprintf("Batterie: Adresse per MAC %s gefunden: %s → %s", f.Mac, f.Alt, f.Neu))
	return neu
}

// sichern: Warteschlange und offene Rückmeldungen auf die Platte (nimmt die Sperre selbst).
func (z *mkZustand) sichern() {
	z.mu.Lock()
	w := append([]mkWert{}, z.werte...)
	e := append([]mkErledigt{}, z.erledigt...)
	z.mu.Unlock()
	if len(w) == 0 {
		mkDateiWeg("puffer.json")
	} else {
		mkDateiSchreiben("puffer.json", w)
	}
	mkDateiSchreiben("erledigt.json", e)
}

// mkMelden: eine Meldung an KAI — Werte (höchstens ein Paket), Rückmeldungen, Zustand. Antwort: Einrichtung + Befehle.
func (z *mkZustand) melden(k *KaiClient) (*mkAntwort, int, error) {
	z.mu.Lock()
	n := len(z.werte)
	if n > mkPaket {
		n = mkPaket
	}
	werte := append([]mkWert{}, z.werte[:n]...)
	erledigt := append([]mkErledigt{}, z.erledigt...)
	stand := map[string]any{"zwang": nil, "fehler": nil}
	if z.zwang != nil {
		stand["zwang"] = map[string]any{"befehl_id": z.zwang.BefehlID, "was": z.zwang.Was, "watt": z.zwang.Watt, "bis_prozent": z.zwang.BisProzent, "bis_at": z.zwang.BisAt}
	}
	if z.fehler != "" {
		stand["fehler"] = z.fehler
	}
	if !z.gelesen.IsZero() {
		stand["gelesen_at"] = smZeit(z.gelesen)
	}
	if z.fund != nil {
		stand["adresse"] = *z.fund // per MAC gefunden — KAI übernimmt sie in die Einrichtung (ab 0.1.177)
	}
	if z.macIst != "" {
		stand["mac_ist"] = z.macIst // MAC zur funktionierenden Adresse — KAI trägt sie ein, wenn dort noch keine steht
	}
	z.mu.Unlock()
	data, code, err := k.do("POST", "/api/edge/batterie", map[string]any{"werte": werte, "erledigt": erledigt, "stand": stand})
	if err != nil || code != 200 {
		z.mu.Lock()
		war := z.offline
		z.offline = true
		z.mu.Unlock()
		if !war && code != 404 {
			logEvent("warn", fmt.Sprintf("Batterie: keine Verbindung zu KAI — Werte werden gepuffert (%d im Puffer)", len(werte)))
		}
		z.sichern()
		if err == nil {
			err = fmt.Errorf("batterie http %d", code)
		}
		return nil, code, err
	}
	var a mkAntwort
	if json.Unmarshal(data, &a) != nil {
		return nil, code, errors.New("Antwort nicht lesbar")
	}
	z.mu.Lock()
	z.werte = z.werte[len(werte):]
	z.erledigt = z.erledigt[len(erledigt):]
	z.offline = false
	z.mu.Unlock()
	z.sichern()
	return &a, code, nil
}

func (z *mkZustand) quittieren(e mkErledigt) {
	z.mu.Lock()
	z.erledigt = append(z.erledigt, e)
	z.mu.Unlock()
	z.sichern()
}

// erledige führt einen Befehl aus und legt die Rückmeldung an.
func (z *mkZustand) erledige(b mkBefehl, c *mkConfig, jetzt time.Time) mkErledigt {
	var d mkBefehlDaten
	if len(b.Daten) > 0 {
		_ = json.Unmarshal(b.Daten, &d)
	}
	if err := mkPruefen(b.Art, d); err != nil {
		return mkErledigt{ID: b.ID, Fehler: "abgelehnt: " + err.Error()}
	}
	host, port, unit := c.Host, c.Port, c.Unit
	z.mu.Lock()
	lauf := z.zwang
	z.mu.Unlock()
	if b.Art == "beenden" && lauf != nil {
		host, port, unit = lauf.Host, lauf.Port, lauf.Unit // so, wie es gestartet wurde
	}
	if host == "" {
		return mkErledigt{ID: b.ID, Fehler: "keine Adresse der Batterie eingerichtet"}
	}
	if port == 0 {
		port = 502
	}
	if unit == 0 {
		unit = 1
	}
	switch b.Art {
	case "beenden":
		if _, err := mkAusfuehren(host, port, unit, mkStoppSchritte(lauf != nil), false); err != nil {
			return mkErledigt{ID: b.ID, Fehler: err.Error()}
		}
		z.mu.Lock()
		z.zwang = nil
		z.mu.Unlock()
		mkDateiWeg("zwang.json")
		logEvent("info", "Batterie: Erzwingen beendet (aus KAI)")
		text := "beendet — Batterie in ihrer Betriebsart"
		if lauf == nil {
			text = "es lief kein Erzwingen — Fernsteuerung aus"
		}
		return mkErledigt{ID: b.ID, Ok: true, Antwort: map[string]any{"text": text}}
	case "erzwingen":
		if _, err := mkAusfuehren(host, port, unit, mkSchritte("erzwingen", d), false); err != nil {
			_, _ = mkAusfuehren(host, port, unit, mkStoppSchritte(true), false) // nicht halb eingeschaltet stehen lassen
			return mkErledigt{ID: b.ID, Fehler: err.Error()}
		}
		bis := jetzt.Add(time.Duration(d.DauerMin) * time.Minute).UTC()
		zw := &mkZwang{BefehlID: b.ID, Was: d.Was, Watt: d.Watt, BisProzent: d.BisProzent, BisAt: bis.Format(time.RFC3339), Host: host, Port: port, Unit: unit}
		mkDateiSchreiben("zwang.json", zw)
		z.mu.Lock()
		z.zwang = zw
		z.mu.Unlock()
		logEvent("info", fmt.Sprintf("Batterie: %s mit %d W bis %s (aus KAI)", d.Was, d.Watt, bis.Local().Format("15:04")))
		return mkErledigt{ID: b.ID, Ok: true, Antwort: map[string]any{"text": "läuft bis " + bis.Local().Format("15:04") + " Uhr", "bis_at": zw.BisAt}}
	case "neustart":
		if _, err := mkAusfuehren(host, port, unit, mkSchritte("neustart", d), true); err != nil {
			return mkErledigt{ID: b.ID, Fehler: err.Error()}
		}
		logEvent("info", "Batterie: Neustart ausgelöst (aus KAI)")
		return mkErledigt{ID: b.ID, Ok: true, Antwort: map[string]any{"text": "ausgeführt"}}
	default: // einstellen
		werte, err := mkAusfuehren(host, port, unit, mkSchritte("einstellen", d), false)
		if err != nil {
			return mkErledigt{ID: b.ID, Fehler: err.Error(), Antwort: map[string]any{"werte": werte}}
		}
		logEvent("info", "Batterie: Einstellungen aus KAI übernommen")
		return mkErledigt{ID: b.ID, Ok: true, Antwort: map[string]any{"text": "übernommen", "werte": werte}}
	}
}

// ablaufPruefen: Erzwingen vorbei → selbst zurückschalten (auch ohne KAI). Gelingt das Schreiben nicht, im nächsten Takt erneut.
func (z *mkZustand) ablaufPruefen(jetzt time.Time) {
	z.mu.Lock()
	lauf := z.zwang
	z.mu.Unlock()
	if !mkAbgelaufen(lauf, jetzt) {
		return
	}
	if _, err := mkAusfuehren(lauf.Host, lauf.Port, lauf.Unit, mkStoppSchritte(true), false); err != nil {
		z.mu.Lock()
		z.fehler = "Erzwingen beenden: " + err.Error()
		z.mu.Unlock()
		return
	}
	z.mu.Lock()
	z.zwang = nil
	z.mu.Unlock()
	mkDateiWeg("zwang.json")
	logEvent("info", "Batterie: Erzwingen nach Ablauf beendet — Batterie in ihrer Betriebsart")
}

// batterieLoop: alle 10 s (Speicher aus: 60 s, KAI ohne Batterie-Route: 5 Min.) melden, Befehle ausführen, im Takt lesen.
func (a *App) batterieLoop() {
	time.Sleep(30 * time.Second)
	z := mkStand
	z.mu.Lock()
	z.laden()
	z.mu.Unlock()
	var cfg mkConfig
	var gelesen time.Time
	_ = mkDateiLesen("konfig.json", &cfg) // ohne Netz mit der zuletzt bekannten Einrichtung weiterlesen
	for {
		warte := mkTaktAus
		z.ablaufPruefen(time.Now())
		z.mu.Lock()
		z.eingerichtet = cfg.Aktiv && cfg.Host != ""
		z.mu.Unlock()
		if cfg.Aktiv && cfg.Host != "" {
			takt := time.Duration(cfg.TaktSek) * time.Second
			if takt < 10*time.Second {
				takt = 30 * time.Second
			}
			if time.Since(gelesen) >= takt {
				gelesen = time.Now()
				port, unit := cfg.Port, cfg.Unit
				if port == 0 {
					port = 502
				}
				if unit == 0 {
					unit = 1
				}
				lies := func(reg int) ([]uint16, error) { return mkLeseReg1(cfg.Host, port, unit, reg) }
				werte, fehler := mkLies(lies, smStempel(time.Now()))
				if len(werte) == 0 && z.adresseSuchen(&cfg, fehler, macSuche, time.Now()) != "" {
					werte, fehler = mkLies(lies, smStempel(time.Now())) // gleich unter der neuen Adresse lesen
				}
				mac := ""
				if len(werte) > 0 {
					mac = macSuche.lerne(cfg.Host)
				}
				z.mu.Lock()
				if mac != "" {
					z.macIst = mac
				}
				w, _ := mkAufnehmen(z.werte, werte, z.offline, z.letzte, time.Now(), mkOfflineIv, mkPufferMax)
				if len(w) != len(z.werte) {
					z.letzte = time.Now()
				}
				z.werte = w
				if fehler != "" && fehler != z.fehler {
					log.Printf("batterie: %s", fehler)
				}
				z.fehler = fehler
				if len(werte) > 0 {
					z.gelesen = time.Now()
				}
				z.zuletztMerken(werte, time.Now())
				z.mu.Unlock()
			}
			warte = mkTaktAktiv
		}
		k := a.getKai()
		if k != nil && a.getCfg().EdgeToken != "" {
			ant, code, err := z.melden(k)
			if code == 404 {
				warte = mkTaktOhneKai // KAI ohne Batterie-Anbindung: nichts tun
			} else if err == nil && ant != nil {
				if ant.Config != nil {
					war := cfg.Aktiv
					z.mu.Lock()
					cfg, z.fund = mkKonfigMitFund(*ant.Config, z.fund)
					offen := z.fund != nil
					z.mu.Unlock()
					if !offen {
						mkDateiWeg("adresse.json")
					}
					mkDateiSchreiben("konfig.json", cfg)
					if cfg.Aktiv && !war {
						logEvent("info", fmt.Sprintf("Batterie: Lesen eingeschaltet (%s:%d, Unit %d, alle %d s)", cfg.Host, cfg.Port, cfg.Unit, cfg.TaktSek))
					}
				}
				for _, b := range ant.Befehle {
					z.quittieren(z.erledige(b, &cfg, time.Now()))
				}
				if len(ant.Befehle) > 0 {
					_, _, _ = z.melden(k) // Rückmeldung gleich hinterher, nicht erst im nächsten Takt
				}
				if cfg.Aktiv {
					warte = mkTaktAktiv
				}
			}
		} else if cfg.Aktiv {
			z.sichern() // ohne Netz: Stand auf die Platte
		}
		time.Sleep(warte)
	}
}
