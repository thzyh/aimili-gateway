package inbound

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	if len(eng.ActiveSlotIDs()) != 2 {
		t.Fatalf("expected both slots active after single-slot reload, got %v", eng.ActiveSlotIDs())
	}
}
