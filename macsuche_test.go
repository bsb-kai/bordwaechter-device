package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// /proc/net/arp wie auf dem Bordwächter Friedrichshafen (Adressen echt aus KAI, MACs Platzhalter)
const arpBeispiel = `IP address       HW type     Flags       HW address            Mask     Device
192.168.101.1     0x1         0x2         aa:bb:cc:00:00:01     *        eth0
192.168.101.178   0x1         0x2         AA:BB:CC:00:00:B2     *        eth0
192.168.101.194   0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.101.50    0x1         0x0         aa:bb:cc:00:00:50     *        eth0
kaputt
`

func TestMacNorm(t *testing.T) {
	for in, soll := range map[string]string{
		"AA:BB:CC:00:00:B2": "aa:bb:cc:00:00:b2", "aa-bb-cc-00-00-b2": "aa:bb:cc:00:00:b2", "aabbcc0000b2": "aa:bb:cc:00:00:b2",
		" aabb.cc00.00b2 ": "aa:bb:cc:00:00:b2", "00:00:00:00:00:00": "", "ff:ff:ff:ff:ff:ff": "", "aa:bb:cc:00:00": "", "zz:bb:cc:00:00:b2": "", "": "",
	} {
		if g := macNorm(in); g != soll {
			t.Errorf("macNorm(%q) = %q, erwartet %q", in, g, soll)
		}
	}
}

func TestArpLesen(t *testing.T) {
	arp := arpLesen(strings.NewReader(arpBeispiel))
	if len(arp) != 2 || arp["192.168.101.178"] != "aa:bb:cc:00:00:b2" || arp["192.168.101.1"] != "aa:bb:cc:00:00:01" {
		t.Fatalf("arp = %v (unvollständige Einträge Flags 0x0 gehören nicht hinein)", arp)
	}
	if ip := ipZuMac(arp, "AA-BB-CC-00-00-B2"); ip != "192.168.101.178" {
		t.Errorf("ipZuMac = %q", ip)
	}
	if ip := ipZuMac(arp, "aa:bb:cc:00:00:50"); ip != "" {
		t.Errorf("unvollständiger Eintrag darf nicht treffen: %q", ip)
	}
	// zwei Adressen mit derselben MAC → nichts raten
	arp["192.168.101.200"] = "aa:bb:cc:00:00:b2"
	if ip := ipZuMac(arp, "aa:bb:cc:00:00:b2"); ip != "" {
		t.Errorf("mehrdeutig: %q", ip)
	}
	if m := macZuIP(arp, "192.168.101.1"); m != "aa:bb:cc:00:00:01" {
		t.Errorf("macZuIP = %q", m)
	}
}

func TestNetz24(t *testing.T) {
	h := netz24("192.168.101.194", "192.168.101.90")
	if len(h) != 253 || h[0] != "192.168.101.1" || h[len(h)-1] != "192.168.101.254" {
		t.Fatalf("netz24: %d Adressen, %v … %v", len(h), h[0], h[len(h)-1])
	}
	for _, x := range h {
		if x == "192.168.101.90" {
			t.Fatal("eigene Adresse darf nicht gepingt werden")
		}
	}
	if netz24("kein-ip", "") != nil {
		t.Error("keine IPv4 → nil")
	}
}

// Prüf-Sucher: ARP-Tabelle vor/nach dem Ping-Sweep, zählt die Sweeps
func pruefSucher(vorher, nachher map[string]string) (*macSucher, *int) {
	sweeps := 0
	aktuell := vorher
	s := &macSucher{letzte: map[string]time.Time{}, intervall: macSucheIntervall,
		arp:   func() map[string]string { return aktuell },
		sweep: func(string) { sweeps++; aktuell = nachher }}
	return s, &sweeps
}

func TestMacSucheArpZuerstDannSweep(t *testing.T) {
	jetzt := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	// steht schon in der ARP-Tabelle → ohne Sweep
	s, sweeps := pruefSucher(map[string]string{"192.168.101.178": "aa:bb:cc:00:00:b2"}, nil)
	if neu, gesucht := s.suche("batterie", "AA:BB:CC:00:00:B2", "192.168.101.194", jetzt); neu != "192.168.101.178" || !gesucht || *sweeps != 0 {
		t.Fatalf("ARP: %q %v sweeps=%d", neu, gesucht, *sweeps)
	}
	// erst nach dem Sweep sichtbar
	s, sweeps = pruefSucher(map[string]string{}, map[string]string{"192.168.101.178": "aa:bb:cc:00:00:b2"})
	if neu, _ := s.suche("batterie", "aa:bb:cc:00:00:b2", "192.168.101.194", jetzt); neu != "192.168.101.178" || *sweeps != 1 {
		t.Fatalf("Sweep: %q sweeps=%d", neu, *sweeps)
	}
	// MAC steht unter der ALTEN Adresse → kein Fund (Gerät antwortet aus anderem Grund nicht)
	s, _ = pruefSucher(map[string]string{"192.168.101.194": "aa:bb:cc:00:00:b2"}, map[string]string{"192.168.101.194": "aa:bb:cc:00:00:b2"})
	if neu, gesucht := s.suche("batterie", "aa:bb:cc:00:00:b2", "192.168.101.194", jetzt); neu != "" || !gesucht {
		t.Fatalf("alte Adresse: %q %v", neu, gesucht)
	}
	// ohne MAC: gar nicht suchen
	s, sweeps = pruefSucher(map[string]string{}, map[string]string{})
	if _, gesucht := s.suche("batterie", "", "192.168.101.194", jetzt); gesucht || *sweeps != 0 {
		t.Fatal("ohne MAC darf nicht gesucht werden")
	}
}

func TestMacSucheGedrosselt(t *testing.T) {
	jetzt := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s, sweeps := pruefSucher(map[string]string{}, map[string]string{})
	if _, g := s.suche("batterie", "aa:bb:cc:00:00:b2", "192.168.101.194", jetzt); !g || *sweeps != 1 {
		t.Fatal("erste Suche muss laufen")
	}
	if _, g := s.suche("batterie", "aa:bb:cc:00:00:b2", "192.168.101.194", jetzt.Add(4*time.Minute+59*time.Second)); g || *sweeps != 1 {
		t.Fatal("innerhalb von 5 Min. darf nicht erneut gesucht werden")
	}
	// anderes Ziel ist eigenständig
	if _, g := s.suche("router", "aa:bb:cc:00:00:01", "192.168.101.1", jetzt.Add(time.Minute)); !g {
		t.Fatal("anderes Ziel ist nicht gedrosselt")
	}
	if _, g := s.suche("batterie", "aa:bb:cc:00:00:b2", "192.168.101.194", jetzt.Add(5*time.Minute)); !g || *sweeps != 3 {
		t.Fatalf("nach 5 Min. wieder suchen (sweeps=%d)", *sweeps)
	}
}

func TestMkKonfigMitFund(t *testing.T) {
	f := &macFund{Alt: "192.168.101.194", Neu: "192.168.101.178", Mac: "aa:bb:cc:00:00:b2"}
	kai := mkConfig{Aktiv: true, Host: "192.168.101.194", Mac: "AA:BB:CC:00:00:B2"}
	// KAI hat die Meldung noch nicht verarbeitet → neue Adresse behalten
	if c, rest := mkKonfigMitFund(kai, f); c.Host != "192.168.101.178" || rest == nil {
		t.Fatalf("noch offen: %+v %v", c, rest)
	}
	// KAI nennt die neue Adresse → erledigt
	kai.Host = "192.168.101.178"
	if c, rest := mkKonfigMitFund(kai, f); c.Host != "192.168.101.178" || rest != nil {
		t.Fatalf("übernommen: %+v %v", c, rest)
	}
	// in KAI von Hand geändert → KAI gilt
	kai.Host = "192.168.101.30"
	if c, rest := mkKonfigMitFund(kai, f); c.Host != "192.168.101.30" || rest != nil {
		t.Fatalf("von Hand: %+v %v", c, rest)
	}
	// älteres KAI ohne MAC → KAI gilt (Verhalten wie bisher)
	if c, rest := mkKonfigMitFund(mkConfig{Host: "192.168.101.194"}, f); c.Host != "192.168.101.194" || rest != nil {
		t.Fatalf("altes KAI: %+v %v", c, rest)
	}
}

// Wechsel der Adresse im Lesedurchgang: alte Adresse stumm → per MAC gefunden → unter der neuen Adresse gelesen, Erzwingen zieht mit
func TestMkAdresseWechsel(t *testing.T) {
	t.Setenv("BORDWAECHTER_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	altLies := mkLeseReg1
	defer func() { mkLeseReg1 = altLies }()
	mkLeseReg1 = func(host string, port, unit, reg int) ([]uint16, error) {
		if host != "192.168.101.178" {
			return nil, errors.New("dial tcp 192.168.101.194:502: connect: no route to host")
		}
		return []uint16{500}, nil
	}
	s, _ := pruefSucher(map[string]string{}, map[string]string{"192.168.101.178": "aa:bb:cc:00:00:b2"})
	z := &mkZustand{zwang: &mkZwang{Host: "192.168.101.194", BisAt: "2099-01-01T00:00:00Z"}}
	cfg := mkConfig{Aktiv: true, Host: "192.168.101.194", Port: 502, Unit: 1, Mac: "aa:bb:cc:00:00:b2"}
	lies := func(reg int) ([]uint16, error) { return mkLeseReg1(cfg.Host, 502, 1, reg) }
	jetzt := time.Now()
	werte, fehler := mkLies(lies, "")
	if len(werte) != 0 || !strings.HasPrefix(fehler, mkFehlerStumm) {
		t.Fatalf("alte Adresse muss stumm sein: %v %q", werte, fehler)
	}
	if neu := z.adresseSuchen(&cfg, fehler, s, jetzt); neu != "192.168.101.178" || cfg.Host != neu {
		t.Fatalf("nicht gefunden: %q %+v", neu, cfg)
	}
	if werte, _ = mkLies(lies, ""); len(werte) == 0 {
		t.Fatal("unter der neuen Adresse muss gelesen werden")
	}
	if z.fund == nil || z.fund.Alt != "192.168.101.194" || z.fund.Neu != "192.168.101.178" || z.zwang.Host != "192.168.101.178" {
		t.Fatalf("Fund/Erzwingen: %+v %+v", z.fund, z.zwang)
	}
	// Fund übersteht einen Neustart
	z2 := &mkZustand{}
	z2.laden()
	if z2.fund == nil || z2.fund.Neu != "192.168.101.178" {
		t.Fatalf("adresse.json: %+v", z2.fund)
	}
	// anderer Fehler (Ausnahme der Batterie) oder ohne MAC → nicht suchen
	cfg2 := mkConfig{Host: "192.168.101.194"}
	if z.adresseSuchen(&cfg2, mkFehlerStumm+"x", s, jetzt.Add(time.Hour)) != "" {
		t.Error("ohne MAC darf nicht gesucht werden")
	}
	cfg2.Mac = "aa:bb:cc:00:00:b2"
	if z.adresseSuchen(&cfg2, "Register 30001: Ausnahme", s, jetzt.Add(time.Hour)) != "" {
		t.Error("nur bei „antwortet nicht“ suchen")
	}
}
