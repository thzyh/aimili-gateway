package api

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
)

// TrafficWindow summarizes host NIC RX/TX bytes over a rolling day window (1d or 7d).
type TrafficWindow struct {
	RXBytes     int64   `json:"rx_bytes"`
	TXBytes     int64   `json:"tx_bytes"`
	TotalBytes  int64   `json:"total_bytes"`
	Ratio       float64 `json:"ratio"`
	DaysCounted int     `json:"days_counted"`
}

// TrafficCycleSummary tracks current billing-cycle usage against the configured VPS monthly quota.
type TrafficCycleSummary struct {
	BillingMode     string  `json:"billing_mode"` // "bidirectional" | "outbound"
	QuotaGB         int     `json:"quota_gb"`     // 0 = unlimited
	ResetDay        int     `json:"reset_day"`    // 1..28
	CycleStart      string  `json:"cycle_start"`  // YYYY-MM-DD (UTC)
	RXBytes         int64   `json:"rx_bytes"`
	TXBytes         int64   `json:"tx_bytes"`
	UsedBytes       int64   `json:"used_bytes"`
	RemainingBytes  int64   `json:"remaining_bytes"` // -1 when QuotaGB == 0
	UsedPercent     float64 `json:"used_percent"`
	EstMonthlyBytes int64   `json:"est_monthly_bytes"`
}

// HostTrafficSummary exposes live NIC throughput, 1d/7d real traffic, and billing-cycle quota state.
type HostTrafficSummary struct {
	Available bool                    `json:"available"`
	Iface     string                  `json:"iface,omitempty"`
	RXKBps    float64                 `json:"rx_kbps"`
	TXKBps    float64                 `json:"tx_kbps"`
	Day1      TrafficWindow           `json:"day1"`
	Day7      TrafficWindow           `json:"day7"`
	Cycle     TrafficCycleSummary     `json:"cycle"`
	Official  *OfficialTrafficSummary `json:"official,omitempty"`
}

// HostTrafficTracker samples Linux /proc/net/dev deltas and persists daily totals in SQLite
// so 1-day, 7-day, and monthly quota usage survive gateway restarts and VPS reboots.
type HostTrafficTracker struct {
	store        *store.Store
	nowFunc      func() time.Time
	readFn       func() (iface string, rx, tx int64, ok bool)
	httpClient   *http.Client
	evoxtBaseURL string

	mu            sync.Mutex
	iface         string
	hasBaseline   bool
	lastRX        int64
	lastTX        int64
	lastSampleAt  time.Time
	rxKBps        float64
	txKBps        float64
	lastPrunedDay string

	officialMu        sync.Mutex
	officialCache     *OfficialTrafficSummary
	officialFetchedAt time.Time
	officialFetching  bool
}

// NewHostTrafficTracker initializes a tracker bound to the store (nil-safe for tests).
func NewHostTrafficTracker(st *store.Store) *HostTrafficTracker {
	t := &HostTrafficTracker{
		store:   st,
		nowFunc: func() time.Time { return time.Now().UTC() },
		readFn:  readLinuxPrimaryNIC,
	}
	t.Sample(context.Background())
	return t
}

// Sample reads the primary public NIC counter, updates live kB/s rate, and persists any delta.
func (t *HostTrafficTracker) Sample(ctx context.Context) {
	if t == nil || t.readFn == nil {
		return
	}
	iface, rx, tx, ok := t.readFn()
	if !ok {
		return
	}
	now := t.nowFunc().UTC()

	var deltaRX, deltaTX int64
	t.mu.Lock()
	t.iface = iface
	if t.hasBaseline {
		dt := now.Sub(t.lastSampleAt).Seconds()
		if rx >= t.lastRX {
			deltaRX = rx - t.lastRX
		}
		if tx >= t.lastTX {
			deltaTX = tx - t.lastTX
		}
		if dt >= 1.0 {
			t.rxKBps = round1(float64(deltaRX) / dt / 1024.0)
			t.txKBps = round1(float64(deltaTX) / dt / 1024.0)
		}
	}
	t.hasBaseline = true
	t.lastRX = rx
	t.lastTX = tx
	t.lastSampleAt = now
	needPrune := t.lastPrunedDay != now.Format("2006-01-02")
	if needPrune {
		t.lastPrunedDay = now.Format("2006-01-02")
	}
	t.mu.Unlock()

	if t.store != nil {
		if deltaRX > 0 || deltaTX > 0 {
			_ = t.store.AddV2HostTrafficDelta(ctx, now.Format("2006-01-02"), deltaRX, deltaTX, now)
		}
		if needPrune {
			_ = t.store.PruneV2HostTrafficBefore(ctx, now.AddDate(0, 0, -90).Format("2006-01-02"))
		}
	}
}

// Snapshot aggregates 1-day, 7-day, and billing-cycle usage + remaining quota.
func (t *HostTrafficTracker) Snapshot(ctx context.Context) HostTrafficSummary {
	if t == nil {
		return HostTrafficSummary{}
	}
	now := t.nowFunc().UTC()
	t.mu.Lock()
	stale := !t.hasBaseline || now.Sub(t.lastSampleAt) >= 15*time.Second
	t.mu.Unlock()
	if stale {
		t.Sample(ctx)
	}

	t.mu.Lock()
	avail := t.hasBaseline
	iface := t.iface
	rxKBps := t.rxKBps
	txKBps := t.txKBps
	t.mu.Unlock()

	quotaGB := 500
	billingMode := "bidirectional"
	resetDay := 1
	var officialCfg OfficialTrafficConfig
	if t.store != nil {
		if cfg, err := t.store.GetV2RouterSettings(ctx); err == nil {
			quotaGB = cfg.TrafficQuotaGB
			if cfg.TrafficBillingMode == "outbound" || cfg.TrafficBillingMode == "bidirectional" {
				billingMode = cfg.TrafficBillingMode
			}
			if cfg.TrafficResetDay >= 1 && cfg.TrafficResetDay <= 28 {
				resetDay = cfg.TrafficResetDay
			}
			officialCfg = OfficialTrafficConfig{
				Provider:   strings.ToLower(strings.TrimSpace(cfg.VPSAPIProvider)),
				Username:   strings.TrimSpace(cfg.VPSAPIUsername),
				PublicKey:  strings.TrimSpace(cfg.VPSAPIPublicKey),
				PrivateKey: strings.TrimSpace(cfg.VPSAPIPrivateKey),
				ServerID:   strings.TrimSpace(cfg.VPSAPIServerID),
			}
		}
	}

	todayStr := now.Format("2006-01-02")
	day7Start := now.AddDate(0, 0, -6).Format("2006-01-02")
	cycleStartDt := computeCycleStartDate(now, resetDay)
	cycleStartStr := cycleStartDt.Format("2006-01-02")

	earliest := day7Start
	if cycleStartStr < earliest {
		earliest = cycleStartStr
	}

	var rows []store.V2HostTrafficDay
	if t.store != nil {
		if list, err := t.store.ListV2HostTrafficSince(ctx, earliest); err == nil {
			rows = list
			if len(rows) > 0 {
				avail = true
			}
		}
	}

	var d1RX, d1TX int64
	var d7RX, d7TX int64
	d7Days := 0
	var cycRX, cycTX int64

	for _, r := range rows {
		if r.Day == todayStr {
			d1RX += r.RXBytes
			d1TX += r.TXBytes
		}
		if r.Day >= day7Start {
			d7RX += r.RXBytes
			d7TX += r.TXBytes
			if r.RXBytes > 0 || r.TXBytes > 0 {
				d7Days++
			}
		}
		if r.Day >= cycleStartStr {
			cycRX += r.RXBytes
			cycTX += r.TXBytes
		}
	}

	usedBytes := cycRX + cycTX
	if billingMode == "outbound" {
		usedBytes = cycTX
	}
	var remainingBytes int64 = -1
	var usedPct float64
	if quotaGB > 0 {
		quotaBytes := int64(quotaGB) * 1000 * 1000 * 1000 // VPS vendors bill decimal GB (10^9)
		if quotaBytes > usedBytes {
			remainingBytes = quotaBytes - usedBytes
		} else {
			remainingBytes = 0
		}
		usedPct = round1(float64(usedBytes) / float64(quotaBytes) * 100.0)
	}

	// Estimate 30-day usage using the 7-day rolling window (or elapsed hours today if only 1 day recorded).
	var estMonthly int64
	d7Billable := d7RX + d7TX
	if billingMode == "outbound" {
		d7Billable = d7TX
	}
	if d7Days >= 2 {
		// Partial today counts as elapsed fraction of current day so estimate stays accurate.
		elapsedToday := now.Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)).Hours() / 24.0
		if elapsedToday < 0.05 {
			elapsedToday = 0.05
		}
		effectiveDays := float64(d7Days-1) + elapsedToday
		estMonthly = int64(float64(d7Billable) / effectiveDays * 30.0)
	} else if d7Billable > 0 {
		elapsedToday := now.Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)).Hours() / 24.0
		if elapsedToday < 0.1 {
			elapsedToday = 0.1
		}
		estMonthly = int64(float64(d7Billable) / elapsedToday * 30.0)
	}

	return HostTrafficSummary{
		Available: avail,
		Iface:     iface,
		RXKBps:    rxKBps,
		TXKBps:    txKBps,
		Day1: TrafficWindow{
			RXBytes:     d1RX,
			TXBytes:     d1TX,
			TotalBytes:  d1RX + d1TX,
			Ratio:       computeTrafficRatio(d1RX, d1TX),
			DaysCounted: 1,
		},
		Day7: TrafficWindow{
			RXBytes:     d7RX,
			TXBytes:     d7TX,
			TotalBytes:  d7RX + d7TX,
			Ratio:       computeTrafficRatio(d7RX, d7TX),
			DaysCounted: d7Days,
		},
		Cycle: TrafficCycleSummary{
			BillingMode:     billingMode,
			QuotaGB:         quotaGB,
			ResetDay:        resetDay,
			CycleStart:      cycleStartStr,
			RXBytes:         cycRX,
			TXBytes:         cycTX,
			UsedBytes:       usedBytes,
			RemainingBytes:  remainingBytes,
			UsedPercent:     usedPct,
			EstMonthlyBytes: estMonthly,
		},
		Official: t.getOfficialSnapshot(officialCfg, now),
	}
}

func (t *HostTrafficTracker) fallbackPublicHost(ctx context.Context) string {
	if t == nil || t.store == nil {
		return ""
	}
	subCfg, ok, err := t.store.GetV2SubscriptionConfig(ctx)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(subCfg.PublicHost)
}

func (t *HostTrafficTracker) getOfficialSnapshot(cfg OfficialTrafficConfig, now time.Time) *OfficialTrafficSummary {
	if t == nil || cfg.Provider == "" {
		return nil
	}
	t.officialMu.Lock()
	var cachedCopy *OfficialTrafficSummary
	if t.officialCache != nil && t.officialCache.Provider == cfg.Provider {
		cp := *t.officialCache
		cachedCopy = &cp
	}
	ttl := officialTrafficTTL
	if cachedCopy != nil && !cachedCopy.Available {
		ttl = officialTrafficErrTTL
	}
	needFetch := !t.officialFetching && (cachedCopy == nil || now.Sub(t.officialFetchedAt) >= ttl)
	if needFetch {
		t.officialFetching = true
	}
	t.officialMu.Unlock()

	if needFetch {
		go func(c OfficialTrafficConfig) {
			fetchCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			res := t.fetchOfficial(fetchCtx, c)
			t.officialMu.Lock()
			t.officialCache = &res
			t.officialFetchedAt = t.nowFunc().UTC()
			t.officialFetching = false
			t.officialMu.Unlock()
		}(cfg)
	}
	if cachedCopy != nil {
		return cachedCopy
	}
	return &OfficialTrafficSummary{
		Configured:    true,
		Available:     false,
		Provider:      cfg.Provider,
		ProviderLabel: vpsProviderLabel(cfg.Provider),
	}
}

func (t *HostTrafficTracker) fetchOfficial(ctx context.Context, cfg OfficialTrafficConfig) OfficialTrafficSummary {
	now := t.nowFunc().UTC()
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "evoxt":
		return fetchEvoxtOfficialTraffic(ctx, t.httpClient, t.evoxtBaseURL, cfg, t.fallbackPublicHost(ctx), now)
	default:
		return OfficialTrafficSummary{
			Configured:    cfg.Provider != "",
			Provider:      cfg.Provider,
			ProviderLabel: vpsProviderLabel(cfg.Provider),
			Error:         "暂不支持该 VPS 官方流量统计接口",
		}
	}
}

// InvalidateOfficialCache drops cached provider telemetry after settings change.
func (t *HostTrafficTracker) InvalidateOfficialCache() {
	if t == nil {
		return
	}
	t.officialMu.Lock()
	t.officialCache = nil
	t.officialFetchedAt = time.Time{}
	t.officialMu.Unlock()
}

// TestOfficialTraffic queries the provider API synchronously and updates cache when cacheResult is true.
func (t *HostTrafficTracker) TestOfficialTraffic(ctx context.Context, cfg OfficialTrafficConfig, cacheResult bool) OfficialTrafficSummary {
	if t == nil {
		return OfficialTrafficSummary{Error: "流量统计模块未初始化"}
	}
	res := t.fetchOfficial(ctx, cfg)
	if cacheResult && cfg.Provider != "" {
		t.officialMu.Lock()
		cp := res
		t.officialCache = &cp
		t.officialFetchedAt = t.nowFunc().UTC()
		t.officialMu.Unlock()
	}
	return res
}

// RefreshOfficialFromStore reloads saved VPS API credentials and updates the official traffic cache synchronously.
func (t *HostTrafficTracker) RefreshOfficialFromStore(ctx context.Context) {
	if t == nil || t.store == nil {
		return
	}
	cfg, err := t.store.GetV2RouterSettings(ctx)
	if err != nil {
		return
	}
	prov := strings.ToLower(strings.TrimSpace(cfg.VPSAPIProvider))
	if prov == "" {
		t.InvalidateOfficialCache()
		return
	}
	_ = t.TestOfficialTraffic(ctx, OfficialTrafficConfig{
		Provider:   prov,
		Username:   strings.TrimSpace(cfg.VPSAPIUsername),
		PublicKey:  strings.TrimSpace(cfg.VPSAPIPublicKey),
		PrivateKey: strings.TrimSpace(cfg.VPSAPIPrivateKey),
		ServerID:   strings.TrimSpace(cfg.VPSAPIServerID),
	}, true)
}

func computeCycleStartDate(now time.Time, resetDay int) time.Time {
	if resetDay < 1 || resetDay > 28 {
		resetDay = 1
	}
	y, m, d := now.UTC().Date()
	if d >= resetDay {
		return time.Date(y, m, resetDay, 0, 0, 0, 0, time.UTC)
	}
	prev := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	return time.Date(prev.Year(), prev.Month(), resetDay, 0, 0, 0, 0, time.UTC)
}

// ComputeNextResetTime returns the next billing-cycle reset timestamp (UTC midnight) after now.
func ComputeNextResetTime(now time.Time, resetDay int) time.Time {
	start := computeCycleStartDate(now, resetDay)
	next := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
	return time.Date(next.Year(), next.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
}

// FormatSubscriptionUserinfo builds a standard Subscription-Userinfo header value
// (compatible with Clash Verge / Mihomo / v2rayN / Shadowrocket) showing real VPS used/remaining
// quota and next reset date. Prefers official VPS API figures (e.g. Evoxt) when available.
func FormatSubscriptionUserinfo(ht HostTrafficSummary, now time.Time) string {
	const gib = float64(1 << 30)
	var upload, download, total, expire int64

	if ht.Official != nil && ht.Official.Available {
		usedBytes := int64(math.Round(ht.Official.UsedGB * gib))
		if usedBytes < 0 {
			usedBytes = 0
		}
		if ht.Official.QuotaGB > 0 {
			total = int64(math.Round(ht.Official.QuotaGB * gib))
		}
		// Split upload/download proportionally using local NIC ratio while keeping upload+download == usedBytes.
		localTotal := ht.Cycle.RXBytes + ht.Cycle.TXBytes
		if localTotal > 0 && ht.Cycle.TXBytes > 0 {
			upload = int64(math.Round(float64(usedBytes) * (float64(ht.Cycle.TXBytes) / float64(localTotal))))
			if upload > usedBytes {
				upload = usedBytes
			}
			download = usedBytes - upload
		} else {
			download = usedBytes
		}
		if dt, err := time.Parse("2006-01-02", strings.TrimSpace(ht.Official.NextResetDate)); err == nil {
			expire = time.Date(dt.Year(), dt.Month(), dt.Day(), 23, 59, 59, 0, time.UTC).Unix()
		} else {
			expire = ComputeNextResetTime(now, ht.Cycle.ResetDay).Unix()
		}
	} else if ht.Available {
		if ht.Cycle.BillingMode == "outbound" {
			upload = ht.Cycle.TXBytes
			download = 0
		} else {
			upload = ht.Cycle.TXBytes
			download = ht.Cycle.RXBytes
		}
		if upload < 0 {
			upload = 0
		}
		if download < 0 {
			download = 0
		}
		if ht.Cycle.QuotaGB > 0 {
			total = int64(ht.Cycle.QuotaGB) * 1_000_000_000
		}
		expire = ComputeNextResetTime(now, ht.Cycle.ResetDay).Unix()
	} else {
		return ""
	}

	parts := []string{
		fmt.Sprintf("upload=%d", upload),
		fmt.Sprintf("download=%d", download),
	}
	if total > 0 {
		parts = append(parts, fmt.Sprintf("total=%d", total))
	}
	if expire > 0 {
		parts = append(parts, fmt.Sprintf("expire=%d", expire))
	}
	return strings.Join(parts, "; ")
}

func computeTrafficRatio(rx, tx int64) float64 {
	if tx <= 0 {
		return 0
	}
	r := float64(rx) / float64(tx)
	return math.Round(r*100) / 100
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func readLinuxPrimaryNIC() (string, int64, int64, bool) {
	if runtime.GOOS != "linux" {
		return "", 0, 0, false
	}
	primary := detectDefaultRouteIface()
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return "", 0, 0, false
	}
	defer f.Close()

	var fallbackIface string
	var fallbackRX, fallbackTX int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		iface := strings.TrimSpace(line[:colon])
		if isVirtualOrLoopbackIface(iface) {
			continue
		}
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseInt(fields[0], 10, 64)
		tx, err2 := strconv.ParseInt(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		if primary != "" && iface == primary {
			return iface, rx, tx, true
		}
		if fallbackIface == "" {
			fallbackIface = iface
			fallbackRX = rx
			fallbackTX = tx
		}
	}
	if fallbackIface != "" {
		return fallbackIface, fallbackRX, fallbackTX, true
	}
	return "", 0, 0, false
}

func detectDefaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[1] == "00000000" {
			return fields[0]
		}
	}
	return ""
}

// SampleHostTraffic triggers a host NIC delta sample and SQLite persistence flush.
func (s *Server) SampleHostTraffic(ctx context.Context) {
	if s != nil && s.hostTraffic != nil {
		s.hostTraffic.Sample(ctx)
	}
}

func isVirtualOrLoopbackIface(name string) bool {
	if name == "" || name == "lo" {
		return true
	}
	for _, p := range []string{"docker", "veth", "br-", "virbr", "wg", "tun", "tap"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
