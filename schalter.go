package main

import "time"

// Erkennung, Anzeige und SIFA getrennt (Papier „Bordwächter: Kamera, SIFA und Seekarte“, 2026-12-03,
// https://claude.ai/artifact/Bqvk92u3TcTbpGpHwfFxRj):
//   - Erkennung: Personen und Boote, jede Erkennung mit Bild und Position an KAI (auch in der Ruhe).
//   - Anzeige: Erkennung auf der Seekarte zeigen ja/nein — hängt nicht mehr an der SIFA.
//   - SIFA (Lampe und Hupe): an/aus · Totmann · Alarm bei Kamera-Erkennung · Alarm bei Kursabweichung.
//   - Ruhe: EINE Regel für Bild, Kamera-Alarm, Kurs und Totmann — Hafenkreis und/oder unter X km/h.
// Die Auswahl „Auslöser“ (trigger_combo) und die zwei getrennten Ruhe-Einstellungen entfallen. Fehlen die neuen Felder
// (älteres KAI), werden sie aus den alten abgeleitet — so verhält sich kein Gerät aus Versehen anders.

type schalter struct {
	SifaAn      bool    // Lampe und Hupe überhaupt
	Totmann     bool    // regelmäßige Aufforderung, auch ganz ohne Kamera
	KameraAlarm bool    // jede erkannte Person / jedes Boot
	KursAlarm   bool    // Kursabweichung (Grenze neben der Fahrrinne)
	Anzeige     bool    // Erkennung als Bild auf der Seekarte
	RuheHafen   bool    // Ruhe im Hafenkreis
	RuheMinKmh  float64 // Ruhe unter X km/h (0 = aus)
	Alt         bool    // aus den alten Feldern abgeleitet (älteres KAI)
}

func wahr(b *bool, sonst bool) bool {
	if b == nil {
		return sonst
	}
	return *b
}

// schalterVon liest die Schalter aus der Konfig. Rein, testbar.
func schalterVon(cfg *Config) schalter {
	s := cfg.SIFA
	tc := s.TriggerCombo
	// Rückfall aus den alten Feldern: wie bisher ausgewertet. Welche Arten zählen, filtert dabei die Erkennung selbst
	// (älteres KAI: nur die aus „alarm_labels“, detect.go) — die SIFA fragt nur, ob die Kamera zum Auslöser gehört.
	camUsed := tc == "camera" || tc == "both" || tc == "either" || tc == ""
	kameraAlt := camUsed
	kursAlt := tc == "gps" || tc == "both" || tc == "either" || tc == ""
	ruheMinAlt := s.MinKmh
	if s.CameraMinKmh > ruheMinAlt {
		ruheMinAlt = s.CameraMinKmh
	}
	r := schalter{
		SifaAn:      wahr(s.An, tc != "aus"),
		Totmann:     s.DeadmanOn || (s.An == nil && tc == "manuell"),
		KameraAlarm: wahr(s.KameraAlarm, kameraAlt),
		KursAlarm:   wahr(s.KursAlarm, kursAlt),
		Anzeige:     wahr(cfg.Detect.Seekarte, kameraAlt),
		RuheHafen:   wahr(s.RuheHafen, s.HarborOff || s.CameraHarborOff),
		RuheMinKmh:  ruheMinAlt,
		Alt:         s.An == nil && s.KameraAlarm == nil && s.KursAlarm == nil && cfg.Detect.Seekarte == nil,
	}
	if s.RuheMinKmh != nil {
		r.RuheMinKmh = *s.RuheMinKmh
	}
	return r
}

// istDunkel: zwischen Sonnenuntergang und -aufgang an der Position (Papier: „Kamera · Erkennung eingeschränkt (dunkel)“ —
// im Dunkeln hat die Kamera bisher nichts erkannt, 27./29.11.: Begegnungen um 07:05, 17:05 und 19:01 Uhr ohne Meldung).
func istDunkel(now time.Time, lat, lng float64) bool {
	u := now.UTC()
	auf, unter, ok := sonnenzeiten(u, lat, lng)
	if !ok {
		return false
	}
	return u.Before(auf) || !u.Before(unter)
}
