package main

// Gerät per MAC wiederfinden (ab KAI-Bordgerät 0.1.177, Peter 2026-12-16). Anlass: der Marstek-Speicher „Friedrichshafen
// Werft Serverraum“ (Bordwächter Friedrichshafen) bekam per DHCP eine neue Adresse (192.168.62.194 → .178), KAI meldete
// „no route to host“. Allgemeiner Baustein — Marstek nutzt ihn als erster (marstek.go), weitere Nutzer s. CLAUDE.md.
//
//   • Ist zu einem Ziel (Adresse + MAC) die Adresse nicht erreichbar, sucht das Gerät die MAC in der eigenen ARP-Tabelle
//     (/proc/net/arp). Steht sie dort nicht, pingt es vorher kurz das /24 der alten Adresse (nur wenn das ein eigenes Netz
//     ist, sonst das eigene Netz) — das füllt die ARP-Tabelle. Gedrosselt: höchstens alle 5 Min. je Ziel.
//   • Gefunden heißt: genau EINE Adresse trägt diese MAC (zwei Treffer → nichts raten) und sie ist nicht die alte.
//   • Lernen: kennt das Gerät zur funktionierenden Adresse die MAC (ARP), meldet der Nutzer sie an KAI (macZuIP).
//   • Ohne MAC: nichts davon — Verhalten wie bisher.

import (
	"bufio"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

const macSucheIntervall = 5 * time.Minute

// macNorm (rein): MAC auf die Form „aa:bb:cc:dd:ee:ff“ bringen; "" = keine gültige MAC. Nimmt „:“, „-“ oder ohne Trenner.
// Ungültig sind auch 00:00:00:00:00:00 und ff:ff:ff:ff:ff:ff (unvollständige ARP-Einträge bzw. Rundruf).
func macNorm(s string) string {
	h := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(s)))
	if len(h) != 12 {
		return ""
	}
	for _, c := range h {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	if h == "000000000000" || h == "ffffffffffff" {
		return ""
	}
	return h[0:2] + ":" + h[2:4] + ":" + h[4:6] + ":" + h[6:8] + ":" + h[8:10] + ":" + h[10:12]
}

// arpLesen (rein, testbar): /proc/net/arp → IP → MAC. Nur vollständige Einträge (Flags ≠ 0x0, gültige MAC).
func arpLesen(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	erste := true
	for sc.Scan() {
		if erste {
			erste = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[2] == "0x0" || net.ParseIP(f[0]) == nil {
			continue
		}
		if m := macNorm(f[3]); m != "" {
			out[f[0]] = m
		}
	}
	return out
}

func arpJetzt() map[string]string {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return map[string]string{}
	}
	defer f.Close()
	return arpLesen(f)
}

// ipZuMac (rein): die EINE Adresse mit dieser MAC; "" bei keinem oder mehreren Treffern (nichts raten).
func ipZuMac(arp map[string]string, mac string) string {
	mac = macNorm(mac)
	if mac == "" {
		return ""
	}
	var treffer []string
	for ip, m := range arp {
		if m == mac {
			treffer = append(treffer, ip)
		}
	}
	if len(treffer) != 1 {
		return ""
	}
	return treffer[0]
}

// macZuIP (rein): MAC zu einer Adresse aus der ARP-Tabelle (zum Lernen); "" = unbekannt.
func macZuIP(arp map[string]string, ip string) string { return arp[strings.TrimSpace(ip)] }

// netz24 (rein): die Adressen x.y.z.1–254 des /24 von ip, ohne `selbst`; nil, wenn ip keine IPv4 ist.
func netz24(ip, selbst string) []string {
	p := net.ParseIP(strings.TrimSpace(ip)).To4()
	if p == nil {
		return nil
	}
	out := make([]string, 0, 254)
	for i := 1; i < 255; i++ {
		h := net.IPv4(p[0], p[1], p[2], byte(i)).String()
		if h != selbst {
			out = append(out, h)
		}
	}
	return out
}

// eigenesNetzFuer: liegt ip in einem Netz einer eigenen Schnittstelle? Rückgabe: eigene Adresse dort (sonst "").
func eigenesNetzFuer(ip string) string {
	p := net.ParseIP(strings.TrimSpace(ip))
	if p == nil {
		return ""
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.Contains(p) {
				return n.IP.To4().String()
			}
		}
	}
	return ""
}

// macSweep: das /24 der alten Adresse kurz anpingen (nur ein eigenes Netz), sonst das eigene Netz — füllt die ARP-Tabelle.
func macSweep(alt string) {
	var hosts []string
	if selbst := eigenesNetzFuer(alt); selbst != "" {
		hosts = netz24(alt, selbst)
	} else {
		hosts, _ = localSubnetHosts()
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 48)
	for _, h := range hosts {
		wg.Add(1)
		sem <- struct{}{}
		go func(h string) {
			defer wg.Done()
			defer func() { <-sem }()
			_ = pingHost(h)
		}(h)
	}
	wg.Wait()
}

// macSucher hält die Drosselung je Ziel. arp/sweep austauschbar für Tests.
type macSucher struct {
	mu        sync.Mutex
	letzte    map[string]time.Time // Schlüssel = Ziel (z. B. „batterie“) + MAC
	intervall time.Duration
	arp       func() map[string]string
	sweep     func(alt string)
}

func neuerMacSucher() *macSucher {
	return &macSucher{letzte: map[string]time.Time{}, intervall: macSucheIntervall, arp: arpJetzt, sweep: macSweep}
}

var macSuche = neuerMacSucher()

// suche: neue Adresse eines nicht erreichbaren Ziels über seine MAC. Rückgabe: neue Adresse ("" = nicht gefunden) und ob
// überhaupt gesucht wurde (false = keine MAC oder noch gedrosselt). Erst die ARP-Tabelle, nur ohne Treffer der Ping-Sweep.
func (s *macSucher) suche(ziel, mac, alt string, jetzt time.Time) (string, bool) {
	mac = macNorm(mac)
	if mac == "" {
		return "", false
	}
	key := ziel + "|" + mac
	s.mu.Lock()
	if t, ok := s.letzte[key]; ok && jetzt.Sub(t) < s.intervall {
		s.mu.Unlock()
		return "", false
	}
	s.letzte[key] = jetzt
	s.mu.Unlock()
	if ip := ipZuMac(s.arp(), mac); ip != "" && ip != alt {
		return ip, true
	}
	s.sweep(alt)
	if ip := ipZuMac(s.arp(), mac); ip != "" && ip != alt {
		return ip, true
	}
	return "", true
}

// lerne: MAC zur gerade funktionierenden Adresse (ARP) — "" wenn unbekannt.
func (s *macSucher) lerne(ip string) string { return macZuIP(s.arp(), ip) }

// macFund: eine per MAC gefundene neue Adresse, bis KAI sie übernommen hat (Meldung im Zustand).
type macFund struct {
	Alt string `json:"alt"`
	Neu string `json:"neu"`
	Mac string `json:"mac"`
	At  string `json:"gefunden_at"`
}
