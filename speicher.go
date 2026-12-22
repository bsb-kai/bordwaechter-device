package main

// Speicherkarte (2026-12-22): ein Bordmusik-Gerät lief voll (rund 1 GB je Stunde), und dabei fiel auf, dass das System nur
// 14 GB nutzt, obwohl 64-GB-Karten gesteckt sein sollen — kopiertes 16-GB-Abbild, Partition nie vergrößert.
//   1. Herzschlag meldet die echte Kartengröße und wie viel davon brachliegt (karteLesen, nur /sys, keine Zusatzprogramme).
//   2. Diagnose zeigt Aufteilung, größte Ordner/Dateien und gelöschte, noch offene Dateien (die verschwinden beim Neustart).
//   3. Befehl „speicher_vergroessern“ aus KAI: Systempartition bis zum Kartenende, danach das Dateisystem — im Betrieb.
//   4. Ab 80 % schreibt das Gerät die größten Dateien einmal je Tag ins Protokoll — nach einem Neustart wäre die Spur weg.
//
// Vergrößert wird NUR der eindeutige Fall: MBR-Tabelle, ext4, Systempartition ist die LETZTE auf der Karte. Der Anfang der
// Partition bleibt, wo er ist (sonst wären die Daten weg) — vor und nach dem Schreiben geprüft. Alles andere: Fehlertext.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	sektor       = 512
	gb           = 1e9
	brachMinByte = int64(1 * gb) // darunter lohnt es nicht (Ausrichtung, Rundung)
)

type karteInfo struct {
	Platte    string // mmcblk0
	Teil      string // mmcblk0p2
	Nr        int
	Start     int64 // Sektoren
	TeilByte  int64
	KarteByte int64
	FsByte    int64
	Letzte    bool // keine Partition dahinter
}

// brachByte: so viel der Karte nutzt das System nicht — Platz hinter der Partition und Partition größer als das Dateisystem.
// Die Verwaltung von ext4 (bis ~5 %) zählt nicht als brach.
func (k karteInfo) brachByte() int64 {
	if !k.Letzte {
		return 0
	}
	b := k.KarteByte - (k.Start*sektor + k.TeilByte)
	if b < brachMinByte {
		b = 0
	}
	if d := k.TeilByte - k.FsByte; k.FsByte > 0 && d > brachMinByte && float64(d) > 0.10*float64(k.TeilByte) {
		b += d
	}
	return b
}

func zahlDatei(p string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(readFileStr(p)), 10, 64)
	return v, err == nil
}

// karteAusSys liest Karte und Partition aus einem /sys-Ordner der Partition (…/block/mmcblk0/mmcblk0p2). Testbar.
func karteAusSys(teilDir string) (karteInfo, error) {
	k := karteInfo{Teil: filepath.Base(teilDir), Platte: filepath.Base(filepath.Dir(teilDir))}
	nr, ok := zahlDatei(filepath.Join(teilDir, "partition"))
	if !ok {
		return k, fmt.Errorf("%s ist keine Partition", k.Teil)
	}
	k.Nr = int(nr)
	start, ok1 := zahlDatei(filepath.Join(teilDir, "start"))
	gr, ok2 := zahlDatei(filepath.Join(teilDir, "size"))
	ges, ok3 := zahlDatei(filepath.Join(filepath.Dir(teilDir), "size"))
	if !ok1 || !ok2 || !ok3 {
		return k, fmt.Errorf("Größe von %s nicht lesbar", k.Teil)
	}
	k.Start, k.TeilByte, k.KarteByte, k.Letzte = start, gr*sektor, ges*sektor, true
	andere, _ := filepath.Glob(filepath.Join(filepath.Dir(teilDir), "*", "start"))
	for _, a := range andere {
		if s, ok := zahlDatei(a); ok && s > start {
			k.Letzte = false
		}
	}
	return k, nil
}

func karteLesen(pfad string) (karteInfo, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(pfad, &st); err != nil {
		return karteInfo{}, err
	}
	dev := uint64(st.Dev)
	maj := (dev>>8)&0xfff | (dev>>32)&^uint64(0xfff)
	min := dev&0xff | (dev>>12)&^uint64(0xff)
	dir, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", maj, min))
	if err != nil {
		return karteInfo{}, fmt.Errorf("Systemlaufwerk nicht gefunden: %w", err)
	}
	k, err := karteAusSys(dir)
	if err != nil {
		return k, err
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(pfad, &fs) == nil {
		k.FsByte = int64(fs.Blocks) * int64(fs.Bsize)
	}
	return k, nil
}

func befehlLaufen(frist time.Duration, eingabe, name string, arg ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), frist)
	defer cancel()
	c := exec.CommandContext(ctx, name, arg...)
	c.Env = append(os.Environ(), "LC_ALL=C", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	if eingabe != "" {
		c.Stdin = strings.NewReader(eingabe)
	}
	b, err := c.CombinedOutput()
	t := strings.TrimSpace(string(b))
	if err != nil {
		if len(t) > 300 {
			t = t[len(t)-300:]
		}
		return t, fmt.Errorf("%s: %v %s", name, err, t)
	}
	return t, nil
}

var reTeilZeile = regexp.MustCompile(`start=\s*(\d+),\s*size=\s*(\d+)`)

// teilAusDump: Anfang und Größe (Sektoren) der Partition aus „sfdisk -d“; nur MBR (label: dos).
func teilAusDump(dump, geraet string) (start, groesse int64, err error) {
	if !strings.Contains(dump, "label: dos") {
		return 0, 0, fmt.Errorf("Partitionstabelle ist nicht vom Typ MBR — von Hand prüfen")
	}
	for _, z := range strings.Split(dump, "\n") {
		if f := strings.Fields(z); len(f) == 0 || f[0] != geraet {
			continue
		}
		if m := reTeilZeile.FindStringSubmatch(z); m != nil {
			start, _ = strconv.ParseInt(m[1], 10, 64)
			groesse, _ = strconv.ParseInt(m[2], 10, 64)
			return start, groesse, nil
		}
	}
	return 0, 0, fmt.Errorf("%s steht nicht in der Partitionstabelle", geraet)
}

func dateisystemVon(pfad string) string {
	for _, z := range strings.Split(readFileStr("/proc/self/mounts"), "\n") {
		if f := strings.Fields(z); len(f) > 2 && f[1] == pfad {
			return f[2]
		}
	}
	return ""
}

// speicherVergroessern: Partition bis zum Kartenende, dann das Dateisystem. pfad = Einhängepunkt ("/"), sicherung = Ordner
// für die alte Partitionstabelle. Liefert den Text fürs Protokoll. Mehrfach aufrufbar (ist nichts brach, passiert nichts).
func speicherVergroessern(pfad, sicherung string) (string, error) {
	k, err := karteLesen(pfad)
	if err != nil {
		return "", err
	}
	if !k.Letzte {
		return "", fmt.Errorf("hinter der Systempartition %s liegt eine weitere — nicht vergrößert", k.Teil)
	}
	if k.brachByte() < brachMinByte {
		return fmt.Sprintf("Speicher ist schon vollständig genutzt (Karte %.0f GB)", float64(k.KarteByte)/gb), nil
	}
	if fs := dateisystemVon(pfad); fs != "ext4" {
		return "", fmt.Errorf("Dateisystem ist %q statt ext4 — nicht vergrößert", fs)
	}
	platte, teil := "/dev/"+k.Platte, "/dev/"+k.Teil
	vorher := k.FsByte
	if k.KarteByte-(k.Start*sektor+k.TeilByte) >= brachMinByte {
		dump, err := befehlLaufen(30*time.Second, "", "sfdisk", "-d", platte)
		if err != nil {
			return "", err
		}
		start, _, err := teilAusDump(dump, teil)
		if err != nil {
			return "", err
		}
		if start != k.Start {
			return "", fmt.Errorf("Partitionstabelle passt nicht zum laufenden System (Anfang %d statt %d) — nichts geändert", start, k.Start)
		}
		// Alte Tabelle aufheben (zurückspielen: sfdisk <Karte> < Datei); ohne Sicherung wird nichts geändert
		if err := os.WriteFile(filepath.Join(sicherung, "partitionen-vorher.txt"), []byte(dump+"\n"), 0o600); err != nil {
			return "", fmt.Errorf("Sicherung der Partitionstabelle fehlgeschlagen: %w", err)
		}
		args := []string{"--no-reread", "--no-tell-kernel", "--force", "-N", strconv.Itoa(k.Nr), platte}
		if _, err := befehlLaufen(30*time.Second, ",+\n", "sfdisk", append([]string{"--no-act"}, args...)...); err != nil {
			return "", fmt.Errorf("Probe abgelehnt, nichts geändert: %w", err)
		}
		if _, err := befehlLaufen(60*time.Second, ",+\n", "sfdisk", args...); err != nil {
			return "", err
		}
		syscall.Sync()
		neu, err := befehlLaufen(30*time.Second, "", "sfdisk", "-d", platte)
		if err != nil {
			return "", err
		}
		s2, g2, err := teilAusDump(neu, teil)
		if err != nil || s2 != k.Start || g2*sektor <= k.TeilByte {
			_, rErr := befehlLaufen(30*time.Second, dump+"\n", "sfdisk", "--no-reread", "--no-tell-kernel", "--force", platte)
			return "", fmt.Errorf("Partition nach dem Schreiben nicht wie erwartet, alte Tabelle zurückgespielt (Fehler dabei: %v)", rErr)
		}
		// Dem laufenden System die neue Größe sagen; geht das nicht, liest es sie beim nächsten Start
		if _, err := befehlLaufen(30*time.Second, "", "partx", "-u", "--nr", strconv.Itoa(k.Nr), platte); err != nil {
			return "", fmt.Errorf("Partition ist vergrößert, das laufende System übernimmt sie erst nach einem Neustart — danach „Speicher vergrößern“ noch einmal (%w)", err)
		}
	}
	if _, err := befehlLaufen(30*time.Minute, "", "resize2fs", teil); err != nil {
		return "", err
	}
	n, err := karteLesen(pfad)
	if err != nil {
		return "", err
	}
	if n.FsByte <= vorher {
		return "", fmt.Errorf("Dateisystem ist nicht gewachsen (%.1f GB)", float64(n.FsByte)/gb)
	}
	return fmt.Sprintf("Speicher vergrößert: %.1f → %.1f GB (Karte %.0f GB)", float64(vorher)/gb, float64(n.FsByte)/gb, float64(n.KarteByte)/gb), nil
}

// speicherBefehl: aus KAI, Quittung mit Ergebnis; das Ergebnis steht zusätzlich im Geräte-Protokoll.
func (a *App) speicherBefehl(n int) {
	text, err := speicherVergroessern("/", filepath.Dir(configPath()))
	a.setSys(collectSystem())
	fehler := ""
	if err != nil {
		fehler = err.Error()
		logEvent("warn", "Speicher vergrößern: "+fehler)
	} else {
		logEvent("info", text)
	}
	for i := 0; i < 20; i++ {
		if k := a.getKai(); k != nil && k.BefehlErledigtPruefen(n, err == nil, fehler) == nil {
			return
		}
		time.Sleep(15 * time.Second)
	}
}

type grosseDatei struct {
	Pfad string
	Byte int64
	Weg  bool // gelöscht, aber noch von einem Programm offen gehalten
}

// offeneGeloeschte: Dateien, die ein Programm noch offen hält, obwohl sie gelöscht sind — sie belegen Platz, stehen in keinem
// Ordner und sind nach einem Neustart spurlos weg.
func offeneGeloeschte(proc string) []grosseDatei {
	var out []grosseDatei
	gesehen := map[string]bool{}
	fds, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "fd", "*"))
	for _, fd := range fds {
		ziel, err := os.Readlink(fd)
		if err != nil || !strings.HasSuffix(ziel, " (deleted)") || strings.HasPrefix(ziel, "/memfd:") || strings.HasPrefix(ziel, "/dev/shm/") {
			continue
		}
		var st syscall.Stat_t
		if syscall.Stat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
			continue
		}
		key := fmt.Sprintf("%d:%d", st.Dev, st.Ino)
		if gesehen[key] {
			continue
		}
		gesehen[key] = true
		prog := strings.TrimSpace(readFileStr(filepath.Join(filepath.Dir(filepath.Dir(fd)), "comm")))
		out = append(out, grosseDatei{Pfad: strings.TrimSuffix(ziel, " (deleted)") + " [" + prog + "]", Byte: int64(st.Blocks) * 512, Weg: true})
	}
	return out
}

// groessteDateien: die n größten Dateien des Systemlaufwerks (nur dieses Laufwerk, belegter Platz), höchstens frist lang.
func groessteDateien(wurzel string, n int, frist time.Duration) (liste []grosseDatei, vollstaendig bool) {
	var w syscall.Stat_t
	if syscall.Stat(wurzel, &w) != nil {
		return nil, false
	}
	ende := time.Now().Add(frist)
	vollstaendig = true
	_ = filepath.WalkDir(wurzel, func(p string, d os.DirEntry, err error) error {
		if time.Now().After(ende) {
			vollstaendig = false
			return filepath.SkipAll
		}
		if err != nil {
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		if d.IsDir() {
			if st.Dev != w.Dev {
				return filepath.SkipDir
			}
			return nil
		}
		if b := int64(st.Blocks) * 512; b >= 1<<20 {
			liste = append(liste, grosseDatei{Pfad: p, Byte: b})
			if len(liste) > 4*n+200 {
				liste = groessteZuerst(liste, n)
			}
		}
		return nil
	})
	return groessteZuerst(liste, n), vollstaendig
}

func groessteZuerst(l []grosseDatei, n int) []grosseDatei {
	sort.SliceStable(l, func(i, j int) bool { return l[i].Byte > l[j].Byte })
	if len(l) > n {
		l = l[:n]
	}
	return l
}

func dateiText(l []grosseDatei, trenner string) string {
	var z []string
	for _, d := range l {
		t := fmt.Sprintf("%.0f MB %s", float64(d.Byte)/1e6, d.Pfad)
		if d.Weg {
			t += " (gelöscht, noch offen)"
		}
		z = append(z, t)
	}
	return strings.Join(z, trenner)
}

// speicherDiagnose: Punkte für die Diagnose in KAI.
func speicherDiagnose() []diagPunkt {
	var p []diagPunkt
	if k, err := karteLesen("/"); err != nil {
		p = append(p, diagPunkt{Titel: "Speicherkarte", Befehl: "Karte und Systempartition", Ausgabe: err.Error()})
	} else {
		t := fmt.Sprintf("Karte /dev/%s: %.1f GB\nSystempartition /dev/%s: %.1f GB\nDateisystem: %.1f GB\nungenutzt: %.1f GB",
			k.Platte, float64(k.KarteByte)/gb, k.Teil, float64(k.TeilByte)/gb, float64(k.FsByte)/gb, float64(k.brachByte())/gb)
		p = append(p, diagPunkt{Titel: "Speicherkarte", Befehl: "Karte und Systempartition",
			Ausgabe: t + "\n\n" + diagShell("lsblk -o NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT 2>&1"), OK: janein(k.brachByte() == 0)})
	}
	dateien, ganz := groessteDateien("/", 25, 60*time.Second)
	aus := dateiText(dateien, "\n")
	if !ganz {
		aus += "\n…(nach 60 s abgebrochen, Liste unvollständig)"
	}
	p = append(p, diagPunkt{Titel: "Größte Dateien", Befehl: "Systemlaufwerk durchsuchen", Ausgabe: aus})
	weg := dateiText(groessteZuerst(offeneGeloeschte("/proc"), 15), "\n")
	if weg == "" {
		weg = "keine"
	}
	p = append(p, diagPunkt{Titel: "Gelöschte, noch offene Dateien", Befehl: "belegen Platz bis zum Neustart des Programms", Ausgabe: weg})
	ordner := "keine Angabe"
	if o, err := befehlLaufen(60*time.Second, "", "sh", "-c", "du -xm --max-depth=4 / 2>/dev/null | sort -rn | head -25"); err == nil {
		ordner = o
	}
	return append(p, diagPunkt{Titel: "Größte Ordner (MB)", Befehl: "du -xm --max-depth=4 / | sort -rn", Ausgabe: ordner})
}

const speicherVollPct = 80.0

var speicherGemeldet time.Time

// speicherSpur: ab 80 % einmal je Tag die größten Dateien ins Protokoll (geht an KAI) — bevor ein Neustart sie wegräumt.
func speicherSpur(pct *float64) {
	if pct == nil || *pct < speicherVollPct || time.Since(speicherGemeldet) < 24*time.Hour {
		return
	}
	speicherGemeldet = time.Now()
	go func(v float64) {
		l, _ := groessteDateien("/", 6, 60*time.Second)
		l = groessteZuerst(append(l, offeneGeloeschte("/proc")...), 6)
		logEvent("warn", fmt.Sprintf("Speicher zu %.0f %% belegt. Größte Dateien: %s", v, dateiText(l, " · ")))
	}(*pct)
}
