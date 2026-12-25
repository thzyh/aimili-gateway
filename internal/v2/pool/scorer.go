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

// CooldownDurationForFailures maps consecutive failure count (1-indexed) to a cooldown duration.
func CooldownDurationForFailures(failCount int) time.Duration {
	if failCount <= 1 {
		return TieredCooldownDurations[0]
	}
	idx := failCount - 1
	if idx >= len(TieredCooldownDurations) {
		idx = len(TieredCooldownDurations) - 1
	}
	return TieredCooldownDurations[idx]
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
	ISP            string     `json:"isp,omitempty"`
	IPClass        IPClass    `json:"ip_class"`
	OVPNConfig     string     `json:"-"`
	OVPNProto      string     `json:"ovpn_proto,omitempty"`
	OVPNPort       int        `json:"ovpn_port,omitempty"`
	SEPort         int        `json:"se_port,omitempty"`
	OfficialScore  int64      `json:"official_score,omitempty"`
	OfficialPingMs int        `json:"official_ping_ms,omitempty"`
	L1RTTMs        int64      `json:"l1_rtt_ms,omitempty"`
	L2TTFBMs       int64      `json:"l2_ttfb_ms,omitempty"`
	L2Verified     bool       `json:"l2_verified"`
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

// ComputeQualityScore computes an explainable 0..100 quality score for a candidate node.
func ComputeQualityScore(c CandidateEntry) int {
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

	if c.InCooldown {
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
// It guarantees all Favorites are included, then interleaves non-public-shared candidates
// round-robin across countries so no country (e.g. JP) is ever starved before probing,
// and only backfills public-vpn-* relays if remaining probe budget allows.
func SelectL1ProbeTargets(entries []CandidateEntry, maxTargets int) []CandidateEntry {
	if maxTargets <= 0 {
		maxTargets = 160
	}
	var favs []CandidateEntry
	byCountry := make(map[string][]CandidateEntry)
	var publicRelays []CandidateEntry

	for _, e := range entries {
		e.QualityScore = ComputeQualityScore(e)
		switch {
		case e.Favorite:
			favs = append(favs, e)
		case e.IPClass == IPClassPublicShared:
			publicRelays = append(publicRelays, e)
		default:
			cc := strings.ToUpper(strings.TrimSpace(e.Country))
			if cc == "" {
				cc = "ZZ"
			}
			byCountry[cc] = append(byCountry[cc], e)
		}
	}

	sort.SliceStable(favs, func(i, j int) bool { return candidateBetter(favs[i], favs[j]) })
	sort.SliceStable(publicRelays, func(i, j int) bool { return candidateBetter(publicRelays[i], publicRelays[j]) })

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

	for _, p := range publicRelays {
		if len(out) >= maxTargets {
			break
		}
		out = append(out, p)
	}
	return out
}

// TrimAndRankCandidates enforces:
// 1) Favorites always pinned at top and protected from eviction;
// 2) Residential nodes prioritized ahead of datacenter/public-shared nodes;
// 3) Country diversity & non-cooldown active nodes ranked ahead of cooled-down nodes;
// 4) High-score datacenter nodes allowed to backfill remaining capacity and displaced by new residential nodes.
func TrimAndRankCandidates(entries []CandidateEntry, capacity int) []CandidateEntry {
	if capacity <= 0 {
		capacity = 72
	}
	var favs, homes, others []CandidateEntry
	for _, e := range entries {
		e.QualityScore = ComputeQualityScore(e)
		switch {
		case e.Favorite:
			favs = append(favs, e)
		case e.IPClass == IPClassResidential:
			homes = append(homes, e)
		default:
			others = append(others, e)
		}
	}

	sort.SliceStable(favs, func(i, j int) bool { return candidateBetter(favs[i], favs[j]) })
	sort.SliceStable(homes, func(i, j int) bool { return candidateBetter(homes[i], homes[j]) })
	sort.SliceStable(others, func(i, j int) bool { return candidateBetter(others[i], others[j]) })

	out := make([]CandidateEntry, 0, capacity)
	// Favorites are never evicted even if they exceed nominal capacity.
	out = append(out, favs...)
	for _, h := range homes {
		if len(out) >= capacity {
			break
		}
		out = append(out, h)
	}
	for _, o := range others {
		if len(out) >= capacity {
			break
		}
		out = append(out, o)
	}
	return out
}
