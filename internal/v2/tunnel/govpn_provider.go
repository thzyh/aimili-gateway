package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bclswl0827/govpn"
	govpnOvpn "github.com/bclswl0827/govpn/protocols/openvpn"
	govpnSE "github.com/bclswl0827/govpn/protocols/softether"
)

const (
	defaultSoftEtherHub        = "VPNGATE"
	defaultVPNGateUser         = "vpn"
	defaultVPNGatePass         = "vpn"
	defaultTraceURL            = "http://1.1.1.1/cdn-cgi/trace"
	fallbackTraceURL           = "http://1.0.0.1/cdn-cgi/trace"
	httpsFallbackTraceURL      = "https://1.1.1.1/cdn-cgi/trace"
	defaultSpeedtestHost       = "speed.cloudflare.com"
	defaultSpeedtestFallbackIP = "104.16.132.229"
	defaultSpeedtestBytes      = 2500000
	hostIPCacheTTL             = 15 * time.Minute
)

type speedtestEndpoint struct {
	Name       string
	Host       string
	Path       string
	UseRange   bool
	FallbackIP string
	Scheme     string // defaults to "https"
	Port       string // defaults to "443"
}

var defaultDownloadEndpoints = []speedtestEndpoint{
	{
		Name:     "apple-cdn",
		Host:     "mensura.cdn-apple.com",
		Path:     "/api/v1/gm/large",
		UseRange: true,
	},
	{
		Name:     "google-cdn",
		Host:     "dl.google.com",
		Path:     "/chrome/mac/universal/stable/GGRO/googlechrome.dmg",
		UseRange: true,
	},
	{
		Name:     "fastly-jsdelivr",
		Host:     "cdn.jsdelivr.net",
		Path:     "/npm/monaco-editor@0.50.0/min/vs/editor/editor.main.js",
		UseRange: true,
	},
	{
		Name:       "cloudflare",
		Host:       defaultSpeedtestHost,
		Path:       "/__down",
		UseRange:   false,
		FallbackIP: defaultSpeedtestFallbackIP,
	},
}

var defaultUploadEndpoints = []speedtestEndpoint{
	{
		Name: "apple-slurp",
		Host: "mensura.cdn-apple.com",
		Path: "/api/v1/gm/slurp",
	},
	{
		Name:       "cloudflare-up",
		Host:       defaultSpeedtestHost,
		Path:       "/__up",
		FallbackIP: defaultSpeedtestFallbackIP,
	},
}

// GovpnOptions configures the dual-protocol userspace tunnel provider.
type GovpnOptions struct {
	PreferSoftEther  bool
	PreferOpenVPN    bool
	AllowOpenVPN     bool
	PortProbeTimeout time.Duration
	ConnectTimeout   time.Duration
	DHCPTimeout      time.Duration
	ProbeTimeout     time.Duration
	SpeedtestTimeout time.Duration
	Limiter          *ConcurrencyLimiter
	// Internal hooks for deterministic testing.
	dialSoftEtherFn   func(ctx context.Context, node CandidateNode) (Session, error)
	dialOpenVPNFn     func(ctx context.Context, node CandidateNode) (Session, error)
	speedtestIPFn     func() string
	downloadEndpoints []speedtestEndpoint
	uploadEndpoints   []speedtestEndpoint
	traceURL          string
}

type cachedHostIP struct {
	ip        string
	expiresAt time.Time
}

// GovpnProvider dials VPN Gate nodes with configurable protocol priority (SoftEther L2 or OpenVPN L3 first).
type GovpnProvider struct {
	opts          GovpnOptions
	preferOpenVPN atomic.Bool
	cfIPMu        sync.Mutex
	hostIPCache   map[string]cachedHostIP
}

// NewGovpnProvider builds a production-ready dual-protocol provider based on Phase 0 findings.
func NewGovpnProvider(opts GovpnOptions) *GovpnProvider {
	if !opts.PreferSoftEther && !opts.AllowOpenVPN {
		opts.PreferSoftEther = true
		opts.AllowOpenVPN = true
	}
	if opts.PortProbeTimeout <= 0 {
		opts.PortProbeTimeout = 1800 * time.Millisecond
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 8 * time.Second
	}
	if opts.DHCPTimeout <= 0 {
		opts.DHCPTimeout = 6 * time.Second
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = 8 * time.Second
	}
	if opts.SpeedtestTimeout <= 0 {
		opts.SpeedtestTimeout = 18 * time.Second
	}
	p := &GovpnProvider{
		opts:        opts,
		hostIPCache: make(map[string]cachedHostIP),
	}
	p.preferOpenVPN.Store(opts.PreferOpenVPN)
	return p
}

// SetPreferOpenVPN dynamically switches dial preference between OpenVPN L3 first
// (zero L2 broadcast noise, ideal for bidirectional-billed VPS like Evoxt)
// and SoftEther L2 first (higher connect rate for outbound-only VPS like DigitalOcean).
func (p *GovpnProvider) SetPreferOpenVPN(prefer bool) {
	if p == nil {
		return
	}
	p.preferOpenVPN.Store(prefer)
}

// PreferOpenVPN reports whether OpenVPN L3 is currently prioritized on new dials.
func (p *GovpnProvider) PreferOpenVPN() bool {
	if p == nil {
		return false
	}
	return p.preferOpenVPN.Load()
}

type govpnSession struct {
	session *govpn.Session
	meter   *wireMeter
	info    TunnelInfo
	once    sync.Once
}

func (s *govpnSession) WireStats() (rxBytes, txBytes int64) {
	if s.meter == nil {
		return 0, 0
	}
	return s.meter.WireStats()
}

func (s *govpnSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if s.session == nil {
		return nil, errors.New("tunnel session is nil")
	}
	return s.session.DialContext(ctx, network, address)
}

func (s *govpnSession) ListenPacket(network, address string) (net.PacketConn, error) {
	if s.session == nil {
		return nil, errors.New("tunnel session is nil")
	}
	return s.session.ListenPacket(network, address)
}

func (s *govpnSession) Info() TunnelInfo {
	return s.info
}

func (s *govpnSession) Close() error {
	var err error
	s.once.Do(func() {
		if s.session != nil {
			err = s.session.Close()
		}
		if s.meter != nil {
			_ = s.meter.Close()
		}
	})
	return err
}

// Dial connects to the candidate node using SoftEther TLS or OpenVPN L3 first depending on PreferOpenVPN,
// automatically falling back to the alternate protocol on failure.
func (p *GovpnProvider) Dial(ctx context.Context, node CandidateNode) (Session, error) {
	if strings.TrimSpace(node.IP) == "" {
		return nil, errors.New("candidate node IP is required")
	}
	release, err := p.opts.Limiter.AcquireDial(ctx, false)
	if err != nil {
		return nil, err
	}
	defer release()

	trySoftEther := func() (Session, error) {
		seFn := p.opts.dialSoftEtherFn
		if seFn == nil {
			seFn = p.dialSoftEther
		}
		return seFn(ctx, node)
	}
	tryOpenVPN := func() (Session, error) {
		ovpnFn := p.opts.dialOpenVPNFn
		if ovpnFn == nil {
			ovpnFn = p.dialOpenVPN
		}
		return ovpnFn(ctx, node)
	}

	canSE := p.opts.PreferSoftEther
	canOVPN := p.opts.AllowOpenVPN && strings.TrimSpace(node.OVPNConfig) != ""

	var errs []string
	if p.preferOpenVPN.Load() {
		if canOVPN {
			sess, err := tryOpenVPN()
			if err == nil {
				return sess, nil
			}
			errs = append(errs, "openvpn: "+err.Error())
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		if canSE {
			sess, err := trySoftEther()
			if err == nil {
				return sess, nil
			}
			errs = append(errs, "softether: "+err.Error())
		}
	} else {
		if canSE {
			sess, err := trySoftEther()
			if err == nil {
				return sess, nil
			}
			errs = append(errs, "softether: "+err.Error())
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		if canOVPN {
			sess, err := tryOpenVPN()
			if err == nil {
				return sess, nil
			}
			errs = append(errs, "openvpn: "+err.Error())
		}
	}

	if len(errs) == 0 {
		return nil, errors.New("no enabled protocol available for candidate node")
	}
	return nil, errors.New(strings.Join(errs, "; "))
}

// DialOpenVPNOnly dials a candidate strictly over OpenVPN (L3 dev tun), bypassing SoftEther L2.
// Used as a zero-broadcast fallback when a node's SoftEther Virtual Hub exhibits high L2 noise.
func (p *GovpnProvider) DialOpenVPNOnly(ctx context.Context, node CandidateNode) (Session, error) {
	if !p.opts.AllowOpenVPN || strings.TrimSpace(node.OVPNConfig) == "" {
		return nil, errors.New("openvpn config unavailable")
	}
	release, err := p.opts.Limiter.AcquireDial(ctx, false)
	if err != nil {
		return nil, err
	}
	defer release()

	ovpnFn := p.opts.dialOpenVPNFn
	if ovpnFn == nil {
		ovpnFn = p.dialOpenVPN
	}
	return ovpnFn(ctx, node)
}

// ExtractOVPNRemote extracts the primary remote protocol and port from an .ovpn payload.
func ExtractOVPNRemote(ovpn string) (proto string, port int) {
	proto = "udp"
	sc := bufio.NewScanner(strings.NewReader(ovpn))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "proto":
			if len(fields) >= 2 {
				proto = strings.ToLower(fields[1])
			}
		case "remote":
			if len(fields) >= 3 {
				if p, err := strconv.Atoi(fields[2]); err == nil && p > 0 {
					port = p
				}
			}
			if len(fields) >= 4 {
				proto = strings.ToLower(fields[3])
			}
		case "port":
			if len(fields) >= 2 && port == 0 {
				if p, err := strconv.Atoi(fields[1]); err == nil && p > 0 {
					port = p
				}
			}
		}
	}
	return proto, port
}

// SoftEtherCandidatePorts returns prioritized TCP ports for connecting to a SoftEther VPN Gate node.
func SoftEtherCandidatePorts(node CandidateNode) []int {
	ports := make([]int, 0, 6)
	seen := make(map[int]bool, 6)
	add := func(p int) {
		if p > 0 && p <= 65535 && !seen[p] {
			seen[p] = true
			ports = append(ports, p)
		}
	}
	if node.SEPort > 0 {
		add(node.SEPort)
	}
	ovpnProto := node.OVPNProto
	ovpnPort := node.OVPNPort
	if ovpnPort == 0 && node.OVPNConfig != "" {
		ovpnProto, ovpnPort = ExtractOVPNRemote(node.OVPNConfig)
	}
	if strings.HasPrefix(strings.ToLower(ovpnProto), "tcp") {
		add(ovpnPort)
	}
	for _, p := range []int{443, 995, 992, 5555, 1194} {
		add(p)
	}
	if !strings.HasPrefix(strings.ToLower(ovpnProto), "tcp") {
		add(ovpnPort)
	}
	return ports
}

func (p *GovpnProvider) probeSoftEtherPort(ctx context.Context, node CandidateNode) (int, error) {
	candidates := SoftEtherCandidatePorts(node)
	if len(candidates) == 0 {
		return 0, errors.New("no candidate TCP ports")
	}
	// If SEPort was already verified by L1 probing, try it directly first without extra parallel probes.
	if node.SEPort > 0 {
		d := net.Dialer{Timeout: p.opts.PortProbeTimeout}
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(node.IP, strconv.Itoa(node.SEPort)))
		if err == nil {
			_ = c.Close()
			return node.SEPort, nil
		}
	}

	type result struct {
		port int
		ok   bool
	}
	ch := make(chan result, len(candidates))
	probeCtx, cancel := context.WithTimeout(ctx, p.opts.PortProbeTimeout+200*time.Millisecond)
	defer cancel()

	for _, port := range candidates {
		go func(tp int) {
			d := net.Dialer{Timeout: p.opts.PortProbeTimeout}
			c, err := d.DialContext(probeCtx, "tcp", net.JoinHostPort(node.IP, strconv.Itoa(tp)))
			if err == nil {
				_ = c.Close()
				ch <- result{port: tp, ok: true}
				return
			}
			ch <- result{port: tp, ok: false}
		}(port)
	}

	for i := 0; i < len(candidates); i++ {
		select {
		case r := <-ch:
			if r.ok {
				cancel()
				return r.port, nil
			}
		case <-probeCtx.Done():
			return 0, fmt.Errorf("softether port probe timeout among %v", candidates)
		}
	}
	return 0, fmt.Errorf("no open softether tcp port among %v", candidates)
}

func (p *GovpnProvider) dialSoftEther(ctx context.Context, node CandidateNode) (Session, error) {
	port, err := p.probeSoftEtherPort(ctx, node)
	if err != nil {
		return nil, err
	}
	targetHost := node.IP
	targetPort := port
	var meter *wireMeter
	if m, localPort, merr := startWireMeter(net.JoinHostPort(node.IP, strconv.Itoa(port)), p.opts.ConnectTimeout); merr == nil {
		meter = m
		targetHost = "127.0.0.1"
		targetPort = localPort
	}
	cfg := govpnSE.Config{
		Server:         targetHost,
		Port:           targetPort,
		Hub:            defaultSoftEtherHub,
		Username:       defaultVPNGateUser,
		AuthType:       govpnSE.AuthAnonymous,
		SkipVerify:     true,
		OpenSSLCompat:  true,
		MaxConnections: 1,
		ConnectTimeout: p.opts.ConnectTimeout,
		DHCPTimeout:    p.opts.DHCPTimeout,
		Logger:         log.New(io.Discard, "", 0),
	}
	client := govpnSE.NewClient(cfg)
	sess, err := client.Start(ctx)
	if err != nil {
		if meter != nil {
			_ = meter.Close()
		}
		return nil, fmt.Errorf("port %d: %w", port, err)
	}
	return &govpnSession{
		session: sess,
		meter:   meter,
		info: TunnelInfo{
			NodeID:        node.ID,
			HostName:      node.HostName,
			IP:            node.IP,
			Country:       node.Country,
			Protocol:      ProtocolSoftEther,
			RemotePort:    port,
			EstablishedAt: time.Now().UTC(),
		},
	}, nil
}

func (p *GovpnProvider) dialOpenVPN(ctx context.Context, node CandidateNode) (Session, error) {
	cfg, err := govpnOvpn.ParseConfig([]byte(node.OVPNConfig))
	if err != nil {
		return nil, fmt.Errorf("parse ovpn: %w", err)
	}
	cfg.Logger = log.New(io.Discard, "", 0)
	if cfg.TLSVersionMin == 0 {
		cfg.TLSVersionMin = tls.VersionTLS10
	}
	if len(cfg.DataCiphers) == 0 {
		cfg.DataCiphers = []string{"AES-128-CBC", "AES-256-GCM", "AES-128-GCM", "CHACHA20-POLY1305"}
	}

	// Official VPN Gate .ovpn profiles carry embedded client certificates (<cert>/<key>) and
	// comment out auth-user-pass. Sending vpn/vpn up front causes AUTH_FAILED on cert-only nodes;
	// try certificate-only auth first, falling back to vpn/vpn if auth is rejected.
	hasCert := len(cfg.Cert) > 0 && len(cfg.Key) > 0
	var sess *govpn.Session
	if hasCert && cfg.Username == "" {
		certCfg := *cfg
		certCfg.Username = ""
		certCfg.Password = ""
		sess, err = govpnOvpn.NewClient(certCfg).Start(ctx)
		if err != nil && ctx.Err() == nil {
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "auth_failed") || strings.Contains(low, "authentication failed") {
				userCfg := *cfg
				userCfg.Username = defaultVPNGateUser
				userCfg.Password = defaultVPNGatePass
				sess, err = govpnOvpn.NewClient(userCfg).Start(ctx)
			}
		}
	} else {
		if cfg.Username == "" {
			cfg.Username = defaultVPNGateUser
			cfg.Password = defaultVPNGatePass
		}
		sess, err = govpnOvpn.NewClient(*cfg).Start(ctx)
	}
	if err != nil {
		return nil, err
	}
	port := cfg.Port
	if len(cfg.Remotes) > 0 && cfg.Remotes[0].Port > 0 {
		port = cfg.Remotes[0].Port
	}
	return &govpnSession{
		session: sess,
		info: TunnelInfo{
			NodeID:        node.ID,
			HostName:      node.HostName,
			IP:            node.IP,
			Country:       node.Country,
			Protocol:      ProtocolOpenVPN,
			RemotePort:    port,
			EstablishedAt: time.Now().UTC(),
		},
	}, nil
}

// VerifyExit issues IP-literal probes strictly inside the tunnel (fail-closed, zero host DNS leak).
// Prefers HTTPS trace (TLS-verified against 1.1.1.1) to defeat plaintext HTTP hijackers on volunteer nodes,
// falling back to HTTP trace endpoints if a residential node blocks TLS to 1.1.1.1.
func (p *GovpnProvider) VerifyExit(ctx context.Context, session Session) (ProbeResult, error) {
	if session == nil {
		return ProbeResult{}, errors.New("session is nil")
	}

	urls := []string{httpsFallbackTraceURL, defaultTraceURL, fallbackTraceURL}
	if p.opts.traceURL != "" {
		urls = []string{p.opts.traceURL}
	}

	perAttempt := p.opts.ProbeTimeout
	if len(urls) > 1 {
		perAttempt = p.opts.ProbeTimeout / 2
		if perAttempt < 4*time.Second {
			perAttempt = 4 * time.Second
		}
		if perAttempt > 6*time.Second {
			perAttempt = 6 * time.Second
		}
	}

	var lastErr error
	for _, targetURL := range urls {
		if ctx.Err() != nil {
			return ProbeResult{}, ctx.Err()
		}
		res, err := p.probeTraceURL(ctx, session, targetURL, perAttempt)
		if err == nil {
			return res, nil
		}
		lastErr = err
		// Fast-abort immediately if the tunnel stack itself is hard dead (no route to host / closed).
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "no route to host") || strings.Contains(low, "closed") {
			return ProbeResult{}, err
		}
	}
	return ProbeResult{}, lastErr
}

func (p *GovpnProvider) probeTraceURL(ctx context.Context, session Session, traceURL string, timeout time.Duration) (ProbeResult, error) {
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			return session.DialContext(dctx, "tcp4", addr)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()

	hc := &http.Client{Transport: tr, Timeout: timeout}
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, traceURL, nil)
	if err != nil {
		return ProbeResult{}, err
	}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return ProbeResult{}, err
	}
	ttfb := time.Since(start)
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return ProbeResult{}, err
	}
	var exitIP string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "ip=") {
			exitIP = strings.TrimSpace(strings.TrimPrefix(line, "ip="))
			break
		}
	}
	if exitIP == "" {
		return ProbeResult{}, fmt.Errorf("trace response status=%d missing exit ip", resp.StatusCode)
	}
	return ProbeResult{
		ExitIP:    exitIP,
		TTFB:      ttfb,
		CheckedAt: time.Now().UTC(),
	}, nil
}

func (p *GovpnProvider) resolveHostIPv4(host, fallbackIP string) (string, error) {
	if p.opts.speedtestIPFn != nil {
		if ip := strings.TrimSpace(p.opts.speedtestIPFn()); ip != "" {
			return ip, nil
		}
	}
	if net.ParseIP(host) != nil {
		return host, nil
	}
	now := time.Now()
	p.cfIPMu.Lock()
	if entry, ok := p.hostIPCache[host]; ok && entry.ip != "" && now.Before(entry.expiresAt) {
		p.cfIPMu.Unlock()
		return entry.ip, nil
	}
	p.cfIPMu.Unlock()

	ips, err := net.LookupIP(host)
	if err == nil {
		for _, ip := range ips {
			if ip4 := ip.To4(); ip4 != nil {
				resolved := ip4.String()
				p.cfIPMu.Lock()
				p.hostIPCache[host] = cachedHostIP{ip: resolved, expiresAt: now.Add(hostIPCacheTTL)}
				p.cfIPMu.Unlock()
				return resolved, nil
			}
		}
	}
	if fallbackIP != "" {
		return fallbackIP, nil
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("no ipv4 found for %s", host)
}

func (p *GovpnProvider) runDownloadEndpoint(ctx context.Context, session Session, ep speedtestEndpoint, bytes int) (int64, time.Duration, error) {
	targetIP, err := p.resolveHostIPv4(ep.Host, ep.FallbackIP)
	if err != nil {
		return 0, 0, err
	}
	scheme := ep.Scheme
	if scheme == "" {
		scheme = "https"
	}
	port := ep.Port
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}

	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			return session.DialContext(dctx, "tcp4", net.JoinHostPort(targetIP, port))
		},
		TLSClientConfig:   &tls.Config{ServerName: ep.Host},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()

	attemptTimeout := 10 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < attemptTimeout {
			attemptTimeout = rem
		}
	}
	actx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()

	rawURL := fmt.Sprintf("%s://%s%s", scheme, ep.Host, ep.Path)
	if !ep.UseRange && strings.Contains(ep.Path, "__down") {
		rawURL = fmt.Sprintf("%s://%s%s?bytes=%d", scheme, ep.Host, ep.Path, bytes)
	}
	req, err := http.NewRequestWithContext(actx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if ep.UseRange && bytes > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", bytes-1))
	}

	hc := &http.Client{Transport: tr, Timeout: attemptTimeout}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, 0, fmt.Errorf("speedtest http %d (%s)", resp.StatusCode, ep.Name)
	}
	n, copyErr := io.Copy(io.Discard, io.LimitReader(resp.Body, int64(bytes)))
	dur := time.Since(start)
	if dur <= 0 {
		dur = time.Millisecond
	}
	minAccepted := int64(32 * 1024)
	if int64(bytes) < minAccepted {
		minAccepted = int64(bytes)
	}
	if n < minAccepted {
		if copyErr != nil {
			return n, dur, copyErr
		}
		return n, dur, fmt.Errorf("speedtest short body %d bytes (%s)", n, ep.Name)
	}
	return n, dur, nil
}

func (p *GovpnProvider) runUploadEndpoint(ctx context.Context, session Session, ep speedtestEndpoint, uploadSize int64) (int64, time.Duration, error) {
	targetIP, err := p.resolveHostIPv4(ep.Host, ep.FallbackIP)
	if err != nil {
		return 0, 0, err
	}
	scheme := ep.Scheme
	if scheme == "" {
		scheme = "https"
	}
	port := ep.Port
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}

	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			return session.DialContext(dctx, "tcp4", net.JoinHostPort(targetIP, port))
		},
		TLSClientConfig:   &tls.Config{ServerName: ep.Host},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()

	upCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()

	upReader := &zeroChunkReader{remaining: uploadSize}
	req, err := http.NewRequestWithContext(upCtx, http.MethodPost, fmt.Sprintf("%s://%s%s", scheme, ep.Host, ep.Path), upReader)
	if err != nil {
		return 0, 0, err
	}
	req.ContentLength = uploadSize
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")

	hc := &http.Client{Transport: tr, Timeout: 7 * time.Second}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return 0, 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, fmt.Errorf("upload http %d (%s)", resp.StatusCode, ep.Name)
	}
	dur := time.Since(start)
	if dur <= 0 {
		dur = time.Millisecond
	}
	sent := uploadSize - upReader.remaining
	if sent <= 0 {
		return 0, dur, errors.New("upload sent 0 bytes")
	}
	return sent, dur, nil
}

// Speedtest runs a single-concurrency streaming HTTPS download & upload test through the tunnel,
// rotating across multiple global Anycast CDN endpoints so WAF/challenge on one host never breaks测速.
func (p *GovpnProvider) Speedtest(ctx context.Context, session Session, bytes int) (SpeedtestResult, error) {
	if session == nil {
		return SpeedtestResult{}, errors.New("session is nil")
	}
	if bytes <= 0 {
		bytes = defaultSpeedtestBytes
	}
	release, err := p.opts.Limiter.AcquireSpeedtest(ctx)
	if err != nil {
		return SpeedtestResult{}, err
	}
	defer release()

	probe, err := p.VerifyExit(ctx, session)
	if err != nil {
		return SpeedtestResult{}, fmt.Errorf("pre-speedtest verify: %w", err)
	}

	sctx, cancel := context.WithTimeout(ctx, p.opts.SpeedtestTimeout)
	defer cancel()

	dlEndpoints := p.opts.downloadEndpoints
	if len(dlEndpoints) == 0 {
		dlEndpoints = defaultDownloadEndpoints
	}

	var (
		n       int64
		dur     time.Duration
		lastErr error
	)
	for _, ep := range dlEndpoints {
		if sctx.Err() != nil {
			if lastErr == nil {
				lastErr = sctx.Err()
			}
			break
		}
		gotN, gotDur, derr := p.runDownloadEndpoint(sctx, session, ep, bytes)
		if derr == nil {
			n = gotN
			dur = gotDur
			lastErr = nil
			break
		}
		lastErr = derr
		low := strings.ToLower(derr.Error())
		if strings.Contains(low, "no route to host") || strings.Contains(low, "session is nil") {
			break
		}
	}
	if lastErr != nil {
		return SpeedtestResult{}, lastErr
	}
	mbps := (float64(n) * 8.0) / (dur.Seconds() * 1000.0 * 1000.0)

	// Lightweight zero-alloc streaming upload test (512 KiB; rotates across endpoints and degrades gracefully).
	var upMbps float64
	var upBytes int64
	var upDur time.Duration
	const uploadSize = 512 * 1024
	upEndpoints := p.opts.uploadEndpoints
	if len(upEndpoints) == 0 {
		upEndpoints = defaultUploadEndpoints
	}
	for _, ep := range upEndpoints {
		if ctx.Err() != nil {
			break
		}
		sent, uDur, uerr := p.runUploadEndpoint(ctx, session, ep, uploadSize)
		if uerr == nil && sent > 0 {
			upBytes = sent
			upDur = uDur
			upMbps = (float64(sent) * 8.0) / (uDur.Seconds() * 1000.0 * 1000.0)
			break
		}
	}

	return SpeedtestResult{
		ExitIP:         probe.ExitIP,
		TTFB:           probe.TTFB,
		DownloadMbps:   mbps,
		UploadMbps:     upMbps,
		BytesRead:      n,
		BytesUploaded:  upBytes,
		Duration:       dur,
		UploadDuration: upDur,
		CheckedAt:      time.Now().UTC(),
	}, nil
}

type zeroChunkReader struct {
	remaining int64
}

func (z *zeroChunkReader) Read(p []byte) (int, error) {
	if z.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > z.remaining {
		n = z.remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = 0x5A
	}
	z.remaining -= n
	return int(n), nil
}
