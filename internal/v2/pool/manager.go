package pool

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// PoolStore is the SQLite persistence contract for favorites, 48h residential history,
// enrichment cache, and cross-slot tiered cooldowns.
type PoolStore interface {
	IPEnrichStore
	ListV2Favorites(ctx context.Context) ([]store.V2Favorite, error)
	UpsertV2Favorite(ctx context.Context, fav store.V2Favorite) error
	DeleteV2Favorite(ctx context.Context, nodeID string) error
	UpdateV2FavoriteNote(ctx context.Context, nodeID, note string) error
	ListV2HomeHistorySince(ctx context.Context, since time.Time) ([]store.V2HomeHistoryRecord, error)
	UpsertV2HomeHistory(ctx context.Context, rec store.V2HomeHistoryRecord) error
	ListV2ActiveCooldowns(ctx context.Context, now time.Time) (map[string]store.V2CooldownRecord, error)
	UpsertV2Cooldown(ctx context.Context, rec store.V2CooldownRecord) error
	DeleteV2Cooldown(ctx context.Context, nodeID string) error
	ClearAllV2Cooldowns(ctx context.Context) error
}

// ManagerOptions configures the L0 -> L1 -> L2 candidate pool manager.
type ManagerOptions struct {
	Capacity        int
	L1ProbeTimeout  time.Duration
	L1Concurrency   int
	L2MaxVerify     int
	Collector       *Collector
	Enricher        *Enricher
	Provider        tunnel.Provider
	Store           PoolStore
	Limiter         *tunnel.ConcurrencyLimiter
	MemoryGuard     *tunnel.MemoryGuard
	NowFunc         func() time.Time
	// Optional hook for deterministic L1 TCP port probing in tests.
	l1ProbeFn func(ctx context.Context, node tunnel.CandidateNode) (openPort int, rtt time.Duration, ok bool)
}

// Manager coordinates multi-source harvesting, L0/L1/L2 funnel probing, 48h residential recall,
// favorites protection, and tiered cooldowns. Implements router.CandidateSupplier.
type Manager struct {
	opts ManagerOptions

	mu           sync.RWMutex
	candidates   []CandidateEntry
	countryStats []CountryAvailability
	lastRawRows  []RawVPNGateRow
	favorites    map[string]store.V2Favorite
	cooldowns    map[string]store.V2CooldownRecord
	history      map[string]store.V2HomeHistoryRecord
	lastSource   string
	lastSyncAt   time.Time
}

// NewManager initializes a v2 candidate pool manager.
func NewManager(opts ManagerOptions) *Manager {
	if opts.Capacity <= 0 {
		opts.Capacity = 72
	}
	if opts.L1ProbeTimeout <= 0 {
		opts.L1ProbeTimeout = 900 * time.Millisecond
	}
	if opts.L1Concurrency <= 0 {
		opts.L1Concurrency = 16
	}
	if opts.L2MaxVerify <= 0 {
		opts.L2MaxVerify = 4
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}
	if opts.Collector == nil {
		opts.Collector = NewCollector(nil, nil)
	}
	if opts.Enricher == nil {
		opts.Enricher = NewEnricher("", nil, opts.Store)
	}
	return &Manager{
		opts:      opts,
		favorites: make(map[string]store.V2Favorite),
		cooldowns: make(map[string]store.V2CooldownRecord),
		history:   make(map[string]store.V2HomeHistoryRecord),
	}
}

// LoadState hydrates favorites, 48h residential history, 6h IP cache, and active cooldowns from SQLite.
func (m *Manager) LoadState(ctx context.Context) error {
	if m.opts.Store == nil {
		return nil
	}
	now := m.opts.NowFunc()
	_ = m.opts.Enricher.WarmFromStore(ctx)

	favs, err := m.opts.Store.ListV2Favorites(ctx)
	if err != nil {
		return err
	}
	hist, err := m.opts.Store.ListV2HomeHistorySince(ctx, now.Add(-48*time.Hour))
	if err != nil {
		return err
	}
	cds, err := m.opts.Store.ListV2ActiveCooldowns(ctx, now)
	if err != nil {
		return err
	}

	m.mu.Lock()
	for _, f := range favs {
		m.favorites[f.NodeID] = f
	}
	for _, h := range hist {
		m.history[h.NodeID] = h
	}
	for id, cd := range cds {
		m.cooldowns[id] = cd
	}
	m.mu.Unlock()
	return nil
}

// Refresh executes the full L0 -> L1 -> L2 funnel pipeline.
func (m *Manager) Refresh(ctx context.Context) ([]CandidateEntry, error) {
	now := m.opts.NowFunc()

	// === L0: Multi-source CSV harvest + 48h residential recall + ip-api /batch 6h enrichment ===
	rows, src, err := m.opts.Collector.Fetch(ctx)
	if err != nil && len(m.history) == 0 {
		return nil, err
	}

	rawByID := make(map[string]CandidateEntry, len(rows)+len(m.history))
	var ips []string
	for _, row := range rows {
		rawByID[row.NodeID] = CandidateEntry{
			NodeID:     row.NodeID,
			HostName:   row.HostName,
			IP:         row.IP,
			Country:    row.CountryShort,
			OVPNConfig: row.OVPNConfig,
			OVPNProto:  row.OVPNProto,
			OVPNPort:   row.OVPNPort,
			LastSeenAt: now,
		}
		ips = append(ips, row.IP)
	}

	// Merge eligible 48h stable residential history records missing from current CSV.
	m.mu.RLock()
	for id, h := range m.history {
		if _, exists := rawByID[id]; exists {
			continue
		}
		if IsEligible48hHomeRecall(h, now) {
			rawByID[id] = CandidateEntry{
				NodeID:       h.NodeID,
				HostName:     h.HostName,
				IP:           h.IP,
				Country:      h.Country,
				IPClass:      IPClassResidential,
				OVPNConfig:   h.OVPNConfig,
				OVPNProto:    h.OVPNProto,
				OVPNPort:     h.OVPNPort,
				SEPort:       h.SEPort,
				L2TTFBMs:     h.AvgTTFBMs,
				RecalledHome: true,
				RecentChecks: h.RecentChecks,
				RecentOK:     h.RecentOK,
				LastTwoOK:    h.LastTwoOK,
				LastSeenAt:   h.LastSeenAt,
			}
			ips = append(ips, h.IP)
		}
	}
	m.mu.RUnlock()

	enriched, _ := m.opts.Enricher.EnrichBatch(ctx, ips)

	m.mu.RLock()
	l0List := make([]CandidateEntry, 0, len(rawByID))
	for id, entry := range rawByID {
		if er, ok := enriched[entry.IP]; ok {
			entry.ISP = er.ISP
			if entry.Country == "" && er.CountryCode != "" {
				entry.Country = er.CountryCode
			}
			entry.IPClass = ClassifyIP(entry.HostName, &er)
		} else if entry.IPClass == "" {
			entry.IPClass = ClassifyIP(entry.HostName, nil)
		}
		if fav, isFav := m.favorites[id]; isFav {
			entry.Favorite = true
			entry.FavoriteNote = fav.Note
		}
		if h, ok := m.history[id]; ok {
			entry.RecentChecks = h.RecentChecks
			entry.RecentOK = h.RecentOK
			entry.LastTwoOK = h.LastTwoOK
			if entry.SEPort == 0 && h.SEPort > 0 {
				entry.SEPort = h.SEPort
			}
			if entry.L2TTFBMs == 0 && h.AvgTTFBMs > 0 {
				entry.L2TTFBMs = h.AvgTTFBMs
			}
		}
		if cd, ok := m.cooldowns[id]; ok && cd.CooldownUntil.After(now) {
			entry.InCooldown = true
			until := cd.CooldownUntil
			entry.CooldownUntil = &until
			entry.CooldownReason = cd.LastReason
			entry.FailCount = cd.FailCount
		}
		l0List = append(l0List, entry)
	}
	m.mu.RUnlock()

	l1Cap := m.opts.Capacity
	if l1Cap > 48 {
		l1Cap = 48
	}
	l0Ranked := TrimAndRankCandidates(l0List, l1Cap)

	// === L1: Lightweight TCP port & RTT probe (zero gVisor stack created, ~2-4s total) ===
	l1Survived := m.runL1Probe(ctx, l0Ranked)
	finalList := TrimAndRankCandidates(l1Survived, m.opts.Capacity)

	// Publish L1-verified candidates immediately so SlotRouter brings up active exits within seconds.
	m.mu.Lock()
	if len(rows) > 0 {
		m.lastRawRows = rows
	}
	m.candidates = finalList
	m.countryStats = computeCountryStats(m.lastRawRows, finalList)
	if src != "" {
		m.lastSource = src
	}
	m.lastSyncAt = now
	m.mu.Unlock()

	// === L2: Bounded, memory-guarded live tunnel verification on Top candidates (capped attempts) ===
	if m.opts.Provider != nil && m.opts.MemoryGuard.AllowLowPriority() == nil {
		updated := append([]CandidateEntry(nil), finalList...)
		m.runL2Verify(ctx, updated, now)
		finalList = TrimAndRankCandidates(updated, m.opts.Capacity)
		m.mu.Lock()
		m.candidates = finalList
		m.countryStats = computeCountryStats(m.lastRawRows, finalList)
		m.mu.Unlock()
	}

	return finalList, nil
}

// RefreshCountry performs a targeted L0 -> L1 -> L2 harvest for a specific country code
// and merges surviving nodes into the active candidate pool.
func (m *Manager) RefreshCountry(ctx context.Context, countryCode string) ([]CandidateEntry, int, error) {
	want := strings.ToUpper(strings.TrimSpace(countryCode))
	if want == "" {
		list, err := m.Refresh(ctx)
		return list, len(list), err
	}
	now := m.opts.NowFunc()

	rows, src, err := m.opts.Collector.Fetch(ctx)
	if err != nil {
		m.mu.RLock()
		rows = append([]RawVPNGateRow(nil), m.lastRawRows...)
		m.mu.RUnlock()
		if len(rows) == 0 {
			return nil, 0, err
		}
	}

	var matched []CandidateEntry
	var ips []string
	for _, row := range rows {
		if !strings.EqualFold(row.CountryShort, want) {
			continue
		}
		matched = append(matched, CandidateEntry{
			NodeID:     row.NodeID,
			HostName:   row.HostName,
			IP:         row.IP,
			Country:    want,
			OVPNConfig: row.OVPNConfig,
			OVPNProto:  row.OVPNProto,
			OVPNPort:   row.OVPNPort,
			LastSeenAt: now,
		})
		ips = append(ips, row.IP)
	}
	if len(matched) == 0 {
		m.mu.Lock()
		if len(rows) > 0 {
			m.lastRawRows = rows
			m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
		}
		out := append([]CandidateEntry(nil), m.candidates...)
		m.mu.Unlock()
		return out, 0, nil
	}

	enriched, _ := m.opts.Enricher.EnrichBatch(ctx, ips)
	m.mu.RLock()
	for i := range matched {
		if er, ok := enriched[matched[i].IP]; ok {
			matched[i].ISP = er.ISP
			matched[i].IPClass = ClassifyIP(matched[i].HostName, &er)
		} else {
			matched[i].IPClass = ClassifyIP(matched[i].HostName, nil)
		}
		if fav, ok := m.favorites[matched[i].NodeID]; ok {
			matched[i].Favorite = true
			matched[i].FavoriteNote = fav.Note
		}
		if cd, ok := m.cooldowns[matched[i].NodeID]; ok && cd.CooldownUntil.After(now) {
			matched[i].InCooldown = true
			until := cd.CooldownUntil
			matched[i].CooldownUntil = &until
			matched[i].CooldownReason = cd.LastReason
			matched[i].FailCount = cd.FailCount
		}
	}
	m.mu.RUnlock()

	if len(matched) > 36 {
		matched = TrimAndRankCandidates(matched, 36)
	}
	probed := m.runL1Probe(ctx, matched)
	if m.opts.Provider != nil && m.opts.MemoryGuard.AllowLowPriority() == nil && len(probed) > 0 {
		m.runL2Verify(ctx, probed, now)
	}

	m.mu.Lock()
	if len(rows) > 0 {
		m.lastRawRows = rows
	}
	if src != "" {
		m.lastSource = src
	}
	mergedMap := make(map[string]CandidateEntry, len(m.candidates)+len(probed))
	for _, c := range m.candidates {
		mergedMap[c.NodeID] = c
	}
	for _, c := range probed {
		mergedMap[c.NodeID] = c
	}
	merged := make([]CandidateEntry, 0, len(mergedMap))
	for _, c := range mergedMap {
		merged = append(merged, c)
	}
	// Ensure pool capacity comfortably holds supplemented country nodes alongside existing pool.
	capSize := m.opts.Capacity
	if capSize < len(probed)+24 {
		capSize = len(probed) + 24
	}
	finalList := TrimAndRankCandidates(merged, capSize)
	m.candidates = finalList
	m.countryStats = computeCountryStats(m.lastRawRows, finalList)
	m.lastSyncAt = now
	m.mu.Unlock()

	return finalList, len(probed), nil
}

func computeCountryStats(rawRows []RawVPNGateRow, candidates []CandidateEntry) []CountryAvailability {
	byCode := make(map[string]*CountryAvailability)
	ensure := func(code string) *CountryAvailability {
		c := strings.ToUpper(strings.TrimSpace(code))
		if c == "" {
			c = "ZZ"
		}
		st, ok := byCode[c]
		if !ok {
			st = &CountryAvailability{Code: c}
			byCode[c] = st
		}
		return st
	}
	for _, row := range rawRows {
		ensure(row.CountryShort).OfficialCount++
	}
	for _, c := range candidates {
		st := ensure(c.Country)
		if c.SEPort > 0 || c.OVPNPort > 0 {
			st.DialableCount++
		}
		if c.IPClass == IPClassResidential {
			st.ResidentialCount++
		} else {
			st.DatacenterCount++
		}
		if c.L2Verified {
			st.VerifiedCount++
		}
	}
	out := make([]CountryAvailability, 0, len(byCode))
	for _, st := range byCode {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ResidentialCount != out[j].ResidentialCount {
			return out[i].ResidentialCount > out[j].ResidentialCount
		}
		if out[i].OfficialCount != out[j].OfficialCount {
			return out[i].OfficialCount > out[j].OfficialCount
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// CountryStats returns per-country official & local availability summaries.
func (m *Manager) CountryStats() []CountryAvailability {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]CountryAvailability, len(m.countryStats))
	copy(out, m.countryStats)
	return out
}

func (m *Manager) runL1Probe(ctx context.Context, list []CandidateEntry) []CandidateEntry {
	probeFn := m.opts.l1ProbeFn
	if probeFn == nil {
		probeFn = m.defaultL1Probe
	}
	sem := make(chan struct{}, m.opts.L1Concurrency)
	results := make([]CandidateEntry, len(list))
	kept := make([]bool, len(list))

	var wg sync.WaitGroup
	for i, item := range list {
		// Favorites always survive L1 even if temporarily unreachable, so they remain visible.
		if item.InCooldown && !item.Favorite {
			continue
		}
		wg.Add(1)
		go func(idx int, c CandidateEntry) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			port, rtt, ok := probeFn(ctx, c.ToTunnelCandidate())
			if ok {
				c.SEPort = port
				c.L1RTTMs = rtt.Milliseconds()
				if c.L1RTTMs <= 0 {
					c.L1RTTMs = 1
				}
				results[idx] = c
				kept[idx] = true
			} else if c.Favorite || c.OVPNProto == "udp" {
				// Keep favorites and UDP-only OVPN nodes as fallback candidates.
				results[idx] = c
				kept[idx] = true
			}
		}(i, item)
	}
	wg.Wait()

	out := make([]CandidateEntry, 0, len(list))
	for i, ok := range kept {
		if ok {
			out = append(out, results[i])
		}
	}
	return TrimAndRankCandidates(out, m.opts.Capacity)
}

func (m *Manager) defaultL1Probe(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
	ports := tunnel.SoftEtherCandidatePorts(node)
	// Probe at most the top 2 highest-probability TCP ports concurrently to keep L1 under ~1s/node.
	if len(ports) > 2 {
		ports = ports[:2]
	}
	if len(ports) == 0 {
		return 0, 0, false
	}
	type res struct {
		port int
		rtt  time.Duration
		ok   bool
	}
	ch := make(chan res, len(ports))
	pctx, cancel := context.WithTimeout(ctx, m.opts.L1ProbeTimeout+100*time.Millisecond)
	defer cancel()
	for _, port := range ports {
		go func(tp int) {
			d := net.Dialer{Timeout: m.opts.L1ProbeTimeout}
			start := time.Now()
			c, err := d.DialContext(pctx, "tcp", net.JoinHostPort(node.IP, strconv.Itoa(tp)))
			if err == nil {
				rtt := time.Since(start)
				_ = c.Close()
				ch <- res{port: tp, rtt: rtt, ok: true}
				return
			}
			ch <- res{ok: false}
		}(port)
	}
	for i := 0; i < len(ports); i++ {
		select {
		case r := <-ch:
			if r.ok {
				cancel()
				return r.port, r.rtt, true
			}
		case <-pctx.Done():
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func (m *Manager) runL2Verify(ctx context.Context, list []CandidateEntry, now time.Time) {
	verified := 0
	attempts := 0
	maxAttempts := m.opts.L2MaxVerify * 2
	if maxAttempts < 6 {
		maxAttempts = 6
	}
	for i := range list {
		if ctx.Err() != nil || verified >= m.opts.L2MaxVerify || attempts >= maxAttempts {
			return
		}
		if list[i].InCooldown {
			continue
		}
		if err := m.opts.MemoryGuard.AllowLowPriority(); err != nil {
			return
		}
		if m.opts.Limiter != nil && m.opts.Limiter.ActiveFlows() >= 16 {
			return
		}
		attempts++
		dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		sess, derr := m.opts.Provider.Dial(dialCtx, list[i].ToTunnelCandidate())
		if derr == nil {
			probe, perr := m.opts.Provider.VerifyExit(dialCtx, sess)
			_ = sess.Close()
			cancel()
			if perr == nil {
				list[i].L2Verified = true
				list[i].L2TTFBMs = probe.TTFB.Milliseconds()
				if list[i].L2TTFBMs <= 0 {
					list[i].L2TTFBMs = 1
				}
				m.recordProbeOutcome(ctx, list[i], true, probe.TTFB, "", now)
				verified++
				continue
			}
			m.recordProbeOutcome(ctx, list[i], false, 0, perr.Error(), now)
			continue
		}
		cancel()
		m.recordProbeOutcome(ctx, list[i], false, 0, derr.Error(), now)
	}
}

func (m *Manager) recordProbeOutcome(ctx context.Context, entry CandidateEntry, ok bool, ttfb time.Duration, reason string, now time.Time) {
	m.mu.Lock()
	h := m.history[entry.NodeID]
	h.NodeID = entry.NodeID
	h.IP = entry.IP
	h.HostName = entry.HostName
	h.Country = entry.Country
	if entry.OVPNConfig != "" {
		h.OVPNConfig = entry.OVPNConfig
	}
	if entry.OVPNProto != "" {
		h.OVPNProto = entry.OVPNProto
	}
	if entry.OVPNPort > 0 {
		h.OVPNPort = entry.OVPNPort
	}
	if entry.SEPort > 0 {
		h.SEPort = entry.SEPort
	}
	h.IsHome = entry.IPClass == IPClassResidential
	h.RecentChecks++
	h.LastSeenAt = now
	if ok {
		h.RecentOK++
		h.LastTwoOK = h.RecentOK >= 2 && (h.RecentChecks == h.RecentOK || h.LastTwoOK)
		if h.RecentChecks == 1 {
			h.LastTwoOK = false
		}
		ms := ttfb.Milliseconds()
		if ms <= 0 {
			ms = 1
		}
		if h.AvgTTFBMs == 0 {
			h.AvgTTFBMs = ms
		} else {
			h.AvgTTFBMs = (h.AvgTTFBMs*3 + ms) / 4
		}
		h.LastOKAt = now
	} else {
		h.LastTwoOK = false
	}
	m.history[entry.NodeID] = h
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2HomeHistory(ctx, h)
	}
	if !ok {
		m.RecordFailure(ctx, entry.NodeID, reason)
	}
}

// RecordFailure applies cross-slot tiered cooldown (10m -> 1h -> 6h -> 24h) and persists it.
func (m *Manager) RecordFailure(ctx context.Context, nodeID, reason string) store.V2CooldownRecord {
	now := m.opts.NowFunc()
	m.mu.Lock()
	rec := m.cooldowns[nodeID]
	rec.NodeID = nodeID
	rec.FailCount++
	rec.CooldownUntil = now.Add(CooldownDurationForFailures(rec.FailCount))
	rec.LastReason = reason
	rec.UpdatedAt = now
	m.cooldowns[nodeID] = rec
	for i := range m.candidates {
		if m.candidates[i].NodeID == nodeID {
			m.candidates[i].InCooldown = true
			until := rec.CooldownUntil
			m.candidates[i].CooldownUntil = &until
			m.candidates[i].CooldownReason = reason
			m.candidates[i].FailCount = rec.FailCount
			m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
		}
	}
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2Cooldown(ctx, rec)
	}
	return rec
}

// ClearCooldown lifts cooldown for one node (or all nodes when nodeID is empty).
func (m *Manager) ClearCooldown(ctx context.Context, nodeID string) error {
	m.mu.Lock()
	if nodeID == "" {
		m.cooldowns = make(map[string]store.V2CooldownRecord)
		for i := range m.candidates {
			m.candidates[i].InCooldown = false
			m.candidates[i].CooldownUntil = nil
			m.candidates[i].CooldownReason = ""
			m.candidates[i].FailCount = 0
		}
	} else {
		delete(m.cooldowns, nodeID)
		for i := range m.candidates {
			if m.candidates[i].NodeID == nodeID {
				m.candidates[i].InCooldown = false
				m.candidates[i].CooldownUntil = nil
				m.candidates[i].CooldownReason = ""
				m.candidates[i].FailCount = 0
			}
		}
	}
	m.candidates = TrimAndRankCandidates(m.candidates, m.opts.Capacity)
	m.mu.Unlock()

	if m.opts.Store != nil {
		if nodeID == "" {
			return m.opts.Store.ClearAllV2Cooldowns(ctx)
		}
		return m.opts.Store.DeleteV2Cooldown(ctx, nodeID)
	}
	return nil
}

// ListFavorites returns all persisted favorites (including offline nodes).
func (m *Manager) ListFavorites() []store.V2Favorite {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]store.V2Favorite, 0, len(m.favorites))
	for _, f := range m.favorites {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// UpdateFavoriteNote updates the user-defined note on an existing favorite node.
func (m *Manager) UpdateFavoriteNote(ctx context.Context, nodeID, note string) error {
	m.mu.Lock()
	fav, ok := m.favorites[nodeID]
	if ok {
		fav.Note = note
		m.favorites[nodeID] = fav
	}
	for i := range m.candidates {
		if m.candidates[i].NodeID == nodeID {
			m.candidates[i].FavoriteNote = note
		}
	}
	m.mu.Unlock()
	if m.opts.Store != nil {
		return m.opts.Store.UpdateV2FavoriteNote(ctx, nodeID, note)
	}
	return nil
}

// RecordSuccess updates rolling residential history after a runtime slot verification passes.
func (m *Manager) RecordSuccess(ctx context.Context, nodeID string, exitIP string, ttfb time.Duration) {
	now := m.opts.NowFunc()
	m.mu.RLock()
	var found *CandidateEntry
	for i := range m.candidates {
		if m.candidates[i].NodeID == nodeID {
			c := m.candidates[i]
			found = &c
			break
		}
	}
	m.mu.RUnlock()
	if found != nil {
		m.recordProbeOutcome(ctx, *found, true, ttfb, "", now)
	}
}

// SetFavorite toggles a node's favorite pin state and persists it to SQLite.
func (m *Manager) SetFavorite(ctx context.Context, fav store.V2Favorite, enabled bool) error {
	m.mu.Lock()
	if enabled {
		if fav.CreatedAt.IsZero() {
			fav.CreatedAt = m.opts.NowFunc()
		}
		m.favorites[fav.NodeID] = fav
	} else {
		delete(m.favorites, fav.NodeID)
	}
	for i := range m.candidates {
		if m.candidates[i].NodeID == fav.NodeID {
			m.candidates[i].Favorite = enabled
		}
	}
	m.candidates = TrimAndRankCandidates(m.candidates, m.opts.Capacity)
	m.mu.Unlock()

	if m.opts.Store != nil {
		if enabled {
			return m.opts.Store.UpsertV2Favorite(ctx, fav)
		}
		return m.opts.Store.DeleteV2Favorite(ctx, fav.NodeID)
	}
	return nil
}

// Candidates returns a copy of the currently ranked candidate pool.
func (m *Manager) Candidates() []CandidateEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]CandidateEntry, len(m.candidates))
	copy(out, m.candidates)
	return out
}

// PickCandidate implements router.CandidateSupplier: picks the highest-ranked non-cooldown
// candidate not in excludeIDs, matching preferredCountry when possible.
func (m *Manager) PickCandidate(ctx context.Context, preferredCountry string, excludeIDs map[string]bool) (tunnel.CandidateNode, error) {
	now := m.opts.NowFunc()
	wantCountry := strings.ToUpper(strings.TrimSpace(preferredCountry))

	m.mu.RLock()
	defer m.mu.RUnlock()

	var fallback *CandidateEntry
	for i := range m.candidates {
		c := &m.candidates[i]
		if excludeIDs != nil && excludeIDs[c.NodeID] {
			continue
		}
		if cd, ok := m.cooldowns[c.NodeID]; ok && cd.CooldownUntil.After(now) {
			continue
		}
		if wantCountry == "" || strings.EqualFold(c.Country, wantCountry) {
			return c.ToTunnelCandidate(), nil
		}
		if fallback == nil {
			fallback = c
		}
	}
	if fallback != nil {
		return fallback.ToTunnelCandidate(), nil
	}
	return tunnel.CandidateNode{}, errors.New("no available candidate in pool")
}
