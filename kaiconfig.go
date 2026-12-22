package main

// Einstellungen aus KAI (Nutzerentscheidung 2026-10-24): alle Einstellungen werden in KAI je Schiff
// gepflegt und hier übernommen; am Gerät bleiben nur KAI-Adresse und Netzwerk. Gekoppelt wird mit einem
// Code AUS KAI (30 Min., einmal) — derselbe Weg tauscht ein defektes Gerät.
//
// Ablauf des Abgleichs (kaiSync):
//  1. das Gerät meldet seinen eigenen Stand (POST /api/edge/config-ist) — hat KAI ein Feld noch nicht,
//     füllt KAI es damit (KAI bleibt führend, überschreibt also nichts, was dort gepflegt ist);
//  2. das Gerät holt die Einstellungen (GET /api/edge/config) und übernimmt NUR die Felder, die KAI
//     liefert — was KAI nicht kennt, bleibt wie es ist;
//  3. das Gerät meldet den übernommenen Stand zurück.
// Ausgelöst, sobald KAI einen neueren Stand meldet (Auftrags-Abruf alle 10 s bzw. Herzschlag).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Felder, die NIE aus KAI kommen: Verbindung zu KAI selbst, lokaler Port, Netzwerk und Hostname (sonst
// käme das Gerät nach einem Fehler nicht mehr ins Netz). IP UND Hostname werden am Gerät gepflegt
// (Festlegung 2026-11-10) — KAI überschreibt beides nicht.
var nurAmGeraet = map[string]bool{"kai_base_url": true, "edge_token": true, "listen": true, "network": true, "hostname": true, "bundle_refresh_sec": true, "kai_config_rev": true,
	"rolle": true, "medien_pfad": true, "medien_ton": true, "bordwaechter": true, "bordwaechter_token": true}

type koppelAntwort struct {
	OK        bool   `json:"ok"`
	Rolle     string `json:"rolle"`
	Token     string `json:"token"`
	Device    string `json:"device"`
	ShipID    int    `json:"ship_id"`
	ConfigRev int    `json:"config_rev"`
	Error     string `json:"error"`
	Medien    *struct {
		Name string `json:"name"`
		Pfad string `json:"pfad"`
	} `json:"medien"`
}

// koppelnMitKai löst einen Kopplungscode aus KAI ein und liefert den Geräte-Schlüssel.
func koppelnMitKai(base, code string) (*koppelAntwort, error) {
	k := newKaiClient(base, "")
	// Rolle kommt aus dem Code (Bordwächter, Bildschirm oder Bordmusik) — „geraet“: mit Gerätesoftware gekoppelt
	body, _ := json.Marshal(map[string]any{"code": code, "geraet": true, "version": version, "serial": geraeteSerial()})
	req, err := http.NewRequest("POST", k.base+"/api/edge/koppeln", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("KAI nicht erreichbar: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var a koppelAntwort
	_ = json.Unmarshal(data, &a)
	if resp.StatusCode != 200 || a.Token == "" {
		if a.Error == "" {
			a.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("%s", a.Error)
	}
	return &a, nil
}

// geraeteSerial: Seriennummer des Raspberry (für KAI zur Wiedererkennung), sonst leer.
func geraeteSerial() string {
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "Serial") {
			if i := strings.Index(l, ":"); i > 0 {
				return strings.TrimSpace(l[i+1:])
			}
		}
	}
	return ""
}

type kaiConfig struct {
	Rev    int            `json:"rev"`
	Config map[string]any `json:"config"`
	ShipID int            `json:"ship_id"`
	Name   string         `json:"name"`
}

func (k *KaiClient) GetConfig() (*kaiConfig, error) {
	data, code, err := k.do("GET", "/api/edge/config", nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("config http %d", code)
	}
	var c kaiConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (k *KaiClient) PostConfigIst(rev int, cfg *Config) error {
	m := configAlsMap(cfg)
	delete(m, "edge_token")
	_, code, err := k.do("POST", "/api/edge/config-ist", map[string]any{"rev": rev, "config": m})
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("config-ist http %d", code)
	}
	return nil
}

func (k *KaiClient) BefehlErledigt(n int, ok bool, fehler string) {
	_ = k.BefehlErledigtPruefen(n, ok, fehler)
}

// BefehlErledigtPruefen: wie BefehlErledigt, meldet aber, ob KAI die Quittung angenommen hat.
func (k *KaiClient) BefehlErledigtPruefen(n int, ok bool, fehler string) error {
	_, code, err := k.do("POST", "/api/edge/befehl-erledigt", map[string]any{"n": n, "ok": ok, "fehler": fehler})
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("HTTP %d", code)
	}
	return nil
}

func configAlsMap(c *Config) map[string]any {
	b, _ := json.Marshal(c)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

// mischeKaiConfig legt die von KAI gelieferten Felder über den aktuellen Stand (rekursiv), ohne die
// Felder, die nur am Gerät gepflegt werden. Reine Funktion (testbar).
func mischeKaiConfig(aktuell *Config, kai map[string]any) (*Config, error) {
	basis := configAlsMap(aktuell)
	for k, v := range kai {
		if nurAmGeraet[k] {
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			ziel, _ := basis[k].(map[string]any)
			if ziel == nil {
				ziel = map[string]any{}
			}
			for sk, sv := range sub {
				ziel[sk] = sv
			}
			basis[k] = ziel
			continue
		}
		basis[k] = v
	}
	b, err := json.Marshal(basis)
	if err != nil {
		return nil, err
	}
	n := defaultConfig()
	if err := json.Unmarshal(b, n); err != nil {
		return nil, err
	}
	return n, nil
}

var kaiSyncMu sync.Mutex

// kaiSync gleicht die Einstellungen mit KAI ab, wenn KAI einen neueren Stand hat (oder erzwingen=true).
func (a *App) kaiSync(kaiRev int, erzwingen bool) {
	if !kaiSyncMu.TryLock() {
		return
	}
	defer kaiSyncMu.Unlock()
	cfg := a.getCfg()
	k := a.getKai()
	if k == nil || cfg.EdgeToken == "" {
		return
	}
	if !erzwingen && kaiRev <= cfg.KaiConfigRev {
		return
	}
	// 1) eigenen Stand melden — füllt in KAI nur die Lücken
	_ = k.PostConfigIst(cfg.KaiConfigRev, cfg)
	// 2) Einstellungen holen und übernehmen
	kc, err := k.GetConfig()
	if err != nil {
		logEvent("warn", "Einstellungen aus KAI nicht abholbar: "+err.Error())
		return
	}
	if kc.Rev == 0 || (kc.Rev <= cfg.KaiConfigRev && !erzwingen) {
		return // in KAI ist (noch) nichts gepflegt bzw. nichts Neues
	}
	n, err := mischeKaiConfig(cfg, kc.Config)
	if err != nil {
		logEvent("error", "Einstellungen aus KAI nicht lesbar: "+err.Error())
		return
	}
	n.KaiBaseURL, n.EdgeToken, n.Listen, n.Network, n.BundleRefreshSec = cfg.KaiBaseURL, cfg.EdgeToken, cfg.Listen, cfg.Network, cfg.BundleRefreshSec
	if kc.ShipID > 0 {
		n.ShipID = kc.ShipID
	}
	n.KaiConfigRev = kc.Rev
	if err := a.applyConfig(n); err != nil {
		logEvent("error", "Einstellungen aus KAI nicht gespeichert: "+err.Error())
		return
	}
	logEvent("info", fmt.Sprintf("Einstellungen aus KAI übernommen (Stand %d)", kc.Rev))
	go a.anzeigeAutomatisch()
	go a.airplayAnwenden() // AirPlay-Empfänger an die (ggf. geänderte) Einstellung anpassen (Bildschirm/Bordmusik)
	// 3) übernommenen Stand zurückmelden
	_ = k.PostConfigIst(kc.Rev, a.getCfg())
}

// kaiBefehl führt einen Testbefehl aus KAI aus (Testschalter gibt es in KAI UND am Gerät).
var letzterBefehl int

func (a *App) kaiBefehl(b *kaiBefehlT) {
	if b == nil || b.N == 0 || b.N == letzterBefehl {
		return
	}
	letzterBefehl = b.N
	if a.geraetBefehl(b) {
		return
	}
	k := a.getKai()
	ok, fehler := true, ""
	switch b.Cmd {
	case "horn":
		a.eng.TestPulse("horn", 3)
	case "lamp":
		a.eng.TestPulse("lamp", 3)
	case "ack":
		a.eng.Ack()
	case "gpio":
		r := runGpioSelftest(a.getCfg())
		for _, p := range r.Pins {
			if !p.OK {
				ok = false
			}
		}
		if !ok {
			fehler = "GPIO-Selbsttest mit Fehlern – Details auf der Konfig-Seite am Gerät"
		}
	default:
		ok, fehler = false, "unbekannter Befehl "+b.Cmd
	}
	logEvent("info", "Testbefehl aus KAI: "+b.Cmd)
	if k != nil {
		k.BefehlErledigt(b.N, ok, fehler)
	}
}

// geraetBefehl: Neustart/Herunterfahren aus KAI (alle Gerätearten) und „Objekterkennung einrichten“.
// Neustart/Herunterfahren erst, NACHDEM KAI den Befehl als erledigt verbucht hat — sonst holte das Gerät
// ihn nach dem Hochfahren erneut ab und startete in einer Schleife neu.
func (a *App) geraetBefehl(b *kaiBefehlT) bool {
	k := a.getKai()
	switch b.Cmd {
	case "reboot", "shutdown":
		if k == nil {
			return true
		}
		if err := k.BefehlErledigtPruefen(b.N, true, ""); err != nil {
			logEvent("warn", "Befehl "+b.Cmd+" nicht ausgeführt: Quittung an KAI fehlgeschlagen ("+err.Error()+")")
			letzterBefehl = 0 // beim nächsten Abruf erneut versuchen
			return true
		}
		wie, text := syscall.LINUX_REBOOT_CMD_RESTART, "Neustart"
		if b.Cmd == "shutdown" {
			wie, text = syscall.LINUX_REBOOT_CMD_POWER_OFF, "Herunterfahren"
		}
		logEvent("info", text+" aus KAI")
		time.Sleep(2 * time.Second)
		syscall.Sync()
		_ = syscall.Reboot(wie)
		return true
	case "diagnose":
		if k != nil {
			k.BefehlErledigt(b.N, true, "")
		}
		go a.diagnoseSenden(b.N)
		return true
	case "detect_setup":
		go a.erkennungEinrichten()
		if k != nil {
			k.BefehlErledigt(b.N, true, "")
		}
		logEvent("info", "Objekterkennung einrichten: aus KAI angestoßen")
		return true
	case "router_modbus_reboot":
		// Router-Neustart per Modbus (routerneustart.go): je Nummer nur einmal, Quittung wird nachgereicht
		go a.routerModbusNeustart(b.N)
		return true
	case "speicher_vergroessern":
		// Systempartition bis zum Kartenende (speicher.go) — Quittung mit Ergebnis nach dem Lauf
		go a.speicherBefehl(b.N)
		return true
	case "airplay_setup":
		go a.airplayEinrichten()
		if k != nil {
			k.BefehlErledigt(b.N, true, "")
		}
		logEvent("info", "AirPlay einrichten: aus KAI angestoßen")
		return true
	}
	return false
}

type kaiBefehlT struct {
	N   int    `json:"n"`
	Cmd string `json:"cmd"`
}

// kaiStartSync: nach dem Start einmal abgleichen (der Stand kann sich offline geändert haben).
func (a *App) kaiStartSync() {
	time.Sleep(15 * time.Second)
	a.kaiSync(0, true)
	a.anzeigeAutomatisch() // Anzeige am Monitor aus KAI einrichten (einmalig, wenn ein Monitor dranhängt)
}

// ausKaiGesteuert: gekoppelt und Einstellungen aus KAI übernommen → am Gerät nur KAI-Adresse und Netzwerk
// änderbar (Festlegung 2026-10-24: Einstellungen werden in KAI gepflegt).
// Bildschirm/Bordmusik gelten ab der Kopplung als aus KAI gesteuert (sie haben keine KAI-Einstellungen, also nie
// KaiConfigRev > 0) — sonst verwarf ein Speichern der Konfig-Seite ihre Rolle, und das Gerät lief als Bordwächter
// weiter (MS-Beispiel 2026-10-26).
// Ebenso der Anzeigerwächter (2026-11-22): er hat keine KAI-Einstellungen, seine Rolle darf ein Speichern nicht verwerfen.
func ausKaiGesteuert(c *Config) bool {
	return c != nil && c.EdgeToken != "" && (c.KaiConfigRev > 0 || istKaiRolle(c.Rolle))
}

// sperreAusKai: was von einer Speicherung der Konfig-Seite übernommen wird. Ist das Gerät aus KAI gesteuert,
// nur KAI-Adresse, Netzwerk und Hostname (alle drei werden am Gerät gepflegt, auch bei Bildschirm/Bordmusik);
// der Rest (auch der Anzeige-Schlüssel) bleibt wie aus KAI übernommen. Rein, testbar.
func sperreAusKai(cur *Config, neu Config) (Config, bool) {
	if !ausKaiGesteuert(cur) {
		return neu, false
	}
	n := *cur
	n.KaiBaseURL, n.Network, n.Hostname = neu.KaiBaseURL, neu.Network, neu.Hostname
	return n, true
}
