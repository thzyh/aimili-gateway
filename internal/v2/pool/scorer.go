package pool

import (
	"sort"
	"strings"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// TieredCooldownDurations defines escalating cross-slot cooldown steps: 10m -> 1h -> 6h -> 24h.
var TieredCooldownDurations = []time.Duration{
	10 * time.Minute,
	1 * time.Hour,
	6 * time.Hour,
	24 * time.Hour,
}

// CooldownDurationForFailures maps consecutive failure count (1-indexed) to a cooldown duration
// using the default 10-minute base tier (10m -> 1h -> 6h -> 24h).
func CooldownDurationForFailures(failCount int) time.Duration {
	return CooldownDurationForFailuresWithBase(failCount, 10)
}

// CooldownDurationForFailuresWithBase scales escalating cooldown tiers from baseMin
// (1x -> 6x -> 36x -> 144x, capped at 24h).
func CooldownDurationForFailuresWithBase(failCount, baseMin int) time.Duration {
	if baseMin < 5 {
		baseMin = 10
	}
	if baseMin > 120 {
		baseMin = 120
	}
	multipliers := []int{1, 6, 36, 144}
	idx := failCount - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(multipliers) {
		idx = len(multipliers) - 1
	}
	d := time.Duration(baseMin*multipliers[idx]) * time.Minute
	if d > 24*time.Hour {
		d = 24 * time.Hour
	}
	return d
}

// CountryAvailability summarizes official upstream counts and local probe results per country.
type CountryAvailability struct {
	Code             string `json:"code"`
	OfficialCount    int    `json:"official_count"`
	DialableCount    int    `json:"dialable_count"`
	ResidentialCount int    `json:"residential_count"`
	DatacenterCount  int    `json:"datacenter_count"`
	VerifiedCount    int    `json:"verified_count"`
}

// CandidateEntry is an enriched, scored candidate node held inside the pool.
type CandidateEntry struct {
	NodeID         string     `json:"node_id"`
	HostName       string     `json:"host_name"`
	IP             string     `json:"ip"`
	ExitIP         string     `json:"exit_ip,omitempty"`
	Country        string     `json:"country"`
	Region         string     `json:"region,omitempty"`
	City           string     `json:"city,omitempty"`
	ISP            string     `json:"isp,omitempty"`
	IPClass        IPClass    `json:"ip_class"`
	OVPNConfig     string     `json:"-"`
	OVPNProto      string     `json:"ovpn_proto,omitempty"`
	OVPNPort       int        `json:"ovpn_port,omitempty"`
	SEPort         int        `json:"se_port,omitempty"`
	OfficialScore        int64      `json:"official_score,omitempty"`
	OfficialPingMs       int        `json:"official_ping_ms,omitempty"`
	OfficialSessions     int        `json:"official_sessions,omitempty"`
	OfficialSpeedBps     int64      `json:"official_speed_bps,omitempty"`
	OfficialUptimeMs     int64      `json:"official_uptime_ms,omitempty"`
	OfficialTotalTraffic int64      `json:"official_total_traffic,omitempty"`
	AvgLifeSeconds       int64      `json:"avg_life_seconds,omitempty"`
	LifeSamples          int        `json:"life_samples,omitempty"`
	MeasuredDownloadMbps float64    `json:"measured_download_mbps,omitempty"`
	MeasuredSpeedAt      *time.Time `json:"measured_speed_at,omitempty"`
	L1RTTMs              int64      `json:"l1_rtt_ms,omitempty"`
	L2TTFBMs       int64      `json:"l2_ttfb_ms,omitempty"`
	L2Verified     bool       `json:"l2_verified"`
	L2VerifiedAt   time.Time  `json:"l2_verified_at,omitempty"`
	RecalledHome   bool       `json:"recalled_home,omitempty"`
	Favorite       bool       `json:"favorite"`
	FavoriteNote   string     `json:"favorite_note,omitempty"`
	QualityScore   int        `json:"quality_score"`
	RecentChecks   int        `json:"recent_checks"`
	RecentOK       int        `json:"recent_ok"`
	LastTwoOK      bool       `json:"last_two_ok"`
	InCooldown     bool       `json:"in_cooldown"`
	CooldownUntil  *time.Time `json:"cooldown_until,omitempty"`
	CooldownReason string     `json:"cooldown_reason,omitempty"`
	FailCount      int        `json:"fail_count,omitempty"`
	LastSeenAt     time.Time  `json:"last_seen_at"`
}

// ToTunnelCandidate converts a pool entry into the lightweight tunnel dial descriptor.
func (c CandidateEntry) ToTunnelCandidate() tunnel.CandidateNode {
	return tunnel.CandidateNode{
		ID:         c.NodeID,
		HostName:   c.HostName,
		IP:         c.IP,
		Country:    c.Country,
		Region:     c.Region,
		City:       c.City,
		OVPNConfig: c.OVPNConfig,
		OVPNProto:  c.OVPNProto,
		OVPNPort:   c.OVPNPort,
		SEPort:     c.SEPort,
		Score:      c.QualityScore,
		IsHome:     c.IPClass == IPClassResidential,
		Favorite:   c.Favorite,
	}
}

// IsEligible48hHomeRecall returns true if a historical residential node qualifies for recall
// when temporarily absent from the live CSV feed (recent >= 3, last 2 all OK, success rate >= 80%, age <= 48h).
func IsEligible48hHomeRecall(rec store.V2HomeHistoryRecord, now time.Time) bool {
	if !rec.IsHome || rec.IP == "" {
		return false
	}
	if rec.RecentChecks < 3 || !rec.LastTwoOK {
		return false
	}
	if float64(rec.RecentOK)/float64(rec.RecentChecks) < 0.80 {
		return false
	}
	refTime := rec.LastOKAt
	if refTime.IsZero() {
		refTime = rec.LastSeenAt
	}
	if refTime.IsZero() || now.Sub(refTime) > 48*time.Hour {
		return false
	}
	return true
}

const (
	// MinRegularCandidateScore is the minimum base quality score required for non-floor regular pool backfill.
	MinRegularCandidateScore = 45
	// CountryFloorMinCount is the target minimum number of candidates preserved per represented country.
	CountryFloorMinCount = 3
	// MeasuredSpeedScoreTTL bounds how long an on-demand speedtest overrides official CSV speed in scoring.
	MeasuredSpeedScoreTTL = 24 * time.Hour
)

// ComputeQualityScore computes an explainable 0..100 quality score for a candidate node.
func ComputeQualityScore(c CandidateEntry) int {
	return computeQualityScore(c, true)
}

func baseQualityScore(c CandidateEntry) int {
	return computeQualityScore(c, false)
}

func computeQualityScore(c CandidateEntry, includeCooldown bool) int {
	score := 40

	switch c.IPClass {
	case IPClassResidential:
		score += 30
	case IPClassDatacenter:
		score -= 5
	case IPClassPublicShared:
		score -= 30 // Hard deprioritization of public-vpn-* university relays.
	}

	if c.SEPort > 0 {
		score += 10 // SoftEther native TLS port verified open.
	}
	if c.L2Verified {
		score += 10
	}
	if c.RecalledHome {
		score += 5
	}

	// Bayesian smoothed historical success rate (prior: 1/2).
	if c.RecentChecks > 0 {
		rate := float64(c.RecentOK+1) / float64(c.RecentChecks+2)
		score += int((rate - 0.5) * 20)
	}

	// Strictly positive latency bonus/penalty (0 means unknown, never treated as 0ms).
	lat := c.L2TTFBMs
	if lat <= 0 {
		lat = c.L1RTTMs
	}
	if lat > 0 {
		switch {
		case lat <= 80:
			score += 10
		case lat <= 200:
			score += 5
		case lat <= 500:
			// neutral
		case lat <= 1000:
			score -= 8
		default:
			score -= 15
		}
	}

	// Crowded volunteer hubs (high concurrent sessions) amplify SoftEther L2 broadcast
	// noise and latency; prefer quiet nodes while penalizing heavily crowded relays.
	if c.OfficialSessions > 0 {
		switch {
		case c.OfficialSessions >= 120:
			score -= 20
		case c.OfficialSessions >= 80:
			score -= 10
		case c.OfficialSessions <= 35:
			score += 5
		}
	}

	// Bandwidth & throughput layer: fresh on-demand measured download speed (<= 24h) overrides
	// official VPN Gate CSV SpeedBps; official speed also guards against crowded per-session throttling.
	hasFreshMeasured := c.MeasuredDownloadMbps > 0 &&
		(c.MeasuredSpeedAt == nil || time.Since(*c.MeasuredSpeedAt) <= MeasuredSpeedScoreTTL)
	if hasFreshMeasured {
		switch {
		case c.MeasuredDownloadMbps >= 40:
			score += 12
		case c.MeasuredDownloadMbps >= 15:
			score += 6
		case c.MeasuredDownloadMbps < 3:
			score -= 12
		case c.MeasuredDownloadMbps < 8:
			score -= 5
		}
	} else if c.OfficialSpeedBps > 0 {
		officialMbps := float64(c.OfficialSpeedBps) / 1_000_000.0
		switch {
		case officialMbps >= 80:
			score += 8
		case officialMbps >= 20:
			score += 4
		case officialMbps < 5:
			score -= 10
		}
		if c.OfficialSessions > 0 && officialMbps/float64(c.OfficialSessions) < 0.5 {
			score -= 6
		}
	}

	// Lifetime stability layer: locally observed average session lifetime (EMA) takes priority
	// over official continuous uptime; official uptime uses a sweet spot (1h..7d) to avoid
	// favoring always-on datacenter/university relays over PPPoE residential lines.
	if c.LifeSamples > 0 && c.AvgLifeSeconds > 0 {
		switch {
		case c.AvgLifeSeconds >= 3600:
			score += 8
		case c.AvgLifeSeconds >= 1200:
			score += 4
		case c.AvgLifeSeconds < 300:
			score -= 10
		}
	} else if c.OfficialUptimeMs > 0 {
		const (
			fifteenMinMs = 15 * 60 * 1000
			oneHourMs    = 60 * 60 * 1000
			sevenDaysMs  = 7 * 24 * 60 * 60 * 1000
		)
		switch {
		case c.OfficialUptimeMs < fifteenMinMs:
			score -= 5
		case c.OfficialUptimeMs >= oneHourMs && c.OfficialUptimeMs <= sevenDaysMs:
			score += 5
		}
	}

	if includeCooldown && c.InCooldown {
		score -= 40
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	return score
}

func effectivePositiveLatency(c CandidateEntry) int64 {
	if c.L2TTFBMs > 0 {
		return c.L2TTFBMs
	}
	if c.L1RTTMs > 0 {
		return c.L1RTTMs
	}
	if c.OfficialPingMs > 0 {
		return int64(c.OfficialPingMs)
	}
	return 999999
}

func candidateBetter(a, b CandidateEntry) bool {
	if a.InCooldown != b.InCooldown {
		return !a.InCooldown
	}
	if a.QualityScore != b.QualityScore {
		return a.QualityScore > b.QualityScore
	}
	if a.L2Verified != b.L2Verified {
		return a.L2Verified
	}
	if (a.SEPort > 0) != (b.SEPort > 0) {
		return a.SEPort > 0
	}
	la := effectivePositiveLatency(a)
	lb := effectivePositiveLatency(b)
	if la != lb {
		return la < lb
	}
	if a.OfficialScore != b.OfficialScore {
		return a.OfficialScore > b.OfficialScore
	}
	return a.NodeID < b.NodeID
}

// SelectL1ProbeTargets selects up to maxTargets candidates for lightweight L1 TCP port probing.
// It guarantees all Favorites are included, interleaves non-public-shared candidates
// round-robin across countries, and includes up to CountryFloorMinCount public-shared relays
// ONLY for scarce countries that have no non-public-shared nodes at all.
func SelectL1ProbeTargets(entries []CandidateEntry, maxTargets int) []CandidateEntry {
	if maxTargets <= 0 {
		maxTargets = 160
	}
	var favs []CandidateEntry
	byCountry := make(map[string][]CandidateEntry)
	publicByCountry := make(map[string][]CandidateEntry)
	countryHasNonPublic := make(map[string]bool)

	for _, e := range entries {
		e.QualityScore = ComputeQualityScore(e)
		cc := strings.ToUpper(strings.TrimSpace(e.Country))
		if cc == "" {
			cc = "ZZ"
		}
		if e.IPClass != IPClassPublicShared {
			countryHasNonPublic[cc] = true
		}
		switch {
		case e.Favorite:
			favs = append(favs, e)
		case e.IPClass == IPClassPublicShared:
			publicByCountry[cc] = append(publicByCountry[cc], e)
		default:
			byCountry[cc] = append(byCountry[cc], e)
		}
	}

	// Only allocate L1 probe slots to public-shared relays for countries that have zero non-public nodes.
	for cc, bucket := range publicByCountry {
		if countryHasNonPublic[cc] {
			continue
		}
		sort.SliceStable(bucket, func(i, j int) bool { return candidateBetter(bucket[i], bucket[j]) })
		limit := CountryFloorMinCount
		if len(bucket) < limit {
			limit = len(bucket)
		}
		byCountry[cc] = append(byCountry[cc], bucket[:limit]...)
	}

	sort.SliceStable(favs, func(i, j int) bool { return candidateBetter(favs[i], favs[j]) })

	countries := make([]string, 0, len(byCountry))
	for cc, bucket := range byCountry {
		sort.SliceStable(bucket, func(i, j int) bool { return candidateBetter(bucket[i], bucket[j]) })
		byCountry[cc] = bucket
		countries = append(countries, cc)
	}
	sort.Slice(countries, func(i, j int) bool {
		if len(byCountry[countries[i]]) != len(byCountry[countries[j]]) {
			return len(byCountry[countries[i]]) > len(byCountry[countries[j]])
		}
		return countries[i] < countries[j]
	})

	out := make([]CandidateEntry, 0, maxTargets)
	out = append(out, favs...)

	for round := 0; len(out) < maxTargets; round++ {
		added := false
		for _, cc := range countries {
			bucket := byCountry[cc]
			if round < len(bucket) {
				out = append(out, bucket[round])
				added = true
				if len(out) >= maxTargets {
					break
				}
			}
		}
		if !added {
			break
		}
	}
	return out
}

// TrimAndRankCandidates enforces:
// 1) Favorites always pinned at top and protected from eviction;
// 2) Country diversity floor: every represented country keeps up to CountryFloorMinCount (3) best nodes
//    (residential -> non-public datacenter -> public_shared only when that country has zero non-public nodes);
// 3) Regular backfill strictly requires non-public-shared nodes with base quality score >= MinRegularCandidateScore (45),
//    prioritizing residential ahead of high-score datacenter nodes and rejecting low-score clutter.
func TrimAndRankCandidates(entries []CandidateEntry, capacity int) []CandidateEntry {
	return TrimAndRankCandidatesWithProtected(entries, capacity, nil)
}

// TrimAndRankCandidatesWithProtected works like TrimAndRankCandidates while additionally guaranteeing
// that nodes explicitly targeted by a user-initiated country replenishment (protectedIDs) are
// preserved in the resulting pool instead of being immediately evicted by an already-full pool.
func TrimAndRankCandidatesWithProtected(entries []CandidateEntry, capacity int, protectedIDs map[string]bool) []CandidateEntry {
	if capacity <= 0 {
		capacity = 72
	}
	var favs, protected, homes, nonPublicOthers, publicRelays []CandidateEntry
	countryHasNonPublic := make(map[string]bool)
	allCountriesSet := make(map[string]bool)

	for _, e := range entries {
		e.QualityScore = ComputeQualityScore(e)
		cc := strings.ToUpper(strings.TrimSpace(e.Country))
		if cc != "" {
			allCountriesSet[cc] = true
			if e.IPClass != IPClassPublicShared {
				countryHasNonPublic[cc] = true
			}
		}
		switch {
		case e.Favorite:
			favs = append(favs, e)
		case len(protectedIDs) > 0 && protectedIDs[e.NodeID]:
			protected = append(protected, e)
		case e.IPClass == IPClassResidential:
			homes = append(homes, e)
		case e.IPClass == IPClassPublicShared:
			publicRelays = append(publicRelays, e)
		default:
			nonPublicOthers = append(nonPublicOthers, e)
		}
	}

	sort.SliceStable(favs, func(i, j int) bool { return candidateBetter(favs[i], favs[j]) })
	sort.SliceStable(protected, func(i, j int) bool { return candidateBetter(protected[i], protected[j]) })
	sort.SliceStable(homes, func(i, j int) bool { return candidateBetter(homes[i], homes[j]) })
	sort.SliceStable(nonPublicOthers, func(i, j int) bool { return candidateBetter(nonPublicOthers[i], nonPublicOthers[j]) })
	sort.SliceStable(publicRelays, func(i, j int) bool { return candidateBetter(publicRelays[i], publicRelays[j]) })

	out := make([]CandidateEntry, 0, capacity)
	seen := make(map[string]bool, capacity)
	countryCounts := make(map[string]int, len(allCountriesSet))
	addEntry := func(e CandidateEntry) {
		if seen[e.NodeID] {
			return
		}
		seen[e.NodeID] = true
		if cc := strings.ToUpper(strings.TrimSpace(e.Country)); cc != "" {
			countryCounts[cc]++
		}
		out = append(out, e)
	}

	// 1) Favorites are never evicted even if they exceed nominal capacity.
	for _, f := range favs {
		addEntry(f)
	}

	// 2) User-triggered targeted country replenishment nodes are guaranteed slots (up to capacity/2).
	maxProtected := capacity / 2
	if maxProtected < 1 {
		maxProtected = 1
	}
	for i, p := range protected {
		if len(out) >= capacity || i >= maxProtected {
			break
		}
		addEntry(p)
	}

	// 3) Country diversity floor: round-robin up to CountryFloorMinCount (3) nodes per country so every
	// country gets at least 1 node first, then 2, then 3. Public-shared relays are allowed here ONLY
	// as a last-resort fallback when that scarce country has zero non-public nodes.
	homesByCC := make(map[string][]CandidateEntry)
	for _, h := range homes {
		if cc := strings.ToUpper(strings.TrimSpace(h.Country)); cc != "" {
			homesByCC[cc] = append(homesByCC[cc], h)
		}
	}
	othersByCC := make(map[string][]CandidateEntry)
	for _, o := range nonPublicOthers {
		if cc := strings.ToUpper(strings.TrimSpace(o.Country)); cc != "" {
			othersByCC[cc] = append(othersByCC[cc], o)
		}
	}
	publicByCC := make(map[string][]CandidateEntry)
	for _, p := range publicRelays {
		if cc := strings.ToUpper(strings.TrimSpace(p.Country)); cc != "" {
			publicByCC[cc] = append(publicByCC[cc], p)
		}
	}

	allCountries := make([]string, 0, len(allCountriesSet))
	for cc := range allCountriesSet {
		allCountries = append(allCountries, cc)
	}
	sort.Strings(allCountries)

	pickNextUnseen := func(list []CandidateEntry) (CandidateEntry, bool) {
		for _, item := range list {
			if !seen[item.NodeID] {
				return item, true
			}
		}
		return CandidateEntry{}, false
	}

	for target := 1; target <= CountryFloorMinCount && len(out) < capacity; target++ {
		for _, cc := range allCountries {
			if len(out) >= capacity {
				break
			}
			if countryCounts[cc] >= target {
				continue
			}
			if e, ok := pickNextUnseen(homesByCC[cc]); ok {
				addEntry(e)
				continue
			}
			if e, ok := pickNextUnseen(othersByCC[cc]); ok {
				addEntry(e)
				continue
			}
			if !countryHasNonPublic[cc] {
				if e, ok := pickNextUnseen(publicByCC[cc]); ok {
					addEntry(e)
				}
			}
		}
	}

	// 4) Regular backfill: only admit non-public-shared nodes meeting MinRegularCandidateScore (45),
	// strictly preferring residential nodes over datacenter nodes.
	for _, h := range homes {
		if len(out) >= capacity {
			break
		}
		if baseQualityScore(h) < MinRegularCandidateScore {
			continue
		}
		addEntry(h)
	}
	for _, o := range nonPublicOthers {
		if len(out) >= capacity {
			break
		}
		if baseQualityScore(o) < MinRegularCandidateScore {
			continue
		}
		addEntry(o)
	}

	// Keep final display ordering intuitive: favorites first, then residential, then others.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Favorite != out[j].Favorite {
			return out[i].Favorite
		}
		ri := out[i].IPClass == IPClassResidential
		rj := out[j].IPClass == IPClassResidential
		if ri != rj {
			return ri
		}
		return candidateBetter(out[i], out[j])
	})
	return out
}
