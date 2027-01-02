package pool

import (
	"context"
	"crypto/tls"
	"encoding/json"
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

// CatalogCacheStore is an optional SQLite persistence extension implemented by *store.Store
// to preserve the last good upstream CSV catalog across restarts and upstream hiccups.
type CatalogCacheStore interface {
	SaveV2CatalogCache(ctx context.Context, rec store.V2CatalogCacheRecord) error
	GetV2CatalogCache(ctx context.Context) (store.V2CatalogCacheRecord, bool, error)
}

const defaultL2VerifyTTL = 60 * time.Minute

// ManagerOptions configures the L0 -> L1 -> L2 candidate pool manager.
type ManagerOptions struct {
	Capacity        int
	CooldownBaseMin int
	L1MaxTargets    int
	L1ProbeTimeout  time.Duration
	L1Concurrency   int
	L2MaxVerify     int
	L2VerifyTTL     time.Duration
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
// favorites protection, persisted catalog cache, and tiered cooldowns. Implements router.CandidateSupplier.
type Manager struct {
	opts ManagerOptions

	refreshMu sync.Mutex

	mu           sync.RWMutex
	candidates   []CandidateEntry
	countryStats []CountryAvailability
	lastRawRows  []RawVPNGateRow
	sessionsByID map[string]int
	favorites    map[string]store.V2Favorite
	cooldowns    map[string]store.V2CooldownRecord
	history      map[string]store.V2HomeHistoryRecord
	lastSource   string
	lastSyncAt   time.Time
	revision     uint64
}

// NewManager initializes a candidate pool manager.
func NewManager(opts ManagerOptions) *Manager {
	if opts.Capacity <= 0 {
		opts.Capacity = 72
	}
	if opts.CooldownBaseMin <= 0 {
		opts.CooldownBaseMin = 10
	}
	if opts.L2VerifyTTL <= 0 {
		opts.L2VerifyTTL = defaultL2VerifyTTL
	}
	if opts.L1MaxTargets <= 0 {
		opts.L1MaxTargets = 160
		if opts.Capacity*2 > opts.L1MaxTargets {
			opts.L1MaxTargets = opts.Capacity * 2
		}
	}
	if opts.L1ProbeTimeout <= 0 {
		opts.L1ProbeTimeout = 1200 * time.Millisecond
	}
	if opts.L1Concurrency <= 0 {
		opts.L1Concurrency = 24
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
		opts:         opts,
		sessionsByID: make(map[string]int),
		favorites:    make(map[string]store.V2Favorite),
		cooldowns:    make(map[string]store.V2CooldownRecord),
		history:      make(map[string]store.V2HomeHistoryRecord),
		revision:     1,
	}
}

func (m *Manager) updateSessionsLocked(rows []RawVPNGateRow) {
	if len(rows) == 0 {
		return
	}
	next := make(map[string]int, len(rows))
	for _, r := range rows {
		if r.NodeID != "" && r.Sessions > 0 {
			next[r.NodeID] = r.Sessions
		}
	}
	m.sessionsByID = next
}

// OfficialSessionsByID returns the latest known official VPN Gate concurrent session count
// for a given node ID (0 if the node is not listed in the latest upstream CSV snapshot).
func (m *Manager) OfficialSessionsByID(nodeID string) int {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if n := m.sessionsByID[id]; n > 0 {
		return n
	}
	for i := range m.candidates {
		if m.candidates[i].NodeID == id {
			return m.candidates[i].OfficialSessions
		}
	}
	return 0
}

// RefreshSessionsOnly executes a lightweight single-source upstream CSV metadata fetch (zero L1/L2 probing)
// to keep official concurrent session counts fresh every ~5 minutes without inflating bandwidth or
// discarding extra multi-vantage rows collected by full Refresh().
func (m *Manager) RefreshSessionsOnly(ctx context.Context) (int, error) {
	if !m.refreshMu.TryLock() {
		return 0, nil
	}
	defer m.refreshMu.Unlock()

	rows, _, err := m.opts.Collector.FetchPrimary(ctx)
	if err != nil || len(rows) == 0 {
		return 0, err
	}

	m.mu.Lock()
	if len(m.lastRawRows) == 0 {
		m.lastRawRows = rows
	} else {
		// Merge refreshed rows into existing multi-vantage catalog without shrinking it.
		idxByID := make(map[string]int, len(m.lastRawRows))
		for i, r := range m.lastRawRows {
			idxByID[r.NodeID] = i
		}
		for _, r := range rows {
			if idx, ok := idxByID[r.NodeID]; ok {
				m.lastRawRows[idx] = r
			} else {
				idxByID[r.NodeID] = len(m.lastRawRows)
				m.lastRawRows = append(m.lastRawRows, r)
			}
		}
	}
	m.updateSessionsLocked(rows)
	rowByID := make(map[string]RawVPNGateRow, len(rows))
	for _, r := range rows {
		if r.NodeID != "" {
			rowByID[r.NodeID] = r
		}
	}
	updated := 0
	scoreChanged := false
	for i := range m.candidates {
		id := m.candidates[i].NodeID
		changed := false
		if row, ok := rowByID[id]; ok {
			if row.Sessions > 0 && m.candidates[i].OfficialSessions != row.Sessions {
				m.candidates[i].OfficialSessions = row.Sessions
				changed = true
			}
			if row.SpeedBps > 0 && m.candidates[i].OfficialSpeedBps != row.SpeedBps {
				m.candidates[i].OfficialSpeedBps = row.SpeedBps
				changed = true
			}
			if row.UptimeMs > 0 && m.candidates[i].OfficialUptimeMs != row.UptimeMs {
				m.candidates[i].OfficialUptimeMs = row.UptimeMs
				changed = true
			}
			if row.TotalTraffic > 0 && m.candidates[i].OfficialTotalTraffic != row.TotalTraffic {
				m.candidates[i].OfficialTotalTraffic = row.TotalTraffic
				changed = true
			}
			updated++
		} else if sess, ok := m.sessionsByID[id]; ok {
			if m.candidates[i].OfficialSessions != sess {
				m.candidates[i].OfficialSessions = sess
				changed = true
			}
			updated++
		}
		if changed {
			m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
			scoreChanged = true
		}
	}
	if scoreChanged && len(m.candidates) > 1 {
		m.candidates = TrimAndRankCandidates(m.candidates, len(m.candidates))
	}
	m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
	m.bumpRevisionLocked()
	m.mu.Unlock()
	return updated, nil
}

func (m *Manager) bumpRevisionLocked() {
	m.revision++
}

// SetCooldownBaseMin updates the base failure cooldown duration (in minutes) used for
// tiered cross-slot cooldown escalation.
func (m *Manager) SetCooldownBaseMin(baseMin int) int {
	if baseMin < 5 {
		baseMin = 5
	}
	if baseMin > 120 {
		baseMin = 120
	}
	m.mu.Lock()
	m.opts.CooldownBaseMin = baseMin
	m.mu.Unlock()
	return baseMin
}

// Capacity returns the current maximum candidate pool size.
func (m *Manager) Capacity() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.opts.Capacity <= 0 {
		return 72
	}
	return m.opts.Capacity
}

// SetCapacity updates the candidate pool capacity at runtime (16..200),
// adjusts the L1 probe budget accordingly, and trims immediately if shrinking.
func (m *Manager) SetCapacity(capacity int) int {
	if capacity < 16 {
		capacity = 16
	}
	if capacity > 200 {
		capacity = 200
	}
	m.mu.Lock()
	m.opts.Capacity = capacity
	l1Targets := 160
	if capacity*2 > l1Targets {
		l1Targets = capacity * 2
	}
	m.opts.L1MaxTargets = l1Targets
	if len(m.candidates) > capacity {
		m.candidates = TrimAndRankCandidates(m.candidates, capacity)
		m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
	}
	m.bumpRevisionLocked()
	m.mu.Unlock()
	return capacity
}

// Revision returns a monotonically increasing version counter bumped whenever pool entries,
// country availability stats, favorites, or cooldown states change.
func (m *Manager) Revision() uint64 {
	m.expireCooldownsIfNeeded(m.opts.NowFunc())
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.revision
}

// LoadState hydrates favorites, 48h residential history, 6h IP cache, persisted catalog cache,
// and active cooldowns from SQLite.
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

	var cachedRows []RawVPNGateRow
	var cachedSrc string
	if cs, ok := m.opts.Store.(CatalogCacheStore); ok {
		if rec, exists, cerr := cs.GetV2CatalogCache(ctx); cerr == nil && exists && now.Sub(rec.FetchedAt) <= 24*time.Hour {
			_ = json.Unmarshal([]byte(rec.PayloadJSON), &cachedRows)
			cachedSrc = rec.Source
		}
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
	if len(cachedRows) > 0 {
		m.lastRawRows = cachedRows
		m.updateSessionsLocked(cachedRows)
		m.lastSource = cachedSrc
	}

	// Pre-hydrate warm candidates from persisted history so UI & Router have immediate fallback state on boot.
	var warm []CandidateEntry
	for id, h := range m.history {
		if h.IP == "" || (h.OVPNConfig == "" && h.SEPort <= 0 && h.OVPNPort <= 0) {
			continue
		}
		ipClass := IPClassUnknown
		if h.IsHome {
			ipClass = IPClassResidential
		} else if IsPublicSharedHost(h.HostName) {
			ipClass = IPClassPublicShared
		}
		c := CandidateEntry{
			NodeID:       h.NodeID,
			HostName:     h.HostName,
			IP:           h.IP,
			Country:      h.Country,
			Region:       h.Region,
			City:         h.City,
			IPClass:      ipClass,
			OVPNConfig:   h.OVPNConfig,
			OVPNProto:    h.OVPNProto,
			OVPNPort:     h.OVPNPort,
			SEPort:       h.SEPort,
			L2TTFBMs:     h.AvgTTFBMs,
			RecentChecks: h.RecentChecks,
			RecentOK:     h.RecentOK,
			LastTwoOK:    h.LastTwoOK,
			LastSeenAt:   h.LastSeenAt,
		}
		if fav, isFav := m.favorites[id]; isFav {
			c.Favorite = true
			c.FavoriteNote = fav.Note
		}
		if cd, hasCD := m.cooldowns[id]; hasCD && cd.CooldownUntil.After(now) {
			c.InCooldown = true
			until := cd.CooldownUntil
			c.CooldownUntil = &until
			c.CooldownReason = cd.LastReason
			c.FailCount = cd.FailCount
		}
		warm = append(warm, c)
	}
	if len(warm) > 0 {
		m.candidates = TrimAndRankCandidates(warm, m.opts.Capacity)
	}
	if len(m.lastRawRows) > 0 || len(m.candidates) > 0 {
		m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
	}
	m.bumpRevisionLocked()
	m.mu.Unlock()
	return nil
}

func (m *Manager) persistCatalogCache(ctx context.Context, rows []RawVPNGateRow, src string, now time.Time) {
	if len(rows) == 0 || m.opts.Store == nil {
		return
	}
	cs, ok := m.opts.Store.(CatalogCacheStore)
	if !ok {
		return
	}
	toSave := rows
	if len(toSave) > 250 {
		toSave = toSave[:250]
	}
	data, err := json.Marshal(toSave)
	if err != nil {
		return
	}
	_ = cs.SaveV2CatalogCache(ctx, store.V2CatalogCacheRecord{
		Source:      src,
		PayloadJSON: string(data),
		FetchedAt:   now,
	})
}

// Refresh executes the full L0 -> L1 -> L2 funnel pipeline with non-destructive fallback.
func (m *Manager) Refresh(ctx context.Context) ([]CandidateEntry, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	now := m.opts.NowFunc()
	m.expireCooldownsIfNeeded(now)

	// === L0: Multi-source CSV harvest + persisted catalog fallback + 48h recall + existing retention ===
	rows, src, fetchErr := m.opts.Collector.Fetch(ctx)
	if fetchErr == nil && len(rows) > 0 {
		m.persistCatalogCache(ctx, rows, src, now)
	}

	m.mu.RLock()
	fallbackRows := m.lastRawRows
	hasHistory := len(m.history) > 0
	hasExisting := len(m.candidates) > 0
	m.mu.RUnlock()

	usingCachedCatalog := false
	if len(rows) == 0 && len(fallbackRows) > 0 {
		rows = append([]RawVPNGateRow(nil), fallbackRows...)
		usingCachedCatalog = true
	}
	if fetchErr != nil && len(rows) == 0 && !hasHistory && !hasExisting {
		return nil, fetchErr
	}

	rawByID := make(map[string]CandidateEntry, len(rows)+64)
	inLiveCSV := make(map[string]bool, len(rows))
	seenIPSet := make(map[string]bool, len(rows)+64)
	var ips []string
	addIP := func(ip string) {
		if ip != "" && !seenIPSet[ip] {
			seenIPSet[ip] = true
			ips = append(ips, ip)
		}
	}

	for _, row := range rows {
		seenAt := now
		if usingCachedCatalog {
			seenAt = now.Add(-5 * time.Minute)
		} else {
			inLiveCSV[row.NodeID] = true
		}
		rawByID[row.NodeID] = CandidateEntry{
			NodeID:               row.NodeID,
			HostName:             row.HostName,
			IP:                   row.IP,
			Country:              row.CountryShort,
			OVPNConfig:           row.OVPNConfig,
			OVPNProto:            row.OVPNProto,
			OVPNPort:             row.OVPNPort,
			OfficialScore:        row.Score,
			OfficialPingMs:       row.PingMs,
			OfficialSessions:     row.Sessions,
			OfficialSpeedBps:     row.SpeedBps,
			OfficialUptimeMs:     row.UptimeMs,
			OfficialTotalTraffic: row.TotalTraffic,
			LastSeenAt:           seenAt,
		}
		addIP(row.IP)
	}

	m.mu.RLock()
	prevByID := make(map[string]CandidateEntry, len(m.candidates))
	for _, prev := range m.candidates {
		prevByID[prev.NodeID] = prev
		if prev.ExitIP != "" && prev.ExitIP != prev.IP {
			addIP(prev.ExitIP)
		}
		// Non-destructive retention: preserve recently active/supplemented candidates missing from a single CSV tick,
		// while evicting non-favorite zombie offline nodes that are already repeatedly failing or pure-UDP in cooldown.
		if _, exists := rawByID[prev.NodeID]; !exists {
			zombieOffline := fetchErr == nil && !prev.Favorite && (prev.FailCount >= 2 || (prev.InCooldown && prev.SEPort == 0))
			if !zombieOffline && (fetchErr != nil || (!prev.LastSeenAt.IsZero() && now.Sub(prev.LastSeenAt) <= 2*time.Hour) || prev.Favorite) {
				rawByID[prev.NodeID] = prev
				addIP(prev.IP)
			}
		}
	}

	// Merge eligible 48h stable residential history records (and broader 48h history if live fetch failed).
	for id, h := range m.history {
		if _, exists := rawByID[id]; exists {
			continue
		}
		eligible48h := IsEligible48hHomeRecall(h, now)
		emergencyRecall := fetchErr != nil && h.IP != "" && !h.LastSeenAt.IsZero() && now.Sub(h.LastSeenAt) <= 48*time.Hour && (h.OVPNConfig != "" || h.SEPort > 0)
		if eligible48h || emergencyRecall {
			ipClass := IPClassUnknown
			if h.IsHome {
				ipClass = IPClassResidential
			}
			rawByID[id] = CandidateEntry{
				NodeID:       h.NodeID,
				HostName:     h.HostName,
				IP:           h.IP,
				Country:      h.Country,
				Region:       h.Region,
				City:         h.City,
				IPClass:      ipClass,
				OVPNConfig:   h.OVPNConfig,
				OVPNProto:    h.OVPNProto,
				OVPNPort:     h.OVPNPort,
				SEPort:       h.SEPort,
				L2TTFBMs:     h.AvgTTFBMs,
				RecalledHome: eligible48h,
				RecentChecks: h.RecentChecks,
				RecentOK:     h.RecentOK,
				LastTwoOK:    h.LastTwoOK,
				LastSeenAt:   h.LastSeenAt,
			}
			addIP(h.IP)
		}
	}
	m.mu.RUnlock()

	enriched, _ := m.opts.Enricher.EnrichBatch(ctx, ips)

	m.mu.RLock()
	l0List := make([]CandidateEntry, 0, len(rawByID))
	for id, entry := range rawByID {
		if prev, ok := prevByID[id]; ok {
			if entry.SEPort == 0 && prev.SEPort > 0 {
				entry.SEPort = prev.SEPort
			}
			if entry.L1RTTMs == 0 && prev.L1RTTMs > 0 {
				entry.L1RTTMs = prev.L1RTTMs
			}
			if entry.L2TTFBMs == 0 && prev.L2TTFBMs > 0 {
				entry.L2TTFBMs = prev.L2TTFBMs
			}
			if prev.L2Verified && !prev.L2VerifiedAt.IsZero() && now.Sub(prev.L2VerifiedAt) <= m.opts.L2VerifyTTL {
				entry.L2Verified = true
				entry.L2VerifiedAt = prev.L2VerifiedAt
			}
			if entry.ExitIP == "" && prev.ExitIP != "" {
				entry.ExitIP = prev.ExitIP
			}
			if entry.ISP == "" && prev.ISP != "" {
				entry.ISP = prev.ISP
			}
			if entry.OfficialSessions == 0 && prev.OfficialSessions > 0 {
				entry.OfficialSessions = prev.OfficialSessions
			}
			if entry.OfficialSpeedBps == 0 && prev.OfficialSpeedBps > 0 {
				entry.OfficialSpeedBps = prev.OfficialSpeedBps
			}
			if entry.OfficialUptimeMs == 0 && prev.OfficialUptimeMs > 0 {
				entry.OfficialUptimeMs = prev.OfficialUptimeMs
			}
			if entry.OfficialTotalTraffic == 0 && prev.OfficialTotalTraffic > 0 {
				entry.OfficialTotalTraffic = prev.OfficialTotalTraffic
			}
			if entry.AvgLifeSeconds == 0 && prev.AvgLifeSeconds > 0 {
				entry.AvgLifeSeconds = prev.AvgLifeSeconds
				entry.LifeSamples = prev.LifeSamples
			}
			if entry.MeasuredDownloadMbps == 0 && prev.MeasuredDownloadMbps > 0 {
				entry.MeasuredDownloadMbps = prev.MeasuredDownloadMbps
				entry.MeasuredSpeedAt = prev.MeasuredSpeedAt
			}
			if entry.Region == "" && prev.Region != "" {
				entry.Region = prev.Region
			}
			if entry.City == "" && prev.City != "" {
				entry.City = prev.City
			}
			if entry.OVPNConfig == "" && prev.OVPNConfig != "" {
				entry.OVPNConfig = prev.OVPNConfig
				entry.OVPNProto = prev.OVPNProto
				entry.OVPNPort = prev.OVPNPort
			}
		}
		if er, ok := enriched[entry.IP]; ok {
			entry.ISP = er.ISP
			if entry.Country == "" && er.CountryCode != "" {
				entry.Country = er.CountryCode
			}
			if er.Region != "" {
				entry.Region = er.Region
			}
			if er.City != "" {
				entry.City = er.City
			}
			entry.IPClass = ClassifyIP(entry.HostName, &er)
		} else if entry.IPClass == "" || entry.IPClass == IPClassUnknown {
			entry.IPClass = ClassifyIP(entry.HostName, nil)
		}
		if entry.ExitIP != "" && entry.ExitIP != entry.IP {
			if exitEr, ok := enriched[entry.ExitIP]; ok {
				if exitEr.Region != "" {
					entry.Region = exitEr.Region
				}
				if exitEr.City != "" {
					entry.City = exitEr.City
				}
				// Downgrade pseudo-residential multi-hop relays whose real exit IP belongs to
				// a commercial VPN/datacenter provider (e.g. PacketHub/NordVPN) or drifts across countries.
				exitClass := ClassifyIP("", &exitEr)
				crossCountry := entry.Country != "" && exitEr.CountryCode != "" && !strings.EqualFold(exitEr.CountryCode, entry.Country)
				if exitClass == IPClassDatacenter || crossCountry {
					entry.IPClass = IPClassDatacenter
				}
			}
		}
		if fav, isFav := m.favorites[id]; isFav {
			entry.Favorite = true
			entry.FavoriteNote = fav.Note
		}
		if h, ok := m.history[id]; ok {
			entry.RecentChecks = h.RecentChecks
			entry.RecentOK = h.RecentOK
			entry.LastTwoOK = h.LastTwoOK
			if entry.Region == "" && h.Region != "" {
				entry.Region = h.Region
			}
			if entry.City == "" && h.City != "" {
				entry.City = h.City
			}
			if entry.SEPort == 0 && h.SEPort > 0 {
				entry.SEPort = h.SEPort
			}
			if entry.L2TTFBMs == 0 && h.AvgTTFBMs > 0 {
				entry.L2TTFBMs = h.AvgTTFBMs
			}
			applyHistoryMetrics(&entry, h)
			if entry.IPClass == IPClassUnknown && h.IsHome {
				entry.IPClass = IPClassResidential
			}
			if !inLiveCSV[id] && IsEligible48hHomeRecall(h, now) {
				entry.RecalledHome = true
			}
		}
		if cd, ok := m.cooldowns[id]; ok && cd.CooldownUntil.After(now) {
			entry.InCooldown = true
			until := cd.CooldownUntil
			entry.CooldownUntil = &until
			entry.CooldownReason = cd.LastReason
			entry.FailCount = cd.FailCount
		} else {
			entry.InCooldown = false
			entry.CooldownUntil = nil
			entry.CooldownReason = ""
		}
		l0List = append(l0List, entry)
	}
	m.mu.RUnlock()

	// Country-interleaved broad L1 target selection so JP and all countries get fair TCP probing.
	m.mu.RLock()
	l1MaxTargets := m.opts.L1MaxTargets
	capSize := m.opts.Capacity
	m.mu.RUnlock()
	l0Targets := SelectL1ProbeTargets(l0List, l1MaxTargets)

	// === L1: Lightweight TCP port & RTT probe (zero gVisor stack created, ~2-3.5s total) ===
	l1Survived := m.runL1Probe(ctx, l0Targets, fetchErr != nil, now)
	finalList := TrimAndRankCandidates(l1Survived, capSize)

	// Publish L1-verified candidates immediately so SlotRouter brings up active exits within seconds.
	m.mu.Lock()
	if fetchErr == nil && len(rows) > 0 {
		m.lastRawRows = rows
		m.updateSessionsLocked(rows)
	}
	m.candidates = finalList
	m.countryStats = computeCountryStats(m.lastRawRows, finalList)
	if src != "" {
		m.lastSource = src
	}
	m.lastSyncAt = now
	m.bumpRevisionLocked()
	m.mu.Unlock()

	// === L2: Bounded, memory-guarded live tunnel verification on Top unverified candidates ===
	if m.opts.Provider != nil && m.opts.MemoryGuard.AllowLowPriority() == nil {
		updated := append([]CandidateEntry(nil), finalList...)
		m.runL2Verify(ctx, updated, now)
		finalList = TrimAndRankCandidates(updated, m.Capacity())
		m.mu.Lock()
		m.candidates = finalList
		m.countryStats = computeCountryStats(m.lastRawRows, finalList)
		m.bumpRevisionLocked()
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

	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	now := m.opts.NowFunc()
	m.expireCooldownsIfNeeded(now)

	rows, src, err := m.opts.Collector.Fetch(ctx)
	if err == nil && len(rows) > 0 {
		m.persistCatalogCache(ctx, rows, src, now)
	} else {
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
			NodeID:               row.NodeID,
			HostName:             row.HostName,
			IP:                   row.IP,
			Country:              want,
			OVPNConfig:           row.OVPNConfig,
			OVPNProto:            row.OVPNProto,
			OVPNPort:             row.OVPNPort,
			OfficialScore:        row.Score,
			OfficialPingMs:       row.PingMs,
			OfficialSessions:     row.Sessions,
			OfficialSpeedBps:     row.SpeedBps,
			OfficialUptimeMs:     row.UptimeMs,
			OfficialTotalTraffic: row.TotalTraffic,
			LastSeenAt:           now,
		})
		ips = append(ips, row.IP)
	}
	if len(matched) == 0 {
		m.mu.Lock()
		if len(rows) > 0 {
			m.lastRawRows = rows
			m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
			m.bumpRevisionLocked()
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
			if er.Region != "" {
				matched[i].Region = er.Region
			}
			if er.City != "" {
				matched[i].City = er.City
			}
			matched[i].IPClass = ClassifyIP(matched[i].HostName, &er)
		} else {
			matched[i].IPClass = ClassifyIP(matched[i].HostName, nil)
		}
		if fav, ok := m.favorites[matched[i].NodeID]; ok {
			matched[i].Favorite = true
			matched[i].FavoriteNote = fav.Note
		}
		if h, ok := m.history[matched[i].NodeID]; ok {
			matched[i].RecentChecks = h.RecentChecks
			matched[i].RecentOK = h.RecentOK
			matched[i].LastTwoOK = h.LastTwoOK
			if matched[i].Region == "" && h.Region != "" {
				matched[i].Region = h.Region
			}
			if matched[i].City == "" && h.City != "" {
				matched[i].City = h.City
			}
			if matched[i].SEPort == 0 && h.SEPort > 0 {
				matched[i].SEPort = h.SEPort
			}
			if matched[i].L2TTFBMs == 0 && h.AvgTTFBMs > 0 {
				matched[i].L2TTFBMs = h.AvgTTFBMs
			}
			applyHistoryMetrics(&matched[i], h)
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

	targets := SelectL1ProbeTargets(matched, 64)
	probed := m.runL1Probe(ctx, targets, false, now)
	if m.opts.Provider != nil && m.opts.MemoryGuard.AllowLowPriority() == nil && len(probed) > 0 {
		m.runL2Verify(ctx, probed, now)
	}

	m.mu.Lock()
	if err == nil && len(rows) > 0 {
		m.lastRawRows = rows
		m.updateSessionsLocked(rows)
	}
	if src != "" {
		m.lastSource = src
	}
	mergedMap := make(map[string]CandidateEntry, len(m.candidates)+len(probed))
	for _, c := range m.candidates {
		mergedMap[c.NodeID] = c
	}
	probedIDs := make(map[string]bool, len(probed))
	for _, c := range probed {
		probedIDs[c.NodeID] = true
		if prev, exists := mergedMap[c.NodeID]; exists {
			if prev.L2Verified && !c.L2Verified && !prev.L2VerifiedAt.IsZero() && now.Sub(prev.L2VerifiedAt) <= m.opts.L2VerifyTTL {
				c.L2Verified = true
				c.L2VerifiedAt = prev.L2VerifiedAt
				if c.L2TTFBMs == 0 {
					c.L2TTFBMs = prev.L2TTFBMs
				}
			}
			if c.ExitIP == "" && prev.ExitIP != "" {
				c.ExitIP = prev.ExitIP
			}
			if c.Region == "" && prev.Region != "" {
				c.Region = prev.Region
			}
			if c.City == "" && prev.City != "" {
				c.City = prev.City
			}
		}
		mergedMap[c.NodeID] = c
	}
	merged := make([]CandidateEntry, 0, len(mergedMap))
	for _, c := range mergedMap {
		merged = append(merged, c)
	}
	capSize := m.opts.Capacity
	if capSize < len(probed)+32 {
		capSize = len(probed) + 32
	}
	finalList := TrimAndRankCandidatesWithProtected(merged, capSize, probedIDs)
	keptCount := 0
	for _, c := range finalList {
		if probedIDs[c.NodeID] {
			keptCount++
		}
	}
	m.candidates = finalList
	m.countryStats = computeCountryStats(m.lastRawRows, finalList)
	m.lastSyncAt = now
	m.bumpRevisionLocked()
	m.mu.Unlock()

	return finalList, keptCount, nil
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
		if !c.InCooldown && (c.SEPort > 0 || c.OVPNPort > 0) {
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
	m.expireCooldownsIfNeeded(m.opts.NowFunc())
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]CountryAvailability, len(m.countryStats))
	copy(out, m.countryStats)
	return out
}

func (m *Manager) runL1Probe(ctx context.Context, list []CandidateEntry, preserveFallback bool, now time.Time) []CandidateEntry {
	probeFn := m.opts.l1ProbeFn
	if probeFn == nil {
		probeFn = m.defaultL1Probe
	}
	sem := make(chan struct{}, m.opts.L1Concurrency)
	results := make([]CandidateEntry, len(list))
	kept := make([]bool, len(list))

	var wg sync.WaitGroup
	for i, item := range list {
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
			} else if c.Favorite || c.OVPNProto == "udp" || (c.InCooldown && (c.SEPort > 0 || c.OVPNPort > 0)) || (preserveFallback && (c.SEPort > 0 || c.OVPNPort > 0)) {
				// Keep favorites, UDP-only OVPN nodes, active cooldown entries (for UI visibility & auto-recovery),
				// and previously verified nodes during upstream hiccups.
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
			if results[i].IPClass == IPClassResidential && results[i].SEPort > 0 {
				m.persistL1Metadata(ctx, results[i], now)
			}
		}
	}
	return TrimAndRankCandidates(out, m.Capacity())
}

// persistL1Metadata saves L1-discovered residential node descriptors in history without inflating L2 RecentOK,
// ensuring L1-verified residential nodes survive restarts and upstream CSV outages.
func (m *Manager) persistL1Metadata(ctx context.Context, entry CandidateEntry, now time.Time) {
	m.mu.Lock()
	h := m.history[entry.NodeID]
	h.NodeID = entry.NodeID
	h.IP = entry.IP
	h.HostName = entry.HostName
	h.Country = entry.Country
	if entry.Region != "" {
		h.Region = entry.Region
	}
	if entry.City != "" {
		h.City = entry.City
	}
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
	h.LastSeenAt = now
	m.history[entry.NodeID] = h
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2HomeHistory(ctx, h)
	}
}

func (m *Manager) defaultL1Probe(ctx context.Context, node tunnel.CandidateNode) (int, time.Duration, bool) {
	ports := tunnel.SoftEtherCandidatePorts(node)
	// Probe up to the top 4 highest-probability SoftEther TCP ports concurrently (~1.2s cap).
	if len(ports) > 4 {
		ports = ports[:4]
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
	tlsTimeout := m.opts.L1ProbeTimeout + 800*time.Millisecond
	if tlsTimeout < 2000*time.Millisecond {
		tlsTimeout = 2000 * time.Millisecond
	}
	pctx, cancel := context.WithTimeout(ctx, m.opts.L1ProbeTimeout+tlsTimeout)
	defer cancel()
	for _, port := range ports {
		go func(tp int) {
			d := net.Dialer{Timeout: m.opts.L1ProbeTimeout}
			start := time.Now()
			rawConn, err := d.DialContext(pctx, "tcp4", net.JoinHostPort(node.IP, strconv.Itoa(tp)))
			if err != nil {
				ch <- res{ok: false}
				return
			}
			// Verify SoftEther TLS handshake responds (rejects ghost TCP-open/TLS-hung nodes like 222.9.70.155:1588).
			_ = rawConn.SetDeadline(time.Now().Add(tlsTimeout))
			tlsConn := tls.Client(rawConn, &tls.Config{
				InsecureSkipVerify: true,
				MinVersion:         tls.VersionTLS10,
			})
			herr := tlsConn.HandshakeContext(pctx)
			_ = tlsConn.Close()
			if herr == nil {
				rtt := time.Since(start)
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
		if list[i].L2Verified && !list[i].L2VerifiedAt.IsZero() && now.Sub(list[i].L2VerifiedAt) <= m.opts.L2VerifyTTL {
			verified++
			continue
		}
		if list[i].L2Verified {
			list[i].L2Verified = false
		}
		if err := m.opts.MemoryGuard.AllowLowPriority(); err != nil {
			return
		}
		if m.opts.Limiter != nil && m.opts.Limiter.ActiveFlows() >= 16 {
			return
		}
		attempts++
		dialCtx, cancel := context.WithTimeout(ctx, 9*time.Second)
		sess, derr := m.opts.Provider.Dial(dialCtx, list[i].ToTunnelCandidate())
		if derr == nil {
			probe, perr := m.opts.Provider.VerifyExit(dialCtx, sess)
			_ = sess.Close()
			cancel()
			if perr == nil {
				list[i].L2Verified = true
				list[i].L2VerifiedAt = now
				if strings.TrimSpace(probe.ExitIP) != "" {
					list[i].ExitIP = strings.TrimSpace(probe.ExitIP)
				}
				list[i].L2TTFBMs = probe.TTFB.Milliseconds()
				if list[i].L2TTFBMs <= 0 {
					list[i].L2TTFBMs = 1
				}
				m.recordProbeOutcome(ctx, list[i], true, probe.TTFB, "", now, false)
				verified++
				continue
			}
			// Speculative background L2 miss leaves L2Verified=false (10-point score gap)
			// without slapping a cross-slot ban on an L1-reachable candidate.
			continue
		}
		cancel()
	}
}

func (m *Manager) recordProbeOutcome(ctx context.Context, entry CandidateEntry, ok bool, ttfb time.Duration, reason string, now time.Time, applyCooldown bool) {
	var clearedCooldown bool
	m.mu.Lock()
	h := m.history[entry.NodeID]
	h.NodeID = entry.NodeID
	if entry.IP != "" {
		h.IP = entry.IP
	}
	if entry.HostName != "" {
		h.HostName = entry.HostName
	}
	if entry.Country != "" {
		h.Country = entry.Country
	}
	if entry.Region != "" {
		h.Region = entry.Region
	}
	if entry.City != "" {
		h.City = entry.City
	}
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
	if entry.IPClass == IPClassResidential {
		h.IsHome = true
	}
	h.RecentChecks++
	h.LastSeenAt = now
	if ok {
		h.RecentOK++
		if h.ConsecOK == 0 && h.LastTwoOK {
			// Legacy row upgraded from schema without consec_ok column.
			h.ConsecOK = 2
		}
		h.ConsecOK++
		h.LastTwoOK = h.ConsecOK >= 2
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
		// Reset consecutive failure escalation whenever a tunnel genuinely succeeds.
		if _, hadCD := m.cooldowns[entry.NodeID]; hadCD {
			delete(m.cooldowns, entry.NodeID)
			clearedCooldown = true
		}
		updatedCand := false
		for i := range m.candidates {
			if m.candidates[i].NodeID == entry.NodeID {
				if !m.candidates[i].L2Verified {
					updatedCand = true
				}
				if strings.TrimSpace(entry.ExitIP) != "" && m.candidates[i].ExitIP != strings.TrimSpace(entry.ExitIP) {
					m.candidates[i].ExitIP = strings.TrimSpace(entry.ExitIP)
					updatedCand = true
				}
				if entry.Region != "" && m.candidates[i].Region == "" {
					m.candidates[i].Region = entry.Region
				}
				if entry.City != "" && m.candidates[i].City == "" {
					m.candidates[i].City = entry.City
				}
				m.candidates[i].L2Verified = true
				m.candidates[i].L2VerifiedAt = now
				m.candidates[i].L2TTFBMs = ms
				m.candidates[i].RecentChecks = h.RecentChecks
				m.candidates[i].RecentOK = h.RecentOK
				m.candidates[i].LastTwoOK = h.LastTwoOK
				m.candidates[i].InCooldown = false
				m.candidates[i].CooldownUntil = nil
				m.candidates[i].CooldownReason = ""
				m.candidates[i].FailCount = 0
				m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
			}
		}
		if clearedCooldown || updatedCand {
			m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
			m.bumpRevisionLocked()
		}
	} else {
		h.ConsecOK = 0
		h.LastTwoOK = false
	}
	m.history[entry.NodeID] = h
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2HomeHistory(ctx, h)
		if clearedCooldown {
			_ = m.opts.Store.DeleteV2Cooldown(ctx, entry.NodeID)
		}
	}
	if !ok && applyCooldown {
		m.RecordFailure(ctx, entry.NodeID, reason)
	}
}

// expireCooldownsIfNeeded lifts InCooldown flags on candidates whose CooldownUntil timestamp has passed,
// restoring their score and availability immediately without waiting for the next 20m CSV refresh.
func (m *Manager) expireCooldownsIfNeeded(now time.Time) {
	m.mu.RLock()
	needUpgrade := false
	for i := range m.candidates {
		if m.candidates[i].InCooldown {
			cd, ok := m.cooldowns[m.candidates[i].NodeID]
			if !ok || !cd.CooldownUntil.After(now) {
				needUpgrade = true
				break
			}
		}
	}
	m.mu.RUnlock()
	if !needUpgrade {
		return
	}

	m.mu.Lock()
	changed := false
	for i := range m.candidates {
		if m.candidates[i].InCooldown {
			cd, ok := m.cooldowns[m.candidates[i].NodeID]
			if !ok || !cd.CooldownUntil.After(now) {
				m.candidates[i].InCooldown = false
				m.candidates[i].CooldownUntil = nil
				m.candidates[i].CooldownReason = ""
				m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
				changed = true
			}
		}
	}
	if changed {
		m.candidates = TrimAndRankCandidates(m.candidates, len(m.candidates))
		m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
		m.bumpRevisionLocked()
	}
	m.mu.Unlock()
}

// RecordFailure applies cross-slot tiered cooldown (10m -> 1h -> 6h -> 24h) and persists it.
// Broadcast-noise evictions use a lightweight, non-escalating single base-tier cooldown and
// preserve historical reachability counters so healthy nodes aren't harshly locked out for hours.
func (m *Manager) RecordFailure(ctx context.Context, nodeID, reason string) store.V2CooldownRecord {
	now := m.opts.NowFunc()
	lowReason := strings.ToLower(reason)
	isNoiseOnly := strings.Contains(lowReason, "high background broadcast noise") || strings.Contains(lowReason, "high_broadcast_noise")

	var updatedHist *store.V2HomeHistoryRecord
	m.mu.Lock()
	rec := m.cooldowns[nodeID]
	rec.NodeID = nodeID
	if isNoiseOnly {
		rec.FailCount = 1
	} else {
		rec.FailCount++
	}
	baseMin := m.opts.CooldownBaseMin
	if baseMin <= 0 {
		baseMin = 10
	}
	rec.CooldownUntil = now.Add(CooldownDurationForFailuresWithBase(rec.FailCount, baseMin))
	rec.LastReason = reason
	rec.UpdatedAt = now
	m.cooldowns[nodeID] = rec
	if !isNoiseOnly {
		if h, ok := m.history[nodeID]; ok {
			h.RecentChecks++
			h.ConsecOK = 0
			h.LastTwoOK = false
			h.LastSeenAt = now
			m.history[nodeID] = h
			hCopy := h
			updatedHist = &hCopy
		}
	}
	for i := range m.candidates {
		if m.candidates[i].NodeID == nodeID {
			m.candidates[i].InCooldown = true
			if !isNoiseOnly {
				m.candidates[i].L2Verified = false
				m.candidates[i].LastTwoOK = false
			}
			if updatedHist != nil {
				m.candidates[i].RecentChecks = updatedHist.RecentChecks
			}
			until := rec.CooldownUntil
			m.candidates[i].CooldownUntil = &until
			m.candidates[i].CooldownReason = reason
			m.candidates[i].FailCount = rec.FailCount
			m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
		}
	}
	if len(m.candidates) > 0 {
		m.candidates = TrimAndRankCandidates(m.candidates, len(m.candidates))
	}
	m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
	m.bumpRevisionLocked()
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2Cooldown(ctx, rec)
		if updatedHist != nil {
			_ = m.opts.Store.UpsertV2HomeHistory(ctx, *updatedHist)
		}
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
	capSize := m.opts.Capacity
	if len(m.candidates) > capSize {
		capSize = len(m.candidates)
	}
	m.candidates = TrimAndRankCandidates(m.candidates, capSize)
	m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
	m.bumpRevisionLocked()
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
	m.bumpRevisionLocked()
	m.mu.Unlock()
	if m.opts.Store != nil {
		return m.opts.Store.UpdateV2FavoriteNote(ctx, nodeID, note)
	}
	return nil
}

func applyHistoryMetrics(entry *CandidateEntry, h store.V2HomeHistoryRecord) {
	if h.LifeSamples > 0 && h.AvgLifeSeconds > 0 {
		entry.AvgLifeSeconds = int64(h.AvgLifeSeconds + 0.5)
		entry.LifeSamples = h.LifeSamples
	}
	if h.MeasuredDownloadMbps > 0 && !h.MeasuredSpeedAt.IsZero() {
		ts := h.MeasuredSpeedAt
		entry.MeasuredDownloadMbps = h.MeasuredDownloadMbps
		entry.MeasuredSpeedAt = &ts
	}
}

func (m *Manager) updateHistoryMetric(ctx context.Context, nodeID string, now time.Time, mutate func(*store.V2HomeHistoryRecord)) {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return
	}
	if now.IsZero() {
		now = m.opts.NowFunc()
	}

	m.mu.Lock()
	h, ok := m.history[id]
	if !ok {
		h = store.V2HomeHistoryRecord{NodeID: id, IP: id}
		for i := range m.candidates {
			if m.candidates[i].NodeID == id {
				c := m.candidates[i]
				h.IP = c.IP
				h.HostName = c.HostName
				h.Country = c.Country
				h.Region = c.Region
				h.City = c.City
				h.OVPNConfig = c.OVPNConfig
				h.OVPNProto = c.OVPNProto
				h.OVPNPort = c.OVPNPort
				h.SEPort = c.SEPort
				h.IsHome = c.IPClass == IPClassResidential
				break
			}
		}
	}
	mutate(&h)
	h.LastSeenAt = now.UTC()
	m.history[id] = h
	hCopy := h

	changed := false
	for i := range m.candidates {
		if m.candidates[i].NodeID == id {
			applyHistoryMetrics(&m.candidates[i], h)
			m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
			changed = true
		}
	}
	if changed {
		if len(m.candidates) > 1 {
			m.candidates = TrimAndRankCandidates(m.candidates, len(m.candidates))
		}
		m.bumpRevisionLocked()
	}
	m.mu.Unlock()

	if m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2HomeHistory(ctx, hCopy)
	}
}

// RecordNodeLifetime records an observed active tunnel session lifetime (in seconds) into the
// node's persisted EMA average lifetime and updates its live quality score immediately.
func (m *Manager) RecordNodeLifetime(ctx context.Context, nodeID string, lifeSeconds int64) {
	if lifeSeconds < 10 {
		return
	}
	m.updateHistoryMetric(ctx, nodeID, m.opts.NowFunc(), func(h *store.V2HomeHistoryRecord) {
		if h.LifeSamples <= 0 || h.AvgLifeSeconds <= 0 {
			h.AvgLifeSeconds = float64(lifeSeconds)
			h.LifeSamples = 1
		} else {
			h.AvgLifeSeconds = h.AvgLifeSeconds*0.65 + float64(lifeSeconds)*0.35
			h.LifeSamples++
		}
	})
}

// RecordNodeMeasuredSpeed caches a freshly measured real download throughput (Mbps) for a node
// and refreshes its quality score so verified speeds take precedence over official CSV estimates.
func (m *Manager) RecordNodeMeasuredSpeed(ctx context.Context, nodeID string, downloadMbps float64, measuredAt time.Time) {
	if downloadMbps <= 0 {
		return
	}
	if measuredAt.IsZero() {
		measuredAt = m.opts.NowFunc()
	}
	m.updateHistoryMetric(ctx, nodeID, measuredAt, func(h *store.V2HomeHistoryRecord) {
		h.MeasuredDownloadMbps = downloadMbps
		h.MeasuredSpeedAt = measuredAt.UTC()
	})
}

// RecordSuccess updates rolling residential history and clears any prior failure cooldown
// after a runtime slot verification passes.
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
	if found == nil {
		if h, ok := m.history[nodeID]; ok {
			ipClass := IPClassUnknown
			if h.IsHome {
				ipClass = IPClassResidential
			}
			c := CandidateEntry{
				NodeID:     h.NodeID,
				HostName:   h.HostName,
				IP:         h.IP,
				Country:    h.Country,
				Region:     h.Region,
				City:       h.City,
				IPClass:    ipClass,
				OVPNConfig: h.OVPNConfig,
				OVPNProto:  h.OVPNProto,
				OVPNPort:   h.OVPNPort,
				SEPort:     h.SEPort,
			}
			found = &c
		} else if nodeID != "" {
			ip := exitIP
			if ip == "" {
				ip = nodeID
			}
			c := CandidateEntry{NodeID: nodeID, IP: ip}
			found = &c
		}
	}
	m.mu.RUnlock()
	if found != nil {
		cleanExit := strings.TrimSpace(exitIP)
		if cleanExit != "" {
			found.ExitIP = cleanExit
		}
		m.recordProbeOutcome(ctx, *found, true, ttfb, "", now, false)
		// When a multi-hop/NAT tunnel exposes a distinct exit IP, asynchronously verify its true
		// IP purity so commercial VPN exits (e.g. PacketHub) cannot masquerade as residential.
		if cleanExit != "" && found.IP != "" && cleanExit != found.IP && m.opts.Enricher != nil {
			nodeCopy := *found
			go m.verifyDistinctExitIPClass(nodeCopy, cleanExit)
		}
	}
}

func (m *Manager) verifyDistinctExitIPClass(entry CandidateEntry, exitIP string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	res, err := m.opts.Enricher.EnrichBatch(ctx, []string{exitIP})
	if err != nil {
		return
	}
	exitEr, ok := res[exitIP]
	if !ok {
		return
	}
	exitClass := ClassifyIP("", &exitEr)
	crossCountry := entry.Country != "" && exitEr.CountryCode != "" && !strings.EqualFold(exitEr.CountryCode, entry.Country)
	downgrade := exitClass == IPClassDatacenter || crossCountry

	var updatedHist *store.V2HomeHistoryRecord
	m.mu.Lock()
	changed := false
	for i := range m.candidates {
		if m.candidates[i].NodeID != entry.NodeID {
			continue
		}
		if exitEr.Region != "" {
			m.candidates[i].Region = exitEr.Region
		}
		if exitEr.City != "" {
			m.candidates[i].City = exitEr.City
		}
		if downgrade && m.candidates[i].IPClass != IPClassDatacenter {
			m.candidates[i].IPClass = IPClassDatacenter
			m.candidates[i].QualityScore = ComputeQualityScore(m.candidates[i])
			changed = true
		}
	}
	if downgrade {
		if h, exists := m.history[entry.NodeID]; exists && h.IsHome {
			h.IsHome = false
			m.history[entry.NodeID] = h
			hCopy := h
			updatedHist = &hCopy
		}
	}
	if changed {
		m.candidates = TrimAndRankCandidates(m.candidates, len(m.candidates))
		m.countryStats = computeCountryStats(m.lastRawRows, m.candidates)
		m.bumpRevisionLocked()
	}
	m.mu.Unlock()

	if updatedHist != nil && m.opts.Store != nil {
		_ = m.opts.Store.UpsertV2HomeHistory(ctx, *updatedHist)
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
			if enabled {
				m.candidates[i].FavoriteNote = fav.Note
			} else {
				m.candidates[i].FavoriteNote = ""
			}
		}
	}
	capSize := m.opts.Capacity
	if len(m.candidates) > capSize {
		capSize = len(m.candidates)
	}
	m.candidates = TrimAndRankCandidates(m.candidates, capSize)
	m.bumpRevisionLocked()
	m.mu.Unlock()

	if m.opts.Store != nil {
		if enabled {
			return m.opts.Store.UpsertV2Favorite(ctx, fav)
		}
		return m.opts.Store.DeleteV2Favorite(ctx, fav.NodeID)
	}
	return nil
}

// Candidates returns a copy of the currently ranked candidate pool (auto-expiring elapsed cooldowns).
func (m *Manager) Candidates() []CandidateEntry {
	m.expireCooldownsIfNeeded(m.opts.NowFunc())
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]CandidateEntry, len(m.candidates))
	copy(out, m.candidates)
	return out
}

// AvailableCount returns the number of non-cooldown candidates currently in pool
// (optionally filtered by country code when country != "").
func (m *Manager) AvailableCount(country string) int {
	m.expireCooldownsIfNeeded(m.opts.NowFunc())
	want := strings.ToUpper(strings.TrimSpace(country))
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for i := range m.candidates {
		c := &m.candidates[i]
		if c.InCooldown {
			continue
		}
		if want == "" || strings.EqualFold(c.Country, want) {
			n++
		}
	}
	return n
}

// NeedsReplenishment inspects current pool health against overall low-water mark (<12)
// and per-slot locked desired countries (<3 available when upstream has more candidates).
func (m *Manager) NeedsReplenishment(desiredCountries []string) (needFull bool, country string) {
	m.expireCooldownsIfNeeded(m.opts.NowFunc())
	m.mu.RLock()
	defer m.mu.RUnlock()

	if len(m.lastRawRows) == 0 {
		return true, ""
	}
	availTotal := 0
	availByCountry := make(map[string]int)
	for i := range m.candidates {
		if m.candidates[i].InCooldown {
			continue
		}
		availTotal++
		cc := strings.ToUpper(strings.TrimSpace(m.candidates[i].Country))
		availByCountry[cc]++
	}
	if availTotal < 12 {
		return true, ""
	}

	officialByCountry := make(map[string]int, len(m.countryStats))
	for _, st := range m.countryStats {
		officialByCountry[strings.ToUpper(strings.TrimSpace(st.Code))] = st.OfficialCount
	}

	seen := make(map[string]bool)
	for _, raw := range desiredCountries {
		cc := strings.ToUpper(strings.TrimSpace(raw))
		if cc == "" || seen[cc] {
			continue
		}
		seen[cc] = true
		avail := availByCountry[cc]
		off := officialByCountry[cc]
		if avail < 3 && (off == 0 || off > avail) {
			return false, cc
		}
	}
	return false, ""
}

// PickCandidate implements router.CandidateSupplier: picks the highest-ranked non-cooldown
// candidate not in excludeIDs, matching preferredCountry when possible.
func (m *Manager) PickCandidate(ctx context.Context, preferredCountry string, excludeIDs map[string]bool) (tunnel.CandidateNode, error) {
	now := m.opts.NowFunc()
	m.expireCooldownsIfNeeded(now)
	wantCountry := strings.ToUpper(strings.TrimSpace(preferredCountry))

	m.mu.RLock()
	defer m.mu.RUnlock()

	var fallback *CandidateEntry
	for i := range m.candidates {
		c := &m.candidates[i]
		if excludeIDs != nil && excludeIDs[c.NodeID] {
			continue
		}
		if c.InCooldown {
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

// GetCandidateByID implements router.CandidateLookup so slots can restore their exact
// persisted residential node across restarts without sliding into another slot's IP.
func (m *Manager) GetCandidateByID(nodeID string) (tunnel.CandidateNode, bool) {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return tunnel.CandidateNode{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	for i := range m.candidates {
		if m.candidates[i].NodeID == id {
			return m.candidates[i].ToTunnelCandidate(), true
		}
	}
	if h, ok := m.history[id]; ok && h.IP != "" && (h.OVPNConfig != "" || h.SEPort > 0) {
		entry := CandidateEntry{
			NodeID:     h.NodeID,
			HostName:   h.HostName,
			IP:         h.IP,
			Country:    h.Country,
			Region:     h.Region,
			City:       h.City,
			OVPNConfig: h.OVPNConfig,
			OVPNProto:  h.OVPNProto,
			OVPNPort:   h.OVPNPort,
			SEPort:     h.SEPort,
		}
		return entry.ToTunnelCandidate(), true
	}
	return tunnel.CandidateNode{}, false
}
