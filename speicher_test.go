package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// /sys-Nachbau: Karte mit Boot- (p1) und Systempartition (p2)
func sysKarte(t *testing.T, karteSekt, start, groesse int64, dahinter bool) string {
	t.Helper()
	platte := filepath.Join(t.TempDir(), "mmcblk0")
	teil := func(name string, nr, s, g int64) {
		d := filepath.Join(platte, name)
		_ = os.MkdirAll(d, 0o755)
		for f, v := range map[string]int64{"partition": nr, "start": s, "size": g} {
			_ = os.WriteFile(filepath.Join(d, f), []byte(strconv.FormatInt(v, 10)+"\n"), 0o644)
		}
	}
	teil("mmcblk0p1", 1, 16384, 1048576)
	teil("mmcblk0p2", 2, start, groesse)
	if dahinter {
		teil("mmcblk0p3", 3, start+groesse, 2048)
	}
	_ = os.WriteFile(filepath.Join(platte, "size"), []byte(strconv.FormatInt(karteSekt, 10)), 0o644)
	return filepath.Join(platte, "mmcblk0p2")
}

func TestKarteBrach(t *testing.T) {
	const start = 1064960
	g16, g64 := int64(30e6), int64(122e6) // Sektoren: ~15,4 GB / ~62,5 GB
	faelle := []struct {
		name          string
		karte, teilGr int64
		fsAnteil      float64
		dahinter      bool
		min, max      float64
	}{
		{"64-GB-Karte mit 16-GB-Abbild", g64, g16 - start, 0.97, false, 46, 48},
		{"ganz genutzt", g64, g64 - start, 0.97, false, 0, 0},
		{"echte 16-GB-Karte", g16, g16 - start, 0.97, false, 0, 0},
		{"Partition groß, Dateisystem noch klein", g64, g64 - start, 0.24, false, 45, 48},
		{"weitere Partition dahinter", g64, g16 - start, 0.97, true, 0, 0},
	}
	for _, f := range faelle {
		k, err := karteAusSys(sysKarte(t, f.karte, start, f.teilGr, f.dahinter))
		if err != nil {
			t.Fatalf("%s: %v", f.name, err)
		}
		k.FsByte = int64(float64(k.TeilByte) * f.fsAnteil)
		if b := float64(k.brachByte()) / gb; b < f.min || b > f.max {
			t.Errorf("%s: brach %.1f GB, erwartet %v–%v", f.name, b, f.min, f.max)
		}
		if k.Nr != 2 || k.Platte != "mmcblk0" || k.Teil != "mmcblk0p2" {
			t.Errorf("%s: %+v", f.name, k)
		}
	}
}

func TestTeilAusDump(t *testing.T) {
	dump := "label: dos\nlabel-id: 0x1234abcd\ndevice: /dev/mmcblk0\nunit: sectors\n\n" +
		"/dev/mmcblk0p1 : start=       16384, size=     1048576, type=c\n/dev/mmcblk0p2 : start=     1064960, size=    28935040, type=83\n"
	s, g, err := teilAusDump(dump, "/dev/mmcblk0p2")
	if err != nil || s != 1064960 || g != 28935040 {
		t.Fatalf("%d %d %v", s, g, err)
	}
	if _, _, err := teilAusDump(strings.Replace(dump, "label: dos", "label: gpt", 1), "/dev/mmcblk0p2"); err == nil {
		t.Fatal("GPT muss abgelehnt werden")
	}
	if _, _, err := teilAusDump(dump, "/dev/mmcblk0p9"); err == nil {
		t.Fatal("fehlende Partition muss ein Fehler sein")
	}
}

func TestGroessteDateien(t *testing.T) {
	d := t.TempDir()
	for name, mb := range map[string]int{"klein": 2, "a/gross": 6, "a/b/mittel": 4} {
		p := filepath.Join(d, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, make([]byte, mb<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l, ganz := groessteDateien(d, 2, 10*time.Second)
	if !ganz || len(l) != 2 || filepath.Base(l[0].Pfad) != "gross" || filepath.Base(l[1].Pfad) != "mittel" {
		t.Fatalf("%v %v", l, ganz)
	}
}

func TestOffeneGeloeschte(t *testing.T) {
	p := filepath.Join(t.TempDir(), "verschwunden")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.Write(make([]byte, 3<<20))
	_ = f.Sync()
	_ = os.Remove(p)
	for _, x := range offeneGeloeschte("/proc") {
		if strings.HasPrefix(x.Pfad, p) && x.Weg && x.Byte >= 3<<20 {
			return
		}
	}
	t.Fatal("gelöschte, offene Datei nicht gefunden")
}

// Echter Lauf auf einem Schleifenlaufwerk (braucht root): SPEICHER_PRUEF_MOUNT = eingehängtes Dateisystem.
// Aufgebaut von pruef-speicher.sh, läuft in der Bau-Pipeline.
func TestVergroessernEcht(t *testing.T) {
	m := os.Getenv("SPEICHER_PRUEF_MOUNT")
	if m == "" {
		t.Skip("nur mit pruef-speicher.sh")
	}
	vor, err := karteLesen(m)
	if err != nil || vor.brachByte() < brachMinByte {
		t.Fatalf("Ausgangslage: %+v %v", vor, err)
	}
	text, err := speicherVergroessern(m, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Log(text)
	nach, _ := karteLesen(m)
	if nach.Start != vor.Start || nach.brachByte() != 0 || nach.FsByte < 2*vor.FsByte {
		t.Fatalf("danach: %+v (vorher %+v)", nach, vor)
	}
	text, err = speicherVergroessern(m, t.TempDir())
	if err != nil || !strings.Contains(text, "schon vollständig") {
		t.Fatalf("zweiter Lauf: %q %v", text, err)
	}
}
