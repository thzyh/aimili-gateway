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
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// DefaultSources lists official VPN Gate CSV endpoints (HTTPS first, HTTP fallback) followed by
// verified hourly GitHub/jsDelivr CSV snapshot mirrors.
var DefaultSources = []string{
	"https://www.vpngate.net/api/iphone/",
	"http://www.vpngate.net/api/iphone/",
	"https://raw.githubusercontent.com/GeorgeXie2333/vpngate-list-mirror/main/data/vpngate.csv",
	"https://cdn.jsdelivr.net/gh/GeorgeXie2333/vpngate-list-mirror@main/data/vpngate.csv",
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
	Operator     string `json:"operator,omitempty"`
	OVPNConfig   string `json:"ovpn_config"`
	OVPNProto    string `json:"ovpn_proto"`
	OVPNPort     int    `json:"ovpn_port"`
	IsPublicVPN  bool   `json:"is_public_vpn"`
}

// Collector fetches VPN Gate CSV feeds with multi-source fallback, partial-stream salvage,
// and optional fallback dialing through an already-active residential tunnel.
type Collector struct {
	Sources             []string
	Client              *http.Client
	PerSourceTimeout    time.Duration
	FallbackDialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewCollector creates a multi-source VPN Gate collector.
// Note: official www.vpngate.net throttles uncompressed 1.3 MB CSV responses to ~50 KB/s (~25-27s),
// so default client/per-source timeout must comfortably exceed 20s.
func NewCollector(sources []string, client *http.Client) *Collector {
	if len(sources) == 0 {
		sources = append([]string(nil), DefaultSources...)
	}
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	return &Collector{
		Sources:          sources,
		Client:           client,
		PerSourceTimeout: 38 * time.Second,
	}
}

// Fetch tries each configured source directly, salvaging partial CSV rows if later sources also fail,
// and falls back to fetching through an active residential exit tunnel when direct datacenter access fails.
func (c *Collector) Fetch(ctx context.Context) ([]RawVPNGateRow, string, error) {
	rows, src, salvaged, salvageSrc, errs := c.trySources(ctx, c.Client)
	if len(rows) > 0 {
		return rows, src, nil
	}

	// If direct datacenter access failed or was blocked, retry via an active residential exit tunnel.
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
		tRows, tSrc, tSalvaged, tSalvageSrc, tErrs := c.trySources(ctx, tunClient)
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

func (c *Collector) trySources(ctx context.Context, client *http.Client) (
	fullRows []RawVPNGateRow, fullSrc string,
	bestSalvaged []RawVPNGateRow, salvageSrc string,
	errs []string,
) {
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	perTimeout := c.PerSourceTimeout
	if perTimeout <= 0 {
		perTimeout = 38 * time.Second
	}

	for _, src := range c.Sources {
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
