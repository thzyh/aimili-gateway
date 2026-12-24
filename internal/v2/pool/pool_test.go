package pool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

func sampleCSVLine(host, ip, country string, port int) string {
	ovpn := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
		"client\ndev tun\nproto tcp\nremote %s %d\ncipher AES-128-CBC\nauth SHA1\n<ca>\nFAKECERTDATA123456789012345678901234567890\n</ca>\n",
		ip, port,
	)))
	return fmt.Sprintf("%s,%s,1000000,25,50000000,%s,%s,10,3600000,100,1000000,2weeks,op,msg,%s", host, ip, country, country, ovpn)
}

type noopSession struct{ info tunnel.TunnelInfo }

func (n *noopSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return nil, nil
}
func (n *noopSession) ListenPacket(network, address string) (net.PacketConn, error) { return nil, nil }
func (n *noopSession) Info() tunnel.TunnelInfo                                      { return n.info }
func (n *noopSession) Close() error                                                 { return nil }

type mockTunnelProvider struct {
	dials atomic.Int32
}

func (m *mockTunnelProvider) Dial(ctx context.Context, node tunnel.CandidateNode) (tunnel.Session, error) {
	m.dials.Add(1)
	return &noopSession{info: tunnel.TunnelInfo{NodeID: node.ID, IP: node.IP, Protocol: tunnel.ProtocolSoftEther}}, nil
}

func (m *mockTunnelProvider) VerifyExit(ctx context.Context, session tunnel.Session) (tunnel.ProbeResult, error) {
	return tunnel.ProbeResult{ExitIP: session.Info().IP, TTFB: 42 * time.Millisecond, CheckedAt: time.Now().UTC()}, nil
}

func (m *mockTunnelProvider) Speedtest(ctx context.Context, session tunnel.Session, bytes int) (tunnel.SpeedtestResult, error) {
	return tunnel.SpeedtestResult{DownloadMbps: 15.0}, nil
}

func TestMultiSourceFallbackAndEnricher6hCache(t *testing.T) {
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer deadSrv.Close()

	csvBody := "*vpn_servers\n#HostName,IP,...\n" +
		sampleCSVLine("public-vpn-101", "219.100.37.1", "JP", 443) + "\n" +
		sampleCSVLine("home-jp-1", "126.34.160.86", "JP", 1376) + "\n" +
		sampleCSVLine("dc-kr-1", "45.77.10.20", "KR", 1194) + "\n"

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(csvBody))
	}))
	defer mirrorSrv.Close()

	col := NewCollector([]string{deadSrv.URL, mirrorSrv.URL}, nil)
	rows, src, err := col.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch fallback failed: %v", err)
	}
	if src != mirrorSrv.URL || len(rows) != 3 {
		t.Fatalf("expected mirror fallback with 3 rows, got src=%s len=%d", src, len(rows))
	}
	if !rows[0].IsPublicVPN || rows[1].IsPublicVPN {
		t.Fatalf("public-vpn-* detection mismatch: %+v", rows)
	}

	// Test ip-api /batch + 6h cache hit (second call must not hit HTTP server).
	var batchHits atomic.Int32
	ipAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batchHits.Add(1)
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var out []ipAPIBatchResponse
		for _, ip := range ips {
			out = append(out, ipAPIBatchResponse{
				Status:      "success",
				Query:       ip,
				CountryCode: "JP",
				ISP:         "SoftBank",
				Hosting:     ip == "45.77.10.20",
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer ipAPISrv.Close()

	enr := NewEnricher(ipAPISrv.URL, nil, nil)
	res1, err := enr.EnrichBatch(context.Background(), []string{"126.34.160.86", "45.77.10.20"})
	if err != nil || len(res1) != 2 {
		t.Fatalf("first EnrichBatch failed: len=%d err=%v", len(res1), err)
	}
	res2, err := enr.EnrichBatch(context.Background(), []string{"126.34.160.86", "45.77.10.20"})
	if err != nil || len(res2) != 2 {
		t.Fatalf("cached EnrichBatch failed: len=%d err=%v", len(res2), err)
	}
	if batchHits.Load() != 1 {
		t.Fatalf("expected 6h cache to serve second batch without HTTP call, got hits=%d", batchHits.Load())
	}
	homeRec := res1["126.34.160.86"]
	dcRec := res1["45.77.10.20"]
	if ClassifyIP("home-jp-1", &homeRec) != IPClassResidential {
		t.Fatal("expected home-jp-1 to be residential")
	}
	if ClassifyIP("dc-kr-1", &dcRec) != IPClassDatacenter {
		t.Fatal("expected dc-kr-1 to be datacenter")
	}
	if ClassifyIP("public-vpn-101", &homeRec) != IPClassPublicShared {
		t.Fatal("expected public-vpn-* to always be public_shared")
	}
}

func TestFullFunnel48hHomeRecallFavoritesAndSQLitePersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v2.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Seed a 48h stable residential node that is NOT in today's CSV -> must be recalled!
	if err := st.UpsertV2HomeHistory(context.Background(), store.V2HomeHistoryRecord{
		NodeID:       "198.51.100.88",
		IP:           "198.51.100.88",
		HostName:     "recalled-home-jp",
		Country:      "JP",
		SEPort:       443,
		IsHome:       true,
		RecentChecks: 5,
		RecentOK:     5,
		LastTwoOK:    true,
		AvgTTFBMs:    60,
		LastSeenAt:   now.Add(-12 * time.Hour),
		LastOKAt:     now.Add(-12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// Seed a favorite node so it must be pinned at the very top.
	if err := st.UpsertV2Favorite(context.Background(), store.V2Favorite{
		NodeID:    "45.77.10.20",
		IP:        "45.77.10.20",
		HostName:  "dc-kr-1",
		Country:   "KR",
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("*vpn_servers\n" +
			sampleCSVLine("public-vpn-99", "219.100.37.99", "JP", 443) + "\n" +
			sampleCSVLine("home-jp-live", "126.34.160.86", "JP", 1376) + "\n" +
			sampleCSVLine("dc-kr-1", "45.77.10.20", "KR", 1194) + "\n"))
	}))
	defer csvSrv.Close()

	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var out []ipAPIBatchResponse
		for _, ip := range ips {
			out = append(out, ipAPIBatchResponse{
				Status:      "success",
				Query:       ip,
				CountryCode: "JP",
				ISP:         "ISP-" + ip,
				Hosting:     ip == "45.77.10.20",
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer ipSrv.Close()

	prov := &mockTunnelProvider{}
	mgr := NewManager(ManagerOptions{
		Capacity:    3, // Small capacity to prove favorite + residential displace public-vpn-*
		Collector:   NewCollector([]string{csvSrv.URL}, nil),
		Enricher:    NewEnricher(ipSrv.URL, nil, st),
		Provider:    prov,
		Store:       st,
		Limiter:     tunnel.NewConcurrencyLimiter(2, 1, 32),
		MemoryGuard: tunnel.NewMemoryGuard(64),
		NowFunc:     func() time.Time { return now },
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			return 443, 35 * time.Millisecond, true
		},
	})

	if err := mgr.LoadState(context.Background()); err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	list, err := mgr.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 trimmed candidates, got %d: %+v", len(list), list)
	}
	// Favorite must be pinned first.
	if list[0].NodeID != "45.77.10.20" || !list[0].Favorite {
		t.Fatalf("expected favorite pinned at index 0, got %+v", list[0])
	}
	// Next two must be residential (live + 48h recalled), evicting public-vpn-99!
	for _, e := range list[1:] {
		if e.IPClass != IPClassResidential {
			t.Fatalf("expected residential priority after favorite, got %+v", e)
		}
	}
	if prov.dials.Load() == 0 {
		t.Fatal("expected L2 verification to dial top candidates")
	}

	// Verify tiered cooldown escalates 10m -> 1h -> 6h -> 24h and hides cooled-down node from PickCandidate.
	cd1 := mgr.RecordFailure(context.Background(), "126.34.160.86", "timeout")
	if cd1.CooldownUntil.Sub(now) != 10*time.Minute {
		t.Fatalf("expected 10m first cooldown, got %v", cd1.CooldownUntil.Sub(now))
	}
	cd2 := mgr.RecordFailure(context.Background(), "126.34.160.86", "timeout")
	if cd2.CooldownUntil.Sub(now) != 1*time.Hour {
		t.Fatalf("expected 1h second cooldown, got %v", cd2.CooldownUntil.Sub(now))
	}
	picked, err := mgr.PickCandidate(context.Background(), "JP", nil)
	if err != nil {
		t.Fatalf("PickCandidate failed: %v", err)
	}
	if picked.ID == "126.34.160.86" {
		t.Fatal("PickCandidate must skip node in active cooldown")
	}

	// Verify v2 router settings persistence round-trip.
	if err := st.SaveV2RouterSettings(context.Background(), store.V2RouterSettings{
		SlotCount:         4,
		StandbyMode:       "dedicated",
		SharedStandbySize: 2,
		PoolCapacity:      96,
		UpdatedAt:         now,
	}); err != nil {
		t.Fatal(err)
	}
	gotCfg, err := st.GetV2RouterSettings(context.Background())
	if err != nil || gotCfg.SlotCount != 4 || gotCfg.StandbyMode != "dedicated" || gotCfg.PoolCapacity != 96 {
		t.Fatalf("unexpected router settings round-trip: %+v err=%v", gotCfg, err)
	}
}
