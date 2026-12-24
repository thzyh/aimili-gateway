package router

import (
	"encoding/binary"
	"testing"
)

func TestBuildAndParseDNSAPacket(t *testing.T) {
	txID, query, err := buildDNSAQuery("www.example.com")
	if err != nil {
		t.Fatalf("buildDNSAQuery failed: %v", err)
	}
	if len(query) < 20 {
		t.Fatalf("query too short: %d", len(query))
	}

	// Build a synthetic response copying the question + adding a compressed A answer (93.184.216.34).
	resp := append([]byte(nil), query...)
	resp[2] = 0x81 // QR=1, RD=1
	resp[3] = 0x80 // RA=1, RCODE=0
	binary.BigEndian.PutUint16(resp[6:8], 1)
	// Answer: pointer to offset 12 (0xC00C), TYPE=A(1), CLASS=IN(1), TTL=60, RDLEN=4, IP
	resp = append(resp,
		0xC0, 0x0C,
		0x00, 0x01,
		0x00, 0x01,
		0x00, 0x00, 0x00, 0x3C,
		0x00, 0x04,
		93, 184, 216, 34,
	)

	ip, err := parseDNSAResponse(txID, resp)
	if err != nil {
		t.Fatalf("parseDNSAResponse failed: %v", err)
	}
	if ip != "93.184.216.34" {
		t.Fatalf("expected 93.184.216.34, got %s", ip)
	}
}

func TestForceIPv4Network(t *testing.T) {
	if got := forceIPv4Network("tcp"); got != "tcp4" {
		t.Fatalf("expected tcp4, got %s", got)
	}
	if got := forceIPv4Network("udp"); got != "udp4" {
		t.Fatalf("expected udp4, got %s", got)
	}
	if got := forceIPv4Network("tcp4"); got != "tcp4" {
		t.Fatalf("expected tcp4, got %s", got)
	}
}
