package main

// Router automatisch neu starten, wenn der GPS-Fix ausbleibt (2026-12-03: „der ausfall gps auf dem teltonika wie wird der
// erkannt und wer startet dann automatisch neu macht das der Bordwächter“ – „er sollte es automatisch machen“).
//
// Erkannt wird der Ausfall wie seit 0.1.142: Fix-Zeit (Register 147) gegen die Router-Uhr (Register 378). Neu: liegt der Fix länger
// als „nach … Min. ohne Fix“ zurück, schreibt der Bordwächter Register 206 = 1 (wie der Knopf „Router neu starten (Modbus)“ in KAI)
// und meldet das an KAI. Zwei Sperren verhindern Schleifen und doppelte Neustarts:
//   - Laufzeit des Routers (Register 1): läuft er noch keinen Mindestabstand, wird nicht neu gestartet. So startet ein zweiter
//     Bordwächter am selben Router (MS-BEISPIEL: Test und Produktion) nicht gleich noch einmal, und nach einem Neustart von Hand
//     (SMS/Modbus) wartet die Automatik ebenfalls.
//   - eigener letzter Versuch (gps-neustart.json neben der config.json, auch über einen Neustart des Bordwächters): frühestens
//     nach dem Mindestabstand wieder — auch wenn der Router das Schreiben abgelehnt hat.
// Ist ein Register nicht lesbar, gibt es keine Aussage und keinen Neustart (hängt der Router ganz, bleibt die SMS aus KAI).
// Einstellungen in KAI (Bordwächter → GPS-Quelle): an/aus (Vorgabe an), nach … Min. ohne Fix (Vorgabe 10), Mindestabstand (120).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const tRegUptime = 1

type autoNeustartEinst struct {
	An         bool
	NachMin    int
	AbstandMin int
}

func autoNeustartVon(cfg *Config) autoNeustartEinst {
	e := autoNeustartEinst{An: true, NachMin: 10, AbstandMin: 120}
	if cfg.GPS.AutoNeustart != nil {
		e.An = *cfg.GPS.AutoNeustart
	}
	if cfg.GPS.AutoNeustartMin > 0 {
		e.NachMin = cfg.GPS.AutoNeustartMin
	}
	if cfg.GPS.AutoNeustartAbstandMin > 0 {
		e.AbstandMin = cfg.GPS.AutoNeustartAbstandMin
	}
	return e
}

// autoNeustartFaellig (rein, testbar): soll jetzt neu gestartet werden? grund erklärt die Antwort (für Protokoll und Tests).
//
//	fixOk/alter     – Fix-Alter aus Register 147/378 (fixOk=false: keine Aussage)
//	uptimeOk/uptime – Laufzeit des Routers aus Register 1
//	letzter         – eigener letzter Versuch (Null = nie)
func autoNeustartFaellig(e autoNeustartEinst, fixOk bool, alter time.Duration, uptimeOk bool, uptime time.Duration, letzter, jetzt time.Time) (bool, string) {
	abstand := time.Duration(e.AbstandMin) * time.Minute
	switch {
	case !e.An:
		return false, "aus"
	case !fixOk:
		return false, "Fix-Zeit nicht lesbar"
	case alter < time.Duration(e.NachMin)*time.Minute:
		return false, "Fix aktuell"
	case !uptimeOk:
		return false, "Laufzeit des Routers nicht lesbar"
	case uptime < abstand:
		return false, fmt.Sprintf("Router läuft erst seit %d Min.", int(uptime.Minutes()))
	case !letzter.IsZero() && jetzt.Sub(letzter) < abstand:
		return false, fmt.Sprintf("letzter Versuch vor %d Min.", int(jetzt.Sub(letzter).Minutes()))
	}
	return true, fmt.Sprintf("GPS ohne Fix seit %d Min.", int(alter.Minutes()))
}

type gpsNeustartStand struct {
	At      time.Time `json:"at"`
	FixSeit string    `json:"fix_seit,omitempty"`
	OK      bool      `json:"ok"`
	Fehler  string    `json:"fehler,omitempty"`
}

func gpsNeustartPfad() string { return filepath.Join(filepath.Dir(configPath()), "gps-neustart.json") }

func ladeGpsNeustart() gpsNeustartStand {
	var s gpsNeustartStand
	if b, err := os.ReadFile(gpsNeustartPfad()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func speichereGpsNeustart(s gpsNeustartStand) {
	b, _ := json.Marshal(s)
	tmp := gpsNeustartPfad() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, gpsNeustartPfad())
	}
}

func routerUptime(host string, port, unit int, to time.Duration) (time.Duration, bool) {
	r, err := modbusReadHolding(host, port, unit, tRegUptime, 2, to)
	if err != nil || len(r) < 2 {
		return 0, false
	}
	return time.Duration(uint32(r[0])<<16|uint32(r[1])) * time.Second, true
}

// für Tests ersetzbar
var (
	gpsFixLesen        = teltonikaFixAlter
	routerUptimeLesen  = routerUptime
	gpsNeustartTakt    = 60 * time.Second
	gpsMeldungPause    = 30 * time.Second
	gpsMeldungVersuche = 120 // 1 h
)

// gpsNeustartPruefen: ein Durchgang. Liefert den neuen Stand, wenn neu gestartet wurde (sonst nil).
func gpsNeustartPruefen(e autoNeustartEinst, host string, port, unit int, jetzt time.Time) *gpsNeustartStand {
	if strings.TrimSpace(host) == "" {
		return nil
	}
	to := 4 * time.Second
	alter, fixText, fixOk := gpsFixLesen(host, port, unit, to)
	if !e.An || !fixOk || alter < time.Duration(e.NachMin)*time.Minute {
		return nil // nur bei Bedarf die Laufzeit lesen
	}
	up, upOk := routerUptimeLesen(host, port, unit, to)
	letzter := ladeGpsNeustart().At
	ok, grund := autoNeustartFaellig(e, fixOk, alter, upOk, up, letzter, jetzt)
	if !ok {
		return nil
	}
	st := gpsNeustartStand{At: jetzt, FixSeit: fixText, OK: true}
	if err := routerSchreiben(host, port, unit, tRegNeustart, 1, 5*time.Second); err != nil {
		var kb keineBestaetigung
		if !errors.As(err, &kb) {
			st.OK, st.Fehler = false, "Router nimmt den Neustart per Modbus nicht an: "+err.Error()
		}
	}
	speichereGpsNeustart(st)
	if st.OK {
		logEvent("warn", fmt.Sprintf("Router automatisch neu gestartet (%s, letzter Fix %s UTC) — Register 206 an %s", grund, fixText, host))
	} else {
		logEvent("warn", fmt.Sprintf("Router automatisch neu starten (%s) fehlgeschlagen: %s", grund, st.Fehler))
	}
	return &st
}

func (a *App) gpsNeustartLoop() {
	time.Sleep(90 * time.Second)
	for {
		cfg := a.getCfg()
		// Nicht an der GPS-Quelle des Geräts festmachen (0.1.159): in der Produktion steht sie bei allen Bordwächtern auf
		// „manual“, die Position läuft über die Router-Diagnose an KAI — der Router ist trotzdem das GPS des Schiffs. Maßgeblich
		// ist die Router-Adresse (routerZiel: aus KAI bzw. GPS-Quelle). Nur mit USB-GPS-Maus nicht: dann hat der Router
		// womöglich gar kein GPS, eine alte Fix-Zeit hieße dort nichts.
		if cfg.GPS.Source != "nmea" {
			ri := a.routerGemerkt() // höchstens alle 5 Min. aus KAI, ohne Netz „Host“
			if st := gpsNeustartPruefen(autoNeustartVon(cfg), ri.Host, ri.Port, ri.Unit, time.Now()); st != nil {
				go a.gpsNeustartMelden(*st)
			}
		}
		time.Sleep(gpsNeustartTakt)
	}
}

// gpsNeustartMelden: an KAI melden — der Router startet gerade neu, also bis zu 1 h alle 30 s nachreichen. Kennt KAI den Weg noch
// nicht (älteres KAI: 404), aufgeben; im Geräte-Protokoll steht es ohnehin.
func (a *App) gpsNeustartMelden(st gpsNeustartStand) {
	for i := 0; i < gpsMeldungVersuche; i++ {
		if k := a.getKai(); k != nil {
			_, code, err := k.do("POST", "/api/edge/router-auto-neustart", map[string]any{
				"at": st.At.UTC().Format(time.RFC3339), "fix_seit": st.FixSeit, "ok": st.OK, "fehler": st.Fehler,
			})
			if err == nil && code < 300 {
				return
			}
			if err == nil && code == 404 {
				return
			}
		}
		time.Sleep(gpsMeldungPause)
	}
}
