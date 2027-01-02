package pool

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// DefaultSources lists all built-in VPN Gate CSV endpoints (official + verified community remote snapshots).
var DefaultSources = []string{
	"https://www.vpngate.net/api/iphone/",
	"http://www.vpngate.net/api/iphone/",
	"https://openmili.github.io/aimili-vpngate/vpngate.csv",
	"https://cdn.jsdelivr.net/gh/GeorgeXie2333/vpngate-list-mirror@main/data/vpngate.csv",
	"https://raw.githubusercontent.com/GeorgeXie2333/vpngate-list-mirror/main/data/vpngate.csv",
}

// DefaultSourceGroups organizes DefaultSources into independent remote vantages.
// Each group tries its primary URL first and falls back to its mirror URL only on failure,
// while distinct groups run concurrently and merge deduplicated IPs to break past VPN Gate's
// ~98-node per-IP sampling cap.
var DefaultSourceGroups = [][]string{
	{
		"https://www.vpngate.net/api/iphone/",
		"http://www.vpngate.net/api/iphone/",
	},
	{
		"https://openmili.github.io/aimili-vpngate/vpngate.csv",
	},
	{
		"https://cdn.jsdelivr.net/gh/GeorgeXie2333/vpngate-list-mirror@main/data/vpngate.csv",
		"https://raw.githubusercontent.com/GeorgeXie2333/vpngate-list-mirror/main/data/vpngate.csv",
	},
}

// RawVPNGateRow represents a parsed row from VPN Gate's CSV feed.
type RawVPNGateRow struct {
	NodeID       string `json:"node_id"`
	HostName     string `json:"host_name"`
	IP           string `json:"ip"`
	Score        int64  `json:"score"`
	PingMs       int    `json:"ping_ms"`
	SpeedBps     int64  `json:"speed_bps"`
	CountryLong  string `json:"country_long"`
	CountryShort string `json:"country_short"`
	Sessions     int    `json:"sessions"`
	UptimeMs     int64  `json:"uptime_ms"`
	TotalTraffic int64  `json:"total_traffic,omitempty"`
	Operator     string `json:"operator,omitempty"`
	OVPNConfig   string `json:"ovpn_config"`
	OVPNProto    string `json:"ovpn_proto"`
	OVPNPort     int    `json:"ovpn_port"`
	IsPublicVPN  bool   `json:"is_public_vpn"`
}

// Collector fetches VPN Gate CSV feeds with concurrent multi-vantage merging, optional bonus
// sampling via an already-active residential tunnel, partial-stream salvage, and disaster fallback.
type Collector struct {
	Sources              []string
	SourceGroups         [][]string
	Client               *http.Client
	PerSourceTimeout     time.Duration
	MirrorTimeout        time.Duration
	TunnelBonusTimeout   time.Duration
	EnableTunnelSampling bool
	FallbackDialContext  func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewCollector creates a multi-vantage VPN Gate collector.
// Note: official www.vpngate.net may throttle uncompressed 1.3 MB CSV responses (~25-27s on some links),
// so default client/per-source timeout comfortably exceeds 20s while mirror/bonus fetches stay bounded.
func NewCollector(sources []string, client *http.Client) *Collector {
	var groups [][]string
	if len(sources) == 0 {
		sources = append([]string(nil), DefaultSources...)
		groups = make([][]string, len(DefaultSourceGroups))
		for i, g := range DefaultSourceGroups {
			groups[i] = append([]string(nil), g...)
		}
	} else {
		groups = make([][]string, 0, len(sources))
		for _, s := range sources {
			if strings.TrimSpace(s) != "" {
				groups = append(groups, []string{s})
			}
		}
	}
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	return &Collector{
		Sources:              sources,
		SourceGroups:         groups,
		Client:               client,
		PerSourceTimeout:     38 * time.Second,
		MirrorTimeout:        12 * time.Second,
		TunnelBonusTimeout:   18 * time.Second,
		EnableTunnelSampling: true,
	}
}

func (c *Collector) effectiveGroups() [][]string {
	if len(c.SourceGroups) > 0 {
		return c.SourceGroups
	}
	if len(c.Sources) == 0 {
		return DefaultSourceGroups
	}
	groups := make([][]string, 0, len(c.Sources))
	for _, s := range c.Sources {
		if strings.TrimSpace(s) != "" {
			groups = append(groups, []string{s})
		}
	}
	return groups
}

type groupFetchResult struct {
	rows       []RawVPNGateRow
	src        string
	salvaged   []RawVPNGateRow
	salvageSrc string
	errs       []string
}

// Fetch runs all configured vantage groups concurrently (plus an optional bonus official fetch
// through an active residential exit tunnel) and merges deduplicated IPs in priority order
// (Official Direct -> Tunnel Vantage -> Remote Snapshots) so fresher official metadata always wins.
func (c *Collector) Fetch(ctx context.Context) ([]RawVPNGateRow, string, error) {
	groups := c.effectiveGroups()
	if len(groups) == 0 {
		return nil, "", fmt.Errorf("no vpngate sources configured")
	}

	// Slot layout: [0] = group 0 (official direct), [1] = optional tunnel bonus, [2..] = remaining groups.
	wantTunnelBonus := c.EnableTunnelSampling && c.FallbackDialContext != nil && len(groups[0]) > 0
	totalSlots := len(groups)
	if wantTunnelBonus {
		totalSlots++
	}
	results := make([]groupFetchResult, totalSlots)

	var wg sync.WaitGroup
	for gi, g := range groups {
		slotIdx := gi
		if wantTunnelBonus && gi > 0 {
			slotIdx = gi + 1
		}
		timeout := c.PerSourceTimeout
		if gi > 0 && c.MirrorTimeout > 0 {
			timeout = c.MirrorTimeout
		}
		wg.Add(1)
		go func(idx int, urls []string, perTO time.Duration) {
			defer wg.Done()
			rows, src, salvaged, salvageSrc, errs := c.trySourcesWithTimeout(ctx, c.Client, urls, perTO)
			results[idx] = groupFetchResult{
				rows:       rows,
				src:        src,
				salvaged:   salvaged,
				salvageSrc: salvageSrc,
				errs:       errs,
			}
		}(slotIdx, g, timeout)
	}

	if wantTunnelBonus {
		wg.Add(1)
		go func(urls []string) {
			defer wg.Done()
			bonusTO := c.TunnelBonusTimeout
			if bonusTO <= 0 {
				bonusTO = 18 * time.Second
			}
			bctx, cancel := context.WithTimeout(ctx, bonusTO)
			defer cancel()
			tr := &http.Transport{
				DialContext:       c.FallbackDialContext,
				DisableKeepAlives: true,
			}
			defer tr.CloseIdleConnections()
			tunClient := &http.Client{
				Transport: tr,
				Timeout:   bonusTO,
			}
			// Only try the primary official URL over the bonus tunnel to stay fast and low-overhead.
			rows, src, salvaged, salvageSrc, errs := c.trySourcesWithTimeout(bctx, tunClient, urls[:1], bonusTO)
			if src != "" {
				src = "tunnel:" + src
			}
			if salvageSrc != "" {
				salvageSrc = "tunnel:" + salvageSrc
			}
			results[1] = groupFetchResult{
				rows:       rows,
				src:        src,
				salvaged:   salvaged,
				salvageSrc: salvageSrc,
				errs:       errs,
			}
		}(groups[0])
	}

	wg.Wait()

	merged, srcs, bestSalvaged, salvageSrc, errs := mergeGroupResults(results)
	if len(merged) > 0 {
		return merged, formatMergedSourceLabel(srcs), nil
	}

	// Disaster recovery: if all direct groups failed and tunnel bonus wasn't active (or failed on primary only),
	// retry all configured URLs sequentially through an active residential exit tunnel.
	if c.FallbackDialContext != nil && ctx.Err() == nil {
		tr := &http.Transport{
			DialContext:       c.FallbackDialContext,
			DisableKeepAlives: true,
		}
		defer tr.CloseIdleConnections()
		tunClient := &http.Client{
			Transport: tr,
			Timeout:   35 * time.Second,
		}
		allURLs := flattenGroups(groups)
		tRows, tSrc, tSalvaged, tSalvageSrc, tErrs := c.trySourcesWithTimeout(ctx, tunClient, allURLs, 30*time.Second)
		if len(tRows) > 0 {
			return tRows, "tunnel:" + tSrc, nil
		}
		if len(tSalvaged) > len(bestSalvaged) {
			bestSalvaged = tSalvaged
			salvageSrc = "tunnel:" + tSalvageSrc
		}
		errs = append(errs, tErrs...)
	}

	if len(bestSalvaged) >= 10 {
		return bestSalvaged, salvageSrc + "#partial", nil
	}
	return nil, "", fmt.Errorf("all vpngate sources failed: %s", strings.Join(errs, "; "))
}

// FetchPrimary performs a lightweight single-source fetch (stopping on the first healthy source),
// used by high-frequency 5-minute session-count refreshes to avoid unnecessary bandwidth overhead.
func (c *Collector) FetchPrimary(ctx context.Context) ([]RawVPNGateRow, string, error) {
	allURLs := flattenGroups(c.effectiveGroups())
	rows, src, salvaged, salvageSrc, errs := c.trySourcesWithTimeout(ctx, c.Client, allURLs, c.PerSourceTimeout)
	if len(rows) > 0 {
		return rows, src, nil
	}
	if c.FallbackDialContext != nil && ctx.Err() == nil {
		tr := &http.Transport{
			DialContext:       c.FallbackDialContext,
			DisableKeepAlives: true,
		}
		defer tr.CloseIdleConnections()
		tunClient := &http.Client{
			Transport: tr,
			Timeout:   35 * time.Second,
		}
		tRows, tSrc, tSalvaged, tSalvageSrc, tErrs := c.trySourcesWithTimeout(ctx, tunClient, allURLs, 30*time.Second)
		if len(tRows) > 0 {
			return tRows, "tunnel:" + tSrc, nil
		}
		if len(tSalvaged) > len(salvaged) {
			salvaged = tSalvaged
			salvageSrc = "tunnel:" + tSalvageSrc
		}
		errs = append(errs, tErrs...)
	}
	if len(salvaged) >= 10 {
		return salvaged, salvageSrc + "#partial", nil
	}
	return nil, "", fmt.Errorf("all vpngate sources failed: %s", strings.Join(errs, "; "))
}

func flattenGroups(groups [][]string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func mergeGroupResults(results []groupFetchResult) (
	merged []RawVPNGateRow, srcs []string,
	bestSalvaged []RawVPNGateRow, salvageSrc string,
	errs []string,
) {
	seenIP := make(map[string]bool, 384)
	for _, res := range results {
		if len(res.rows) > 0 {
			if res.src != "" {
				srcs = append(srcs, res.src)
			}
			for _, row := range res.rows {
				if row.IP == "" || seenIP[row.IP] {
					continue
				}
				seenIP[row.IP] = true
				merged = append(merged, row)
			}
		}
		if len(res.salvaged) > len(bestSalvaged) {
			bestSalvaged = res.salvaged
			salvageSrc = res.salvageSrc
		}
		errs = append(errs, res.errs...)
	}
	return merged, srcs, bestSalvaged, salvageSrc, errs
}

func formatMergedSourceLabel(srcs []string) string {
	if len(srcs) == 0 {
		return ""
	}
	if len(srcs) == 1 {
		return srcs[0]
	}
	return strings.Join(srcs, " + ")
}

func (c *Collector) trySourcesWithTimeout(ctx context.Context, client *http.Client, sources []string, perTimeout time.Duration) (
	fullRows []RawVPNGateRow, fullSrc string,
	bestSalvaged []RawVPNGateRow, salvageSrc string,
	errs []string,
) {
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	if perTimeout <= 0 {
		perTimeout = 38 * time.Second
	}

	for _, src := range sources {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err().Error())
			break
		}
		sctx, cancel := context.WithTimeout(ctx, perTimeout)
		req, err := http.NewRequestWithContext(sctx, http.MethodGet, src, nil)
		if err != nil {
			cancel()
			errs = append(errs, fmt.Sprintf("%s: %v", src, err))
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; aimili-gateway/v2)")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			errs = append(errs, fmt.Sprintf("%s: %v", src, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		cancel()

		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("%s: http %d", src, resp.StatusCode))
			continue
		}
		if rerr != nil {
			// Salvage complete newline-terminated CSV rows already downloaded before timeout/reset.
			if idx := strings.LastIndexByte(string(body), '\n'); idx > 0 {
				partial := ParseVPNGateCSV(string(body[:idx]))
				if len(partial) > len(bestSalvaged) {
					bestSalvaged = partial
					salvageSrc = src
				}
			}
			errs = append(errs, fmt.Sprintf("%s: read: %v (salvaged=%d)", src, rerr, len(bestSalvaged)))
			continue
		}

		rows := ParseVPNGateCSV(string(body))
		if len(rows) > 0 {
			return rows, src, bestSalvaged, salvageSrc, errs
		}
		errs = append(errs, fmt.Sprintf("%s: parsed 0 valid nodes", src))
	}
	return nil, "", bestSalvaged, salvageSrc, errs
}

// ParseVPNGateCSV parses the official VPN Gate iphone CSV format into deduplicated rows.
func ParseVPNGateCSV(raw string) []RawVPNGateRow {
	var out []RawVPNGateRow
	seenIP := make(map[string]bool)

	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 256*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "*") || strings.HasPrefix(line, "#") {
			continue
		}
		r := csv.NewReader(strings.NewReader(line))
		r.FieldsPerRecord = -1
		rec, err := r.Read()
		if err != nil || len(rec) < 15 {
			continue
		}
		ip := strings.TrimSpace(rec[1])
		if ip == "" || seenIP[ip] {
			continue
		}
		ovpnBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rec[14]))
		if err != nil || len(ovpnBytes) < 64 {
			continue
		}
		seenIP[ip] = true
		hostName := strings.TrimSpace(rec[0])
		score, _ := strconv.ParseInt(strings.TrimSpace(rec[2]), 10, 64)
		ping, _ := strconv.Atoi(strings.TrimSpace(rec[3]))
		speed, _ := strconv.ParseInt(strings.TrimSpace(rec[4]), 10, 64)
		sessions, _ := strconv.Atoi(strings.TrimSpace(rec[7]))
		uptime, _ := strconv.ParseInt(strings.TrimSpace(rec[8]), 10, 64)
		totalTraffic, _ := strconv.ParseInt(strings.TrimSpace(rec[10]), 10, 64)
		ovpnText := string(ovpnBytes)
		proto, port := tunnel.ExtractOVPNRemote(ovpnText)

		row := RawVPNGateRow{
			NodeID:       ip,
			HostName:     hostName,
			IP:           ip,
			Score:        score,
			PingMs:       ping,
			SpeedBps:     speed,
			CountryLong:  strings.TrimSpace(rec[5]),
			CountryShort: strings.ToUpper(strings.TrimSpace(rec[6])),
			Sessions:     sessions,
			UptimeMs:     uptime,
			TotalTraffic: totalTraffic,
			Operator:     strings.TrimSpace(rec[12]),
			OVPNConfig:   ovpnText,
			OVPNProto:    proto,
			OVPNPort:     port,
			IsPublicVPN:  IsPublicSharedHost(hostName),
		}
		out = append(out, row)
	}
	return out
}

// IsPublicSharedHost flags Tsukuba university shared relays (`public-vpn-*`) for hard deprioritization.
func IsPublicSharedHost(hostName string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(hostName)), "public-vpn-")
}
