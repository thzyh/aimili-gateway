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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

func sampleCSVLine(host, ip, country string, port int) string {
	return sampleCSVLineWithSessions(host, ip, country, port, 10)
}

func sampleCSVLineWithSessions(host, ip, country string, port, sessions int) string {
	ovpn := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
		"client\ndev tun\nproto tcp\nremote %s %d\ncipher AES-128-CBC\nauth SHA1\n<ca>\nFAKECERTDATA123456789012345678901234567890\n</ca>\n",
		ip, port,
	)))
	return fmt.Sprintf("%s,%s,1000000,25,50000000,%s,%s,%d,3600000,100,1000000,2weeks,op,msg,%s", host, ip, country, country, sessions, ovpn)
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

func TestSelectL1ProbeTargetsInterleavesCountries(t *testing.T) {
	var entries []CandidateEntry
	// 50 KR nodes with lexicographically small IP strings ("112.10.0.X")
	for i := 1; i <= 50; i++ {
		ip := fmt.Sprintf("112.10.0.%d", i)
		entries = append(entries, CandidateEntry{
			NodeID:  ip,
			IP:      ip,
			Country: "KR",
			IPClass: IPClassResidential,
		})
	}
	// 25 JP nodes with lexicographically high IP strings ("58.87.0.X") that previously got cut off
	for i := 1; i <= 25; i++ {
		ip := fmt.Sprintf("58.87.0.%d", i)
		entries = append(entries, CandidateEntry{
			NodeID:  ip,
			IP:      ip,
			Country: "JP",
			IPClass: IPClassResidential,
		})
	}

	selected := SelectL1ProbeTargets(entries, 40)
	if len(selected) != 40 {
		t.Fatalf("expected 40 targets, got %d", len(selected))
	}
	jpCount := 0
	for _, c := range selected {
		if c.Country == "JP" {
			jpCount++
		}
	}
	if jpCount < 18 {
		t.Fatalf("expected fair country interleaving for JP (>=18/40), got jpCount=%d", jpCount)
	}
}

func TestCatalogCachePersistenceAndNonDestructiveUpstreamOutage(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v2_cache.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	var upstreamDown atomic.Bool

	csvBody := "*vpn_servers\n"
	for i := 1; i <= 8; i++ {
		csvBody += sampleCSVLine(fmt.Sprintf("home-jp-%d", i), fmt.Sprintf("126.34.160.%d", i), "JP", 1300+i) + "\n"
	}
	for i := 1; i <= 6; i++ {
		csvBody += sampleCSVLine(fmt.Sprintf("home-kr-%d", i), fmt.Sprintf("14.46.190.%d", i), "KR", 1400+i) + "\n"
	}

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upstreamDown.Load() {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		_, _ = w.Write([]byte(csvBody))
	}))
	defer csvSrv.Close()

	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var out []ipAPIBatchResponse
		for _, ip := range ips {
			cc := "KR"
			if len(ip) >= 6 && ip[:6] == "126.34" {
				cc = "JP"
			}
			out = append(out, ipAPIBatchResponse{
				Status:      "success",
				Query:       ip,
				CountryCode: cc,
				ISP:         "Residential-ISP",
				Hosting:     false,
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer ipSrv.Close()

	newMgr := func() *Manager {
		return NewManager(ManagerOptions{
			Capacity:    72,
			Collector:   NewCollector([]string{csvSrv.URL}, nil),
			Enricher:    NewEnricher(ipSrv.URL, nil, st),
			Store:       st,
			Limiter:     tunnel.NewConcurrencyLimiter(2, 1, 32),
			MemoryGuard: tunnel.NewMemoryGuard(64),
			NowFunc:     func() time.Time { return now },
			l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
				return node.OVPNPort, 40 * time.Millisecond, true
			},
		})
	}

	mgr1 := newMgr()
	list1, err := mgr1.Refresh(context.Background())
	if err != nil || len(list1) != 14 {
		t.Fatalf("initial Refresh expected 14 candidates, got len=%d err=%v", len(list1), err)
	}

	// Simulate total upstream CSV outage: existing L1-only candidates and OfficialCount MUST survive!
	upstreamDown.Store(true)
	now = now.Add(20 * time.Minute)
	list2, err := mgr1.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh during upstream outage should fallback cleanly, got err=%v", err)
	}
	if len(list2) != 14 {
		t.Fatalf("expected all 14 L1 candidates preserved during upstream outage, got %d", len(list2))
	}

	// Simulate full service restart while upstream is still down: SQLite catalog cache + L1 history MUST hydrate!
	mgr2 := newMgr()
	if err := mgr2.LoadState(context.Background()); err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	stats := mgr2.CountryStats()
	jpOfficial := 0
	for _, cs := range stats {
		if cs.Code == "JP" {
			jpOfficial = cs.OfficialCount
		}
	}
	if jpOfficial != 8 {
		t.Fatalf("expected persisted OfficialCount=8 for JP after restart during outage, got %d (stats=%+v)", jpOfficial, stats)
	}
	list3, err := mgr2.Refresh(context.Background())
	if err != nil || len(list3) != 14 {
		t.Fatalf("post-restart Refresh during outage expected 14 candidates from persisted cache, got len=%d err=%v", len(list3), err)
	}
}

func TestCooldownVisibilityAutoExpiryResetAndLowWater(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	csvBody := "*vpn_servers\n" +
		sampleCSVLine("home-jp-1", "126.34.160.1", "JP", 1301) + "\n" +
		sampleCSVLine("home-jp-2", "126.34.160.2", "JP", 1302) + "\n" +
		sampleCSVLine("home-jp-3", "126.34.160.3", "JP", 1303) + "\n" +
		sampleCSVLine("home-jp-4", "126.34.160.4", "JP", 1304) + "\n"

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(csvBody))
	}))
	defer csvSrv.Close()

	mgr := NewManager(ManagerOptions{
		Capacity:    72,
		Collector:   NewCollector([]string{csvSrv.URL}, nil),
		Enricher:    NewEnricher("http://127.0.0.1:1", &http.Client{Timeout: 50 * time.Millisecond}, nil),
		Limiter:     tunnel.NewConcurrencyLimiter(2, 1, 32),
		MemoryGuard: tunnel.NewMemoryGuard(64),
		NowFunc:     func() time.Time { return now },
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			// Only 2 JP nodes pass L1 initially so JP has 2 available out of 4 official
			if node.IP == "126.34.160.1" || node.IP == "126.34.160.2" {
				return node.OVPNPort, 30 * time.Millisecond, true
			}
			return 0, 0, false
		},
	})

	if _, err := mgr.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Put 126.34.160.1 into 10m cooldown and re-refresh: it MUST remain visible in Candidates() with InCooldown=true!
	mgr.RecordFailure(context.Background(), "126.34.160.1", "transient timeout")
	list, err := mgr.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	foundCooldown := false
	for _, c := range list {
		if c.NodeID == "126.34.160.1" && c.InCooldown {
			foundCooldown = true
		}
	}
	if !foundCooldown {
		t.Fatalf("expected cooled-down node to remain visible in pool with InCooldown=true, got %+v", list)
	}

	// Advance clock by 11 minutes -> cooldown must auto-expire in Candidates() without waiting for Refresh!
	now = now.Add(11 * time.Minute)
	afterExpiry := mgr.Candidates()
	for _, c := range afterExpiry {
		if c.NodeID == "126.34.160.1" && c.InCooldown {
			t.Fatalf("expected cooldown to auto-expire after 11m, still InCooldown: %+v", c)
		}
	}

	// RecordSuccess must reset consecutive FailCount back to 0 and record verified ExitIP when distinct from dial IP.
	mgr.RecordSuccess(context.Background(), "126.34.160.1", "114.163.101.144", 45*time.Millisecond)
	foundExit := false
	for _, c := range mgr.Candidates() {
		if c.NodeID == "126.34.160.1" && c.IP == "126.34.160.1" && c.ExitIP == "114.163.101.144" {
			foundExit = true
		}
	}
	if !foundExit {
		t.Fatalf("expected RecordSuccess to persist distinct ExitIP on candidate entry")
	}
	cd := mgr.RecordFailure(context.Background(), "126.34.160.1", "second separate hiccup")
	if cd.FailCount != 1 || cd.CooldownUntil.Sub(now) != 10*time.Minute {
		t.Fatalf("expected RecordSuccess to reset FailCount to 0 -> next failure=1 (10m), got %+v", cd)
	}

	// Check NeedsReplenishment: total available < 12 triggers full replenishment.
	needFull, _ := mgr.NeedsReplenishment([]string{"JP"})
	if !needFull {
		t.Fatal("expected needFull=true when total available candidates < 12")
	}
}

func TestRefreshCountryProtectsScarceCountryWhenPoolIsFull(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

	// Build a full pool of 72 residential JP nodes plus 1 scarce US datacenter node.
	var sb strings.Builder
	sb.WriteString("*vpn_servers\n")
	for i := 1; i <= 72; i++ {
		sb.WriteString(sampleCSVLine(fmt.Sprintf("home-jp-%d", i), fmt.Sprintf("126.34.160.%d", i), "JP", 1300+i))
		sb.WriteString("\n")
	}
	sb.WriteString(sampleCSVLine("dc-us-1", "198.51.100.88", "US", 1443))
	sb.WriteString("\n")

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sb.String()))
	}))
	defer csvSrv.Close()

	mgr := NewManager(ManagerOptions{
		Capacity:    72,
		Collector:   NewCollector([]string{csvSrv.URL}, nil),
		Enricher:    NewEnricher("http://127.0.0.1:1", &http.Client{Timeout: 50 * time.Millisecond}, nil),
		Limiter:     tunnel.NewConcurrencyLimiter(2, 1, 32),
		MemoryGuard: tunnel.NewMemoryGuard(64),
		NowFunc:     func() time.Time { return now },
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			return node.OVPNPort, 30 * time.Millisecond, true
		},
	})

	// Seed full 72 JP residential nodes in pool first.
	seed := make([]CandidateEntry, 0, 72)
	for i := 1; i <= 72; i++ {
		seed = append(seed, CandidateEntry{
			NodeID:       fmt.Sprintf("126.34.160.%d", i),
			HostName:     fmt.Sprintf("home-jp-%d", i),
			IP:           fmt.Sprintf("126.34.160.%d", i),
			Country:      "JP",
			IPClass:      IPClassResidential,
			SEPort:       1300 + i,
			L2Verified:   true,
			QualityScore: 95,
			LastSeenAt:   now,
		})
	}
	mgr.mu.Lock()
	mgr.candidates = seed
	mgr.mu.Unlock()

	// Targeted refresh for US must NOT evict the newly probed US datacenter node even though 72 JP homes exist.
	list, added, err := mgr.RefreshCountry(context.Background(), "US")
	if err != nil {
		t.Fatalf("RefreshCountry(US) failed: %v", err)
	}
	if added != 1 {
		t.Fatalf("expected added=1 surviving US node, got %d", added)
	}
	foundUS := false
	for _, c := range list {
		if c.Country == "US" && c.IP == "198.51.100.88" {
			foundUS = true
			break
		}
	}
	if !foundUS {
		t.Fatalf("newly supplemented US node was evicted from candidate pool!")
	}

	// Subsequent regular TrimAndRankCandidates must also keep at least 1 US node via country diversity floor.
	afterRegular := TrimAndRankCandidates(list, 72)
	foundAfter := false
	for _, c := range afterRegular {
		if c.Country == "US" {
			foundAfter = true
			break
		}
	}
	if !foundAfter {
		t.Fatalf("scarce US country node lost during regular TrimAndRankCandidates")
	}
}

func TestTrimAndRankFiltersLowScoreButPreservesScarceCountryFloor(t *testing.T) {
	var entries []CandidateEntry
	// JP has 5 high-score residential nodes (80+), 1 high-score DC (45+),
	// 3 low-score high-latency DC nodes (30-37), and 4 public-shared relays (20).
	for i := 1; i <= 5; i++ {
		entries = append(entries, CandidateEntry{
			NodeID:  fmt.Sprintf("jp-home-%d", i),
			IP:      fmt.Sprintf("126.10.0.%d", i),
			Country: "JP",
			IPClass: IPClassResidential,
			SEPort:  1443,
			L1RTTMs: 60,
		})
	}
	entries = append(entries, CandidateEntry{
		NodeID:  "jp-dc-fast",
		IP:      "45.10.0.1",
		Country: "JP",
		IPClass: IPClassDatacenter,
		SEPort:  1443,
		L1RTTMs: 120, // 40 - 5 + 10 + 5 = 50 (>=45)
	})
	for i := 1; i <= 3; i++ {
		entries = append(entries, CandidateEntry{
			NodeID:  fmt.Sprintf("jp-dc-slow-%d", i),
			IP:      fmt.Sprintf("45.20.0.%d", i),
			Country: "JP",
			IPClass: IPClassDatacenter,
			SEPort:  1443,
			L1RTTMs: 800, // 40 - 5 + 10 - 8 = 37 (<45)
		})
	}
	for i := 1; i <= 4; i++ {
		entries = append(entries, CandidateEntry{
			NodeID:   fmt.Sprintf("jp-pub-%d", i),
			HostName: fmt.Sprintf("public-vpn-%d", i),
			IP:       fmt.Sprintf("219.100.37.%d", i),
			Country:  "JP",
			IPClass:  IPClassPublicShared,
			SEPort:   443,
			L1RTTMs:  300, // 40 - 30 + 10 = 20 (<45)
		})
	}

	// GB is a scarce country with 2 low-score DC nodes (35, 37) and 1 public-shared relay (20).
	// Floor keeps the 2 DC nodes and does NOT pull in the public-shared relay since GB has non-public nodes.
	entries = append(entries,
		CandidateEntry{NodeID: "gb-dc-1", IP: "109.122.3.1", Country: "GB", IPClass: IPClassDatacenter, SEPort: 1443, L1RTTMs: 750},
		CandidateEntry{NodeID: "gb-dc-2", IP: "109.122.3.2", Country: "GB", IPClass: IPClassDatacenter, OVPNPort: 1194, L1RTTMs: 400},
		CandidateEntry{NodeID: "gb-pub-1", HostName: "public-vpn-gb", IP: "109.122.3.9", Country: "GB", IPClass: IPClassPublicShared, SEPort: 443, L1RTTMs: 250},
	)

	// RO is an ultra-scarce country with 4 low-score DC nodes: floor caps it at 3.
	for i := 1; i <= 4; i++ {
		entries = append(entries, CandidateEntry{
			NodeID:  fmt.Sprintf("ro-dc-%d", i),
			IP:      fmt.Sprintf("89.10.0.%d", i),
			Country: "RO",
			IPClass: IPClassDatacenter,
			SEPort:  1443,
			L1RTTMs: 900, // 37 (<45)
		})
	}

	// AR has ONLY public-shared relays (4 of them, score 20): floor allows up to 3 as last-resort fallback!
	for i := 1; i <= 4; i++ {
		entries = append(entries, CandidateEntry{
			NodeID:   fmt.Sprintf("ar-pub-%d", i),
			HostName: fmt.Sprintf("public-vpn-ar-%d", i),
			IP:       fmt.Sprintf("190.10.0.%d", i),
			Country:  "AR",
			IPClass:  IPClassPublicShared,
			SEPort:   443,
			L1RTTMs:  300,
		})
	}

	// Verify SelectL1ProbeTargets skips JP public-shared relays but probes up to 3 AR public-shared relays.
	probeTargets := SelectL1ProbeTargets(entries, 100)
	arProbeCnt := 0
	for _, pt := range probeTargets {
		if pt.Country == "JP" && pt.IPClass == IPClassPublicShared {
			t.Fatalf("SelectL1ProbeTargets should not probe JP public-shared relay %s", pt.NodeID)
		}
		if pt.Country == "AR" && pt.IPClass == IPClassPublicShared {
			arProbeCnt++
		}
	}
	if arProbeCnt != 3 {
		t.Fatalf("expected 3 AR fallback public-shared relays in L1 targets, got %d", arProbeCnt)
	}

	// Pool capacity 100 has ample empty slots, yet low-score clutter MUST NOT backfill!
	got := TrimAndRankCandidates(entries, 100)
	counts := make(map[string]int)
	ids := make(map[string]bool)
	for _, c := range got {
		counts[c.Country]++
		ids[c.NodeID] = true
		if c.Country == "JP" && (c.IPClass == IPClassPublicShared || c.QualityScore < MinRegularCandidateScore) {
			t.Fatalf("JP low-score/public node leaked into pool: %+v", c)
		}
		if c.NodeID == "gb-pub-1" {
			t.Fatalf("GB public-shared relay should not be admitted when GB has non-public nodes")
		}
	}
	if counts["JP"] != 6 || !ids["jp-dc-fast"] {
		t.Fatalf("expected 6 JP nodes (5 homes + 1 fast DC >=45), got %d", counts["JP"])
	}
	if counts["GB"] != 2 {
		t.Fatalf("expected 2 GB floor DC nodes, got %d", counts["GB"])
	}
	if counts["RO"] != 3 {
		t.Fatalf("expected 3 RO floor DC nodes (capped at 3), got %d", counts["RO"])
	}
	if counts["AR"] != 3 {
		t.Fatalf("expected 3 AR fallback public-shared nodes, got %d", counts["AR"])
	}
}

func TestLastTwoOKRequiresTrueConsecutiveSuccesses(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(ManagerOptions{
		NowFunc: func() time.Time { return now },
	})
	entry := CandidateEntry{
		NodeID:  "126.88.1.1",
		IP:      "126.88.1.1",
		Country: "JP",
		IPClass: IPClassResidential,
		SEPort:  1443,
	}

	// 1st OK -> ConsecOK=1, LastTwoOK must be false
	mgr.recordProbeOutcome(context.Background(), entry, true, 50*time.Millisecond, "", now, false)
	if h := mgr.history[entry.NodeID]; h.ConsecOK != 1 || h.LastTwoOK {
		t.Fatalf("after 1st OK expected ConsecOK=1 LastTwoOK=false, got %+v", h)
	}

	// 2nd consecutive OK -> ConsecOK=2, LastTwoOK must be true
	mgr.recordProbeOutcome(context.Background(), entry, true, 50*time.Millisecond, "", now.Add(time.Minute), false)
	if h := mgr.history[entry.NodeID]; h.ConsecOK != 2 || !h.LastTwoOK {
		t.Fatalf("after 2nd OK expected ConsecOK=2 LastTwoOK=true, got %+v", h)
	}

	// Failure resets ConsecOK=0 and LastTwoOK=false
	mgr.RecordFailure(context.Background(), entry.NodeID, "timeout")
	if h := mgr.history[entry.NodeID]; h.ConsecOK != 0 || h.LastTwoOK {
		t.Fatalf("after failure expected ConsecOK=0 LastTwoOK=false, got %+v", h)
	}

	// Single OK after failure MUST NOT mark LastTwoOK=true (regression test for old RecentChecks>=2 bug)
	mgr.recordProbeOutcome(context.Background(), entry, true, 55*time.Millisecond, "", now.Add(2*time.Minute), false)
	if h := mgr.history[entry.NodeID]; h.ConsecOK != 1 || h.LastTwoOK {
		t.Fatalf("after single OK post-failure expected ConsecOK=1 LastTwoOK=false, got %+v", h)
	}

	// Second consecutive OK after failure restores LastTwoOK=true
	mgr.recordProbeOutcome(context.Background(), entry, true, 45*time.Millisecond, "", now.Add(3*time.Minute), false)
	if h := mgr.history[entry.NodeID]; h.ConsecOK != 2 || !h.LastTwoOK {
		t.Fatalf("after 2nd consecutive OK post-failure expected ConsecOK=2 LastTwoOK=true, got %+v", h)
	}

	// Custom CooldownBaseMin (15m) drives first tier cooldown duration instead of hardcoded 10m
	mgr.SetCooldownBaseMin(15)
	cd := mgr.RecordFailure(context.Background(), "126.88.1.99", "custom_base")
	if got := cd.CooldownUntil.Sub(now); got != 15*time.Minute {
		t.Fatalf("expected 15m first-tier cooldown for baseMin=15, got %v", got)
	}
}

func TestRegionCityEnrichmentAndZombieOfflineCooldownEviction(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v2_geo_zombie.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var includeUS atomic.Bool
	includeUS.Store(true)

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "*vpn_servers\n" + sampleCSVLine("home-jp-1", "126.34.160.86", "JP", 1376) + "\n"
		if includeUS.Load() {
			body += sampleCSVLine("udp-us-dead", "50.7.87.164", "US", 47024) + "\n"
		}
		_, _ = w.Write([]byte(body))
	}))
	defer csvSrv.Close()

	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var out []ipAPIBatchResponse
		for _, ip := range ips {
			if ip == "126.34.160.86" {
				out = append(out, ipAPIBatchResponse{
					Status:      "success",
					Query:       ip,
					CountryCode: "JP",
					RegionName:  "爱知县",
					City:        "名古屋市",
					ISP:         "SoftBank BB",
					Hosting:     false,
				})
			} else {
				out = append(out, ipAPIBatchResponse{
					Status:      "success",
					Query:       ip,
					CountryCode: "US",
					RegionName:  "加利福尼亚州",
					City:        "洛杉矶",
					ISP:         "FDCservers.net",
					Hosting:     true,
				})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer ipSrv.Close()

	mgr := NewManager(ManagerOptions{
		Capacity:    32,
		Collector:   NewCollector([]string{csvSrv.URL}, nil),
		Enricher:    NewEnricher(ipSrv.URL, nil, st),
		Store:       st,
		Limiter:     tunnel.NewConcurrencyLimiter(2, 1, 32),
		MemoryGuard: tunnel.NewMemoryGuard(64),
		NowFunc:     func() time.Time { return now },
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			if node.IP == "126.34.160.86" {
				return 1376, 35 * time.Millisecond, true
			}
			// Simulate pure-UDP / TCP-unreachable US node failing L1 TCP probe.
			return 0, 0, false
		},
	})

	// Seed the US node as already in cooldown (SEPort=0) from prior dial attempts.
	mgr.mu.Lock()
	mgr.candidates = []CandidateEntry{
		{
			NodeID:     "50.7.87.164",
			HostName:   "udp-us-dead",
			IP:         "50.7.87.164",
			Country:    "US",
			OVPNProto:  "udp",
			OVPNPort:   47024,
			SEPort:     0,
			LastSeenAt: now.Add(-10 * time.Minute),
		},
	}
	mgr.mu.Unlock()
	mgr.RecordFailure(context.Background(), "50.7.87.164", "timeout")

	// First Refresh: US is still in live CSV, JP gets Chinese Region/City enriched & persisted.
	list1, err := mgr.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh 1 failed: %v", err)
	}
	foundJP := false
	for _, c := range list1 {
		if c.NodeID == "126.34.160.86" {
			foundJP = true
			if c.Region != "爱知县" || c.City != "名古屋市" {
				t.Fatalf("expected JP region/city 爱知县/名古屋市, got %q/%q", c.Region, c.City)
			}
			tn := c.ToTunnelCandidate()
			if tn.Region != "爱知县" || tn.City != "名古屋市" {
				t.Fatalf("ToTunnelCandidate dropped region/city: %+v", tn)
			}
		}
	}
	if !foundJP {
		t.Fatalf("expected JP node in candidate pool, got %+v", list1)
	}

	// Second Refresh: US node disappeared from live CSV -> zombie offline cooldown node must be evicted!
	includeUS.Store(false)
	now = now.Add(5 * time.Minute)
	list2, err := mgr.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh 2 failed: %v", err)
	}
	for _, c := range list2 {
		if c.NodeID == "50.7.87.164" {
			t.Fatalf("expected offline cooled-down pure-UDP zombie node to be evicted, still present: %+v", c)
		}
	}

	// Restart recovery: LoadState must restore JP region/city from SQLite history.
	mgr2 := NewManager(ManagerOptions{
		Capacity:  32,
		Collector: NewCollector([]string{csvSrv.URL}, nil),
		Enricher:  NewEnricher(ipSrv.URL, nil, st),
		Store:     st,
		NowFunc:   func() time.Time { return now },
	})
	if err := mgr2.LoadState(context.Background()); err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	cand, ok := mgr2.GetCandidateByID("126.34.160.86")
	if !ok || cand.Region != "爱知县" || cand.City != "名古屋市" {
		t.Fatalf("expected LoadState/GetCandidateByID to preserve region/city, got ok=%v cand=%+v", ok, cand)
	}
}

func TestSessionCrowdScoringAndPseudoResidentialExitDowngrade(t *testing.T) {
	// 1. Commercial VPN provider with hosting=false in ip-api must still be classified as datacenter.
	packetHub := store.V2IPEnrichRecord{
		IP:          "186.247.39.72",
		CountryCode: "JP",
		ISP:         "PacketHub S.A.",
		Hosting:     false,
		Proxy:       false,
	}
	if cls := ClassifyIP("laud", &packetHub); cls != IPClassDatacenter {
		t.Fatalf("expected PacketHub S.A. to classify as datacenter, got %s", cls)
	}

	// 2. Session crowd scoring: quiet hub (<=35) scores significantly higher than crowded hub (>=120).
	quiet := CandidateEntry{IPClass: IPClassResidential, SEPort: 1443, OfficialSessions: 20}
	crowded := CandidateEntry{IPClass: IPClassResidential, SEPort: 1443, OfficialSessions: 175}
	qScore := ComputeQualityScore(quiet)
	cScore := ComputeQualityScore(crowded)
	if qScore-cScore < 20 {
		t.Fatalf("expected quiet hub score (%d) to beat crowded hub score (%d) by >=20", qScore, cScore)
	}

	// 3. Multi-hop node with residential entry IP but commercial VPN exit IP must be downgraded,
	// while genuine same-country CGNAT residential entry->exit stays residential.
	now := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("*vpn_servers\n" +
			sampleCSVLine("laud", "115.179.206.241", "JP", 443) + "\n" +
			sampleCSVLine("home-cgnat", "126.34.160.86", "JP", 1376) + "\n"))
	}))
	defer csvSrv.Close()

	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ips []string
		_ = json.NewDecoder(r.Body).Decode(&ips)
		var out []ipAPIBatchResponse
		for _, ip := range ips {
			switch ip {
			case "186.247.39.72":
				out = append(out, ipAPIBatchResponse{Status: "success", Query: ip, CountryCode: "JP", RegionName: "东京都", City: "东京", ISP: "PacketHub S.A.", Hosting: false})
			case "114.163.101.144":
				out = append(out, ipAPIBatchResponse{Status: "success", Query: ip, CountryCode: "JP", RegionName: "大阪府", City: "大阪市", ISP: "SoftBank BB", Hosting: false})
			default:
				out = append(out, ipAPIBatchResponse{Status: "success", Query: ip, CountryCode: "JP", RegionName: "东京都", City: "Minato", ISP: "ARTERIA Networks", Hosting: false})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer ipSrv.Close()

	mgr := NewManager(ManagerOptions{
		Capacity:    32,
		Collector:   NewCollector([]string{csvSrv.URL}, nil),
		Enricher:    NewEnricher(ipSrv.URL, nil, nil),
		NowFunc:     func() time.Time { return now },
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			return node.OVPNPort, 40 * time.Millisecond, true
		},
	})
	mgr.mu.Lock()
	mgr.candidates = []CandidateEntry{
		{NodeID: "115.179.206.241", HostName: "laud", IP: "115.179.206.241", ExitIP: "186.247.39.72", Country: "JP", IPClass: IPClassResidential, LastSeenAt: now},
		{NodeID: "126.34.160.86", HostName: "home-cgnat", IP: "126.34.160.86", ExitIP: "114.163.101.144", Country: "JP", IPClass: IPClassResidential, LastSeenAt: now},
	}
	mgr.mu.Unlock()

	list, err := mgr.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	byID := make(map[string]CandidateEntry, len(list))
	for _, c := range list {
		byID[c.NodeID] = c
	}
	if byID["115.179.206.241"].IPClass != IPClassDatacenter {
		t.Fatalf("expected pseudo-residential PacketHub exit node downgraded to datacenter, got %+v", byID["115.179.206.241"])
	}
	if byID["126.34.160.86"].IPClass != IPClassResidential {
		t.Fatalf("expected genuine CGNAT residential node to stay residential, got %+v", byID["126.34.160.86"])
	}
}

func TestRefreshSessionsOnlyUpdatesActiveCountsWithoutProbing(t *testing.T) {
	var curSessions atomic.Int32
	curSessions.Store(22)

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ovpn := base64.StdEncoding.EncodeToString([]byte("client\ndev tun\nproto tcp\nremote 126.34.160.86 1376\ncipher AES-128-CBC\nauth SHA1\n<ca>\nFAKECERTDATA123456789012345678901234567890\n</ca>\n"))
		line := fmt.Sprintf("home-jp,126.34.160.86,1000000,25,50000000,Japan,JP,%d,3600000,100,1000000,2weeks,op,msg,%s", curSessions.Load(), ovpn)
		_, _ = w.Write([]byte("*vpn_servers\n" + line + "\n"))
	}))
	defer csvSrv.Close()

	var l1Calls atomic.Int32
	mgr := NewManager(ManagerOptions{
		Capacity:  32,
		Collector: NewCollector([]string{csvSrv.URL}, nil),
		Enricher:  NewEnricher("http://127.0.0.1:1", &http.Client{Timeout: 50 * time.Millisecond}, nil),
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			l1Calls.Add(1)
			return 1376, 30 * time.Millisecond, true
		},
	})
	if _, err := mgr.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := mgr.OfficialSessionsByID("126.34.160.86"); got != 22 {
		t.Fatalf("expected initial sessions=22, got %d", got)
	}
	beforeProbes := l1Calls.Load()

	// Upstream session count changes to 145 -> RefreshSessionsOnly updates count & score with ZERO L1 probes.
	curSessions.Store(145)
	updated, err := mgr.RefreshSessionsOnly(context.Background())
	if err != nil || updated != 1 {
		t.Fatalf("RefreshSessionsOnly expected updated=1 err=nil, got updated=%d err=%v", updated, err)
	}
	if l1Calls.Load() != beforeProbes {
		t.Fatalf("RefreshSessionsOnly must not run L1 probes, calls went from %d to %d", beforeProbes, l1Calls.Load())
	}
	if got := mgr.OfficialSessionsByID("126.34.160.86"); got != 145 {
		t.Fatalf("expected refreshed sessions=145, got %d", got)
	}

	// Repeated broadcast-noise evictions stay capped at a single gentle base-tier cooldown (FailCount=1).
	mgr.SetCooldownBaseMin(15)
	cd1 := mgr.RecordFailure(context.Background(), "126.34.160.86", "high background broadcast noise (40.0 kB/s)")
	cd2 := mgr.RecordFailure(context.Background(), "126.34.160.86", "high_broadcast_noise: 42.0 kB/s")
	if cd1.FailCount != 1 || cd2.FailCount != 1 {
		t.Fatalf("expected noise cooldown FailCount capped at 1, got %d / %d", cd1.FailCount, cd2.FailCount)
	}
}

func TestCollectorConcurrentMultiVantageMergeAndTunnelBonus(t *testing.T) {
	// Source 1 (primary direct): returns JP-1 (sessions=15) and JP-2
	// When requested via tunnel dialer (differentiated by custom header/dialer), returns JP-1 (sessions=99) + US-1!
	var directHits, tunnelHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "" && tunnelHits.Load() > 0 && directHits.Load() > 0 {
			// Still handled cleanly below; differentiate via separate tunnel server address using dialer redirect.
		}
		directHits.Add(1)
		_, _ = w.Write([]byte("*vpn_servers\n" +
			sampleCSVLineWithSessions("home-jp-1", "126.34.160.1", "JP", 1301, 15) + "\n" +
			sampleCSVLineWithSessions("home-jp-2", "126.34.160.2", "JP", 1302, 20) + "\n"))
	}))
	defer primarySrv.Close()

	tunnelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnelHits.Add(1)
		_, _ = w.Write([]byte("*vpn_servers\n" +
			sampleCSVLineWithSessions("home-jp-1", "126.34.160.1", "JP", 1301, 99) + "\n" +
			sampleCSVLineWithSessions("home-us-1", "70.189.147.10", "US", 443, 12) + "\n"))
	}))
	defer tunnelSrv.Close()

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("*vpn_servers\n" +
			sampleCSVLineWithSessions("home-jp-2", "126.34.160.2", "JP", 1302, 88) + "\n" +
			sampleCSVLineWithSessions("home-vn-1", "113.161.10.20", "VN", 443, 8) + "\n"))
	}))
	defer mirrorSrv.Close()

	col := NewCollector([]string{primarySrv.URL, mirrorSrv.URL}, nil)
	col.FallbackDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", strings.TrimPrefix(tunnelSrv.URL, "http://"))
	}

	rows, src, err := col.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch multi-vantage failed: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("expected 4 deduplicated rows across direct+tunnel+mirror, got %d (%+v)", len(rows), rows)
	}
	if !strings.Contains(src, " + ") || !strings.Contains(src, "tunnel:") {
		t.Fatalf("expected merged source label with tunnel vantage, got %q", src)
	}
	byIP := make(map[string]RawVPNGateRow, len(rows))
	for _, r := range rows {
		byIP[r.IP] = r
	}
	// Primary direct metadata must win over tunnel/mirror on overlapping IPs.
	if byIP["126.34.160.1"].Sessions != 15 || byIP["126.34.160.2"].Sessions != 20 {
		t.Fatalf("expected primary direct sessions (15, 20) to win deduplication, got %d / %d",
			byIP["126.34.160.1"].Sessions, byIP["126.34.160.2"].Sessions)
	}
	if _, ok := byIP["70.189.147.10"]; !ok {
		t.Fatalf("expected US node from bonus tunnel vantage")
	}
	if _, ok := byIP["113.161.10.20"]; !ok {
		t.Fatalf("expected VN node from concurrent mirror vantage")
	}

	// FetchPrimary must stop on the first working source without triggering mirror/tunnel.
	beforeTunnel := tunnelHits.Load()
	pRows, pSrc, err := col.FetchPrimary(context.Background())
	if err != nil || len(pRows) != 2 || pSrc != primarySrv.URL {
		t.Fatalf("FetchPrimary expected 2 rows from primary only, got len=%d src=%q err=%v", len(pRows), pSrc, err)
	}
	if tunnelHits.Load() != beforeTunnel {
		t.Fatalf("FetchPrimary must not dial tunnel when primary succeeds")
	}
}

func TestComputeQualityScoreThreeLayerBandwidthAndLifetime(t *testing.T) {
	base := CandidateEntry{
		NodeID:  "n-base",
		IPClass: IPClassDatacenter, // baseline 35 so we stay well below 100 clamp
	}

	// Layer 1: Official speed bonus vs slow penalty & crowded per-session penalty.
	fastQuiet := base
	fastQuiet.OfficialSpeedBps = 100_000_000 // 100 Mbps (+8)
	fastQuiet.OfficialSessions = 20          // <=35 (+5), 5 Mbps/user
	slowNode := base
	slowNode.OfficialSpeedBps = 3_000_000 // 3 Mbps (-10)
	slowNode.OfficialSessions = 20        // <=35 (+5), 0.15 Mbps/user (-6)
	if ComputeQualityScore(fastQuiet)-ComputeQualityScore(slowNode) < 20 {
		t.Fatalf("expected fast quiet node (%d) to significantly outscore slow node (%d)",
			ComputeQualityScore(fastQuiet), ComputeQualityScore(slowNode))
	}

	// Crowded per-session penalty: 50 Mbps / 110 sessions (< 0.5 Mbps/user) gets penalized vs 50 Mbps / 40 sessions.
	crowded := base
	crowded.OfficialSpeedBps = 50_000_000
	crowded.OfficialSessions = 110
	normal := base
	normal.OfficialSpeedBps = 50_000_000
	normal.OfficialSessions = 40
	if ComputeQualityScore(normal) <= ComputeQualityScore(crowded) {
		t.Fatalf("expected less crowded node (%d) to beat crowded per-user node (%d)",
			ComputeQualityScore(normal), ComputeQualityScore(crowded))
	}

	// Layer 3: Fresh measured download speed overrides official speed.
	now := time.Now().UTC()
	measuredFast := slowNode
	measuredFast.MeasuredDownloadMbps = 55.0
	measuredFast.MeasuredSpeedAt = &now
	if ComputeQualityScore(measuredFast) <= ComputeQualityScore(slowNode)+20 {
		t.Fatalf("expected fresh measured 55 Mbps (%d) to override slow official speed (%d)",
			ComputeQualityScore(measuredFast), ComputeQualityScore(slowNode))
	}

	// Layer 1 uptime sweet spot (1h..7d gets +5, <15m gets -5, >7d gets 0 so DC relays don't dominate).
	freshUnstable := base
	freshUnstable.OfficialUptimeMs = 5 * 60 * 1000 // 5m (-5)
	sweetSpot := base
	sweetSpot.OfficialUptimeMs = 4 * 3600 * 1000 // 4h (+5)
	alwaysOnDC := base
	alwaysOnDC.OfficialUptimeMs = 30 * 24 * 3600 * 1000 // 30d (0)
	if ComputeQualityScore(sweetSpot) <= ComputeQualityScore(alwaysOnDC) ||
		ComputeQualityScore(alwaysOnDC) <= ComputeQualityScore(freshUnstable) {
		t.Fatalf("unexpected uptime ordering: sweet=%d alwaysOn=%d fresh=%d",
			ComputeQualityScore(sweetSpot), ComputeQualityScore(alwaysOnDC), ComputeQualityScore(freshUnstable))
	}

	// Layer 2: Locally observed EMA average lifetime overrides official uptime.
	localLong := freshUnstable
	localLong.LifeSamples = 3
	localLong.AvgLifeSeconds = 4200 // 70m (+8 instead of -5)
	localShort := sweetSpot
	localShort.LifeSamples = 2
	localShort.AvgLifeSeconds = 120 // 2m (-10 instead of +5)
	if ComputeQualityScore(localLong)-ComputeQualityScore(localShort) < 15 {
		t.Fatalf("expected locally long-lived node (%d) to decisively beat flaky node (%d)",
			ComputeQualityScore(localLong), ComputeQualityScore(localShort))
	}
}

func TestRefreshSessionsOnlySyncsSpeedUptimeAndLifetimeCache(t *testing.T) {
	var curSpeed atomic.Int64
	var curUptime atomic.Int64
	var curTraffic atomic.Int64
	curSpeed.Store(10_000_000)      // 10 Mbps
	curUptime.Store(5 * 60 * 1000)  // 5m
	curTraffic.Store(123456789)

	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ovpn := base64.StdEncoding.EncodeToString([]byte("client\ndev tun\nproto tcp\nremote 126.34.160.86 1376\ncipher AES-128-CBC\nauth SHA1\n<ca>\nFAKECERTDATA123456789012345678901234567890\n</ca>\n"))
		line := fmt.Sprintf("home-jp,126.34.160.86,1000000,25,%d,Japan,JP,20,%d,500,%d,2weeks,op,msg,%s",
			curSpeed.Load(), curUptime.Load(), curTraffic.Load(), ovpn)
		_, _ = w.Write([]byte("*vpn_servers\n" + line + "\n"))
	}))
	defer csvSrv.Close()

	mgr := NewManager(ManagerOptions{
		Capacity:  32,
		Collector: NewCollector([]string{csvSrv.URL}, nil),
		Enricher:  NewEnricher("http://127.0.0.1:1", &http.Client{Timeout: 50 * time.Millisecond}, nil),
		l1ProbeFn: func(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
			return 1376, 30 * time.Millisecond, true
		},
	})
	if _, err := mgr.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	c0 := mgr.Candidates()[0]
	if c0.OfficialSpeedBps != 10_000_000 || c0.OfficialUptimeMs != 5*60*1000 || c0.OfficialTotalTraffic != 123456789 {
		t.Fatalf("unexpected initial official metrics: %+v", c0)
	}
	score0 := c0.QualityScore

	// 5-minute lightweight refresh picks up faster speed (120 Mbps) & sweet-spot uptime (3h) with zero probes.
	curSpeed.Store(120_000_000)
	curUptime.Store(3 * 3600 * 1000)
	curTraffic.Store(987654321)
	if updated, err := mgr.RefreshSessionsOnly(context.Background()); err != nil || updated != 1 {
		t.Fatalf("RefreshSessionsOnly failed: updated=%d err=%v", updated, err)
	}
	c1 := mgr.Candidates()[0]
	if c1.OfficialSpeedBps != 120_000_000 || c1.OfficialUptimeMs != 3*3600*1000 || c1.OfficialTotalTraffic != 987654321 {
		t.Fatalf("expected refreshed speed/uptime/traffic, got %+v", c1)
	}
	if c1.QualityScore <= score0 {
		t.Fatalf("expected score to rise after speed/uptime improvement: before=%d after=%d", score0, c1.QualityScore)
	}

	// Local EMA lifetime + on-demand measured speed updates take effect immediately.
	mgr.RecordNodeLifetime(context.Background(), "126.34.160.86", 4000)
	mgr.RecordNodeLifetime(context.Background(), "126.34.160.86", 2000) // EMA = 4000*0.65 + 2000*0.35 = 3300
	mgr.RecordNodeMeasuredSpeed(context.Background(), "126.34.160.86", 48.5, time.Now().UTC())
	c2 := mgr.Candidates()[0]
	if c2.LifeSamples != 2 || c2.AvgLifeSeconds < 3290 || c2.AvgLifeSeconds > 3310 {
		t.Fatalf("expected EMA lifetime ~3300s (2 samples), got samples=%d avg=%d", c2.LifeSamples, c2.AvgLifeSeconds)
	}
	if c2.MeasuredDownloadMbps != 48.5 || c2.MeasuredSpeedAt == nil {
		t.Fatalf("expected cached measured speed 48.5 Mbps, got %+v", c2)
	}
}
