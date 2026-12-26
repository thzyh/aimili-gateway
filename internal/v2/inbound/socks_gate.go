package inbound

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	v2router "github.com/thzyh/aimili-gateway/internal/v2/router"
)

// SocksPolicy controls live SOCKS5H credentials, public exposure, and source IP allowlisting
// without requiring root firewall rules or restarting sing-box VLESS/Hysteria2 inbounds.
type SocksPolicy struct {
	Username      string
	Password      string
	PublicEnabled bool
	AllowlistRaw  string
	prefixes      []netip.Prefix
}

// ParseAllowlist parses newline/comma/space-separated IPv4/IPv6 addresses or CIDRs.
func ParseAllowlist(raw string) ([]netip.Prefix, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';' || r == ' ' || r == '\t'
	})
	out := make([]netip.Prefix, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, fmt.Errorf("无效 CIDR 规则 %q: %w", f, err)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("无效 IP 地址 %q: %w", f, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

type socksListener struct {
	slotID   string
	port     int
	bindAddr string
	ln       net.Listener
	cancel   context.CancelFunc
}

// SocksGateManager runs dedicated per-slot RFC1928/1929 SOCKS5H listeners routed through SlotRouter.
type SocksGateManager struct {
	slotRouter *v2router.SlotRouter
	listenAddr string

	mu        sync.RWMutex
	policy    SocksPolicy
	listeners map[string]*socksListener

	blockedCount atomic.Int64
}

func NewSocksGateManager(sr *v2router.SlotRouter, listenAddr string, policy SocksPolicy) *SocksGateManager {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "0.0.0.0"
	}
	prefixes, _ := ParseAllowlist(policy.AllowlistRaw)
	policy.prefixes = prefixes
	return &SocksGateManager{
		slotRouter: sr,
		listenAddr: listenAddr,
		policy:     policy,
		listeners:  make(map[string]*socksListener),
	}
}

func (m *SocksGateManager) effectiveBindAddr(pol SocksPolicy) string {
	if !pol.PublicEnabled {
		return "127.0.0.1"
	}
	return m.listenAddr
}

// UpdatePolicy hot-swaps credentials, public exposure, and allowlist with zero downtime,
// rebinding SOCKS5H listeners between loopback (127.0.0.1) and public listenAddr when PublicEnabled changes.
func (m *SocksGateManager) UpdatePolicy(policy SocksPolicy) error {
	prefixes, err := ParseAllowlist(policy.AllowlistRaw)
	if err != nil {
		return err
	}
	policy.prefixes = prefixes
	m.mu.Lock()
	prevBind := m.effectiveBindAddr(m.policy)
	nextBind := m.effectiveBindAddr(policy)
	m.policy = policy
	var slotsToRebind []struct {
		slotID string
		port   int
	}
	if prevBind != nextBind {
		for id, cur := range m.listeners {
			slotsToRebind = append(slotsToRebind, struct {
				slotID string
				port   int
			}{slotID: id, port: cur.port})
			cur.cancel()
			_ = cur.ln.Close()
			delete(m.listeners, id)
		}
	}
	m.mu.Unlock()

	var firstErr error
	for _, sl := range slotsToRebind {
		if err := m.EnsureSlot(sl.slotID, sl.port); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Policy returns a copy of the active SOCKS5H access policy.
func (m *SocksGateManager) Policy() SocksPolicy {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.policy
}

// BlockedCount returns total connections rejected by source IP policy.
func (m *SocksGateManager) BlockedCount() int64 {
	return m.blockedCount.Load()
}

// EnsureSlot starts or updates a dedicated SOCKS5H listener for one slot.
func (m *SocksGateManager) EnsureSlot(slotID string, port int) error {
	if port <= 0 || port > 65535 {
		return nil
	}
	m.mu.Lock()
	bindAddr := m.effectiveBindAddr(m.policy)
	if cur, ok := m.listeners[slotID]; ok && cur.port == port && cur.bindAddr == bindAddr {
		m.mu.Unlock()
		return nil
	} else if ok {
		cur.cancel()
		_ = cur.ln.Close()
		delete(m.listeners, slotID)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bindAddr, strconv.Itoa(port)))
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("listen socks5h %s:%d: %w", bindAddr, port, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sl := &socksListener{slotID: slotID, port: port, bindAddr: bindAddr, ln: ln, cancel: cancel}
	m.listeners[slotID] = sl
	m.mu.Unlock()

	go m.acceptLoop(ctx, sl)
	return nil
}

// StopSlot closes one slot's SOCKS5H listener.
func (m *SocksGateManager) StopSlot(slotID string) {
	m.mu.Lock()
	if cur, ok := m.listeners[slotID]; ok {
		cur.cancel()
		_ = cur.ln.Close()
		delete(m.listeners, slotID)
	}
	m.mu.Unlock()
}

// Close shuts down all SOCKS5H listeners.
func (m *SocksGateManager) Close() {
	m.mu.Lock()
	for id, cur := range m.listeners {
		cur.cancel()
		_ = cur.ln.Close()
		delete(m.listeners, id)
	}
	m.mu.Unlock()
}

func (m *SocksGateManager) acceptLoop(ctx context.Context, sl *socksListener) {
	for {
		conn, err := sl.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go m.handleConn(ctx, sl.slotID, conn)
	}
}

func (m *SocksGateManager) isSourceAllowed(remote net.Addr, pol SocksPolicy) bool {
	tcpAddr, ok := remote.(*net.TCPAddr)
	if !ok {
		return false
	}
	ip, ok := netip.AddrFromSlice(tcpAddr.IP)
	if !ok {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	if !pol.PublicEnabled {
		return false
	}
	if len(pol.prefixes) == 0 {
		return true
	}
	for _, p := range pol.prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (m *SocksGateManager) handleConn(ctx context.Context, slotID string, client net.Conn) {
	defer client.Close()

	pol := m.Policy()
	if !m.isSourceAllowed(client.RemoteAddr(), pol) {
		m.blockedCount.Add(1)
		return
	}

	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	// 1. Greeting: VER(1) NMETHODS(1) METHODS(N)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}

	needAuth := pol.Username != ""
	var chosen byte = 0xFF
	for _, mt := range methods {
		if needAuth && mt == 0x02 {
			chosen = 0x02
			break
		}
		if !needAuth && mt == 0x00 {
			chosen = 0x00
			break
		}
	}
	if _, err := client.Write([]byte{0x05, chosen}); err != nil || chosen == 0xFF {
		return
	}

	// 2. Username/Password auth (RFC 1929)
	if chosen == 0x02 {
		ah := make([]byte, 2)
		if _, err := io.ReadFull(client, ah); err != nil || ah[0] != 0x01 {
			return
		}
		uBuf := make([]byte, int(ah[1]))
		if _, err := io.ReadFull(client, uBuf); err != nil {
			return
		}
		pLen := make([]byte, 1)
		if _, err := io.ReadFull(client, pLen); err != nil {
			return
		}
		pBuf := make([]byte, int(pLen[0]))
		if _, err := io.ReadFull(client, pBuf); err != nil {
			return
		}
		okUser := subtle.ConstantTimeCompare(uBuf, []byte(pol.Username)) == 1
		okPass := subtle.ConstantTimeCompare(pBuf, []byte(pol.Password)) == 1
		if !okUser || !okPass {
			_, _ = client.Write([]byte{0x01, 0x01})
			return
		}
		if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
			return
		}
	}

	// 3. Request: VER(1) CMD(1) RSV(1) ATYP(1) DST.ADDR DST.PORT(2)
	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil || req[0] != 0x05 {
		return
	}
	if req[1] != 0x01 { // Only CONNECT supported
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	var host string
	switch req[3] {
	case 0x01: // IPv4
		addr := make([]byte, 4)
		if _, err := io.ReadFull(client, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	case 0x03: // Domain name (SOCKS5H remote resolution)
		ln := make([]byte, 1)
		if _, err := io.ReadFull(client, ln); err != nil {
			return
		}
		dom := make([]byte, int(ln[0]))
		if _, err := io.ReadFull(client, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04: // IPv6
		addr := make([]byte, 16)
		if _, err := io.ReadFull(client, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	default:
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(client, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)
	dest := net.JoinHostPort(host, strconv.Itoa(int(port)))

	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	upstream, err := m.slotRouter.RouteDialContext(dialCtx, slotID, "tcp", dest)
	cancel()
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()

	// Clear handshake deadline for active relay.
	_ = client.SetDeadline(time.Time{})
	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		if cw, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		if cw, ok := client.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}
