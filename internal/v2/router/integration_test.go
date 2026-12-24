package router_test

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/pool"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

type integSession struct {
	info     tunnel.TunnelInfo
	closed   atomic.Bool
	probeErr atomic.Pointer[error]
}

func (s *integSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if s.closed.Load() {
		return nil, errors.New("closed")
	}
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, nil
}
func (s *integSession) ListenPacket(network, address string) (net.PacketConn, error) {
	return nil, errors.New("unsupported")
}
func (s *integSession) Info() tunnel.TunnelInfo { return s.info }
func (s *integSession) Close() error            { s.closed.Store(true); return nil }

type integProvider struct {
	mu       sync.Mutex
	sessions map[string]*integSession
}

func (p *integProvider) Dial(ctx context.Context, node tunnel.CandidateNode) (tunnel.Session, error) {
	s := &integSession{
		info: tunnel.TunnelInfo{
			NodeID:        node.ID,
			HostName:      node.HostName,
			IP:            node.IP,
			Country:       node.Country,
			Protocol:      tunnel.ProtocolSoftEther,
			RemotePort:    443,
			EstablishedAt: time.Now().UTC(),
		},
	}
	p.mu.Lock()
	p.sessions[node.ID] = s
	p.mu.Unlock()
	return s, nil
}

func (p *integProvider) VerifyExit(ctx context.Context, sess tunnel.Session) (tunnel.ProbeResult, error) {
	if is, ok := sess.(*integSession); ok {
		if ep := is.probeErr.Load(); ep != nil && *ep != nil {
			return tunnel.ProbeResult{}, *ep
		}
	}
	return tunnel.ProbeResult{ExitIP: sess.Info().IP, TTFB: 40 * time.Millisecond, CheckedAt: time.Now().UTC()}, nil
}

func (p *integProvider) Speedtest(ctx context.Context, sess tunnel.Session, bytes int) (tunnel.SpeedtestResult, error) {
	return tunnel.SpeedtestResult{DownloadMbps: 14.2}, nil
}

func TestPhase1EndToEndStorePoolRouterLoop(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "phase1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	tlsMock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsMock.Close()

	rawLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(rawLn, tlsMock.TLS)
	defer tlsLn.Close()
	go func() {
		for {
			c, err := tlsLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if tc, ok := conn.(*tls.Conn); ok {
					_ = tc.Handshake()
				}
			}(c)
		}
	}()
	localPort := rawLn.Addr().(*net.TCPAddr).Port

	csvBodyLocal := "*vpn_servers\n"
	for i := 1; i <= 8; i++ {
		ip := fmt.Sprintf("127.0.0.%d", i)
		ovpn := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
			"client\ndev tun\nproto tcp\nremote %s %d\ncipher AES-128-CBC\n<ca>\nCERTDATA1234567890123456789012345678901234567890\n</ca>\n", ip, localPort,
		)))
		csvBodyLocal += fmt.Sprintf("home-jp-%d,%s,1000000,20,50000000,Japan,JP,5,3600000,50,100000,2weeks,op,msg,%s\n", i, ip, ovpn)
	}
	csvSrvLocal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(csvBodyLocal))
	}))
	defer csvSrvLocal.Close()

	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var resp []map[string]any
		for _, ip := range ips {
			resp = append(resp, map[string]any{
				"status": "success", "query": ip, "countryCode": "JP", "isp": "NTT", "hosting": false,
			})
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ipSrv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	prov := &integProvider{sessions: make(map[string]*integSession)}
	lim := tunnel.NewConcurrencyLimiter(2, 1, 32)
	memGuard := tunnel.NewMemoryGuard(64)

	mgr := pool.NewManager(pool.ManagerOptions{
		Capacity:       20,
		L1ProbeTimeout: 500 * time.Millisecond,
		Collector:      pool.NewCollector([]string{csvSrvLocal.URL}, nil),
		Enricher:       pool.NewEnricher(ipSrv.URL, nil, st),
		Provider:       prov,
		Store:          st,
		Limiter:        lim,
		MemoryGuard:    memGuard,
		NowFunc:        nowFn,
	})
	if err := mgr.LoadState(ctx); err != nil {
		t.Fatal(err)
	}
	cands, err := mgr.Refresh(ctx)
	if err != nil || len(cands) < 6 {
		t.Fatalf("expected >= 6 refreshed candidates via L0->L1->L2, got %d err=%v", len(cands), err)
	}

	r := router.NewSlotRouter(prov, router.Options{
		DefaultSlotCount:  4,
		StandbyMode:       router.StandbyModeShared,
		SharedStandbySize: 2,
		MaxSessionAge:     45 * time.Minute,
		HealthyInterval:   60 * time.Second,
		Supplier:          mgr,
		Limiter:           lim,
		MemoryGuard:       memGuard,
		NowFunc:           nowFn,
		OnNodeFailed: func(nodeID, reason string) {
			mgr.RecordFailure(ctx, nodeID, reason)
		},
		OnNodeSucceeded: func(nodeID, exitIP string, ttfb time.Duration) {
			mgr.RecordSuccess(ctx, nodeID, exitIP, ttfb)
		},
	})
	defer r.Close()

	// Single MaintainOnce should auto-populate all 4 active slots + 2 shared standbys!
	r.MaintainOnce(ctx)
	snap := r.Snapshot()
	if snap.ActiveSlotCount != 4 || len(snap.SharedStandbys) != 2 {
		t.Fatalf("expected 4 active slots and 2 shared standbys, got slots=%d standbys=%d", snap.ActiveSlotCount, len(snap.SharedStandbys))
	}
	for _, s := range snap.Slots {
		if s.Active == nil {
			t.Fatalf("expected slot %s to be populated", s.SlotID)
		}
	}

	// Kill slot-1 with "no route to host" -> instant promotion + persistent cooldown in SQLite!
	deadNodeID := snap.Slots[0].Active.NodeID
	prov.mu.Lock()
	deadSess := prov.sessions[deadNodeID]
	prov.mu.Unlock()
	hardErr := errors.New("connect tcp 1.1.1.1:80: no route to host")
	deadSess.probeErr.Store(&hardErr)

	clockMu.Lock()
	now = now.Add(2 * time.Minute)
	clockMu.Unlock()
	r.MaintainOnce(ctx)

	snap2 := r.Snapshot()
	if snap2.Slots[0].Active == nil || snap2.Slots[0].Active.NodeID == deadNodeID {
		t.Fatalf("expected slot-1 to fail over away from dead %s, got %+v", deadNodeID, snap2.Slots[0].Active)
	}
	cds, err := st.ListV2ActiveCooldowns(ctx, nowFn())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cds[deadNodeID]; !ok {
		t.Fatalf("expected failed node %s persisted in v2_node_cooldowns, got %+v", deadNodeID, cds)
	}
}
