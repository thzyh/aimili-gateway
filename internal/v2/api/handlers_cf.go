package api

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	cfCacheTTL        = 10 * time.Minute
	cfCIDRCacheTTL    = 24 * time.Hour
	cfSourceMaxBytes  = 64 * 1024
	cfSourceTimeout   = 6 * time.Second
	cfOfficialCIDRURL = "https://www.cloudflare.com/ips-v4"
)

// defaultCloudflareIPv4CIDRs mirrors https://www.cloudflare.com/ips-v4 as a reliable fallback.
var defaultCloudflareIPv4CIDRs = []string{
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
}

type cfPreferredSource struct {
	Name       string
	URL        string
	DefaultISP string // "ct", "cu", "cmcc", "speed", or "" (detect from tag)
}

var defaultCFPreferredSources = []cfPreferredSource{
	{
		Name:       "ip.164746.xyz",
		URL:        "https://addressesapi.090227.xyz/ip.164746.xyz",
		DefaultISP: "speed",
	},
	{
		Name:       "090227/电信",
		URL:        "https://090227.pages.dev/bestcf?isp=ct&ips=8",
		DefaultISP: "ct",
	},
	{
		Name:       "090227/联通",
		URL:        "https://090227.pages.dev/bestcf?isp=cu&ips=8",
		DefaultISP: "cu",
	},
	{
		Name:       "090227/移动",
		URL:        "https://090227.pages.dev/bestcf?isp=cmcc&ips=8",
		DefaultISP: "cmcc",
	},
	{
		Name:       "CloudFlareYes",
		URL:        "https://addressesapi.090227.xyz/CloudFlareYes",
		DefaultISP: "",
	},
}

type cfCuratedDomain struct {
	Host   string
	Source string
	Note   string
}

var defaultCFCuratedDomains = []cfCuratedDomain{
	{
		Host:   "cf.090227.xyz",
		Source: "090227 自动优选域名",
		Note:   "三网自动轮换官方边缘 IP，无需手动维护",
	},
	{
		Host:   "saas.sin.fan",
		Source: "CF SaaS 优选域名",
		Note:   "多地区 Anycast 稳定解析，适合长期挂机",
	},
	{
		Host:   "bestcf.030101.xyz",
		Source: "BestCF 自动优选域名",
		Note:   "定时更新三网最优 Cloudflare 官方 IP",
	},
	{
		Host:   "icook.hk",
		Source: "亚太常用 CF 优选域名",
		Note:   "亚太及大陆方向表现稳定，官方边缘直达",
	},
}

// CFPreferredItem represents a single official-CIDR-verified Cloudflare preferred IP or domain.
type CFPreferredItem struct {
	Address          string `json:"address"`
	Kind             string `json:"kind"` // "ip" | "domain"
	ISP              string `json:"isp"`  // "ct" | "cu" | "cmcc" | "speed" | "domain"
	ISPLabel         string `json:"isp_label"`
	Source           string `json:"source"`
	Metric           string `json:"metric,omitempty"`
	Note             string `json:"note,omitempty"`
	OfficialVerified bool   `json:"official_verified"`
}

// CFPreferredResponse is returned by GET /api/v2/cf/preferred-ips.
type CFPreferredResponse struct {
	Items         []CFPreferredItem `json:"items"`
	Domains       []CFPreferredItem `json:"domains"`
	TotalReturned int               `json:"total_returned"`
	FilteredNonCF int               `json:"filtered_non_cf"`
	SourcesOK     []string          `json:"sources_ok"`
	SourcesFailed []string          `json:"sources_failed,omitempty"`
	CIDRCount     int               `json:"cidr_count"`
	Cached        bool              `json:"cached"`
	FetchedAt     string            `json:"fetched_at"`
}

type cfPreferredState struct {
	mu           sync.Mutex
	cachedAt     time.Time
	snapshot     *CFPreferredResponse
	cidrsFetched time.Time
	cidrs        []*net.IPNet

	httpClient *http.Client
	sources    []cfPreferredSource
	cidrURL    string
	domains    []cfCuratedDomain
	lookupIPv4 func(ctx context.Context, host string) ([]net.IP, error)
}

func newCFPreferredState() *cfPreferredState {
	return &cfPreferredState{
		cidrs: parseIPv4CIDRs(defaultCloudflareIPv4CIDRs),
		httpClient: &http.Client{
			Timeout: cfSourceTimeout,
		},
		sources: defaultCFPreferredSources,
		cidrURL: cfOfficialCIDRURL,
		domains: defaultCFCuratedDomains,
		lookupIPv4: func(ctx context.Context, host string) ([]net.IP, error) {
			return net.DefaultResolver.LookupIP(ctx, "ip4", host)
		},
	}
}

func parseIPv4CIDRs(raw []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(s)
		if err != nil || ipNet == nil || ipNet.IP.To4() == nil {
			continue
		}
		out = append(out, ipNet)
	}
	return out
}

func isOfficialCloudflareIP(ip net.IP, cidrs []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	for _, n := range cidrs {
		if n.Contains(ip4) {
			return true
		}
	}
	return false
}

func cfISPLabel(isp string) string {
	switch isp {
	case "ct":
		return "电信"
	case "cu":
		return "联通"
	case "cmcc":
		return "移动"
	case "speed":
		return "三网测速榜"
	case "domain":
		return "优选域名"
	default:
		return "三网通用"
	}
}

var cfSpeedMetricRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(MB/s|Mbps|KB/s)`)

func parseCFSourceLines(body string, src cfPreferredSource, cidrs []*net.IPNet) (items []CFPreferredItem, filteredNonCF int) {
	seen := make(map[string]struct{})
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		addrPart := line
		tagPart := ""
		if idx := strings.Index(line, "#"); idx >= 0 {
			addrPart = strings.TrimSpace(line[:idx])
			tagPart = strings.TrimSpace(line[idx+1:])
		}
		// Strip optional :port or comma-separated fields.
		if idx := strings.IndexAny(addrPart, ", \t"); idx >= 0 {
			addrPart = strings.TrimSpace(addrPart[:idx])
		}
		host := addrPart
		if h, _, err := net.SplitHostPort(addrPart); err == nil {
			host = h
		} else if strings.Count(addrPart, ":") == 1 {
			host = strings.SplitN(addrPart, ":", 2)[0]
		}
		host = strings.TrimSpace(host)
		ip := net.ParseIP(host)
		if ip == nil || ip.To4() == nil {
			// Skip non-IP lines (e.g., promo domains embedded in bestcf list; curated domains are verified separately).
			continue
		}
		ipStr := ip.To4().String()
		if !isOfficialCloudflareIP(ip, cidrs) {
			filteredNonCF++
			continue
		}

		isp := src.DefaultISP
		if isp == "" {
			isp = detectCFISPFromTag(tagPart)
		}
		if isp == "" {
			isp = "speed"
		}

		key := isp + "|" + ipStr
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		metric := ""
		if m := cfSpeedMetricRe.FindStringSubmatch(tagPart); len(m) == 3 {
			metric = fmt.Sprintf("%s %s", m[1], m[2])
		}
		note := ""
		if metric != "" {
			note = "国内探针实测速率 " + metric
		} else {
			note = fmt.Sprintf("国内%s探针优选", cfISPLabel(isp))
		}

		items = append(items, CFPreferredItem{
			Address:          ipStr,
			Kind:             "ip",
			ISP:              isp,
			ISPLabel:         cfISPLabel(isp),
			Source:           src.Name,
			Metric:           metric,
			Note:             note,
			OfficialVerified: true,
		})
	}
	return items, filteredNonCF
}

func detectCFISPFromTag(tag string) string {
	upper := strings.ToUpper(tag)
	switch {
	case strings.Contains(upper, "CT") || strings.Contains(tag, "电信"):
		return "ct"
	case strings.Contains(upper, "CU") || strings.Contains(tag, "联通"):
		return "cu"
	case strings.Contains(upper, "CMCC") || strings.HasPrefix(upper, "CM-") || strings.Contains(upper, " CM") || strings.Contains(tag, "移动"):
		return "cmcc"
	default:
		return "speed"
	}
}

func (c *cfPreferredState) getCIDRs(ctx context.Context) []*net.IPNet {
	c.mu.Lock()
	if len(c.cidrs) > 0 && !c.cidrsFetched.IsZero() && time.Since(c.cidrsFetched) < cfCIDRCacheTTL {
		out := c.cidrs
		c.mu.Unlock()
		return out
	}
	fallback := c.cidrs
	url := c.cidrURL
	client := c.httpClient
	c.mu.Unlock()

	if url != "" {
		reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
		if err == nil {
			req.Header.Set("User-Agent", "Aimili-Gateway/2.3")
			resp, err := client.Do(req)
			if err == nil {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, cfSourceMaxBytes))
				_ = resp.Body.Close()
				if readErr == nil && resp.StatusCode == http.StatusOK {
					parsed := parseIPv4CIDRs(strings.Split(string(body), "\n"))
					if len(parsed) >= 10 {
						c.mu.Lock()
						c.cidrs = parsed
						c.cidrsFetched = time.Now().UTC()
						c.mu.Unlock()
						return parsed
					}
				}
			}
		}
	}
	if len(fallback) == 0 {
		fallback = parseIPv4CIDRs(defaultCloudflareIPv4CIDRs)
	}
	return fallback
}

func (c *cfPreferredState) fetchSnapshot(ctx context.Context, forceRefresh bool) CFPreferredResponse {
	c.mu.Lock()
	if !forceRefresh && c.snapshot != nil && time.Since(c.cachedAt) < cfCacheTTL {
		snap := *c.snapshot
		snap.Cached = true
		c.mu.Unlock()
		return snap
	}
	sources := c.sources
	domains := c.domains
	client := c.httpClient
	lookup := c.lookupIPv4
	c.mu.Unlock()

	cidrs := c.getCIDRs(ctx)

	type srcResult struct {
		name          string
		items         []CFPreferredItem
		filteredNonCF int
		err           error
	}

	resCh := make(chan srcResult, len(sources))
	var wg sync.WaitGroup
	for _, src := range sources {
		wg.Add(1)
		go func(s cfPreferredSource) {
			defer wg.Done()
			reqCtx, cancel := context.WithTimeout(ctx, cfSourceTimeout)
			defer cancel()
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.URL, nil)
			if err != nil {
				resCh <- srcResult{name: s.Name, err: err}
				return
			}
			req.Header.Set("User-Agent", "Aimili-Gateway/2.3")
			resp, err := client.Do(req)
			if err != nil {
				resCh <- srcResult{name: s.Name, err: err}
				return
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, cfSourceMaxBytes))
			_ = resp.Body.Close()
			if readErr != nil {
				resCh <- srcResult{name: s.Name, err: readErr}
				return
			}
			if resp.StatusCode != http.StatusOK {
				resCh <- srcResult{name: s.Name, err: fmt.Errorf("HTTP %d", resp.StatusCode)}
				return
			}
			items, filtered := parseCFSourceLines(string(body), s, cidrs)
			resCh <- srcResult{name: s.Name, items: items, filteredNonCF: filtered}
		}(src)
	}

	// Verify curated preferred domains in parallel via DNS lookup against official CF CIDRs.
	domCh := make(chan CFPreferredItem, len(domains))
	var domWG sync.WaitGroup
	for _, dom := range domains {
		domWG.Add(1)
		go func(d cfCuratedDomain) {
			defer domWG.Done()
			if lookup == nil {
				return
			}
			dCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			ips, err := lookup(dCtx, d.Host)
			if err != nil || len(ips) == 0 {
				return
			}
			validIPs := make([]string, 0, len(ips))
			for _, ip := range ips {
				if ip4 := ip.To4(); ip4 != nil {
					if !isOfficialCloudflareIP(ip4, cidrs) {
						return
					}
					validIPs = append(validIPs, ip4.String())
				}
			}
			if len(validIPs) == 0 {
				return
			}
			sort.Strings(validIPs)
			metric := validIPs[0]
			if len(validIPs) > 1 {
				metric = fmt.Sprintf("%s 等 %d 个官方 IP", validIPs[0], len(validIPs))
			}
			domCh <- CFPreferredItem{
				Address:          d.Host,
				Kind:             "domain",
				ISP:              "domain",
				ISPLabel:         "优选域名",
				Source:           d.Source,
				Metric:           metric,
				Note:             d.Note,
				OfficialVerified: true,
			}
		}(dom)
	}

	wg.Wait()
	close(resCh)
	domWG.Wait()
	close(domCh)

	// Merge source results in stable source order.
	bySource := make(map[string]srcResult, len(sources))
	for r := range resCh {
		bySource[r.name] = r
	}

	var allItems []CFPreferredItem
	seenKey := make(map[string]struct{})
	var sourcesOK []string
	var sourcesFailed []string
	totalFiltered := 0

	for _, s := range sources {
		r, ok := bySource[s.Name]
		if !ok || r.err != nil {
			sourcesFailed = append(sourcesFailed, s.Name)
			continue
		}
		sourcesOK = append(sourcesOK, s.Name)
		totalFiltered += r.filteredNonCF
		for _, item := range r.items {
			k := item.ISP + "|" + item.Address
			if _, dup := seenKey[k]; dup {
				continue
			}
			seenKey[k] = struct{}{}
			allItems = append(allItems, item)
		}
	}

	// Preserve curated domain order.
	verifiedDomMap := make(map[string]CFPreferredItem, len(domains))
	for item := range domCh {
		verifiedDomMap[item.Address] = item
	}
	verifiedDomains := make([]CFPreferredItem, 0, len(verifiedDomMap))
	for _, d := range domains {
		if item, ok := verifiedDomMap[d.Host]; ok {
			verifiedDomains = append(verifiedDomains, item)
		}
	}

	if allItems == nil {
		allItems = []CFPreferredItem{}
	}
	if verifiedDomains == nil {
		verifiedDomains = []CFPreferredItem{}
	}
	if sourcesOK == nil {
		sourcesOK = []string{}
	}

	now := time.Now().UTC()
	snap := CFPreferredResponse{
		Items:         allItems,
		Domains:       verifiedDomains,
		TotalReturned: len(allItems),
		FilteredNonCF: totalFiltered,
		SourcesOK:     sourcesOK,
		SourcesFailed: sourcesFailed,
		CIDRCount:     len(cidrs),
		Cached:        false,
		FetchedAt:     now.Format(time.RFC3339),
	}

	// Only cache if at least one upstream source or domain succeeded.
	if len(sourcesOK) > 0 || len(verifiedDomains) > 0 {
		c.mu.Lock()
		copied := snap
		c.snapshot = &copied
		c.cachedAt = now
		c.mu.Unlock()
	}
	return snap
}

func (s *Server) handleCFPreferredIPs(w http.ResponseWriter, r *http.Request) {
	isp := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("isp")))
	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")

	snap := s.cfState.fetchSnapshot(r.Context(), forceRefresh)

	if isp != "" && isp != "all" {
		if isp == "domain" {
			snap.Items = []CFPreferredItem{}
		} else {
			filtered := make([]CFPreferredItem, 0, len(snap.Items))
			for _, it := range snap.Items {
				if it.ISP == isp {
					filtered = append(filtered, it)
				}
			}
			snap.Items = filtered
		}
		snap.TotalReturned = len(snap.Items)
	}

	writeJSON(w, http.StatusOK, snap)
}
