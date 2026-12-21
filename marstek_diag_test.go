package main

import (
	"bufio"
	"strings"
	"testing"
)

func TestArpZeilen(t *testing.T) {
	in := "IP address       HW type     Flags       HW address            Mask     Device\n" +
		"192.168.102.200   0x1         0x2         dc:04:5a:03:e5:5c     *        eth0\n" +
		"192.168.102.7     0x1         0x0         00:00:00:00:00:00     *        eth0\n" +
		"192.168.102.40    0x1         0x2         b8:27:eb:00:00:01     *        eth0\n"
	got := arpZeilen(bufio.NewScanner(strings.NewReader(in)))
	if strings.Join(got, ",") != "192.168.102.200,192.168.102.40" {
		t.Fatalf("got %v", got)
	}
}

func TestMarstekText(t *testing.T) {
	if s := marstekText([]uint16{863}, []uint16{uint16(0xFFFF - 249)}, []uint16{5312}); s != "Ladestand 86.3 % · Batterieleistung -250 W · Batteriespannung 53.12 V" {
		t.Fatalf("got %q", s)
	}
	if marstekText(nil, nil, nil) != "" {
		t.Fatal("leer erwartet")
	}
}
