package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ipInspectCacheTTL     = 6 * time.Hour
	ipInspectCacheMaxSize = 128
	ipInspectSourceLimit  = 32 * 1024
	ipInspectHTMLLimit    = 96 * 1024
	ipInspectTimeout      = 4500 * time.Millisecond
)

// IPSourceReport captures one external IP intelligence provider's raw verdict.
type IPSourceReport struct {
	Source       string `json:"source"`
	OK           bool   `json:"ok"`
	LatencyMs    int64  `json:"latency_ms"`
	Country      string `json:"country,omitempty"`
	CountryCode  string `json:"country_code,omitempty"`
	Region       string `json:"region,omitempty"`
	City         string `json:"city,omitempty"`
	ISP          string `json:"isp,omitempty"`
	ASN          string `json:"asn,omitempty"`
	Hostname     string `json:"hostname,omitempty"`
	RiskScore    *int   `json:"risk_score,omitempty"`
	IsProxy      *bool  `json:"is_proxy,omitempty"`
	IsVPN        *bool  `json:"is_vpn,omitempty"`
	IsTor        *bool  `json:"is_tor,omitempty"`
	IsDatacenter *bool  `json:"is_datacenter,omitempty"`
	IsMobile     *bool  `json:"is_mobile,omitempty"`
	ProxyType    string `json:"proxy_type,omitempty"`
	Error        string `json:"error,omitempty"`
}

// IPInspectReport is the multi-source cross-verified IP report returned by GET /api/v2/ip/inspect.
type IPInspectReport struct {
	IP                   string           `json:"ip"`
	ConsensusCountry     string           `json:"consensus_country"`
	ConsensusCountryCode string           `json:"consensus_country_code"`
	ConsensusRegion      string           `json:"consensus_region,omitempty"`
	ConsensusCity        string           `json:"consensus_city,omitempty"`
	GeoConsistent        bool             `json:"geo_consistent"`
	GeoDivergenceNote    string           `json:"geo_divergence_note,omitempty"`
	ISP                  string           `json:"isp,omitempty"`
	ASN                  string           `json:"asn,omitempty"`
	Hostname             string           `json:"hostname,omitempty"`
	NetworkType          string           `json:"network_type"` // "residential" | "mobile" | "datacenter" | "unknown"
	NetworkTypeLabel     string           `json:"network_type_label"`
	CompositeRiskScore   int              `json:"composite_risk_score"` // 0-100
	RiskLevel            string           `json:"risk_level"`           // "low" | "medium" | "high"
	RiskLevelLabel       string           `json:"risk_level_label"`
	ProxyHits            int              `json:"proxy_hits"`
	DatacenterHits       int              `json:"datacenter_hits"`
	SourcesTotal         int              `json:"sources_total"`
	SourcesOK            int              `json:"sources_ok"`
	Sources              []IPSourceReport `json:"sources"`
	Ping0URL             string           `json:"ping0_url"`
	ScamalyticsURL       string           `json:"scamalytics_url"`
	Cached               bool             `json:"cached"`
	CheckedAt            string           `json:"checked_at"`
}

type ipInspectCacheEntry struct {
	report   IPInspectReport
	cachedAt time.Time
}

type ipIntelKeys struct {
	IPAPIIsKey      string
	ProxyCheckKey   string
	ScamalyticsUser string
	ScamalyticsKey  string
	IP2LocationKey  string
}

type ipInspectEndpoints struct {
	ipAPI          func(ip string) string
	proxyCheck     func(ip, key string) string
	ipQuery        func(ip string) string
	scamalytics    func(ip string) string
	scamalyticsAPI func(ip, user, key string) string
	ipAPIIs        func(ip, key string) string
	ip2Location    func(ip, key string) string
	ipInfoBB       func(ip string) string
}

type ipInspectState struct {
	mu         sync.Mutex
	cache      map[string]ipInspectCacheEntry
	keys       ipIntelKeys
	httpClient *http.Client
	endpoints  ipInspectEndpoints
}

func newIPInspectState() *ipInspectState {
	return &ipInspectState{
		cache: make(map[string]ipInspectCacheEntry),
		httpClient: &http.Client{
			Timeout: ipInspectTimeout,
		},
		endpoints: ipInspectEndpoints{
			ipAPI: func(ip string) string {
				return fmt.Sprintf("http://ip-api.com/json/%s?fields=status,message,country,countryCode,regionName,city,isp,org,as,mobile,proxy,hosting,query&lang=zh-CN", url.PathEscape(ip))
			},
			proxyCheck: func(ip, key string) string {
				u := fmt.Sprintf("https://proxycheck.io/v2/%s?vpn=1&asn=1&risk=1", url.PathEscape(ip))
				if strings.TrimSpace(key) != "" {
					u += "&key=" + url.QueryEscape(strings.TrimSpace(key))
				}
				return u
			},
			ipQuery: func(ip string) string {
				return fmt.Sprintf("https://api.ipquery.io/%s", url.PathEscape(ip))
			},
			scamalytics: func(ip string) string {
				return fmt.Sprintf("https://scamalytics.com/ip/%s", url.PathEscape(ip))
			},
			scamalyticsAPI: func(ip, user, key string) string {
				return fmt.Sprintf("https://api11.scamalytics.com/v3/%s/?key=%s&ip=%s",
					url.PathEscape(strings.TrimSpace(user)),
					url.QueryEscape(strings.TrimSpace(key)),
					url.QueryEscape(ip))
			},
			ipAPIIs: func(ip, key string) string {
				u := fmt.Sprintf("https://api.ipapi.is/?q=%s", url.QueryEscape(ip))
				if strings.TrimSpace(key) != "" {
					u += "&key=" + url.QueryEscape(strings.TrimSpace(key))
				}
				return u
			},
			ip2Location: func(ip, key string) string {
				u := fmt.Sprintf("https://api.ip2location.io/?ip=%s", url.QueryEscape(ip))
				if strings.TrimSpace(key) != "" {
					u += "&key=" + url.QueryEscape(strings.TrimSpace(key))
				}
				return u
			},
			ipInfoBB: func(ip string) string {
				return fmt.Sprintf("https://blackbox.ipinfo.app/lookup/%s", url.PathEscape(ip))
			},
		},
	}
}

func (st *ipInspectState) setKeys(keys ipIntelKeys) {
	st.mu.Lock()
	st.keys = keys
	// Clear cached reports so new API keys take effect immediately on next inspection.
	st.cache = make(map[string]ipInspectCacheEntry)
	st.mu.Unlock()
}

func (st *ipInspectState) getKeys() ipIntelKeys {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.keys
}

func isPublicUnicastIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	return true
}

func (st *ipInspectState) fetchBodyLimit(ctx context.Context, rawURL string, maxBytes int64, accept string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, ipInspectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := st.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func (st *ipInspectState) fetchBody(ctx context.Context, rawURL string) ([]byte, error) {
	return st.fetchBodyLimit(ctx, rawURL, ipInspectSourceLimit, "application/json")
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func (st *ipInspectState) queryIPAPI(ctx context.Context, ip string) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ip-api.com"}
	body, err := st.fetchBody(ctx, st.endpoints.ipAPI(ip))
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	var payload struct {
		Status      string `json:"status"`
		Message     string `json:"message"`
		Country     string `json:"country"`
		CountryCode string `json:"countryCode"`
		RegionName  string `json:"regionName"`
		City        string `json:"city"`
		ISP         string `json:"isp"`
		Org         string `json:"org"`
		AS          string `json:"as"`
		Mobile      bool   `json:"mobile"`
		Proxy       bool   `json:"proxy"`
		Hosting     bool   `json:"hosting"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		rep.Error = "返回格式解析失败"
		return rep
	}
	if payload.Status != "success" {
		rep.Error = "查询未命中"
		return rep
	}
	rep.OK = true
	rep.Country = strings.TrimSpace(payload.Country)
	rep.CountryCode = strings.ToUpper(strings.TrimSpace(payload.CountryCode))
	rep.Region = strings.TrimSpace(payload.RegionName)
	rep.City = strings.TrimSpace(payload.City)
	rep.ISP = firstNonEmptyStr(payload.ISP, payload.Org)
	rep.ASN = strings.TrimSpace(payload.AS)
	rep.IsMobile = boolPtr(payload.Mobile)
	rep.IsProxy = boolPtr(payload.Proxy)
	rep.IsDatacenter = boolPtr(payload.Hosting)
	return rep
}

func (st *ipInspectState) queryProxyCheck(ctx context.Context, ip string, keys ipIntelKeys) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "proxycheck.io"}
	body, err := st.fetchBody(ctx, st.endpoints.proxyCheck(ip, keys.ProxyCheckKey))
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		rep.Error = "返回格式解析失败"
		return rep
	}
	entryRaw, ok := raw[ip]
	if !ok {
		rep.Error = "未返回目标 IP 数据"
		return rep
	}
	var entry struct {
		ASN          string `json:"asn"`
		Hostname     string `json:"hostname"`
		Provider     string `json:"provider"`
		Organisation string `json:"organisation"`
		Country      string `json:"country"`
		ISOCode      string `json:"isocode"`
		Region       string `json:"region"`
		City         string `json:"city"`
		Proxy        string `json:"proxy"`
		Type         string `json:"type"`
		Risk         *int   `json:"risk"`
	}
	if err := json.Unmarshal(entryRaw, &entry); err != nil {
		rep.Error = "结果字段解析失败"
		return rep
	}
	rep.OK = true
	rep.Country = strings.TrimSpace(entry.Country)
	rep.CountryCode = strings.ToUpper(strings.TrimSpace(entry.ISOCode))
	rep.Region = strings.TrimSpace(entry.Region)
	rep.City = strings.TrimSpace(entry.City)
	rep.ISP = firstNonEmptyStr(entry.Provider, entry.Organisation)
	rep.ASN = strings.TrimSpace(entry.ASN)
	rep.Hostname = strings.TrimSpace(entry.Hostname)
	rep.ProxyType = strings.TrimSpace(entry.Type)
	isProxy := strings.EqualFold(strings.TrimSpace(entry.Proxy), "yes")
	rep.IsProxy = boolPtr(isProxy)
	if strings.Contains(strings.ToLower(entry.Type), "vpn") {
		rep.IsVPN = boolPtr(true)
	}
	if entry.Risk != nil {
		score := clampInt(*entry.Risk, 0, 100)
		rep.RiskScore = intPtr(score)
	}
	return rep
}

func (st *ipInspectState) queryIPQuery(ctx context.Context, ip string) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ipquery.io"}
	body, err := st.fetchBody(ctx, st.endpoints.ipQuery(ip))
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	var payload struct {
		ISP struct {
			ASN string `json:"asn"`
			Org string `json:"org"`
			ISP string `json:"isp"`
		} `json:"isp"`
		Location struct {
			Country     string `json:"country"`
			CountryCode string `json:"country_code"`
			State       string `json:"state"`
			City        string `json:"city"`
		} `json:"location"`
		Risk struct {
			IsMobile     bool `json:"is_mobile"`
			IsVPN        bool `json:"is_vpn"`
			IsTor        bool `json:"is_tor"`
			IsProxy      bool `json:"is_proxy"`
			IsDatacenter bool `json:"is_datacenter"`
			RiskScore    int  `json:"risk_score"`
		} `json:"risk"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		rep.Error = "返回格式解析失败"
		return rep
	}
	rep.OK = true
	rep.Country = strings.TrimSpace(payload.Location.Country)
	rep.CountryCode = strings.ToUpper(strings.TrimSpace(payload.Location.CountryCode))
	rep.Region = strings.TrimSpace(payload.Location.State)
	rep.City = strings.TrimSpace(payload.Location.City)
	rep.ISP = firstNonEmptyStr(payload.ISP.ISP, payload.ISP.Org)
	rep.ASN = strings.TrimSpace(payload.ISP.ASN)
	rep.IsMobile = boolPtr(payload.Risk.IsMobile)
	rep.IsVPN = boolPtr(payload.Risk.IsVPN)
	rep.IsTor = boolPtr(payload.Risk.IsTor)
	rep.IsProxy = boolPtr(payload.Risk.IsProxy || payload.Risk.IsVPN || payload.Risk.IsTor)
	rep.IsDatacenter = boolPtr(payload.Risk.IsDatacenter)
	rep.RiskScore = intPtr(clampInt(payload.Risk.RiskScore, 0, 100))
	return rep
}

var abuserFloatRe = regexp.MustCompile(`(\d+(?:\.\d+)?)`)

func parseAbuserScoreTo100(raw string) (int, bool) {
	m := abuserFloatRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 2 {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f <= 1.0 {
		return clampInt(int(math.Round(f*100)), 0, 100), true
	}
	return clampInt(int(math.Round(f)), 0, 100), true
}

func (st *ipInspectState) queryIPAPIIs(ctx context.Context, ip string, keys ipIntelKeys) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ipapi.is"}
	body, err := st.fetchBody(ctx, st.endpoints.ipAPIIs(ip, keys.IPAPIIsKey))
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		rep.Error = "返回格式解析失败"
		return rep
	}
	readStr := func(k string) string {
		if v, ok := raw[k]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	readBoolPtr := func(k string) *bool {
		if v, ok := raw[k]; ok {
			var b bool
			if json.Unmarshal(v, &b) == nil {
				return &b
			}
		}
		return nil
	}

	rep.Hostname = readStr("hostname")
	rep.Country = readStr("country")
	rep.Region = readStr("region")
	rep.City = readStr("city")
	rep.ISP = readStr("company")
	rep.ASN = readStr("asn")

	// Also support nested full-tier schema if returned.
	if locRaw, ok := raw["location"]; ok {
		var loc struct {
			Country     string `json:"country"`
			CountryCode string `json:"country_code"`
			State       string `json:"state"`
			City        string `json:"city"`
		}
		if json.Unmarshal(locRaw, &loc) == nil {
			rep.Country = firstNonEmptyStr(rep.Country, loc.Country)
			rep.CountryCode = firstNonEmptyStr(rep.CountryCode, strings.ToUpper(loc.CountryCode))
			rep.Region = firstNonEmptyStr(rep.Region, loc.State)
			rep.City = firstNonEmptyStr(rep.City, loc.City)
		}
	}
	var maxAbuserScore = -1
	if compRaw, ok := raw["company"]; ok {
		var comp struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			AbuserScore string `json:"abuser_score"`
		}
		if json.Unmarshal(compRaw, &comp) == nil {
			if rep.ISP == "" {
				rep.ISP = strings.TrimSpace(comp.Name)
			}
			if sc, ok := parseAbuserScoreTo100(comp.AbuserScore); ok && sc > maxAbuserScore {
				maxAbuserScore = sc
			}
		}
	}
	if asnRaw, ok := raw["asn"]; ok {
		var asn struct {
			ASN         int    `json:"asn"`
			Org         string `json:"org"`
			AbuserScore string `json:"abuser_score"`
		}
		if json.Unmarshal(asnRaw, &asn) == nil {
			if rep.ASN == "" && asn.ASN > 0 {
				rep.ASN = fmt.Sprintf("AS%d %s", asn.ASN, strings.TrimSpace(asn.Org))
			}
			if sc, ok := parseAbuserScoreTo100(asn.AbuserScore); ok && sc > maxAbuserScore {
				maxAbuserScore = sc
			}
		}
	}
	rep.IsDatacenter = readBoolPtr("is_datacenter")
	rep.IsProxy = readBoolPtr("is_proxy")
	rep.IsVPN = readBoolPtr("is_vpn")
	rep.IsTor = readBoolPtr("is_tor")
	rep.IsMobile = readBoolPtr("is_mobile")
	isAbuser := readBoolPtr("is_abuser")
	if maxAbuserScore >= 0 {
		score := maxAbuserScore
		if isAbuser != nil && *isAbuser && score < 70 {
			score = 70
		}
		rep.RiskScore = intPtr(score)
	}

	if rep.CountryCode == "" && rep.Country != "" {
		rep.CountryCode = countryNameToCode(rep.Country)
	}
	if rep.Country == "" && rep.ISP == "" && rep.ASN == "" {
		rep.Error = "未返回有效情报字段"
		return rep
	}
	rep.OK = true
	return rep
}

var (
	scamScoreRe = regexp.MustCompile(`"score"\s*:\s*"?(\d+)"?`)
	scamTitleRe = regexp.MustCompile(`Fraud Score:\s*(\d+)`)
	scamRiskRe  = regexp.MustCompile(`"risk"\s*:\s*"([^"]+)"`)
)

func (st *ipInspectState) queryScamalytics(ctx context.Context, ip string, keys ipIntelKeys) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "scamalytics.com"}
	// Prefer official JSON API when user configured free Scamalytics credentials.
	if keys.ScamalyticsUser != "" && keys.ScamalyticsKey != "" && st.endpoints.scamalyticsAPI != nil {
		if body, err := st.fetchBody(ctx, st.endpoints.scamalyticsAPI(ip, keys.ScamalyticsUser, keys.ScamalyticsKey)); err == nil {
			var apiResp struct {
				Status       string `json:"status"`
				Score        *int   `json:"score"`
				Risk         string `json:"risk"`
				IsDatacenter *bool  `json:"is_datacenter"`
				IsVPN        *bool  `json:"is_vpn"`
				IsProxy      *bool  `json:"is_proxy"`
				IsTor        *bool  `json:"is_tor"`
			}
			if json.Unmarshal(body, &apiResp) == nil && apiResp.Score != nil {
				rep.LatencyMs = time.Since(t0).Milliseconds()
				rep.OK = true
				rep.RiskScore = intPtr(clampInt(*apiResp.Score, 0, 100))
				rep.IsDatacenter = apiResp.IsDatacenter
				rep.IsVPN = apiResp.IsVPN
				rep.IsProxy = apiResp.IsProxy
				rep.IsTor = apiResp.IsTor
				switch strings.ToLower(strings.TrimSpace(apiResp.Risk)) {
				case "very high":
					rep.ProxyType = "极高欺诈风险（官方 API）"
				case "high":
					rep.ProxyType = "高欺诈风险（官方 API）"
				case "medium":
					rep.ProxyType = "中等欺诈风险（官方 API）"
				default:
					rep.ProxyType = "低欺诈风险（官方 API）"
				}
				return rep
			}
		}
	}
	if st.endpoints.scamalytics == nil {
		rep.Error = "未配置数据源"
		return rep
	}
	body, err := st.fetchBodyLimit(ctx, st.endpoints.scamalytics(ip), ipInspectHTMLLimit, "text/html,application/xhtml+xml")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	text := string(body)
	var scoreStr string
	if m := scamScoreRe.FindStringSubmatch(text); len(m) == 2 {
		scoreStr = m[1]
	} else if m := scamTitleRe.FindStringSubmatch(text); len(m) == 2 {
		scoreStr = m[1]
	}
	if scoreStr == "" {
		rep.Error = "未解析到欺诈分"
		return rep
	}
	score, err := strconv.Atoi(scoreStr)
	if err != nil {
		rep.Error = "欺诈分格式异常"
		return rep
	}
	score = clampInt(score, 0, 100)
	rep.OK = true
	rep.RiskScore = intPtr(score)
	if m := scamRiskRe.FindStringSubmatch(text); len(m) == 2 {
		switch strings.ToLower(strings.TrimSpace(m[1])) {
		case "very high":
			rep.ProxyType = "极高欺诈风险"
			rep.IsProxy = boolPtr(true)
		case "high":
			rep.ProxyType = "高欺诈风险"
			rep.IsProxy = boolPtr(true)
		case "medium":
			rep.ProxyType = "中等欺诈风险"
		default:
			rep.ProxyType = "低欺诈风险"
			rep.IsProxy = boolPtr(false)
		}
	}
	return rep
}

func (st *ipInspectState) queryIPInfoBlackbox(ctx context.Context, ip string) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "blackbox.ipinfo.app"}
	if st.endpoints.ipInfoBB == nil {
		rep.Error = "未配置数据源"
		return rep
	}
	body, err := st.fetchBodyLimit(ctx, st.endpoints.ipInfoBB(ip), 256, "text/plain")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	ans := strings.ToUpper(strings.TrimSpace(string(body)))
	if ans != "Y" && ans != "N" {
		rep.Error = "未返回有效判定"
		return rep
	}
	rep.OK = true
	isProxy := ans == "Y"
	rep.IsProxy = boolPtr(isProxy)
	if isProxy {
		rep.ProxyType = "IPinfo 黑盒命中代理/机房"
	}
	return rep
}

func countryNameToCode(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "japan", "日本":
		return "JP"
	case "south korea", "korea", "republic of korea", "韩国":
		return "KR"
	case "thailand", "泰国":
		return "TH"
	case "vietnam", "viet nam", "越南":
		return "VN"
	case "united states", "united states of america", "usa", "美国":
		return "US"
	case "singapore", "新加坡":
		return "SG"
	case "hong kong", "中国香港":
		return "HK"
	case "taiwan", "中国台湾":
		return "TW"
	case "united kingdom", "great britain", "英国":
		return "GB"
	case "germany", "德国":
		return "DE"
	case "netherlands", "荷兰":
		return "NL"
	case "canada", "加拿大":
		return "CA"
	case "australia", "澳大利亚":
		return "AU"
	case "france", "法国":
		return "FR"
	case "indonesia", "印度尼西亚":
		return "ID"
	case "malaysia", "马来西亚":
		return "MY"
	case "philippines", "菲律宾":
		return "PH"
	case "india", "印度":
		return "IN"
	case "china", "中国":
		return "CN"
	default:
		return ""
	}
}

func (st *ipInspectState) queryIP2Location(ctx context.Context, ip string, keys ipIntelKeys) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ip2location.io"}
	body, err := st.fetchBody(ctx, st.endpoints.ip2Location(ip, keys.IP2LocationKey))
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return rep
	}
	var payload struct {
		CountryCode string `json:"country_code"`
		CountryName string `json:"country_name"`
		RegionName  string `json:"region_name"`
		CityName    string `json:"city_name"`
		ASN         string `json:"asn"`
		AS          string `json:"as"`
		IsProxy     *bool  `json:"is_proxy"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		rep.Error = "返回格式解析失败"
		return rep
	}
	if payload.CountryCode == "" && payload.CountryName == "" {
		rep.Error = "未命中记录"
		return rep
	}
	rep.OK = true
	rep.CountryCode = strings.ToUpper(strings.TrimSpace(payload.CountryCode))
	rep.Country = strings.TrimSpace(payload.CountryName)
	rep.Region = strings.TrimSpace(payload.RegionName)
	rep.City = strings.TrimSpace(payload.CityName)
	rep.ISP = strings.TrimSpace(payload.AS)
	if payload.ASN != "" {
		rep.ASN = "AS" + strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(payload.ASN)), "AS")
	}
	rep.IsProxy = payload.IsProxy
	return rep
}

func (st *ipInspectState) inspect(ctx context.Context, ip string, forceRefresh bool) IPInspectReport {
	st.mu.Lock()
	if !forceRefresh {
		if ent, ok := st.cache[ip]; ok && time.Since(ent.cachedAt) < ipInspectCacheTTL {
			rep := ent.report
			rep.Cached = true
			st.mu.Unlock()
			return rep
		}
	}
	st.mu.Unlock()

	keys := st.getKeys()
	results := make([]IPSourceReport, 7)
	var wg sync.WaitGroup
	wg.Add(7)
	go func() { defer wg.Done(); results[0] = st.queryScamalytics(ctx, ip, keys) }()
	go func() { defer wg.Done(); results[1] = st.queryProxyCheck(ctx, ip, keys) }()
	go func() { defer wg.Done(); results[2] = st.queryIPQuery(ctx, ip) }()
	go func() { defer wg.Done(); results[3] = st.queryIPAPI(ctx, ip) }()
	go func() { defer wg.Done(); results[4] = st.queryIPAPIIs(ctx, ip, keys) }()
	go func() { defer wg.Done(); results[5] = st.queryIP2Location(ctx, ip, keys) }()
	go func() { defer wg.Done(); results[6] = st.queryIPInfoBlackbox(ctx, ip) }()
	wg.Wait()

	rep := aggregateIPInspectReports(ip, results, time.Now().UTC())
	if rep.SourcesOK > 0 {
		st.mu.Lock()
		if len(st.cache) >= ipInspectCacheMaxSize {
			// Evict oldest entry to keep RAM strictly bounded.
			var oldestKey string
			var oldestTime time.Time
			for k, v := range st.cache {
				if oldestKey == "" || v.cachedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.cachedAt
				}
			}
			if oldestKey != "" {
				delete(st.cache, oldestKey)
			}
		}
		st.cache[ip] = ipInspectCacheEntry{report: rep, cachedAt: time.Now().UTC()}
		st.mu.Unlock()
	}
	return rep
}

func aggregateIPInspectReports(ip string, sources []IPSourceReport, now time.Time) IPInspectReport {
	countryCodeVotes := make(map[string]int)
	countryNameByCode := make(map[string]string)
	cityVotes := make(map[string]int)
	cityOriginal := make(map[string]string)
	regionVotes := make(map[string]int)
	regionOriginal := make(map[string]string)

	var (
		sourcesOK      int
		isp            string
		asn            string
		hostname       string
		proxyHits      int
		vpnHits        int
		torHits        int
		datacenterHits int
		mobileHits     int
		riskScores     []int
	)

	for _, s := range sources {
		if !s.OK {
			continue
		}
		sourcesOK++
		if s.CountryCode != "" {
			countryCodeVotes[s.CountryCode]++
			// Prefer Chinese country name from ip-api.com when available.
			if s.Source == "ip-api.com" && s.Country != "" {
				countryNameByCode[s.CountryCode] = s.Country
			} else if _, exists := countryNameByCode[s.CountryCode]; !exists && s.Country != "" {
				countryNameByCode[s.CountryCode] = s.Country
			}
		}
		if s.City != "" {
			norm := strings.ToLower(strings.TrimSpace(s.City))
			cityVotes[norm]++
			if _, exists := cityOriginal[norm]; !exists {
				cityOriginal[norm] = s.City
			}
		}
		if s.Region != "" {
			norm := strings.ToLower(strings.TrimSpace(s.Region))
			regionVotes[norm]++
			if _, exists := regionOriginal[norm]; !exists {
				regionOriginal[norm] = s.Region
			}
		}
		if isp == "" && s.ISP != "" {
			isp = s.ISP
		}
		if asn == "" && s.ASN != "" {
			asn = s.ASN
		}
		if hostname == "" && s.Hostname != "" {
			hostname = s.Hostname
		}
		if s.IsProxy != nil && *s.IsProxy {
			proxyHits++
		}
		if s.IsVPN != nil && *s.IsVPN {
			vpnHits++
		}
		if s.IsTor != nil && *s.IsTor {
			torHits++
		}
		if s.IsDatacenter != nil && *s.IsDatacenter {
			datacenterHits++
		}
		if s.IsMobile != nil && *s.IsMobile {
			mobileHits++
		}
		if s.RiskScore != nil {
			riskScores = append(riskScores, *s.RiskScore)
		}
	}

	consCode := pickTopVote(countryCodeVotes)
	consCountry := countryNameByCode[consCode]
	if consCountry == "" {
		consCountry = consCode
	}
	consCityNorm := pickTopVote(cityVotes)
	consCity := cityOriginal[consCityNorm]
	consRegionNorm := pickTopVote(regionVotes)
	consRegion := regionOriginal[consRegionNorm]

	// Detect geo consistency across reporting sources.
	geoConsistent := true
	geoDivergenceNote := ""
	if len(countryCodeVotes) > 1 {
		geoConsistent = false
		codes := sortedMapKeys(countryCodeVotes)
		geoDivergenceNote = "不同情报库对国家归属存在分歧：" + strings.Join(codes, " / ")
	} else if len(cityVotes) > 1 {
		geoConsistent = false
		var cities []string
		for _, k := range sortedMapKeys(cityVotes) {
			cities = append(cities, cityOriginal[k])
		}
		geoDivergenceNote = fmt.Sprintf("各库国家一致（%s），但城市定位有差异：%s", firstNonEmptyStr(consCountry, consCode), strings.Join(cities, " / "))
	}

	// Network type classification.
	networkType := "unknown"
	networkLabel := "待识别"
	if sourcesOK > 0 {
		switch {
		case datacenterHits > 0 || looksLikeDatacenterISP(isp, hostname):
			networkType = "datacenter"
			networkLabel = "机房 / 托管商宽"
		case mobileHits > 0:
			networkType = "mobile"
			networkLabel = "移动蜂窝宽带"
		default:
			networkType = "residential"
			networkLabel = "住宅家宽"
		}
	}

	// Composite risk score (0-100): transparent combination of numeric risk feeds + cross-source flags.
	compositeScore := 0
	if len(riskScores) > 0 {
		sum := 0
		for _, sc := range riskScores {
			sum += sc
		}
		compositeScore = sum / len(riskScores)
	}
	if torHits > 0 && compositeScore < 85 {
		compositeScore = 85
	}
	if datacenterHits > 0 && compositeScore < 35 {
		compositeScore = 35
	}
	if len(riskScores) == 0 && (proxyHits > 0 || vpnHits > 0) {
		compositeScore = clampInt(proxyHits*30+vpnHits*25, 0, 95)
	}
	compositeScore = clampInt(compositeScore, 0, 100)

	riskLevel := "low"
	riskLabel := "低风险 · 较纯净"
	switch {
	case compositeScore >= 61:
		riskLevel = "high"
		riskLabel = "高风险 · 易触发验证码/风控"
	case compositeScore >= 26:
		riskLevel = "medium"
		riskLabel = "中风险 · 含代理历史或波动"
	}

	return IPInspectReport{
		IP:                   ip,
		ConsensusCountry:     consCountry,
		ConsensusCountryCode: consCode,
		ConsensusRegion:      consRegion,
		ConsensusCity:        consCity,
		GeoConsistent:        geoConsistent,
		GeoDivergenceNote:    geoDivergenceNote,
		ISP:                  isp,
		ASN:                  asn,
		Hostname:             hostname,
		NetworkType:          networkType,
		NetworkTypeLabel:     networkLabel,
		CompositeRiskScore:   compositeScore,
		RiskLevel:            riskLevel,
		RiskLevelLabel:       riskLabel,
		ProxyHits:            proxyHits,
		DatacenterHits:       datacenterHits,
		SourcesTotal:         len(sources),
		SourcesOK:            sourcesOK,
		Sources:              sources,
		Ping0URL:             "https://ping0.cc/ip/" + url.PathEscape(ip),
		ScamalyticsURL:       "https://scamalytics.com/ip/" + url.PathEscape(ip),
		Cached:               false,
		CheckedAt:            now.Format(time.RFC3339),
	}
}

func looksLikeDatacenterISP(isp, hostname string) bool {
	s := strings.ToLower(isp + " " + hostname)
	for _, kw := range []string{
		"amazon", "aws", "digitalocean", "vultr", "linode", "akamai connected cloud",
		"hetzner", "ovh", "oracle cloud", "google cloud", "microsoft azure", "alibaba", "tencent cloud",
		"datacenter", "hosting", "colo", "vps",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func pickTopVote(votes map[string]int) string {
	bestKey := ""
	bestVal := 0
	for k, v := range votes {
		if v > bestVal || (v == bestVal && k < bestKey) {
			bestKey = k
			bestVal = v
		}
	}
	return bestKey
}

func sortedMapKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *Server) handleIPInspect(w http.ResponseWriter, r *http.Request) {
	ipStr := strings.TrimSpace(r.URL.Query().Get("ip"))
	parsed := net.ParseIP(ipStr)
	if !isPublicUnicastIP(parsed) {
		writeErr(w, http.StatusBadRequest, "请输入有效的公网 IPv4 或 IPv6 地址")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	rep := s.ipInspectState.inspect(r.Context(), parsed.String(), forceRefresh)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) ipKeysStatusPayload(k ipIntelKeys) map[string]any {
	configured := 0
	if k.IPAPIIsKey != "" {
		configured++
	}
	if k.ProxyCheckKey != "" {
		configured++
	}
	if k.ScamalyticsUser != "" && k.ScamalyticsKey != "" {
		configured++
	}
	if k.IP2LocationKey != "" {
		configured++
	}
	return map[string]any{
		"has_ipapi_is_key":    k.IPAPIIsKey != "",
		"has_proxycheck_key":  k.ProxyCheckKey != "",
		"has_scamalytics_key": k.ScamalyticsUser != "" && k.ScamalyticsKey != "",
		"scamalytics_user":    k.ScamalyticsUser,
		"has_ip2location_key": k.IP2LocationKey != "",
		"configured_count":    configured,
	}
}

func (s *Server) handleIPKeysGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ipKeysStatusPayload(s.ipInspectState.getKeys()))
}

func (s *Server) handleIPKeysPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IPAPIIsKey       *string `json:"ipapi_is_key"`
		ClearIPAPIIs     bool    `json:"clear_ipapi_is"`
		ProxyCheckKey    *string `json:"proxycheck_key"`
		ClearProxyCheck  bool    `json:"clear_proxycheck"`
		ScamalyticsUser  *string `json:"scamalytics_user"`
		ScamalyticsKey   *string `json:"scamalytics_key"`
		ClearScamalytics bool    `json:"clear_scamalytics"`
		IP2LocationKey   *string `json:"ip2location_key"`
		ClearIP2Location bool    `json:"clear_ip2location"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}

	keys := s.ipInspectState.getKeys()
	if req.ClearIPAPIIs {
		keys.IPAPIIsKey = ""
	} else if req.IPAPIIsKey != nil && strings.TrimSpace(*req.IPAPIIsKey) != "" {
		keys.IPAPIIsKey = strings.TrimSpace(*req.IPAPIIsKey)
	}
	if req.ClearProxyCheck {
		keys.ProxyCheckKey = ""
	} else if req.ProxyCheckKey != nil && strings.TrimSpace(*req.ProxyCheckKey) != "" {
		keys.ProxyCheckKey = strings.TrimSpace(*req.ProxyCheckKey)
	}
	if req.ClearScamalytics {
		keys.ScamalyticsUser = ""
		keys.ScamalyticsKey = ""
	} else {
		if req.ScamalyticsUser != nil {
			keys.ScamalyticsUser = strings.TrimSpace(*req.ScamalyticsUser)
		}
		if req.ScamalyticsKey != nil && strings.TrimSpace(*req.ScamalyticsKey) != "" {
			keys.ScamalyticsKey = strings.TrimSpace(*req.ScamalyticsKey)
		}
	}
	if req.ClearIP2Location {
		keys.IP2LocationKey = ""
	} else if req.IP2LocationKey != nil && strings.TrimSpace(*req.IP2LocationKey) != "" {
		keys.IP2LocationKey = strings.TrimSpace(*req.IP2LocationKey)
	}

	if s.cfg.Store != nil {
		cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取配置失败："+humanizeTunnelError(err))
			return
		}
		cur.IPAPIIsKey = keys.IPAPIIsKey
		cur.ProxyCheckKey = keys.ProxyCheckKey
		cur.ScamalyticsUser = keys.ScamalyticsUser
		cur.ScamalyticsKey = keys.ScamalyticsKey
		cur.IP2LocationKey = keys.IP2LocationKey
		cur.UpdatedAt = time.Now().UTC()
		if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存 IP 情报 API Key 失败："+humanizeTunnelError(err))
			return
		}
	}

	s.ipInspectState.setKeys(keys)
	writeJSON(w, http.StatusOK, s.ipKeysStatusPayload(keys))
}
