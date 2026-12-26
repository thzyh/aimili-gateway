package router

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

const (
	dnsCacheMaxEntries = 256
	dnsCacheTTL        = 3 * time.Minute
	dnsUDPTimeout      = 1200 * time.Millisecond
	dnsTCPTimeout      = 1500 * time.Millisecond
)

type dnsCacheItem struct {
	ip        string
	expiresAt time.Time
}

// tunnelDNSCache caches per-tunnel IPv4 DNS answers resolved strictly INSIDE the exit tunnel
// so CDNs (YouTube/Google/Netflix/etc.) resolve near the residential exit instead of the VPS,
// and IPv4-only tunnels never stall on AAAA/IPv6 addresses.
type tunnelDNSCache struct {
	mu      sync.RWMutex
	entries map[string]dnsCacheItem
}

func newTunnelDNSCache() *tunnelDNSCache {
	return &tunnelDNSCache{
		entries: make(map[string]dnsCacheItem, 32),
	}
}

func (c *tunnelDNSCache) get(host string, now time.Time) (string, bool) {
	c.mu.RLock()
	item, ok := c.entries[host]
	c.mu.RUnlock()
	if !ok || now.After(item.expiresAt) {
		return "", false
	}
	return item.ip, true
}

func (c *tunnelDNSCache) put(host, ip string, now time.Time) {
	c.mu.Lock()
	if len(c.entries) >= dnsCacheMaxEntries {
		for k, v := range c.entries {
			if now.After(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= dnsCacheMaxEntries {
			// Drop one arbitrary entry to keep bounded memory on 512 MiB VPS.
			for k := range c.entries {
				delete(c.entries, k)
				break
			}
		}
	}
	c.entries[host] = dnsCacheItem{ip: ip, expiresAt: now.Add(dnsCacheTTL)}
	c.mu.Unlock()
}

// forceIPv4Network pins ambiguous "tcp"/"udp" to "tcp4"/"udp4" for IPv4-only VPN Gate tunnels.
func forceIPv4Network(network string) string {
	switch strings.ToLower(strings.TrimSpace(network)) {
	case "tcp", "":
		return "tcp4"
	case "udp":
		return "udp4"
	default:
		return network
	}
}

// resolveAddressThroughTunnel resolves hostnames to IPv4 strictly via the active tunnel's own egress
// (1.1.1.1:53 -> 8.8.8.8:53 with separate UDP/TCP timeout budgets, never falling back to host DNS)
// and caches the result per tunnel.
func resolveAddressThroughTunnel(ctx context.Context, lt *liveTunnel, address string, now time.Time) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return address
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return address
	}

	normHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if normHost == "" {
		return address
	}

	if lt.dnsCache != nil {
		if ip, ok := lt.dnsCache.get(normHost, now); ok {
			return net.JoinHostPort(ip, port)
		}
	}

	// Query A record strictly through the residential exit tunnel so geo-DNS lands locally
	// and never leaks domain lookups to the VPS host resolver.
	for _, resolver := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		ip, qerr := queryIPv4OverTunnel(ctx, lt.session, resolver, normHost)
		if qerr == nil && ip != "" {
			if lt.dnsCache != nil {
				lt.dnsCache.put(normHost, ip, now)
			}
			return net.JoinHostPort(ip, port)
		}
	}
	return address
}

func queryIPv4OverTunnel(ctx context.Context, sess tunnel.Session, resolverAddr, domain string) (string, error) {
	if sess == nil {
		return "", errors.New("nil session")
	}
	txID, query, err := buildDNSAQuery(domain)
	if err != nil {
		return "", err
	}

	// Prefer fast UDP/53 inside the userspace tunnel with its own bounded timeout budget.
	if pc, err := sess.ListenPacket("udp4", ""); err == nil {
		udpDeadline := time.Now().Add(dnsUDPTimeout)
		if parentDl, ok := ctx.Deadline(); ok && parentDl.Before(udpDeadline) {
			udpDeadline = parentDl
		}
		_ = pc.SetDeadline(udpDeadline)
		if udpAddr, rerr := net.ResolveUDPAddr("udp4", resolverAddr); rerr == nil {
			if _, werr := pc.WriteTo(query, udpAddr); werr == nil {
				buf := make([]byte, 512)
				n, _, rerr2 := pc.ReadFrom(buf)
				if rerr2 == nil && n > 12 {
					if ip, perr := parseDNSAResponse(txID, buf[:n]); perr == nil && ip != "" {
						_ = pc.Close()
						return ip, nil
					}
				}
			}
		}
		_ = pc.Close()
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	// Fallback to TCP/53 inside the tunnel with a fresh timeout budget (works even when UDP is filtered).
	tcpCtx, cancel := context.WithTimeout(ctx, dnsTCPTimeout)
	defer cancel()
	conn, err := sess.DialContext(tcpCtx, "tcp4", resolverAddr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	tcpDeadline := time.Now().Add(dnsTCPTimeout)
	if dl, ok := tcpCtx.Deadline(); ok && dl.Before(tcpDeadline) {
		tcpDeadline = dl
	}
	_ = conn.SetDeadline(tcpDeadline)

	frame := make([]byte, 2+len(query))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(query)))
	copy(frame[2:], query)
	if _, err := conn.Write(frame); err != nil {
		return "", err
	}
	lenBuf := make([]byte, 2)
	if _, err := readFullBytes(conn, lenBuf); err != nil {
		return "", err
	}
	respLen := int(binary.BigEndian.Uint16(lenBuf))
	if respLen <= 12 || respLen > 4096 {
		return "", errors.New("invalid dns tcp response length")
	}
	resp := make([]byte, respLen)
	if _, err := readFullBytes(conn, resp); err != nil {
		return "", err
	}
	return parseDNSAResponse(txID, resp)
}

func readFullBytes(c net.Conn, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := c.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// buildDNSAQuery constructs a minimal RFC 1035 standard A-record query packet.
func buildDNSAQuery(domain string) (uint16, []byte, error) {
	labels := strings.Split(strings.TrimSuffix(domain, "."), ".")
	if len(labels) == 0 {
		return 0, nil, errors.New("empty domain")
	}
	var idBytes [2]byte
	_, _ = rand.Read(idBytes[:])
	txID := binary.BigEndian.Uint16(idBytes[:])

	buf := make([]byte, 0, 64)
	// Header: ID, Flags (RD=1 -> 0x0100), QDCOUNT=1, AN/NS/AR=0
	buf = append(buf, idBytes[0], idBytes[1], 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00)
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return 0, nil, errors.New("invalid domain label")
		}
		buf = append(buf, byte(len(lbl)))
		buf = append(buf, lbl...)
	}
	buf = append(buf, 0x00)       // root terminator
	buf = append(buf, 0x00, 0x01) // QTYPE = A
	buf = append(buf, 0x00, 0x01) // QCLASS = IN
	return txID, buf, nil
}

// parseDNSAResponse extracts the first valid IPv4 A record from an RFC 1035 response.
func parseDNSAResponse(expectedID uint16, pkt []byte) (string, error) {
	if len(pkt) < 12 {
		return "", errors.New("short dns packet")
	}
	if binary.BigEndian.Uint16(pkt[0:2]) != expectedID {
		return "", errors.New("dns transaction id mismatch")
	}
	rcode := pkt[3] & 0x0f
	if rcode != 0 {
		return "", errors.New("dns error rcode")
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	anCount := int(binary.BigEndian.Uint16(pkt[6:8]))
	if anCount == 0 {
		return "", errors.New("no dns answers")
	}

	off := 12
	for i := 0; i < qdCount; i++ {
		next, err := skipDNSName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return "", errors.New("malformed dns question")
		}
		off = next + 4 // QTYPE + QCLASS
	}

	for i := 0; i < anCount; i++ {
		next, err := skipDNSName(pkt, off)
		if err != nil || next+10 > len(pkt) {
			return "", errors.New("malformed dns answer header")
		}
		off = next
		rtype := binary.BigEndian.Uint16(pkt[off : off+2])
		rclass := binary.BigEndian.Uint16(pkt[off+2 : off+4])
		rdlen := int(binary.BigEndian.Uint16(pkt[off+8 : off+10]))
		off += 10
		if off+rdlen > len(pkt) {
			return "", errors.New("truncated dns rdata")
		}
		if rtype == 1 && rclass == 1 && rdlen == 4 {
			ip := net.IPv4(pkt[off], pkt[off+1], pkt[off+2], pkt[off+3]).String()
			return ip, nil
		}
		off += rdlen
	}
	return "", errors.New("no ipv4 A record in dns answer")
}

func skipDNSName(pkt []byte, off int) (int, error) {
	for i := 0; i < 128; i++ {
		if off >= len(pkt) {
			return 0, errors.New("dns name out of bounds")
		}
		ln := int(pkt[off])
		if ln == 0 {
			return off + 1, nil
		}
		if ln&0xc0 == 0xc0 {
			if off+2 > len(pkt) {
				return 0, errors.New("dns pointer out of bounds")
			}
			return off + 2, nil
		}
		off += 1 + ln
	}
	return 0, errors.New("dns name loop")
}
