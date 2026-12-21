package main

// GPS des Routers automatisch auch am Gerät (ab 0.1.160; 2026-12-03: „Alles, was in KAI ist, muss die GPS-Koordinaten
// benutzen … Diese Einstellung manuell und Teltonika war doch nur bezogen auf den Bordwächter selber“ — „es muss doch jetzt
// endlich mal passen“).
//
// Vorher: KAI bekam die Position auf allen Schiffen über die Router-Diagnose (teltonika.go, Register 143/145/179), das Gerät
// selbst aber nur, wenn seine GPS-Quelle auf „teltonika“ stand — in der Produktion stand sie bei allen 19 Bordwächtern auf
// „manual“ (Vorgabe, Lat-Register Platzhalter 0). Seekarte und Pilot am Steuerstand und der Kurs-Alarm hatten dort keine
// Position.
//
// 03.12. abends: „automatisch GPS des Routers, USB und dann noch wieder Teltonika, das versteht doch gar keiner“ → ab 0.1.161
// gibt es nur noch ZWEI Möglichkeiten: „Router“ (Vorgabe; gespeichert als „teltonika“, ältere Werte „manual“/leer gelten genauso) und
// „USB-GPS-Maus“ („nmea“). Register, Port, Unit und Format stellt niemand mehr ein — sie kommen aus der Registerkarte in KAI.
//
// Router: kennt das Gerät eine Router-Adresse (aus KAI oder „Host“), liest
// es dieselben Register wie die Router-Diagnose für KAI — aus der Registerkarte in KAI, sonst Breite 143, Länge 145, Tempo 179
// (float32, wie am Teltonika der MS-BEISPIEL geprüft). Eine EINE Quelle, keine Einstellung nötig. Eine von Hand gesetzte Position
// (/api/position, nur zum Testen) geht vor, solange sie frisch ist. „teltonika“ (eigene Register) und „nmea“ (USB-GPS-Maus)
// bleiben wie gehabt.
//
// Doppelt an KAI geht nichts: im automatischen Betrieb meldet das Gerät seine Position nur, wenn die Router-Diagnose aus ist —
// sonst kommt sie für KAI schon über die Router-Diagnose (wie bisher).

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type routerInfo struct {
	Host                     string
	Port, Unit               int
	LatReg, LngReg, SpeedReg int
	Format                   string
	At                       time.Time
}

// routerGpsRegister (rein, testbar): GPS-Register aus der Registerkarte in KAI, sonst die Teltonika-Werte.
func routerGpsRegister(regs []tRegDef) (lat, lng, speed int, format string) {
	lat, lng, speed, format = 143, 145, 179, "float32"
	for _, r := range regs {
		if r.typ != "" && r.typ != "float32" {
			continue
		}
		switch r.measure {
		case "gps_latitude":
			lat = r.addr
		case "gps_longitude":
			lng = r.addr
		case "gps_speed":
			speed = r.addr
		}
	}
	return
}

var (
	routerCacheMu sync.Mutex
	routerCache   routerInfo
	routerHolen   = func(a *App) (teltonikaCfg, error) { // für Tests ersetzbar
		if k := a.getKai(); k != nil {
			return k.GetTeltonikaConfig()
		}
		return teltonikaCfg{}, fmt.Errorf("keine KAI-Verbindung")
	}
)

// routerGemerkt: Router-Adresse und GPS-Register, höchstens alle 5 Minuten aus KAI geholt (das GPS fragt alle 5 s). Ohne KAI gilt
// die Adresse aus „Host“ und die Teltonika-Register — so läuft es auch ohne Netz.
func (a *App) routerGemerkt() routerInfo {
	routerCacheMu.Lock()
	defer routerCacheMu.Unlock()
	if !routerCache.At.IsZero() && time.Since(routerCache.At) < 5*time.Minute {
		return routerCache
	}
	cfg := a.getCfg()
	ri := routerInfo{Host: strings.TrimSpace(cfg.GPS.Host), Port: cfg.GPS.Port, Unit: cfg.GPS.Unit, At: time.Now()}
	var regs []tRegDef
	if kc, err := routerHolen(a); err == nil {
		if strings.TrimSpace(kc.Host) != "" {
			ri.Host, ri.Port = strings.TrimSpace(kc.Host), kc.Port
		}
		regs = kc.Regs
	}
	ri.LatReg, ri.LngReg, ri.SpeedReg, ri.Format = routerGpsRegister(regs)
	if ri.Port == 0 {
		ri.Port = 502
	}
	if ri.Unit == 0 {
		ri.Unit = 1
	}
	routerCache = ri
	return ri
}

// autoGPS: GPS-Quelle „manual“ = automatisch das GPS des Routers (s. oben).
type autoGPS struct{ a *App }

func (g *autoGPS) Read() (Position, error) {
	if p, err := g.a.manual.Read(); err == nil && time.Since(p.TS) < 2*time.Minute {
		return p, nil // von Hand gesetzt (Test)
	}
	ri := g.a.routerGemerkt()
	if ri.Host == "" {
		return Position{}, fmt.Errorf("keine Router-Adresse — GPS des Routers nicht lesbar")
	}
	c := *g.a.getCfg()
	c.GPS.Host, c.GPS.Port, c.GPS.Unit = ri.Host, ri.Port, ri.Unit
	c.GPS.LatReg, c.GPS.LngReg, c.GPS.SpeedReg, c.GPS.HeadingReg, c.GPS.Format = ri.LatReg, ri.LngReg, ri.SpeedReg, -1, ri.Format
	return (&TeltonikaGPS{cfg: &c}).Read()
}

// gpsQuelleBauen: „nmea“ = USB-GPS-Maus, alles andere = Router (s. oben).
func (a *App) gpsQuelleBauen(cfg *Config) GPSSource {
	if cfg.GPS.Source == "nmea" {
		return buildGPS(cfg, a.manual)
	}
	return &autoGPS{a: a}
}

// positionAnKai: im automatischen Betrieb nur melden, wenn die Router-Diagnose aus ist (sonst bekommt KAI die Position dort).
func (a *App) positionAnKai(cfg *Config, src GPSSource) bool {
	if !cfg.SendPosition {
		return false
	}
	if _, auto := src.(*autoGPS); auto {
		return !a.getReportTeltonika()
	}
	return true
}
