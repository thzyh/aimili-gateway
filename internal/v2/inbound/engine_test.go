package inbound

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/adapter/endpoint"
	sbinbound "github.com/sagernet/sing-box/adapter/inbound"
	sboutbound "github.com/sagernet/sing-box/adapter/outbound"
	boxService "github.com/sagernet/sing-box/adapter/service"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/dns"
	"github.com/sagernet/sing-box/dns/transport/local"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/hysteria2"
	"github.com/sagernet/sing-box/protocol/socks"
	"github.com/sagernet/sing/common/json/badoption"
	"golang.org/x/net/proxy"

	"github.com/thzyh/aimili-gateway/internal/store"
	v2router "github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/subscription"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
)

type loopbackSession struct {
	info      tunnel.TunnelInfo
	backendIP string
}

func (s *loopbackSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", s.backendIP)
}
func (s *loopbackSession) ListenPacket(network, address string) (net.PacketConn, error) {
	return nil, errors.New("unsupported")
}
func (s *loopbackSession) Info() tunnel.TunnelInfo { return s.info }
func (s *loopbackSession) Close() error            { return nil }

type loopbackProvider struct {
	backendByNode map[string]string
}

func (p *loopbackProvider) Dial(ctx context.Context, node tunnel.CandidateNode) (tunnel.Session, error) {
	addr, ok := p.backendByNode[node.ID]
	if !ok {
		return nil, errors.New("unknown node")
	}
	return &loopbackSession{
		info:      tunnel.TunnelInfo{NodeID: node.ID, IP: node.IP, Country: node.Country, Protocol: tunnel.ProtocolSoftEther},
		backendIP: addr,
	}, nil
}

func (p *loopbackProvider) VerifyExit(ctx context.Context, sess tunnel.Session) (tunnel.ProbeResult, error) {
	return tunnel.ProbeResult{ExitIP: sess.Info().IP, TTFB: 10 * time.Millisecond, CheckedAt: time.Now().UTC()}, nil
}

func (p *loopbackProvider) Speedtest(ctx context.Context, sess tunnel.Session, bytes int) (tunnel.SpeedtestResult, error) {
	return tunnel.SpeedtestResult{DownloadMbps: 20}, nil
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestThinSingBoxSlotOutboundLiveTrafficAndZeroRestartSwap(t *testing.T) {
	backendA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("EXIT-A"))
	}))
	defer backendA.Close()

	backendB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("EXIT-B"))
	}))
	defer backendB.Close()

	prov := &loopbackProvider{
		backendByNode: map[string]string{
			"node-a": strings.TrimPrefix(backendA.URL, "http://"),
			"node-b": strings.TrimPrefix(backendB.URL, "http://"),
		},
	}

	sr := v2router.NewSlotRouter(prov, v2router.Options{DefaultSlotCount: 2})
	defer sr.Close()

	if _, err := sr.ReplaceSlot(context.Background(), "slot-1", tunnel.CandidateNode{ID: "node-a", IP: "198.51.100.1", Country: "JP"}); err != nil {
		t.Fatal(err)
	}

	cm, err := tlsutil.NewCertManager(t.TempDir(), "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(sr, EngineOptions{
		ListenAddr: "127.0.0.1",
		SocksUser:  "u1",
		SocksPass:  "p1",
		CertMgr:    cm,
	})
	defer eng.Close()

	socksPort := freeTCPPort(t)
	if err := eng.ReloadSlot(context.Background(), store.V2InboundSlot{
		SlotID:     "slot-1",
		Protocol:   "socks5",
		PublicPort: socksPort,
		Enabled:    true,
	}); err != nil {
		t.Fatalf("ReloadSlot socks5 failed: %v", err)
	}

	dialer, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", socksPort), &proxy.Auth{User: "u1", Password: "p1"}, proxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			},
			DisableKeepAlives: true,
		},
		Timeout: 5 * time.Second,
	}

	fetch := func() string {
		resp, err := httpClient.Get("http://198.51.100.99/check")
		if err != nil {
			t.Fatalf("request through sing-box -> SlotOutbound failed: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	// Request 1 must exit via node-a.
	if got := fetch(); got != "EXIT-A" {
		t.Fatalf("expected EXIT-A, got %q", got)
	}

	// Atomically swap slot-1 exit inside SlotRouter WITHOUT touching sing-box Engine!
	if _, err := sr.ReplaceSlot(context.Background(), "slot-1", tunnel.CandidateNode{ID: "node-b", IP: "198.51.100.2", Country: "KR"}); err != nil {
		t.Fatal(err)
	}

	// Request 2 on the exact same unchanged inbound listener must immediately exit via node-b!
	if got := fetch(); got != "EXIT-B" {
		t.Fatalf("expected EXIT-B after atomic slot swap, got %q", got)
	}
}

func TestPerSlotProtocolHotSwitchRealityAndHysteria2(t *testing.T) {
	sr := v2router.NewSlotRouter(nil, v2router.Options{DefaultSlotCount: 2})
	defer sr.Close()

	cm, err := tlsutil.NewCertManager(t.TempDir(), "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(sr, EngineOptions{
		ListenAddr: "127.0.0.1",
		CertMgr:    cm,
	})
	defer eng.Close()

	priv, pub, err := subscription.GenerateRealityKeypair()
	if err != nil {
		t.Fatal(err)
	}
	uuid, err := subscription.GenerateUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	shortID, err := subscription.GenerateRandomHex(4)
	if err != nil {
		t.Fatal(err)
	}

	p1 := freeTCPPort(t)
	p2 := freeTCPPort(t)

	// Start slot-1 as VLESS+REALITY Vision and slot-2 as Hysteria2 sharing CertManager cert.
	if err := eng.ApplySlots(context.Background(), []store.V2InboundSlot{
		{
			SlotID:            "slot-1",
			Protocol:          "vless_reality",
			PublicPort:        p1,
			UUID:              uuid,
			RealityPrivateKey: priv,
			RealityPublicKey:  pub,
			RealityShortID:    shortID,
			RealitySNI:        "www.microsoft.com",
			Enabled:           true,
		},
		{
			SlotID:      "slot-2",
			Protocol:    "hysteria2",
			PublicPort:  p2,
			Hy2Password: "hy2pass",
			Enabled:     true,
		},
	}); err != nil {
		t.Fatalf("ApplySlots failed: %v", err)
	}
	if len(eng.ActiveSlotIDs()) != 2 {
		t.Fatalf("expected 2 active inbound slots, got %v", eng.ActiveSlotIDs())
	}

	// Hot-switch slot-1 from VLESS+REALITY to Hysteria2 on the exact same port without touching slot-2.
	if err := eng.ReloadSlot(context.Background(), store.V2InboundSlot{
		SlotID:      "slot-1",
		Protocol:    "hysteria2",
		PublicPort:  p1,
		Hy2Password: "hy2pass-slot1",
		Enabled:     true,
	}); err != nil {
		t.Fatalf("hot-switch slot-1 to hysteria2 failed: %v", err)
	}
	// Re-applying identical slot specs must NOT restart or replace existing sing-box instances.
	eng.mu.Lock()
	box1Before := eng.boxes["slot-1"]
	box2Before := eng.boxes["slot-2"]
	eng.mu.Unlock()
	if err := eng.ApplySlots(context.Background(), []store.V2InboundSlot{
		{
			SlotID:      "slot-1",
			Protocol:    "hysteria2",
			PublicPort:  p1,
			Hy2Password: "hy2pass-slot1",
			Enabled:     true,
		},
		{
			SlotID:      "slot-2",
			Protocol:    "hysteria2",
			PublicPort:  p2,
			Hy2Password: "hy2pass",
			Enabled:     true,
		},
	}); err != nil {
		t.Fatalf("idempotent ApplySlots failed: %v", err)
	}
	eng.mu.Lock()
	if eng.boxes["slot-1"] != box1Before || eng.boxes["slot-2"] != box2Before {
		eng.mu.Unlock()
		t.Fatal("ApplySlots unnecessarily restarted unchanged inbound slots")
	}
	eng.mu.Unlock()

	// SOCKS5H binds strictly to 127.0.0.1 when PublicEnabled is false.
	socksPort := freeTCPPort(t)
	sg := NewSocksGateManager(sr, "0.0.0.0", SocksPolicy{PublicEnabled: false})
	defer sg.Close()
	if err := sg.EnsureSlot("slot-1", socksPort); err != nil {
		t.Fatalf("EnsureSlot socks loopback failed: %v", err)
	}
	sg.mu.RLock()
	bindAddr := sg.listeners["slot-1"].bindAddr
	sg.mu.RUnlock()
	if bindAddr != "127.0.0.1" {
		t.Fatalf("expected loopback bind 127.0.0.1 when PublicEnabled=false, got %q", bindAddr)
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()
	return port
}

func TestHysteria2SurvivesCanceledCallerContextAndRoutesTraffic(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("EXIT-HY2-OK"))
	}))
	defer backend.Close()

	prov := &loopbackProvider{
		backendByNode: map[string]string{
			"node-hy2": strings.TrimPrefix(backend.URL, "http://"),
		},
	}
	sr := v2router.NewSlotRouter(prov, v2router.Options{DefaultSlotCount: 1})
	defer sr.Close()

	if _, err := sr.ReplaceSlot(context.Background(), "slot-1", tunnel.CandidateNode{ID: "node-hy2", IP: "198.51.100.7", Country: "JP"}); err != nil {
		t.Fatal(err)
	}

	cm, err := tlsutil.NewCertManager(t.TempDir(), "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(sr, EngineOptions{
		ListenAddr:  "127.0.0.1",
		Hy2UpMbps:   100,
		Hy2DownMbps: 100,
		CertMgr:     cm,
	})
	defer eng.Close()

	hy2Port := freeUDPPort(t)
	// Simulate an HTTP handler's transient r.Context() being canceled immediately after ReloadSlot returns!
	reqCtx, reqCancel := context.WithCancel(context.Background())
	if err := eng.ReloadSlot(reqCtx, store.V2InboundSlot{
		SlotID:      "slot-1",
		Protocol:    "hysteria2",
		PublicPort:  hy2Port,
		Hy2Password: "hy2-test-secret",
		Enabled:     true,
	}); err != nil {
		reqCancel()
		t.Fatalf("ReloadSlot hysteria2 failed: %v", err)
	}
	reqCancel()
	// Give any goroutines bound to reqCtx a moment to fail if lifecycle isolation is broken.
	time.Sleep(50 * time.Millisecond)

	// Start a real sing-box client (local SOCKS5 -> Hysteria2 outbound) dialing our Engine's Hysteria2 inbound.
	clientSocksPort := freeTCPPort(t)
	inReg := sbinbound.NewRegistry()
	socks.RegisterInbound(inReg)
	outReg := sboutbound.NewRegistry()
	hysteria2.RegisterOutbound(outReg)
	epReg := endpoint.NewRegistry()
	dnsReg := dns.NewTransportRegistry()
	local.RegisterTransport(dnsReg)
	svcReg := boxService.NewRegistry()
	certReg := certificate.NewRegistry()

	lo := badoption.Addr(netip.MustParseAddr("127.0.0.1"))
	clientBox, err := box.New(box.Options{
		Context: box.Context(context.Background(), inReg, outReg, epReg, dnsReg, svcReg, certReg),
		Options: option.Options{
			Log: &option.LogOptions{Disabled: true},
			Inbounds: []option.Inbound{{
				Type: C.TypeSOCKS,
				Tag:  "socks-in",
				Options: &option.SocksInboundOptions{
					ListenOptions: option.ListenOptions{
						Listen:     &lo,
						ListenPort: uint16(clientSocksPort),
					},
				},
			}},
			Outbounds: []option.Outbound{{
				Type: C.TypeHysteria2,
				Tag:  "hy2-out",
				Options: &option.Hysteria2OutboundOptions{
					ServerOptions: option.ServerOptions{
						Server:     "127.0.0.1",
						ServerPort: uint16(hy2Port),
					},
					Password: "hy2-test-secret",
					UpMbps:   100,
					DownMbps: 100,
					OutboundTLSOptionsContainer: option.OutboundTLSOptionsContainer{
						TLS: &option.OutboundTLSOptions{
							Enabled:    true,
							ServerName: "aimili-gateway.local",
							Insecure:   true,
						},
					},
				},
			}},
			Route: &option.RouteOptions{Final: "hy2-out"},
		},
	})
	if err != nil {
		t.Fatalf("create client sing-box failed: %v", err)
	}
	if err := clientBox.Start(); err != nil {
		t.Fatalf("start client sing-box failed: %v", err)
	}
	defer clientBox.Close()

	dialer, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", clientSocksPort), nil, proxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			},
			DisableKeepAlives: true,
		},
		Timeout: 5 * time.Second,
	}
	resp, err := hc.Get("http://198.51.100.99/check")
	if err != nil {
		t.Fatalf("Hysteria2 live request after caller ctx cancel failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "EXIT-HY2-OK" {
		t.Fatalf("expected EXIT-HY2-OK through Hysteria2, got %q", string(body))
	}
}
