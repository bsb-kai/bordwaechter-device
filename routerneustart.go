package main

// Router-Neustart per Modbus (2026-12-03: „sollten wir vorab noch den Modbus-Start testen“; Idee vom selben Morgen:
// „wäre auch Neustart durch HTML-Befehl, MQTT oder Modbus auch möglich?“). KAI schickt den Befehl „router_modbus_reboot“,
// der Bordwächter schreibt im Schiffsnetz Register 206 = 1 des Teltonika-Routers („Set parameters“: Reboot; gleiche Zählweise
// wie die Leseregister 147/378). Schneller als die SMS und ohne SMS-Dienst — geht aber nur, solange der Router per Netz
// antwortet; hängt er ganz, bleibt die SMS.
//
// Ablauf: erst schreiben (im Bordnetz, unabhängig vom Internet), dann quittieren. Startet der Router neu, bricht die
// Verbindung zu KAI ab; die Quittung wird alle 30 s nachgereicht, bis sie ankommt. Ausgeführt wird der Befehl je Nummer nur
// EINMAL — die Nummer steht in router-neustart.json neben der config.json, auch über einen Neustart des Bordwächters
// (sonst holte er den noch nicht quittierten Befehl nach dem Neustart erneut ab und startete den Router ein zweites Mal).

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const tRegNeustart = 206

type routerNeustartStand struct {
	N         int    `json:"n"`
	OK        bool   `json:"ok"`
	Fehler    string `json:"fehler,omitempty"`
	Quittiert bool   `json:"quittiert"`
}

func routerNeustartPfad() string {
	return filepath.Join(filepath.Dir(configPath()), "router-neustart.json")
}

func ladeRouterNeustart() routerNeustartStand {
	var s routerNeustartStand
	if b, err := os.ReadFile(routerNeustartPfad()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func speichereRouterNeustart(s routerNeustartStand) {
	b, _ := json.Marshal(s)
	tmp := routerNeustartPfad() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, routerNeustartPfad())
	}
}

// für Tests ersetzbar
var (
	routerSchreiben        = modbusWriteRegister
	routerQuittungPause    = 30 * time.Second
	routerQuittungVersuche = 120 // 1 h
)

// routerNeustartAusfuehren: schreibt den Neustart (einmal je Nummer) und liefert das Ergebnis für die Quittung.
// keineBestaetigung gilt als ausgeführt: der Auftrag ging hinaus, der Router startet womöglich schon neu.
func routerNeustartAusfuehren(n int, host string, port, unit int) routerNeustartStand {
	if st := ladeRouterNeustart(); st.N == n {
		return st // schon ausgeführt — nur noch quittieren
	}
	st := routerNeustartStand{N: n, OK: true}
	if strings.TrimSpace(host) == "" {
		st.OK, st.Fehler = false, "keine Router-Adresse eingetragen (Schiffe & Landestellen → Bordwächter → GPS-Quelle)"
	} else if err := routerSchreiben(host, port, unit, tRegNeustart, 1, 5*time.Second); err != nil {
		var kb keineBestaetigung
		if errors.As(err, &kb) {
			logEvent("info", "Router-Neustart per Modbus gesendet, der Router hat nicht mehr bestätigt (startet vermutlich schon neu)")
		} else {
			st.OK, st.Fehler = false, "Router nimmt den Neustart per Modbus nicht an: "+err.Error()
		}
	}
	speichereRouterNeustart(st)
	if st.OK {
		logEvent("info", "Router-Neustart per Modbus an "+host+" (Register 206) aus KAI")
	} else {
		logEvent("warn", st.Fehler)
	}
	return st
}

func (a *App) routerZiel() (string, int, int) {
	cfg := a.getCfg()
	host, port := strings.TrimSpace(cfg.GPS.Host), cfg.GPS.Port
	if k := a.getKai(); k != nil {
		if kc, err := k.GetTeltonikaConfig(); err == nil && strings.TrimSpace(kc.Host) != "" {
			host, port = strings.TrimSpace(kc.Host), kc.Port
		}
	}
	if port == 0 {
		port = 502
	}
	unit := cfg.GPS.Unit
	if unit == 0 {
		unit = 1 // Teltonika-Router: Slave 1
	}
	return host, port, unit
}

func (a *App) routerModbusNeustart(n int) {
	host, port, unit := a.routerZiel()
	st := routerNeustartAusfuehren(n, host, port, unit)
	for i := 0; i < routerQuittungVersuche && !st.Quittiert; i++ {
		if k := a.getKai(); k != nil && k.BefehlErledigtPruefen(st.N, st.OK, st.Fehler) == nil {
			st.Quittiert = true
			speichereRouterNeustart(st)
			return
		}
		time.Sleep(routerQuittungPause)
	}
}
