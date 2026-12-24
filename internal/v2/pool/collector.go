package pool

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// DefaultSources lists the official VPN Gate CSV API plus a jsDelivr HTTPS mirror fallback.
var DefaultSources = []string{
	"https://www.vpngate.net/api/iphone/",
	"https://cdn.jsdelivr.net/gh/vpngate-mirror/vpngate-csv@main/iphone.csv",
}

// RawVPNGateRow represents a parsed row from VPN Gate's CSV feed.
type RawVPNGateRow struct {
	NodeID       string
	HostName     string
	IP           string
	Score        int64
	PingMs       int
	SpeedBps     int64
	CountryLong  string
	CountryShort string
	Sessions     int
	UptimeMs     int64
	Operator     string
	OVPNConfig   string
	OVPNProto    string
	OVPNPort     int
	IsPublicVPN  bool
}

// Collector fetches VPN Gate CSV feeds with multi-source fallback.
type Collector struct {
	Sources []string
	Client  *http.Client
}

// NewCollector creates a multi-source VPN Gate collector.
func NewCollector(sources []string, client *http.Client) *Collector {
	if len(sources) == 0 {
		sources = append([]string(nil), DefaultSources...)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &Collector{Sources: sources, Client: client}
}

// Fetch tries each source in order and returns the first non-empty parsed node list.
func (c *Collector) Fetch(ctx context.Context) ([]RawVPNGateRow, string, error) {
	var errs []string
	for _, src := range c.Sources {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", src, err))
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; aimili-gateway/v2)")
		resp, err := c.Client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", src, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			errs = append(errs, fmt.Sprintf("%s: read: %v", src, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("%s: http %d", src, resp.StatusCode))
			continue
		}
		rows := ParseVPNGateCSV(string(body))
		if len(rows) > 0 {
			return rows, src, nil
		}
		errs = append(errs, fmt.Sprintf("%s: parsed 0 valid nodes", src))
	}
	return nil, "", fmt.Errorf("all vpngate sources failed: %s", strings.Join(errs, "; "))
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
