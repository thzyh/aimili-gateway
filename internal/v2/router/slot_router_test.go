package router

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

type fakeSession struct {
	info        tunnel.TunnelInfo
	closed      atomic.Bool
	probeErr    atomic.Pointer[error]
	dialLatency time.Duration
}

func (s *fakeSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if s.closed.Load() {
		return nil, errors.New("session closed")
	}
	if s.dialLatency > 0 {
		time.Sleep(s.dialLatency)
	}
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, nil
}

func (s *fakeSession) ListenPacket(network, address string) (net.PacketConn, error) {
	return nil, errors.New("not implemented")
}

func (s *fakeSession) Info() tunnel.TunnelInfo { return s.info }
func (s *fakeSession) Close() error {
	s.closed.Store(true)
	return nil
}

type fakeProvider struct {
	mu       sync.Mutex
	failIP   map[string]error
	sessions map[string][]*fakeSession
	dialCnt  atomic.Int64
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{
		failIP:   make(map[string]error),
		sessions: make(map[string][]*fakeSession),
	}
}

func (p *fakeProvider) Dial(ctx context.Context, node tunnel.CandidateNode) (tunnel.Session, error) {
	p.dialCnt.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err, ok := p.failIP[node.IP]; ok && err != nil {
		return nil, err
	}
	s := &fakeSession{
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
	p.sessions[node.ID] = append(p.sessions[node.ID], s)
	return s, nil
}

func (p *fakeProvider) VerifyExit(ctx context.Context, session tunnel.Session) (tunnel.ProbeResult, error) {
	fs, ok := session.(*fakeSession)
	if ok {
		if ep := fs.probeErr.Load(); ep != nil && *ep != nil {
			return tunnel.ProbeResult{}, *ep
		}
		if fs.closed.Load() {
			return tunnel.ProbeResult{}, errors.New("connect tcp 1.1.1.1:80: no route to host")
		}
	}
	info := session.Info()
	return tunnel.ProbeResult{
		ExitIP:    info.IP,
		TTFB:      45 * time.Millisecond,
		CheckedAt: time.Now().UTC(),
	}, nil
}

func (p *fakeProvider) Speedtest(ctx context.Context, session tunnel.Session, bytes int) (tunnel.SpeedtestResult, error) {
	return tunnel.SpeedtestResult{DownloadMbps: 12.5}, nil
}

type fakeSupplier struct {
	mu    sync.Mutex
	nodes []tunnel.CandidateNode
}

func (s *fakeSupplier) PickCandidate(ctx context.Context, preferredCountry string, excludeIDs map[string]bool) (tunnel.CandidateNode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if excludeIDs[n.ID] {
			continue
		}
		if preferredCountry == "" || n.Country == preferredCountry {
			return n, nil
		}
	}
	for _, n := range s.nodes {
		if !excludeIDs[n.ID] {
			return n, nil
		}
	}
	return tunnel.CandidateNode{}, errors.New("no candidates left")
}

func TestSlotRouterMakeBeforeBreakAndBoundedDrain(t *testing.T) {
	prov := newFakeProvider()
	r := NewSlotRouter(prov, Options{
		DefaultSlotCount: 4,
		DrainTimeout:     200 * time.Millisecond,
	})
	defer r.Close()

	// Fail-closed when slot has no tunnel.
	if _, err := r.RouteDialContext(context.Background(), "slot-1", "tcp", "1.1.1.1:80"); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatalf("expected ErrSlotUnavailable, got %v", err)
	}

	// Bring up slot-1 with node-a.
	nA := tunnel.CandidateNode{ID: "node-a", IP: "10.0.0.1", Country: "JP"}
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", nA); err != nil {
		t.Fatalf("ReplaceSlot node-a failed: %v", err)
	}
	sessA := prov.sessions["node-a"][0]

	// Hold an active in-flight connection on node-a.
	connA, err := r.RouteDialContext(context.Background(), "slot-1", "tcp", "1.1.1.1:80")
	if err != nil {
		t.Fatalf("RouteDialContext failed: %v", err)
	}

	// Replacement failure MUST keep node-a healthy and unclosed.
	prov.failIP["10.0.0.2"] = errors.New("dial timeout")
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", tunnel.CandidateNode{ID: "node-bad", IP: "10.0.0.2"}); err == nil {
		t.Fatal("expected failed replacement")
	}
	if sessA.closed.Load() {
		t.Fatal("node-a must NOT be closed when replacement failed")
	}

	// Successful replacement atomically switches to node-b while node-a drains gracefully.
	nB := tunnel.CandidateNode{ID: "node-b", IP: "10.0.0.3", Country: "KR"}
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", nB); err != nil {
		t.Fatalf("ReplaceSlot node-b failed: %v", err)
	}
	if sessA.closed.Load() {
		t.Fatal("node-a should remain open while connA is still in-flight")
	}
	// Closing connA finishes drain immediately and closes sessA.
	_ = connA.Close()
	deadline := time.Now().Add(500 * time.Millisecond)
	for !sessA.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !sessA.closed.Load() {
		t.Fatal("expected node-a session to close after draining")
	}
}

func TestSlotRouterProactive45mRefreshAndFailover(t *testing.T) {
	prov := newFakeProvider()
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	sup := &fakeSupplier{
		nodes: []tunnel.CandidateNode{
			{ID: "jp-1", IP: "10.1.0.1", Country: "JP"},
			{ID: "kr-1", IP: "10.1.0.2", Country: "KR"},
			{ID: "hk-1", IP: "10.1.0.3", Country: "HK"},
		},
	}

	var failedIDs []string
	r := NewSlotRouter(prov, Options{
		DefaultSlotCount:  1,
		StandbyMode:       StandbyModeShared,
		SharedStandbySize: 1,
		MaxSessionAge:     45 * time.Minute,
		HealthyInterval:   90 * time.Second,
		DegradedInterval:  20 * time.Second,
		FailThreshold:     2,
		Supplier:          sup,
		NowFunc:           nowFn,
		OnNodeFailed: func(nodeID, reason string) {
			failedIDs = append(failedIDs, nodeID)
		},
	})
	defer r.Close()

	// Initial bring-up + shared standby fill.
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", sup.nodes[0]); err != nil {
		t.Fatal(err)
	}
	r.MaintainOnce(context.Background())
	snap := r.Snapshot()
	if len(snap.SharedStandbys) != 1 {
		t.Fatalf("expected 1 shared standby populated, got %d", len(snap.SharedStandbys))
	}
	gen1 := snap.Slots[0].Active.Generation

	// Advance clock by 46 minutes -> triggers proactive same-node Make-Before-Break refresh!
	clockMu.Lock()
	curTime = curTime.Add(46 * time.Minute)
	clockMu.Unlock()
	r.MaintainOnce(context.Background())
	snap = r.Snapshot()
	if snap.Slots[0].Active.NodeID != "jp-1" || snap.Slots[0].Active.Generation <= gen1 {
		t.Fatalf("expected proactive same-node refresh to new generation, got node=%s gen=%d (old %d)",
			snap.Slots[0].Active.NodeID, snap.Slots[0].Active.Generation, gen1)
	}

	// Simulate "no route to host" hard death -> instant failover to shared standby!
	latestSess := prov.sessions["jp-1"][len(prov.sessions["jp-1"])-1]
	hardErr := errors.New("connect tcp 1.1.1.1:80: no route to host")
	latestSess.probeErr.Store(&hardErr)
	clockMu.Lock()
	curTime = curTime.Add(2 * time.Minute)
	clockMu.Unlock()

	r.MaintainOnce(context.Background())
	snap = r.Snapshot()
	if snap.Slots[0].Active == nil || snap.Slots[0].Active.NodeID == "jp-1" {
		t.Fatalf("expected failover away from dead jp-1, got %+v", snap.Slots[0].Active)
	}
	if len(failedIDs) == 0 || failedIDs[0] != "jp-1" {
		t.Fatalf("expected OnNodeFailed for jp-1, got %v", failedIDs)
	}
}

func TestStandbyModeSwitchAndChurnZeroGoroutineLeak(t *testing.T) {
	prov := newFakeProvider()
	r := NewSlotRouter(prov, Options{
		DefaultSlotCount:  4,
		StandbyMode:       StandbyModeShared,
		SharedStandbySize: 2,
		DrainTimeout:      50 * time.Millisecond,
	})
	defer r.Close()

	for i := 1; i <= 4; i++ {
		if _, err := r.ReplaceSlot(context.Background(), fmt.Sprintf("slot-%d", i), tunnel.CandidateNode{
			ID: fmt.Sprintf("a-%d", i), IP: fmt.Sprintf("10.2.0.%d", i), Country: "JP",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.AddSharedStandby(context.Background(), tunnel.CandidateNode{ID: "sb-1", IP: "10.2.1.1", Country: "KR"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AddSharedStandby(context.Background(), tunnel.CandidateNode{ID: "sb-2", IP: "10.2.1.2", Country: "HK"}); err != nil {
		t.Fatal(err)
	}

	// Switch Shared -> Dedicated live: standbys migrate onto slots without disturbing active exits.
	if err := r.SetStandbyMode(StandbyModeDedicated, 2); err != nil {
		t.Fatal(err)
	}
	snap := r.Snapshot()
	if snap.StandbyMode != StandbyModeDedicated || len(snap.SharedStandbys) != 0 {
		t.Fatalf("expected dedicated mode with 0 shared standbys, got %+v", snap)
	}
	if snap.Slots[0].DedicatedStandby == nil || snap.Slots[0].DedicatedStandby.NodeID != "sb-1" {
		t.Fatalf("expected sb-1 migrated to slot-1 dedicated standby, got %+v", snap.Slots[0].DedicatedStandby)
	}

	// Dedicated zero-dial swap trades active <-> standby cleanly.
	if _, err := r.SwapWithStandby("slot-1"); err != nil {
		t.Fatal(err)
	}
	snap = r.Snapshot()
	if snap.Slots[0].Active.NodeID != "sb-1" || snap.Slots[0].DedicatedStandby.NodeID != "a-1" {
		t.Fatalf("expected zero-dial trade between sb-1 and a-1, got active=%s standby=%s",
			snap.Slots[0].Active.NodeID, snap.Slots[0].DedicatedStandby.NodeID)
	}

	// Switch back Dedicated -> Shared.
	if err := r.SetStandbyMode(StandbyModeShared, 2); err != nil {
		t.Fatal(err)
	}
	if len(r.Snapshot().SharedStandbys) != 2 {
		t.Fatalf("expected 2 standbys returned to shared pool, got %d", len(r.Snapshot().SharedStandbys))
	}

	// 100 rapid replacements must not leak goroutines.
	runtime.GC()
	baseGR := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		_, err := r.ReplaceSlot(context.Background(), "slot-1", tunnel.CandidateNode{
			ID: fmt.Sprintf("churn-%d", i), IP: fmt.Sprintf("10.3.0.%d", i%250+1), Country: "JP",
		})
		if err != nil {
			t.Fatalf("churn %d failed: %v", i, err)
		}
	}
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	afterGR := runtime.NumGoroutine()
	if afterGR > baseGR+4 {
		t.Fatalf("possible goroutine leak after 100 replacements: before=%d after=%d", baseGR, afterGR)
	}
}

func TestSameNodeSelfHealStandbyHealthCheckAndStrictDesiredCountry(t *testing.T) {
	prov := newFakeProvider()
	sup := &fakeSupplier{nodes: []tunnel.CandidateNode{
		{ID: "jp-1", IP: "10.9.0.1", Country: "JP"},
		{ID: "jp-2", IP: "10.9.0.2", Country: "JP"},
		{ID: "kr-1", IP: "10.9.0.3", Country: "KR"},
	}}
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	r := NewSlotRouter(prov, Options{
		DefaultSlotCount:  1,
		StandbyMode:       StandbyModeShared,
		SharedStandbySize: 1,
		HealthyInterval:   90 * time.Second,
		DegradedInterval:  20 * time.Second,
		FailThreshold:     2,
		Supplier:          sup,
		NowFunc:           nowFn,
	})
	defer r.Close()

	_ = r.SetSlotDesiredCountry("slot-1", "JP")
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", sup.nodes[0]); err != nil {
		t.Fatal(err)
	}
	// MaintainOnce must pre-warm a JP standby (matching slot-1's locked JP country) rather than KR.
	r.MaintainOnce(context.Background())
	snap := r.Snapshot()
	if len(snap.SharedStandbys) != 1 || snap.SharedStandbys[0].Country != "JP" {
		t.Fatalf("expected shared standby to pre-warm locked country JP, got %+v", snap.SharedStandbys)
	}

	// 1) Simulate transient timeout on jp-1's active session while jp-1 node itself can still be re-dialed:
	//    slot-1 must self-heal onto a fresh session of jp-1 WITHOUT changing the user's IP!
	oldSess := prov.sessions["jp-1"][len(prov.sessions["jp-1"])-1]
	timeoutErr := errors.New("context deadline exceeded")
	oldSess.probeErr.Store(&timeoutErr)
	genBefore := snap.Slots[0].Active.Generation

	clockMu.Lock()
	curTime = curTime.Add(95 * time.Second)
	clockMu.Unlock()
	r.MaintainOnce(context.Background()) // 1st failure -> degraded

	clockMu.Lock()
	curTime = curTime.Add(25 * time.Second)
	clockMu.Unlock()
	r.MaintainOnce(context.Background()) // 2nd failure -> same-node self-heal!

	snap = r.Snapshot()
	if snap.Slots[0].Active == nil || snap.Slots[0].Active.NodeID != "jp-1" || snap.Slots[0].Active.Generation <= genBefore {
		t.Fatalf("expected same-node Make-Before-Break self-heal preserving jp-1 IP, got %+v (old gen=%d)", snap.Slots[0].Active, genBefore)
	}

	// 2) Simulate the shared standby (jp-2) silently dying while idle -> MaintainOnce must evict and replace it!
	deadSB := prov.sessions["jp-2"][len(prov.sessions["jp-2"])-1]
	deadSB.probeErr.Store(&timeoutErr)
	clockMu.Lock()
	curTime = curTime.Add(95 * time.Second)
	clockMu.Unlock()
	r.MaintainOnce(context.Background())
	if !deadSB.closed.Load() {
		t.Fatal("expected MaintainOnce to detect and close dead zombie shared standby proactively")
	}

	// 3) Verify SwapWithStandbyNode swaps with a specifically selected shared standby and returns healthy active back to shared pool.
	r2 := NewSlotRouter(prov, Options{
		DefaultSlotCount:  1,
		StandbyMode:       StandbyModeShared,
		SharedStandbySize: 2,
		NowFunc:           nowFn,
	})
	defer r2.Close()
	if _, err := r2.ReplaceSlot(context.Background(), "slot-1", sup.nodes[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.AddSharedStandby(context.Background(), sup.nodes[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.AddSharedStandby(context.Background(), sup.nodes[2]); err != nil {
		t.Fatal(err)
	}
	swapped, err := r2.SwapWithStandbyNode("slot-1", "kr-1")
	if err != nil {
		t.Fatalf("SwapWithStandbyNode failed: %v", err)
	}
	if swapped.NodeID != "kr-1" {
		t.Fatalf("expected active swapped to kr-1, got %s", swapped.NodeID)
	}
	snap2 := r2.Snapshot()
	foundReturned := false
	for _, st := range snap2.SharedStandbys {
		if st.NodeID == "jp-1" {
			foundReturned = true
		}
	}
	if !foundReturned || len(snap2.SharedStandbys) != 2 {
		t.Fatalf("expected healthy jp-1 returned to shared standby pool (size 2), got %+v", snap2.SharedStandbys)
	}
}

type fakeLookupSupplier struct {
	fakeSupplier
}

func (f *fakeLookupSupplier) GetCandidateByID(nodeID string) (tunnel.CandidateNode, bool) {
	for _, n := range f.nodes {
		if n.ID == nodeID {
			return n, true
		}
	}
	return tunnel.CandidateNode{}, false
}

func TestPersistedSlotRestorePreventsSlidingAndGentleAgingKeepsHealthyIP(t *testing.T) {
	prov := newFakeProvider()
	// Note order: jp-new ranks #1, jp-old ranks #2, jp-3 ranks #3.
	// Without persisted restoration, slot-2 would steal jp-new and push jp-old into slot-3!
	sup := &fakeLookupSupplier{fakeSupplier: fakeSupplier{nodes: []tunnel.CandidateNode{
		{ID: "th-1", IP: "10.10.0.1", Country: "TH"},
		{ID: "jp-new", IP: "10.10.0.2", Country: "JP"},
		{ID: "jp-old", IP: "10.10.0.3", Country: "JP"},
		{ID: "jp-3", IP: "10.10.0.4", Country: "JP"},
	}}}
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	boundEvents := make(map[string]string)
	r := NewSlotRouter(prov, Options{
		DefaultSlotCount:  3,
		StandbyMode:       StandbyModeShared,
		SharedStandbySize: 1,
		MaxSessionAge:     45 * time.Minute,
		Supplier:          sup,
		NowFunc:           nowFn,
		OnSlotNodeBound: func(slotID, nodeID, exitIP, reason string) {
			boundEvents[slotID] = nodeID
		},
	})
	defer r.Close()

	_ = r.SetSlotDesiredCountry("slot-2", "JP")
	_ = r.SetSlotDesiredCountry("slot-3", "JP")
	// Simulate persisted bindings from before restart:
	_ = r.SetSlotLastNodeID("slot-1", "th-1")
	_ = r.SetSlotLastNodeID("slot-2", "jp-old")
	_ = r.SetSlotLastNodeID("slot-3", "jp-3")

	r.MaintainOnce(context.Background())
	snap := r.Snapshot()
	if snap.Slots[0].Active == nil || snap.Slots[0].Active.NodeID != "th-1" {
		t.Fatalf("expected slot-1 restored to th-1, got %+v", snap.Slots[0].Active)
	}
	if snap.Slots[1].Active == nil || snap.Slots[1].Active.NodeID != "jp-old" {
		t.Fatalf("expected slot-2 restored to jp-old without sliding, got %+v", snap.Slots[1].Active)
	}
	if snap.Slots[2].Active == nil || snap.Slots[2].Active.NodeID != "jp-3" {
		t.Fatalf("expected slot-3 restored to jp-3 without sliding, got %+v", snap.Slots[2].Active)
	}
	if boundEvents["slot-2"] != "jp-old" || boundEvents["slot-3"] != "jp-3" {
		t.Fatalf("expected OnSlotNodeBound callback persisted bindings, got %+v", boundEvents)
	}

	// Simulate 45-min aging refresh where same-node re-dial fails (e.g. home router rejects 2nd concurrent session),
	// while the EXISTING tunnel on jp-old is still 100% healthy -> MUST keep jp-old IP instead of switching!
	prov.mu.Lock()
	prov.failIP["10.10.0.3"] = errors.New("concurrent session limit")
	prov.mu.Unlock()

	clockMu.Lock()
	curTime = curTime.Add(46 * time.Minute)
	clockMu.Unlock()
	r.MaintainOnce(context.Background())

	snap = r.Snapshot()
	if snap.Slots[1].Active == nil || snap.Slots[1].Active.NodeID != "jp-old" {
		t.Fatalf("expected gentle aging guard to KEEP healthy jp-old IP when redial fails, got %+v", snap.Slots[1].Active)
	}
}

type meteredFakeSession struct {
	*fakeSession
	wireRX atomic.Int64
	wireTX atomic.Int64
}

func (m *meteredFakeSession) WireStats() (int64, int64) {
	return m.wireRX.Load(), m.wireTX.Load()
}

type meteredFakeProvider struct {
	mu       sync.Mutex
	sessions map[string]*meteredFakeSession
	noiseBps map[string]int64 // simulated bytes added during admission check
}

func (p *meteredFakeProvider) Dial(ctx context.Context, node tunnel.CandidateNode) (tunnel.Session, error) {
	s := &meteredFakeSession{
		fakeSession: &fakeSession{info: tunnel.TunnelInfo{NodeID: node.ID, IP: node.IP, Country: node.Country, Protocol: tunnel.ProtocolSoftEther}},
	}
	p.mu.Lock()
	if p.sessions == nil {
		p.sessions = make(map[string]*meteredFakeSession)
	}
	p.sessions[node.ID] = s
	bps := p.noiseBps[node.ID]
	p.mu.Unlock()
	if bps > 0 {
		go func() {
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for i := 0; i < 15; i++ {
				<-ticker.C
				s.wireRX.Add(bps / 100)
			}
		}()
	}
	return s, nil
}

func (p *meteredFakeProvider) VerifyExit(ctx context.Context, session tunnel.Session) (tunnel.ProbeResult, error) {
	return tunnel.ProbeResult{ExitIP: session.Info().IP, TTFB: 30 * time.Millisecond, CheckedAt: time.Now().UTC()}, nil
}

func (p *meteredFakeProvider) Speedtest(ctx context.Context, session tunnel.Session, bytes int) (tunnel.SpeedtestResult, error) {
	return tunnel.SpeedtestResult{ExitIP: session.Info().IP, DownloadMbps: 20}, nil
}

func TestBroadcastNoiseAdmissionRejectionAndRuntimeEviction(t *testing.T) {
	prov := &meteredFakeProvider{
		noiseBps: map[string]int64{
			"noisy-1": 200 * 1024, // 200 KiB/s L2 broadcast flood
			"clean-1": 512,        // 0.5 KiB/s clean node
			"clean-2": 256,        // 0.25 KiB/s clean standby
		},
	}
	failedIDs := make(map[string]string)
	sup := &fakeSupplier{nodes: []tunnel.CandidateNode{
		{ID: "noisy-1", IP: "10.0.0.1", Country: "JP"},
		{ID: "clean-1", IP: "10.0.0.2", Country: "JP"},
		{ID: "clean-2", IP: "10.0.0.3", Country: "JP"},
	}}
	// Supplier skips nodes already recorded as failed.
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	r := NewSlotRouter(prov, Options{
		DefaultSlotCount:        1,
		StandbyMode:             StandbyModeShared,
		SharedStandbySize:       1,
		HealthyInterval:         60 * time.Second,
		IdleNoiseCheckDuration:  60 * time.Millisecond,
		MaxIdleNoiseBytesPerSec: 16 * 1024,
		Supplier:                sup,
		NowFunc:                 nowFn,
		OnNodeFailed: func(nodeID, reason string) {
			failedIDs[nodeID] = reason
		},
	})
	defer r.Close()

	// 1. Admission check must reject noisy-1 during AddSharedStandby and record failure.
	if _, err := r.AddSharedStandby(context.Background(), sup.nodes[0]); err == nil {
		t.Fatal("expected noisy-1 to be rejected by admission idle-noise check")
	}
	if _, ok := failedIDs["noisy-1"]; !ok {
		t.Fatalf("expected OnNodeFailed called for noisy-1, got %+v", failedIDs)
	}

	// 2. Clean nodes are admitted normally.
	if _, err := r.ReplaceSlot(context.Background(), "slot-1", sup.nodes[1]); err != nil {
		t.Fatalf("expected clean-1 accepted, got %v", err)
	}
	if _, err := r.AddSharedStandby(context.Background(), sup.nodes[2]); err != nil {
		t.Fatalf("expected clean-2 accepted as standby, got %v", err)
	}

	// 3. Legitimate user download traffic (high wireRX matched by high appRX) must NOT trigger eviction!
	prov.mu.Lock()
	clean1Sess := prov.sessions["clean-1"]
	prov.mu.Unlock()
	clean1Sess.wireRX.Add(5 * 1024 * 1024) // 5 MiB wire RX
	r.slots["slot-1"].rxBytes.Add(5 * 1024 * 1024) // 5 MiB legitimate app RX
	clockMu.Lock()
	curTime = curTime.Add(65 * time.Second)
	clockMu.Unlock()
	r.MaintainOnce(context.Background())
	if got := r.Snapshot().Slots[0].Active.NodeID; got != "clean-1" {
		t.Fatalf("legitimate high appRX download must not trigger noise eviction, got %s", got)
	}

	// 4. Sudden massive L2 broadcast flood with 0 appRX (>= 3x limit = 48 KiB/s) evicts clean-1 -> promotes clean-2!
	clean1Sess.wireRX.Add(10 * 1024 * 1024) // +10 MiB pure broadcast flood over 65s (~157 KiB/s)
	clockMu.Lock()
	curTime = curTime.Add(65 * time.Second)
	clockMu.Unlock()
	r.MaintainOnce(context.Background())
	if got := r.Snapshot().Slots[0].Active.NodeID; got != "clean-2" {
		t.Fatalf("expected runtime noise flood to rotate slot-1 to clean-2, got %s", got)
	}
	if reason := failedIDs["clean-1"]; !strings.Contains(reason, "high_broadcast_noise") {
		t.Fatalf("expected clean-1 marked high_broadcast_noise, got %q", reason)
	}

	// 5. Actively-used exit (activeConns > 0) gets 2x tolerance: 24 KiB/s (< 2*16 = 32 KiB/s) must NOT evict!
	prov.mu.Lock()
	clean2Sess := prov.sessions["clean-2"]
	prov.mu.Unlock()
	activeLT := r.slots["slot-1"].active.Load()
	activeLT.activeConns.Store(2)
	for i := 0; i < 2; i++ {
		clean2Sess.wireRX.Add(65 * 24 * 1024) // 24 KiB/s excess (> 16 KiB/s idle limit, < 32 KiB/s active limit)
		clockMu.Lock()
		curTime = curTime.Add(65 * time.Second)
		clockMu.Unlock()
		r.MaintainOnce(context.Background())
	}
	if got := r.Snapshot().Slots[0].Active.NodeID; got != "clean-2" {
		t.Fatalf("expected actively-used clean-2 to survive 24 KiB/s (< 2x limit), got %s", got)
	}
	activeLT.activeConns.Store(0)
}
