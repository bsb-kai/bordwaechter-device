package main

// Objekterkennung (optional, per Konfig zuschaltbar): fragt die HTTP-API eines lokal laufenden
// Frigate ab und meldet jeden neuen Treffer (person/boat …) über den vorhandenen Edge-Event-Weg
// an KAI — kind="detection", state=<label>, mit Standbild. Kein zweites Programm, keine externen
// Abhängigkeiten: Frigate macht die Erkennung, der Bordwächter ist die Brücke zu KAI.
//
// Läuft nur, wenn cfg.Detect.Enabled. Ist das Feature aus (oder kein AI-Beschleuniger/Frigate da),
// schläft die Schleife bloß — dasselbe Image läuft so als normaler Bordwächter weiter.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var detectHTTP = &http.Client{Timeout: 10 * time.Second}

var (
	detectStart  = time.Now()
	frigateLetzt *bool // zuletzt gemeldeter Zustand (nur Wechsel ins Geräte-Protokoll/KAI)
)

// frigateErreichbar schreibt nur WECHSEL ins Geräte-Protokoll (das nach KAI geht) — sonst sähe man in
// KAI nie, dass die Brücke Frigate nicht erreicht (vorher stand das nur im Journal am Gerät).
func frigateErreichbar(ok bool, grund string) {
	if frigateLetzt != nil && *frigateLetzt == ok {
		return
	}
	frigateLetzt = &ok
	if ok {
		logEvent("info", "Objekterkennung: Frigate erreichbar")
	} else {
		logEvent("warn", "Objekterkennung: Frigate nicht erreichbar ("+grund+")")
	}
}

// Ein Ereignis, wie es Frigates /api/events liefert (nur die Felder, die wir brauchen).
type frigateEvent struct {
	ID        string   `json:"id"`
	Camera    string   `json:"camera"`
	Label     string   `json:"label"`
	TopScore  float64  `json:"top_score"`
	Score     float64  `json:"score"`
	StartTime float64  `json:"start_time"`
	EndTime   *float64 `json:"end_time"` // nil = Objekt ist noch im Bild
	Zones     []string `json:"zones"`    // Zonen, die das Objekt betreten hat (Frigate)
	// Ab Frigate 0.14 steht die Sicherheit unter data.* (top_score/score oben sind dann leer) — vorher
	// galt jeder Treffer als 0 % und wurde unter dem Mindest-Score verworfen (MS-Beispiel 2026-11-02).
	Data struct {
		TopScore float64 `json:"top_score"`
		Score    float64 `json:"score"`
	} `json:"data"`
}

// sicherheit: die beste verfügbare Angabe (neue Frigate-Versionen unter data.*, alte oben). Rein, testbar.
func (e frigateEvent) imWasser() bool {
	for _, z := range e.Zones {
		if z == "wasser" {
			return true
		}
	}
	return false
}

func (e frigateEvent) sicherheit() float64 {
	for _, v := range []float64{e.Data.TopScore, e.TopScore, e.Data.Score, e.Score} {
		if v > 0 {
			return v
		}
	}
	return 0
}

func labelDe(l string) string {
	switch l {
	case "person":
		return "Person"
	case "boat":
		return "Boot"
	default:
		return l
	}
}

func (a *App) detectLoop() {
	seen := map[string]bool{} // schon gemeldete Frigate-Event-IDs (gegen Doppelmeldung)
	for {
		cfg := a.getCfg()
		if cfg.Detect.Enabled && cfg.Detect.FrigateURL != "" {
			a.pollFrigate(cfg, seen)
		} else {
			a.eng.ErkennungStand(false, false, time.Now())
		}
		sleepSec(cfg.Detect.PollSec, 3)
	}
}

func (a *App) pollFrigate(cfg *Config, seen map[string]bool) {
	base := strings.TrimRight(cfg.Detect.FrigateURL, "/")
	labels := cfg.Detect.Labels
	if labels == "" {
		labels = "person,boat"
	}
	q := fmt.Sprintf("%s/api/events?limit=50&include_thumbnails=0&labels=%s", base, url.QueryEscape(labels))
	resp, err := detectHTTP.Get(q)
	if err != nil {
		log.Printf("detect: Frigate nicht erreichbar: %v", err)
		frigateErreichbar(false, err.Error())
		a.eng.ErkennungStand(true, false, time.Now())
		return
	}
	frigateErreichbar(true, "")
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("detect: Frigate /api/events HTTP %d", resp.StatusCode)
		a.eng.ErkennungStand(true, false, time.Now())
		return
	}
	var events []frigateEvent
	if err := json.NewDecoder(resp.Body).Decode(&events); err != nil {
		log.Printf("detect: Antwort unlesbar: %v", err)
		a.eng.ErkennungStand(true, false, time.Now())
		return
	}
	a.eng.ErkennungStand(true, true, time.Now())
	// Welche Objekte gerade im Bild sind (Nummer je Objekt) — die SIFA-Logik entscheidet mit den Schaltern und der Ruhe,
	// ob daraus ein Bild auf der Seekarte bzw. ein Kamera-Alarm wird (schalter.go). Neue Schalter: jede erkannte Person
	// und jedes Boot zählt; älteres KAI ohne die Schalter: wie bisher nur die Arten aus „alarm_labels“.
	nurWasser := cfg.Detect.HorizontProzent > 0 || cfg.Detect.UntenProzent > 0
	arten := labels
	if schalterVon(cfg).Alt {
		arten = cfg.Detect.AlarmLabels
	}
	a.eng.Erkennungen(aktiveObjekte(events, arten, cfg.Detect.MinScore, nurWasser), time.Now())
	// Frigate liefert neueste zuerst; chronologisch melden (älteste zuerst).
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.ID == "" || seen[e.ID] {
			continue
		}
		if e.StartTime > 0 && e.StartTime < float64(detectStart.Unix()-60) {
			seen[e.ID] = true // vor dem Start dieses Programms erkannt → schon gemeldet (kein Nachmelden nach Neustart)
			continue
		}
		// Noch im Bild, aber (noch) nicht auf dem Wasser oder (noch) unter dem Mindest-Score: beim nächsten
		// Abruf erneut prüfen — Sicherheit und Zone wachsen, solange Frigate das Objekt verfolgt. Erst ein
		// beendetes Ereignis wird endgültig verworfen.
		score := e.sicherheit()
		passt := score >= cfg.Detect.MinScore && (!nurWasser || e.imWasser())
		if !passt {
			if e.EndTime != nil {
				seen[e.ID] = true
			}
			continue
		}
		seen[e.ID] = true // ab jetzt als gemeldet merken
		// Im Hafenkreis (oder ohne Position) kein Bild an KAI — nur die Erkennung selbst (03.12.)
		snap := ""
		if a.eng.BildErlaubt() {
			snap = fetchSnapshotB64(fmt.Sprintf("%s/api/events/%s/snapshot.jpg", base, url.PathEscape(e.ID)))
		}
		detail := fmt.Sprintf("%s erkannt (%.0f%%)", labelDe(e.Label), score*100)
		k := a.getKai()
		if k == nil || cfg.EdgeToken == "" {
			continue
		}
		// mit der Position des Schiffs beim Bild (vorher leer — 03.12.: Begegnungen sollen sich später finden lassen)
		if err := k.PostEvent("detection", e.Label, detail, a.eng.CurrentPos(), 0, snap); err != nil {
			log.Printf("detect: melden fehlgeschlagen: %v", err)
			delete(seen, e.ID) // beim nächsten Durchlauf erneut versuchen
		}
	}
	// Speicher begrenzen: die Merkliste nicht unbegrenzt wachsen lassen.
	if len(seen) > 5000 {
		for id := range seen {
			delete(seen, id)
		}
	}
}

// alarmAusErkennung: ist gerade ein Objekt einer Alarm-Art im Bild (laufendes Frigate-Ereignis, Sicherheit
// mindestens minScore)? Leer oder „aus“ = nie (KAI braucht einen echten Wert, um zurückzuschalten). Rein, testbar.
func alarmAusErkennung(events []frigateEvent, alarmLabels string, minScore float64, nurWasser bool) bool {
	arten := map[string]bool{}
	for _, l := range strings.Split(alarmLabels, ",") {
		if l = strings.TrimSpace(l); l != "" && l != "aus" {
			arten[l] = true
		}
	}
	if len(arten) == 0 {
		return false
	}
	for _, e := range events {
		if e.EndTime == nil && arten[e.Label] && e.sicherheit() >= minScore && (!nurWasser || e.imWasser()) {
			return true
		}
	}
	return false
}

// aktiveObjekte: Nummern der Objekte, die gerade im Bild sind (laufendes Frigate-Ereignis einer der Arten, Sicherheit
// mindestens minScore, auf Wunsch nur auf der Wasserfläche). Leer oder „aus“ = keine. Rein, testbar.
func aktiveObjekte(events []frigateEvent, artenListe string, minScore float64, nurWasser bool) []string {
	arten := map[string]bool{}
	for _, l := range strings.Split(artenListe, ",") {
		if l = strings.TrimSpace(l); l != "" && l != "aus" {
			arten[l] = true
		}
	}
	var ids []string
	for _, e := range events {
		if e.ID != "" && e.EndTime == nil && arten[e.Label] && e.sicherheit() >= minScore && (!nurWasser || e.imWasser()) {
			ids = append(ids, e.ID)
		}
	}
	return ids
}
