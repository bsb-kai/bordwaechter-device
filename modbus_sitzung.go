package main

// Eine offen gehaltene Modbus-TCP-Verbindung je Teilnehmer (2026-12-08, MF-BEISPIEL): der Marstek Venus E
// nimmt nur EINE Verbindung an und lehnt schnell folgende neue Verbindungen ab („connection refused“) — mit einer
// Verbindung je Register kam nur der erste Wert (Ladestand) an. Wie die HA-Integration bleibt die Verbindung offen;
// nach mkLeerlauf ohne Anfrage wird sie geschlossen (dann darf ein anderer Teilnehmer). Bei einem Fehler: schließen,
// kurz warten, einmal neu verbinden.

import (
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const mkLeerlauf = 20 * time.Second

type modbusSitzung struct {
	mu    sync.Mutex
	addr  string
	conn  net.Conn
	tid   uint16
	timer *time.Timer
}

var mbSitzungen = struct {
	sync.Mutex
	m map[string]*modbusSitzung
}{m: map[string]*modbusSitzung{}}

func sitzungFuer(host string, port int) *modbusSitzung {
	addr := fmt.Sprintf("%s:%d", host, port)
	mbSitzungen.Lock()
	defer mbSitzungen.Unlock()
	s := mbSitzungen.m[addr]
	if s == nil {
		s = &modbusSitzung{addr: addr}
		mbSitzungen.m[addr] = s
	}
	return s
}

func (s *modbusSitzung) schliessen() {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
}

// anfrage schickt eine PDU und liefert die Antwort-PDU (ab Function Code). Hält die Verbindung offen.
func (s *modbusSitzung) anfrage(unit int, pdu []byte, timeout time.Duration) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var letzter error
	for versuch := 0; versuch < 2; versuch++ {
		if versuch > 0 {
			s.schliessen()
			time.Sleep(time.Second)
		}
		if s.conn == nil {
			c, err := net.DialTimeout("tcp", s.addr, timeout)
			if err != nil {
				letzter = err
				continue
			}
			s.conn = c
		}
		antwort, err := s.einmal(unit, pdu, timeout)
		if err == nil {
			s.leerlaufNeu()
			return antwort, nil
		}
		letzter = err
		if _, ok := err.(modbusAusnahme); ok { // Antwort mit Ausnahme: Verbindung ist in Ordnung
			s.leerlaufNeu()
			return nil, err
		}
	}
	s.schliessen()
	return nil, letzter
}

func (s *modbusSitzung) einmal(unit int, pdu []byte, timeout time.Duration) ([]byte, error) {
	s.tid++
	_ = s.conn.SetDeadline(time.Now().Add(timeout))
	req := append([]byte{byte(s.tid >> 8), byte(s.tid), 0, 0, byte((len(pdu) + 1) >> 8), byte(len(pdu) + 1), byte(unit)}, pdu...)
	if _, err := s.conn.Write(req); err != nil {
		return nil, err
	}
	for {
		head := make([]byte, 7)
		if _, err := io.ReadFull(s.conn, head); err != nil {
			return nil, err
		}
		n := int(head[4])<<8 | int(head[5])
		if n < 2 || n > 260 {
			return nil, fmt.Errorf("modbus: ungültige Länge %d", n)
		}
		body := make([]byte, n-1)
		if _, err := io.ReadFull(s.conn, body); err != nil {
			return nil, err
		}
		if uint16(head[0])<<8|uint16(head[1]) != s.tid { // alte Antwort aus einem abgebrochenen Versuch → verwerfen
			continue
		}
		if body[0]&0x80 != 0 {
			code := byte(0)
			if len(body) > 1 {
				code = body[1]
			}
			return nil, modbusAusnahme{fc: body[0], code: code}
		}
		return body, nil
	}
}

func (s *modbusSitzung) leerlaufNeu() {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(mkLeerlauf, func() { s.mu.Lock(); s.schliessen(); s.mu.Unlock() })
}

// sitzungLesen: Read Holding Registers (0x03) über die offene Verbindung.
func sitzungLesen(host string, port, unit, reg, count int, timeout time.Duration) ([]uint16, error) {
	body, err := sitzungFuer(host, port).anfrage(unit, []byte{0x03, byte(reg >> 8), byte(reg), byte(count >> 8), byte(count)}, timeout)
	if err != nil {
		return nil, err
	}
	if len(body) < 2 || int(body[1]) != len(body)-2 {
		return nil, fmt.Errorf("modbus: unvollständige Antwort")
	}
	regs := make([]uint16, (len(body)-2)/2)
	for i := range regs {
		regs[i] = uint16(body[2+2*i])<<8 | uint16(body[3+2*i])
	}
	return regs, nil
}

// sitzungSchreiben: Write Single Register (0x06), bei „Funktion unbekannt“ 0x10 — wie modbusWriteRegister.
func sitzungSchreiben(host string, port, unit, reg int, wert uint16, timeout time.Duration) error {
	s := sitzungFuer(host, port)
	_, err := s.anfrage(unit, []byte{0x06, byte(reg >> 8), byte(reg), byte(wert >> 8), byte(wert)}, timeout)
	if ae, ok := err.(modbusAusnahme); ok && ae.code == 1 {
		_, err = s.anfrage(unit, []byte{0x10, byte(reg >> 8), byte(reg), 0x00, 0x01, 0x02, byte(wert >> 8), byte(wert)}, timeout)
	}
	if err != nil {
		if _, ok := err.(modbusAusnahme); !ok {
			return keineBestaetigung{err}
		}
	}
	return err
}
