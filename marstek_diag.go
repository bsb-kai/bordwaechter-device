package main

// Diagnose „Modbus TCP im Schiffsnetz“ (ab 0.1.166, 2026-12-07: Marstek-Speicher Venus E v3 auf der MF-BEISPIEL,
// 192.168.102.200 — „Erreichbarkeit testen“). Prüft bei allen Nachbarn aus der ARP-Tabelle Port 502 und liest bei offenem Port
// die Register eines Marstek Venus E v3 (Registerliste der HA-Integration ViperRNMC/marstek_venus_modbus, MIT, venus/components.py:
// Ladestand 34002 ×0,1 %, Batterieleistung 30001 W (mit Vorzeichen), Batteriespannung 30100 ×0,01 V; Unit-ID 1). Nur lesend.

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// arpNachbarn: IPv4-Adressen aus /proc/net/arp mit gültiger MAC (Flags ≠ 0x0).
func arpNachbarn() []string {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil
	}
	defer f.Close()
	return arpZeilen(bufio.NewScanner(f))
}

// arpZeilen (rein, testbar): liest das Format von /proc/net/arp.
func arpZeilen(sc *bufio.Scanner) []string {
	var ips []string
	erste := true
	for sc.Scan() {
		if erste {
			erste = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[2] == "0x0" || f[3] == "00:00:00:00:00:00" || net.ParseIP(f[0]) == nil {
			continue
		}
		ips = append(ips, f[0])
	}
	return ips
}

// marstekText (rein, testbar): Werte eines Venus E v3 lesbar machen; nil = nicht lesbar.
func marstekText(soc, leistung, spannung []uint16) string {
	var t []string
	if len(soc) == 1 {
		t = append(t, fmt.Sprintf("Ladestand %.1f %%", float64(soc[0])/10))
	}
	if len(leistung) == 1 {
		t = append(t, fmt.Sprintf("Batterieleistung %d W", int16(leistung[0])))
	}
	if len(spannung) == 1 {
		t = append(t, fmt.Sprintf("Batteriespannung %.2f V", float64(spannung[0])/100))
	}
	if len(t) == 0 {
		return ""
	}
	return strings.Join(t, " · ")
}

func modbusNachbarnText() string {
	ips := arpNachbarn()
	if len(ips) == 0 {
		return "keine Nachbarn in der ARP-Tabelle"
	}
	var mu sync.Mutex
	var offen []string
	var wg sync.WaitGroup
	for _, ip := range ips {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			if c, err := net.DialTimeout("tcp", ip+":502", 1500*time.Millisecond); err == nil {
				c.Close()
				mu.Lock()
				offen = append(offen, ip)
				mu.Unlock()
			}
		}(ip)
	}
	wg.Wait()
	sort.Strings(offen)
	var b strings.Builder
	fmt.Fprintf(&b, "%d Nachbarn geprüft, Port 502 offen bei %d\n", len(ips), len(offen))
	for _, ip := range offen {
		lies := func(reg int) []uint16 {
			r, err := modbusReadHolding(ip, 502, 1, reg, 1, 3*time.Second)
			if err != nil {
				return nil
			}
			return r
		}
		txt := marstekText(lies(34002), lies(30001), lies(30100))
		if txt == "" {
			txt = "Port offen, Marstek-Register (Unit 1) nicht lesbar"
		} else {
			txt = "Marstek Venus E v3? " + txt
		}
		fmt.Fprintf(&b, "\n%s: %s", ip, txt)
	}
	return b.String()
}
