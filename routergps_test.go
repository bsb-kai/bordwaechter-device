package main

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"strconv"
	"testing"
	"time"
)

// GPS des Routers automatisch auch am Gerät (routergps.go, ab 0.1.160).

// Prüf-Router für Lesezugriffe (FC 0x03): antwortet mit den Registern aus regs, unbekannte Register = 0.
func pruefRouterLesen(t *testing.T, regs map[int]uint16) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					head := make([]byte, 7)
					if _, err := io.ReadFull(c, head); err != nil {
						return
					}
					pdu := make([]byte, int(binary.BigEndian.Uint16(head[4:6]))-1)
					if _, err := io.ReadFull(c, pdu); err != nil {
						return
					}
					start, n := int(binary.BigEndian.Uint16(pdu[1:3])), int(binary.BigEndian.Uint16(pdu[3:5]))
					daten := make([]byte, 0, 2*n)
					for i := 0; i < n; i++ {
						daten = binary.BigEndian.AppendUint16(daten, regs[start+i])
					}
					antwort := append([]byte{pdu[0], byte(len(daten))}, daten...)
					h := append([]byte{}, head[:4]...)
					h = binary.BigEndian.AppendUint16(h, uint16(len(antwort)+1))
					h = append(h, head[6])
					if _, err := c.Write(append(h, antwort...)); err != nil {
						return
					}
				}
			}(c)
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	pi, _ := strconv.Atoi(p)
	return h, pi
}

func float32Regs(m map[int]uint16, addr int, v float32) {
	b := math.Float32bits(v)
	m[addr], m[addr+1] = uint16(b>>16), uint16(b)
}

func textRegs(m map[int]uint16, addr int, s string) {
	for i := 0; i < len(s); i += 2 {
		hi, lo := s[i], byte(0)
		if i+1 < len(s) {
			lo = s[i+1]
		}
		m[addr+i/2] = uint16(hi)<<8 | uint16(lo)
	}
}

// Router wie die Teltonika der MS-BEISPIEL: Breite 143, Länge 145, Tempo 179 (float32), Fix-Zeit 147, Router-Uhr 378
func lindauRouter(t *testing.T, fixVorSek int) (string, int) {
	jetzt := time.Now().UTC()
	r := map[int]uint16{}
	float32Regs(r, 143, 47.6012)
	float32Regs(r, 145, 9.4198)
	float32Regs(r, 179, 19.8)
	textRegs(r, 147, jetzt.Add(-time.Duration(fixVorSek)*time.Second).Format("2006-01-02 15:04:05"))
	textRegs(r, 378, jetzt.Format("2006-01-02T15:04:05")+"+0000")
	return pruefRouterLesen(t, r)
}

func appMitRouter(t *testing.T, host string, port int, quelle string) *App {
	mitPruefOrdner(t)
	c := defaultConfig()
	c.GPS.Source, c.GPS.Host, c.GPS.Port = quelle, host, port // wie in der Produktion: Lat-Register bleibt Platzhalter 0
	a := &App{cfg: c, manual: &ManualGPS{}}
	a.src = a.gpsQuelleBauen(c)
	routerCacheMu.Lock()
	routerCache = routerInfo{}
	routerCacheMu.Unlock()
	alt := routerHolen
	routerHolen = func(*App) (teltonikaCfg, error) { return teltonikaCfg{}, io.EOF } // ohne KAI: „Host“ + Teltonika-Register
	t.Cleanup(func() { routerHolen = alt })
	return a
}

func TestRouterGpsRegisterAusKai(t *testing.T) {
	if la, ln, sp, f := routerGpsRegister(nil); la != 143 || ln != 145 || sp != 179 || f != "float32" {
		t.Fatalf("Rückfall falsch: %d %d %d %s", la, ln, sp, f)
	}
	regs := []tRegDef{{addr: 200, typ: "float32", measure: "gps_latitude"}, {addr: 202, typ: "float32", measure: "gps_longitude"},
		{addr: 7, typ: "string", measure: "gps_speed"}} // falscher Typ wird nicht genommen
	if la, ln, sp, _ := routerGpsRegister(regs); la != 200 || ln != 202 || sp != 179 {
		t.Fatalf("Registerkarte aus KAI nicht genommen: %d %d %d", la, ln, sp)
	}
}

func TestManualHeisstAutomatischRouterGps(t *testing.T) {
	h, p := lindauRouter(t, 2)
	a := appMitRouter(t, h, p, "manual")
	if _, ok := a.src.(*autoGPS); !ok {
		t.Fatalf("„manual“ muss automatisch das Router-GPS nehmen, ist %T", a.src)
	}
	pos, err := a.src.Read()
	if err != nil || !pos.Valid {
		t.Fatalf("Position nicht gelesen: %v", err)
	}
	if math.Abs(pos.Lat-47.6012) > 1e-4 || math.Abs(pos.Lng-9.4198) > 1e-4 || math.Abs(pos.SpeedKmh-19.8) > 1e-3 {
		t.Fatalf("falsche Werte: %+v", pos)
	}
}

func TestAutomatischOhneFixKeinePosition(t *testing.T) {
	h, p := lindauRouter(t, 3*24*3600) // Fix seit drei Tagen (KS-BEISPIEL, 13.11.)
	a := appMitRouter(t, h, p, "manual")
	if _, err := a.src.Read(); err == nil {
		t.Fatal("bei altem Fix darf es keine Position geben")
	}
}

func TestHandPositionGehtVor(t *testing.T) {
	h, p := lindauRouter(t, 2)
	a := appMitRouter(t, h, p, "manual")
	a.manual.Set(Position{Lat: 47.5, Lng: 9.6})
	if pos, err := a.src.Read(); err != nil || pos.Lat != 47.5 {
		t.Fatalf("frische Hand-Position (Test) muss vorgehen: %+v %v", pos, err)
	}
}

func TestOhneRouterAdresseKeinePosition(t *testing.T) {
	a := appMitRouter(t, "", 502, "manual")
	if _, err := a.src.Read(); err == nil {
		t.Fatal("ohne Router-Adresse keine Position")
	}
}

// Nur noch zwei Möglichkeiten (ab 0.1.161): Router („teltonika“, ältere „manual“/leer genauso) und USB-GPS-Maus („nmea“).
func TestNurRouterOderUsb(t *testing.T) {
	a := appMitRouter(t, "192.168.9.1", 502, "teltonika")
	for _, q := range []string{"teltonika", "manual", ""} {
		c := defaultConfig()
		c.GPS.Source = q
		if _, ok := a.gpsQuelleBauen(c).(*autoGPS); !ok {
			t.Fatalf("„%s“ muss das GPS des Routers nehmen", q)
		}
	}
	c := defaultConfig()
	c.GPS.Source = "nmea"
	if _, ok := a.gpsQuelleBauen(c).(*autoGPS); ok {
		t.Fatal("USB-GPS-Maus darf nicht automatisch auf den Router umschalten")
	}
}

// Nichts doppelt an KAI: automatisch nur melden, wenn die Router-Diagnose aus ist (sonst kommt die Position dort an).
func TestPositionAnKaiNichtDoppelt(t *testing.T) {
	a := appMitRouter(t, "192.168.9.1", 502, "manual")
	if a.positionAnKai(a.cfg, a.src) {
		t.Fatal("Router-Diagnose an (Vorgabe): automatisch darf das Gerät die Position nicht zusätzlich melden")
	}
	a.setReportTeltonika(false)
	if !a.positionAnKai(a.cfg, a.src) {
		t.Fatal("Router-Diagnose aus: dann muss das Gerät die Position melden")
	}
	c := defaultConfig()
	c.GPS.Source = "nmea"
	if !a.positionAnKai(c, a.gpsQuelleBauen(c)) {
		t.Fatal("USB-GPS-Maus meldet wie bisher selbst an KAI (keine Router-Diagnose mit GPS)")
	}
}
