package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"github.com/thzyh/aimili-gateway/internal/store"
)

const (
	ipInspectCacheTTL     = 6 * time.Hour
	ipInspectCacheMaxSize = 128
	ipInspectSourceLimit  = 32 * 1024
	ipInspectHTMLLimit    = 96 * 1024
	ipInspectTimeout      = 4500 * time.Millisecond
	ipKeyTestProbeIP      = "1.1.1.1"
)

const (
	providerIPAPIIs     = "ipapi_is"
	providerProxyCheck  = "proxycheck"
	providerScamalytics = "scamalytics"
	providerIP2Location = "ip2location"
)

type ipProviderMeta struct {
	Provider         string
	Name             string
	QuotaLimit       int
	QuotaPeriod      string // "daily" | "monthly"
	FreeNote         string
	RequiresUsername bool
	RegisterURL      string
}

var ipProviderOrder = []string{
	providerIPAPIIs,
	providerProxyCheck,
	providerScamalytics,
	providerIP2Location,
}

var ipProviderCatalog = map[string]ipProviderMeta{
	providerIPAPIIs: {
		Provider:         providerIPAPIIs,
		Name:             "ipapi.is",
		QuotaLimit:       1000,
		QuotaPeriod:      "daily",
		FreeNote:         "1,000 次/天 · 解锁第 4 个独立风险分（服务商实时返回剩余次数）",
		RequiresUsername: false,
		RegisterURL:      "https://ipapi.is/",
	},
	providerProxyCheck: {
		Provider:         providerProxyCheck,
		Name:             "proxycheck.io",
		QuotaLimit:       1000,
		QuotaPeriod:      "daily",
		FreeNote:         "免 Key 100 次/天 → 填 Key 1,000 次/天（多 Key 用完自动轮换）",
		RequiresUsername: false,
		RegisterURL:      "https://proxycheck.io/",
	},
	providerScamalytics: {
		Provider:         providerScamalytics,
		Name:             "scamalytics.com",
		QuotaLimit:       5000,
		QuotaPeriod:      "monthly",
		FreeNote:         "5,000 次/月 · 走官方 JSON API，避免网页解析波动",
		RequiresUsername: true,
		RegisterURL:      "https://scamalytics.com/ip/api/pricing",
	},
	providerIP2Location: {
		Provider:         providerIP2Location,
		Name:             "ip2location.io",
		QuotaLimit:       50000,
		QuotaPeriod:      "monthly",
		FreeNote:         "免 Key 1,000 次/天 → 填 Key 50,000 次/月（精准地理库）",
		RequiresUsername: false,
		RegisterURL:      "https://www.ip2location.io/",
	},
}

// IPSourceReport captures one external IP intelligence provider's raw verdict and API key usage.
type IPSourceReport struct {
	Source               string `json:"source"`
	OK                   bool   `json:"ok"`
	LatencyMs            int64  `json:"latency_ms"`
	Country              string `json:"country,omitempty"`
	CountryCode          string `json:"country_code,omitempty"`
	Region               string `json:"region,omitempty"`
	City                 string `json:"city,omitempty"`
	ISP                  string `json:"isp,omitempty"`
	ASN                  string `json:"asn,omitempty"`
	Hostname             string `json:"hostname,omitempty"`
	RiskScore            *int   `json:"risk_score,omitempty"`
	IsProxy              *bool  `json:"is_proxy,omitempty"`
	IsVPN                *bool  `json:"is_vpn,omitempty"`
	IsTor                *bool  `json:"is_tor,omitempty"`
	IsDatacenter         *bool  `json:"is_datacenter,omitempty"`
	IsMobile             *bool  `json:"is_mobile,omitempty"`
	ProxyType            string `json:"proxy_type,omitempty"`
	Error                string `json:"error,omitempty"`
	UsedAPIKey           bool   `json:"used_api_key"`
	KeyLabel             string `json:"key_label,omitempty"`
	QuotaRemaining       *int   `json:"quota_remaining,omitempty"`
	QuotaLimit           int    `json:"quota_limit,omitempty"`
	QuotaPeriod          string `json:"quota_period,omitempty"`
	QuotaExact           bool   `json:"quota_exact,omitempty"`
	RotatedFromExhausted bool   `json:"rotated_from_exhausted,omitempty"`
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

// IPIntelKeyView is the safe, masked representation of one API key in the pool.
type IPIntelKeyView struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Label          string `json:"label"`
	Username       string `json:"username,omitempty"`
	MaskedKey      string `json:"masked_key"`
	QuotaLimit     int    `json:"quota_limit"`
	QuotaPeriod    string `json:"quota_period"`
	UsedCount      int    `json:"used_count"`
	Remaining      int    `json:"remaining"`
	QuotaExact     bool   `json:"quota_exact"`
	LastStatus     string `json:"last_status"` // "untested" | "valid" | "exhausted" | "invalid"
	LastError      string `json:"last_error,omitempty"`
	ExhaustedUntil string `json:"exhausted_until,omitempty"`
	LastUsedAt     string `json:"last_used_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// IPProviderPoolView summarizes one provider's key pool and remaining aggregate quota.
type IPProviderPoolView struct {
	Provider         string           `json:"provider"`
	Name             string           `json:"name"`
	QuotaLimit       int              `json:"quota_limit"`
	QuotaPeriod      string           `json:"quota_period"`
	FreeNote         string           `json:"free_note"`
	RequiresUsername bool             `json:"requires_username"`
	RegisterURL      string           `json:"register_url"`
	TotalKeys        int              `json:"total_keys"`
	ActiveKeys       int              `json:"active_keys"`
	ExhaustedKeys    int              `json:"exhausted_keys"`
	InvalidKeys      int              `json:"invalid_keys"`
	TotalRemaining   int              `json:"total_remaining"`
	TotalQuota       int              `json:"total_quota"`
	Keys             []IPIntelKeyView `json:"keys"`
}

// IPKeysPoolResponse is returned by GET / POST / DELETE /api/v2/ip/keys.
type IPKeysPoolResponse struct {
	Providers       []IPProviderPoolView `json:"providers"`
	ConfiguredCount int                  `json:"configured_count"`
	TotalKeys       int                  `json:"total_keys"`
	Added           int                  `json:"added,omitempty"`
	Skipped         int                  `json:"skipped,omitempty"`
}

// IPKeyTestResult is returned by POST /api/v2/ip/keys/test.
type IPKeyTestResult struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status"` // "valid" | "exhausted" | "invalid" | "error"
	Message       string `json:"message"`
	LatencyMs     int64  `json:"latency_ms"`
	Remaining     *int   `json:"remaining,omitempty"`
	QuotaLimit    int    `json:"quota_limit"`
	QuotaPeriod   string `json:"quota_period"`
	QuotaExact    bool   `json:"quota_exact"`
	SampleSummary string `json:"sample_summary,omitempty"`
}

type ipInspectCacheEntry struct {
	report   IPInspectReport
	cachedAt time.Time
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
	store      *store.Store
	cache      map[string]ipInspectCacheEntry
	pool       map[string][]store.V2IPIntelKey
	httpClient *http.Client
	endpoints  ipInspectEndpoints
	nowFn      func() time.Time
}

func newIPInspectState() *ipInspectState {
	return &ipInspectState{
		cache: make(map[string]ipInspectCacheEntry),
		pool:  make(map[string][]store.V2IPIntelKey),
		httpClient: &http.Client{
			Timeout: ipInspectTimeout,
		},
		nowFn: func() time.Time { return time.Now().UTC() },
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

func generateIPKeyID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "ipk_" + hex.EncodeToString(b)
}

func maskSecretKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= 8 {
		if len(r) <= 2 {
			return "••••"
		}
		return string(r[:1]) + "••••" + string(r[len(r)-1:])
	}
	return string(r[:4]) + "••••" + string(r[len(r)-4:])
}

func currentPeriodKey(period string, now time.Time) string {
	u := now.UTC()
	if period == "monthly" {
		return u.Format("2006-01")
	}
	return u.Format("2006-01-02")
}

func nextPeriodReset(period string, now time.Time) time.Time {
	u := now.UTC()
	if period == "monthly" {
		return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

func periodLabelCN(period string) string {
	if period == "monthly" {
		return "本月"
	}
	return "今日"
}

func normalizeKeyForNow(k *store.V2IPIntelKey, now time.Time) bool {
	meta, ok := ipProviderCatalog[k.Provider]
	changed := false
	if ok {
		if k.QuotaLimit <= 0 {
			k.QuotaLimit = meta.QuotaLimit
			changed = true
		}
		if k.QuotaPeriod == "" {
			k.QuotaPeriod = meta.QuotaPeriod
			changed = true
		}
	}
	if k.QuotaPeriod == "" {
		k.QuotaPeriod = "daily"
		changed = true
	}
	curPeriod := currentPeriodKey(k.QuotaPeriod, now)
	if k.PeriodKey != curPeriod {
		k.PeriodKey = curPeriod
		k.UsedCount = 0
		k.RemoteRemaining = -1
		if k.LastStatus == "exhausted" {
			k.LastStatus = "valid"
			k.LastError = ""
		}
		k.ExhaustedUntil = time.Time{}
		changed = true
	}
	if k.LastStatus == "exhausted" && !k.ExhaustedUntil.IsZero() && !now.Before(k.ExhaustedUntil) {
		k.LastStatus = "valid"
		k.LastError = ""
		k.ExhaustedUntil = time.Time{}
		if k.RemoteRemaining == 0 {
			k.RemoteRemaining = -1
		}
		changed = true
	}
	if k.LastStatus == "" {
		k.LastStatus = "untested"
		changed = true
	}
	return changed
}

func computeKeyRemaining(k store.V2IPIntelKey, now time.Time) (remaining int, exact bool) {
	copyKey := k
	normalizeKeyForNow(&copyKey, now)
	if copyKey.LastStatus == "invalid" {
		return 0, false
	}
	if copyKey.LastStatus == "exhausted" {
		return 0, copyKey.RemoteRemaining >= 0
	}
	if copyKey.RemoteRemaining >= 0 {
		return copyKey.RemoteRemaining, true
	}
	rem := copyKey.QuotaLimit - copyKey.UsedCount
	if rem < 0 {
		rem = 0
	}
	return rem, false
}

func formatKeyDisplayLabel(k store.V2IPIntelKey, index int) string {
	masked := maskSecretKey(k.APIKey)
	if strings.TrimSpace(k.Label) != "" {
		return fmt.Sprintf("%s (%s)", strings.TrimSpace(k.Label), masked)
	}
	return fmt.Sprintf("Key %d (%s)", index+1, masked)
}

func (st *ipInspectState) loadFromStore(s *store.Store) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.store = s
	st.pool = make(map[string][]store.V2IPIntelKey)
	if s == nil {
		return
	}
	ctx := context.Background()
	now := st.nowFn()

	existing, err := s.ListV2IPIntelKeys(ctx)
	if err == nil {
		for _, k := range existing {
			if _, ok := ipProviderCatalog[k.Provider]; !ok {
				continue
			}
			if normalizeKeyForNow(&k, now) {
				_ = s.UpsertV2IPIntelKey(ctx, k)
			}
			st.pool[k.Provider] = append(st.pool[k.Provider], k)
		}
	}

	// One-time seamless migration from legacy single-key columns in v2_subscription_config.
	if subCfg, ok, err := s.GetV2SubscriptionConfig(ctx); err == nil && ok {
		hadLegacy := strings.TrimSpace(subCfg.IPAPIIsKey) != "" ||
			strings.TrimSpace(subCfg.ProxyCheckKey) != "" ||
			strings.TrimSpace(subCfg.ScamalyticsKey) != "" ||
			strings.TrimSpace(subCfg.IP2LocationKey) != ""
		allPersisted := true
		migrate := func(provider, username, apiKey string) {
			apiKey = strings.TrimSpace(apiKey)
			username = strings.TrimSpace(username)
			if apiKey == "" {
				return
			}
			if provider == providerScamalytics && username == "" {
				return
			}
			for _, cur := range st.pool[provider] {
				if cur.APIKey == apiKey && cur.Username == username {
					return
				}
			}
			meta := ipProviderCatalog[provider]
			entry := store.V2IPIntelKey{
				ID:              generateIPKeyID(),
				Provider:        provider,
				Label:           fmt.Sprintf("Key %d", len(st.pool[provider])+1),
				Username:        username,
				APIKey:          apiKey,
				QuotaLimit:      meta.QuotaLimit,
				QuotaPeriod:     meta.QuotaPeriod,
				PeriodKey:       currentPeriodKey(meta.QuotaPeriod, now),
				UsedCount:       0,
				RemoteRemaining: -1,
				LastStatus:      "untested",
				CreatedAt:       now,
			}
			if err := s.UpsertV2IPIntelKey(ctx, entry); err != nil {
				allPersisted = false
				return
			}
			st.pool[provider] = append(st.pool[provider], entry)
		}
		migrate(providerIPAPIIs, "", subCfg.IPAPIIsKey)
		migrate(providerProxyCheck, "", subCfg.ProxyCheckKey)
		migrate(providerScamalytics, subCfg.ScamalyticsUser, subCfg.ScamalyticsKey)
		migrate(providerIP2Location, "", subCfg.IP2LocationKey)
		if hadLegacy && allPersisted {
			_ = s.ClearLegacyIPIntelKeys(ctx)
		}
	}
}

func (st *ipInspectState) persistKeyLocked(ctx context.Context, k store.V2IPIntelKey) {
	if st.store != nil {
		_ = st.store.UpsertV2IPIntelKey(ctx, k)
	}
}

func (st *ipInspectState) clearCacheLocked() {
	st.cache = make(map[string]ipInspectCacheEntry)
}

type addIPKeyItem struct {
	Label    string `json:"label"`
	Username string `json:"username"`
	APIKey   string `json:"api_key"`
}

func (st *ipInspectState) addKeys(ctx context.Context, provider string, items []addIPKeyItem) (added int, skipped int, err error) {
	meta, ok := ipProviderCatalog[provider]
	if !ok {
		return 0, 0, fmt.Errorf("不支持的情报源类型：%s", provider)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.nowFn()
	list := st.pool[provider]

	for _, item := range items {
		keyVal := strings.TrimSpace(item.APIKey)
		userVal := strings.TrimSpace(item.Username)
		labelVal := strings.TrimSpace(item.Label)
		if keyVal == "" {
			continue
		}
		if meta.RequiresUsername && userVal == "" {
			return added, skipped, fmt.Errorf("%s 需要同时填写 API 用户名与 API Key", meta.Name)
		}
		dup := false
		for _, cur := range list {
			if cur.APIKey == keyVal && cur.Username == userVal {
				dup = true
				break
			}
		}
		if dup {
			skipped++
			continue
		}
		if labelVal == "" {
			labelVal = fmt.Sprintf("Key %d", len(list)+1)
		}
		entry := store.V2IPIntelKey{
			ID:              generateIPKeyID(),
			Provider:        provider,
			Label:           labelVal,
			Username:        userVal,
			APIKey:          keyVal,
			QuotaLimit:      meta.QuotaLimit,
			QuotaPeriod:     meta.QuotaPeriod,
			PeriodKey:       currentPeriodKey(meta.QuotaPeriod, now),
			UsedCount:       0,
			RemoteRemaining: -1,
			LastStatus:      "untested",
			CreatedAt:       now.Add(time.Duration(added) * time.Millisecond),
		}
		if st.store != nil {
			if err := st.store.UpsertV2IPIntelKey(ctx, entry); err != nil {
				return added, skipped, err
			}
		}
		list = append(list, entry)
		added++
	}
	st.pool[provider] = list
	if added > 0 {
		st.clearCacheLocked()
	}
	return added, skipped, nil
}

func (st *ipInspectState) deleteKey(ctx context.Context, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	found := false
	for _, list := range st.pool {
		for _, k := range list {
			if k.ID == id {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return false, nil
	}
	if st.store != nil {
		if err := st.store.DeleteV2IPIntelKey(ctx, id); err != nil {
			return false, err
		}
	}
	for prov, list := range st.pool {
		next := make([]store.V2IPIntelKey, 0, len(list))
		for _, k := range list {
			if k.ID == id {
				continue
			}
			next = append(next, k)
		}
		if len(next) != len(list) {
			st.pool[prov] = next
		}
	}
	st.clearCacheLocked()
	return true, nil
}

func (st *ipInspectState) clearProviderKeys(ctx context.Context, provider string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	list := st.pool[provider]
	for _, k := range list {
		if st.store != nil {
			if err := st.store.DeleteV2IPIntelKey(ctx, k.ID); err != nil {
				return err
			}
		}
	}
	delete(st.pool, provider)
	st.clearCacheLocked()
	return nil
}

func (st *ipInspectState) findKeyByID(id string) (store.V2IPIntelKey, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.nowFn()
	for prov, list := range st.pool {
		for i := range list {
			if list[i].ID == id {
				if normalizeKeyForNow(&list[i], now) {
					st.pool[prov] = list
					st.persistKeyLocked(context.Background(), list[i])
				}
				return list[i], true
			}
		}
	}
	return store.V2IPIntelKey{}, false
}

func (st *ipInspectState) poolSnapshot() IPKeysPoolResponse {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.nowFn()

	providers := make([]IPProviderPoolView, 0, len(ipProviderOrder))
	configuredCount := 0
	totalKeys := 0

	for _, prov := range ipProviderOrder {
		meta := ipProviderCatalog[prov]
		list := st.pool[prov]
		pv := IPProviderPoolView{
			Provider:         meta.Provider,
			Name:             meta.Name,
			QuotaLimit:       meta.QuotaLimit,
			QuotaPeriod:      meta.QuotaPeriod,
			FreeNote:         meta.FreeNote,
			RequiresUsername: meta.RequiresUsername,
			RegisterURL:      meta.RegisterURL,
			Keys:             make([]IPIntelKeyView, 0, len(list)),
		}
		for i := range list {
			if normalizeKeyForNow(&list[i], now) {
				st.persistKeyLocked(context.Background(), list[i])
			}
			k := list[i]
			rem, exact := computeKeyRemaining(k, now)
			pv.TotalKeys++
			totalKeys++
			switch k.LastStatus {
			case "exhausted":
				pv.ExhaustedKeys++
			case "invalid":
				pv.InvalidKeys++
			default:
				pv.ActiveKeys++
				pv.TotalRemaining += rem
				pv.TotalQuota += k.QuotaLimit
			}
			exhaustedStr := ""
			if !k.ExhaustedUntil.IsZero() && k.LastStatus == "exhausted" {
				exhaustedStr = k.ExhaustedUntil.UTC().Format(time.RFC3339)
			}
			lastUsedStr := ""
			if !k.LastUsedAt.IsZero() {
				lastUsedStr = k.LastUsedAt.UTC().Format(time.RFC3339)
			}
			label := strings.TrimSpace(k.Label)
			if label == "" {
				label = fmt.Sprintf("Key %d", i+1)
			}
			pv.Keys = append(pv.Keys, IPIntelKeyView{
				ID:             k.ID,
				Provider:       k.Provider,
				Label:          label,
				Username:       k.Username,
				MaskedKey:      maskSecretKey(k.APIKey),
				QuotaLimit:     k.QuotaLimit,
				QuotaPeriod:    k.QuotaPeriod,
				UsedCount:      k.UsedCount,
				Remaining:      rem,
				QuotaExact:     exact,
				LastStatus:     k.LastStatus,
				LastError:      k.LastError,
				ExhaustedUntil: exhaustedStr,
				LastUsedAt:     lastUsedStr,
				CreatedAt:      k.CreatedAt.UTC().Format(time.RFC3339),
			})
		}
		if pv.TotalKeys > 0 {
			configuredCount++
		}
		providers = append(providers, pv)
	}

	return IPKeysPoolResponse{
		Providers:       providers,
		ConfiguredCount: configuredCount,
		TotalKeys:       totalKeys,
	}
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

func (st *ipInspectState) fetchHTTP(ctx context.Context, rawURL string, maxBytes int64, accept string) (int, http.Header, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, ipInspectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := st.httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, body, nil
}

func (st *ipInspectState) fetchBodyLimit(ctx context.Context, rawURL string, maxBytes int64, accept string) ([]byte, error) {
	code, _, body, err := st.fetchHTTP(ctx, rawURL, maxBytes, accept)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", code)
	}
	return body, nil
}

func (st *ipInspectState) fetchBody(ctx context.Context, rawURL string) ([]byte, error) {
	return st.fetchBodyLimit(ctx, rawURL, ipInspectSourceLimit, "application/json")
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

type keyAttemptOutcome int

const (
	outcomeOK keyAttemptOutcome = iota
	outcomeExhausted
	outcomeInvalid
	outcomeTransientError
)

type keyAttemptResult struct {
	Report          IPSourceReport
	Outcome         keyAttemptOutcome
	RemoteRemaining int       // >= 0 if provider returned exact remaining quota; -1 otherwise
	ResetAt         time.Time // optional exact reset time from provider headers
	ErrorMessage    string
}

func parseQuotaHeaderInt(h http.Header, keys ...string) int {
	if h == nil {
		return -1
	}
	for _, k := range keys {
		if v := strings.TrimSpace(h.Get(k)); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				return n
			}
		}
	}
	return -1
}

func parseQuotaResetHeader(h http.Header, keys ...string) time.Time {
	if h == nil {
		return time.Time{}
	}
	for _, k := range keys {
		if v := strings.TrimSpace(h.Get(k)); v != "" {
			if ts, err := strconv.ParseInt(v, 10, 64); err == nil && ts > 1_700_000_000 {
				return time.Unix(ts, 0).UTC()
			}
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				return t.UTC()
			}
		}
	}
	return time.Time{}
}

func (st *ipInspectState) candidateKeysForProvider(provider string) (candidates []store.V2IPIntelKey, indexMap map[string]int, hadAnyConfigured bool, hadExhaustedBefore bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.nowFn()
	list := st.pool[provider]
	hadAnyConfigured = len(list) > 0
	indexMap = make(map[string]int, len(list))
	for i := range list {
		if normalizeKeyForNow(&list[i], now) {
			st.persistKeyLocked(context.Background(), list[i])
		}
		k := list[i]
		indexMap[k.ID] = i
		if k.LastStatus == "invalid" {
			continue
		}
		if k.LastStatus == "exhausted" {
			hadExhaustedBefore = true
			continue
		}
		candidates = append(candidates, k)
	}
	return candidates, indexMap, hadAnyConfigured, hadExhaustedBefore
}

func (st *ipInspectState) recordKeyOutcome(ctx context.Context, provider, keyID string, res keyAttemptResult) (updated store.V2IPIntelKey, remaining int, exact bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.nowFn()
	list := st.pool[provider]
	for i := range list {
		if list[i].ID != keyID {
			continue
		}
		normalizeKeyForNow(&list[i], now)
		list[i].LastUsedAt = now
		switch res.Outcome {
		case outcomeOK:
			list[i].UsedCount++
			list[i].LastStatus = "valid"
			list[i].LastError = ""
			list[i].ExhaustedUntil = time.Time{}
			if res.RemoteRemaining >= 0 {
				list[i].RemoteRemaining = res.RemoteRemaining
			}
			rem, ex := computeKeyRemaining(list[i], now)
			if rem == 0 {
				list[i].LastStatus = "exhausted"
				list[i].LastError = "本周期额度已用尽，下次将自动轮换下一把 Key"
				if !res.ResetAt.IsZero() {
					list[i].ExhaustedUntil = res.ResetAt
				} else {
					list[i].ExhaustedUntil = nextPeriodReset(list[i].QuotaPeriod, now)
				}
			}
			st.pool[provider] = list
			st.persistKeyLocked(ctx, list[i])
			return list[i], rem, ex
		case outcomeExhausted:
			list[i].LastStatus = "exhausted"
			list[i].RemoteRemaining = 0
			if list[i].UsedCount < list[i].QuotaLimit {
				list[i].UsedCount = list[i].QuotaLimit
			}
			if !res.ResetAt.IsZero() {
				list[i].ExhaustedUntil = res.ResetAt
			} else {
				list[i].ExhaustedUntil = nextPeriodReset(list[i].QuotaPeriod, now)
			}
			list[i].LastError = firstNonEmptyStr(res.ErrorMessage, "额度已耗尽")
			st.pool[provider] = list
			st.persistKeyLocked(ctx, list[i])
			return list[i], 0, true
		case outcomeInvalid:
			list[i].LastStatus = "invalid"
			list[i].LastError = firstNonEmptyStr(res.ErrorMessage, "API Key 无效或未授权")
			st.pool[provider] = list
			st.persistKeyLocked(ctx, list[i])
			return list[i], 0, false
		}
		return list[i], 0, false
	}
	return store.V2IPIntelKey{}, 0, false
}

func (st *ipInspectState) runWithKeyPool(
	ctx context.Context,
	provider string,
	tryWithKey func(ctx context.Context, k store.V2IPIntelKey) keyAttemptResult,
	fallbackKeyless func(ctx context.Context) IPSourceReport,
) IPSourceReport {
	candidates, indexMap, hadAnyConfigured, hadExhaustedBefore := st.candidateKeysForProvider(provider)
	rotated := hadExhaustedBefore
	var lastErrReport *IPSourceReport

	for _, k := range candidates {
		attempt := tryWithKey(ctx, k)
		switch attempt.Outcome {
		case outcomeOK:
			updated, rem, exact := st.recordKeyOutcome(ctx, provider, k.ID, attempt)
			rep := attempt.Report
			rep.UsedAPIKey = true
			rep.KeyLabel = formatKeyDisplayLabel(updated, indexMap[k.ID])
			rep.QuotaRemaining = intPtr(rem)
			rep.QuotaLimit = updated.QuotaLimit
			rep.QuotaPeriod = updated.QuotaPeriod
			rep.QuotaExact = exact
			rep.RotatedFromExhausted = rotated
			return rep
		case outcomeExhausted:
			st.recordKeyOutcome(ctx, provider, k.ID, attempt)
			rotated = true
			r := attempt.Report
			lastErrReport = &r
			continue
		case outcomeInvalid:
			st.recordKeyOutcome(ctx, provider, k.ID, attempt)
			r := attempt.Report
			lastErrReport = &r
			continue
		default:
			r := attempt.Report
			lastErrReport = &r
			// Transient network/5xx error: do not mark key bad; fall back or return.
			return r
		}
	}

	// No usable key left (either unconfigured or all keys exhausted/invalid): fall back to keyless mode.
	rep := fallbackKeyless(ctx)
	rep.UsedAPIKey = false
	if !rep.OK && hadAnyConfigured && lastErrReport != nil && lastErrReport.Error != "" {
		rep.Error = fmt.Sprintf("Key 池均不可用（%s），免 Key 回退亦失败：%s", lastErrReport.Error, rep.Error)
	}
	return rep
}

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

func (st *ipInspectState) attemptProxyCheck(ctx context.Context, ip, key string) keyAttemptResult {
	t0 := time.Now()
	rep := IPSourceReport{Source: "proxycheck.io"}
	code, headers, body, err := st.fetchHTTP(ctx, st.endpoints.proxyCheck(ip, key), ipInspectSourceLimit, "application/json")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code == http.StatusTooManyRequests {
		rep.Error = "今日查询额度已耗尽（HTTP 429）"
		return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ResetAt: parseQuotaResetHeader(headers, "X-RateLimit-Reset"), ErrorMessage: rep.Error}
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		rep.Error = fmt.Sprintf("API Key 无效或被拒绝（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		if code != http.StatusOK {
			rep.Error = fmt.Sprintf("服务返回 HTTP %d", code)
			return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = "返回格式解析失败"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	var statusStr, msgStr string
	if v, ok := raw["status"]; ok {
		_ = json.Unmarshal(v, &statusStr)
	}
	if v, ok := raw["message"]; ok {
		_ = json.Unmarshal(v, &msgStr)
	}
	lowerStatus := strings.ToLower(strings.TrimSpace(statusStr))
	lowerMsg := strings.ToLower(strings.TrimSpace(msgStr))
	if lowerStatus == "denied" || lowerStatus == "error" {
		if strings.Contains(lowerMsg, "exhausted") || strings.Contains(lowerMsg, "limit") || strings.Contains(lowerMsg, "exceeded") || strings.Contains(lowerMsg, "queries") {
			rep.Error = "今日查询额度已耗尽"
			return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ErrorMessage: rep.Error}
		}
		if strings.Contains(lowerMsg, "key") || strings.Contains(lowerMsg, "invalid") || strings.Contains(lowerMsg, "denied") {
			rep.Error = "API Key 无效或未启用"
			return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = "接口返回拒绝：" + firstNonEmptyStr(msgStr, statusStr)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code != http.StatusOK {
		rep.Error = fmt.Sprintf("HTTP %d", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	entryRaw, ok := raw[ip]
	if !ok {
		rep.Error = "未返回目标 IP 数据"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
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
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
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
	return keyAttemptResult{Report: rep, Outcome: outcomeOK, RemoteRemaining: -1}
}

func (st *ipInspectState) queryProxyCheck(ctx context.Context, ip string) IPSourceReport {
	return st.runWithKeyPool(
		ctx,
		providerProxyCheck,
		func(ctx context.Context, k store.V2IPIntelKey) keyAttemptResult {
			return st.attemptProxyCheck(ctx, ip, k.APIKey)
		},
		func(ctx context.Context) IPSourceReport {
			return st.attemptProxyCheck(ctx, ip, "").Report
		},
	)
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

func (st *ipInspectState) attemptIPAPIIs(ctx context.Context, ip, key string) keyAttemptResult {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ipapi.is"}
	code, headers, body, err := st.fetchHTTP(ctx, st.endpoints.ipAPIIs(ip, key), ipInspectSourceLimit, "application/json")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	remoteRem := parseQuotaHeaderInt(headers, "X-Quota-Remaining", "X-RateLimit-Remaining")
	resetAt := parseQuotaResetHeader(headers, "X-Quota-Reset", "X-RateLimit-Reset")

	if code == http.StatusTooManyRequests {
		rep.Error = "今日查询额度已耗尽（HTTP 429）"
		return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ResetAt: resetAt, ErrorMessage: rep.Error}
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		rep.Error = fmt.Sprintf("API Key 无效或未授权（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		if code != http.StatusOK {
			rep.Error = fmt.Sprintf("HTTP %d", code)
			return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = "返回格式解析失败"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if errRaw, hasErr := raw["error"]; hasErr {
		var errStr string
		_ = json.Unmarshal(errRaw, &errStr)
		low := strings.ToLower(errStr)
		if strings.Contains(low, "quota") || strings.Contains(low, "limit") || strings.Contains(low, "exceeded") || strings.Contains(low, "429") {
			rep.Error = "今日查询额度已耗尽"
			return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ResetAt: resetAt, ErrorMessage: rep.Error}
		}
		if strings.Contains(low, "key") || strings.Contains(low, "auth") || strings.Contains(low, "invalid") || strings.Contains(low, "unauthorized") {
			rep.Error = "API Key 无效"
			return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = firstNonEmptyStr(errStr, fmt.Sprintf("HTTP %d", code))
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code != http.StatusOK {
		rep.Error = fmt.Sprintf("HTTP %d", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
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
	maxAbuserScore := -1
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
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: remoteRem, ResetAt: resetAt, ErrorMessage: rep.Error}
	}
	rep.OK = true
	return keyAttemptResult{Report: rep, Outcome: outcomeOK, RemoteRemaining: remoteRem, ResetAt: resetAt}
}

func (st *ipInspectState) queryIPAPIIs(ctx context.Context, ip string) IPSourceReport {
	return st.runWithKeyPool(
		ctx,
		providerIPAPIIs,
		func(ctx context.Context, k store.V2IPIntelKey) keyAttemptResult {
			return st.attemptIPAPIIs(ctx, ip, k.APIKey)
		},
		func(ctx context.Context) IPSourceReport {
			return st.attemptIPAPIIs(ctx, ip, "").Report
		},
	)
}

var (
	scamScoreRe = regexp.MustCompile(`"score"\s*:\s*"?(\d+)"?`)
	scamTitleRe = regexp.MustCompile(`Fraud Score:\s*(\d+)`)
	scamRiskRe  = regexp.MustCompile(`"risk"\s*:\s*"([^"]+)"`)
)

func (st *ipInspectState) attemptScamalyticsAPI(ctx context.Context, ip, user, key string) keyAttemptResult {
	t0 := time.Now()
	rep := IPSourceReport{Source: "scamalytics.com"}
	if st.endpoints.scamalyticsAPI == nil {
		rep.Error = "未配置官方 API 端点"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	code, _, body, err := st.fetchHTTP(ctx, st.endpoints.scamalyticsAPI(ip, user, key), ipInspectSourceLimit, "application/json")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code == http.StatusTooManyRequests {
		rep.Error = "本月查询额度已耗尽（HTTP 429）"
		return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ErrorMessage: rep.Error}
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		rep.Error = fmt.Sprintf("用户名或 API Key 无效（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	var apiResp struct {
		Status       string `json:"status"`
		Error        string `json:"error"`
		Score        *int   `json:"score"`
		Risk         string `json:"risk"`
		IsDatacenter *bool  `json:"is_datacenter"`
		IsVPN        *bool  `json:"is_vpn"`
		IsProxy      *bool  `json:"is_proxy"`
		IsTor        *bool  `json:"is_tor"`
		Credits      *struct {
			Used      *int `json:"used"`
			Remaining *int `json:"remaining"`
		} `json:"credits"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		rep.Error = fmt.Sprintf("返回格式解析失败（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if strings.EqualFold(apiResp.Status, "error") || apiResp.Error != "" {
		low := strings.ToLower(apiResp.Error)
		if strings.Contains(low, "credit") || strings.Contains(low, "quota") || strings.Contains(low, "limit") || strings.Contains(low, "exhausted") {
			rep.Error = "本月查询额度已耗尽"
			return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ErrorMessage: rep.Error}
		}
		if strings.Contains(low, "invalid") || strings.Contains(low, "auth") || strings.Contains(low, "key") || strings.Contains(low, "denied") || strings.Contains(low, "forbidden") || strings.Contains(low, "user") {
			rep.Error = "API 用户名或 Key 无效"
			return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = firstNonEmptyStr(apiResp.Error, "官方 API 返回异常")
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code != http.StatusOK || apiResp.Score == nil {
		rep.Error = fmt.Sprintf("未返回欺诈分（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	remoteRem := -1
	if apiResp.Credits != nil && apiResp.Credits.Remaining != nil && *apiResp.Credits.Remaining >= 0 {
		remoteRem = *apiResp.Credits.Remaining
	}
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
	return keyAttemptResult{Report: rep, Outcome: outcomeOK, RemoteRemaining: remoteRem}
}

func (st *ipInspectState) queryScamalyticsKeyless(ctx context.Context, ip string) IPSourceReport {
	t0 := time.Now()
	rep := IPSourceReport{Source: "scamalytics.com"}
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

func (st *ipInspectState) queryScamalytics(ctx context.Context, ip string) IPSourceReport {
	return st.runWithKeyPool(
		ctx,
		providerScamalytics,
		func(ctx context.Context, k store.V2IPIntelKey) keyAttemptResult {
			return st.attemptScamalyticsAPI(ctx, ip, k.Username, k.APIKey)
		},
		func(ctx context.Context) IPSourceReport {
			return st.queryScamalyticsKeyless(ctx, ip)
		},
	)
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

func (st *ipInspectState) attemptIP2Location(ctx context.Context, ip, key string) keyAttemptResult {
	t0 := time.Now()
	rep := IPSourceReport{Source: "ip2location.io"}
	code, headers, body, err := st.fetchHTTP(ctx, st.endpoints.ip2Location(ip, key), ipInspectSourceLimit, "application/json")
	rep.LatencyMs = time.Since(t0).Milliseconds()
	if err != nil {
		rep.Error = humanizeTunnelError(err)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code == http.StatusTooManyRequests {
		rep.Error = "本月查询额度已耗尽（HTTP 429）"
		return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ResetAt: parseQuotaResetHeader(headers, "X-RateLimit-Reset"), ErrorMessage: rep.Error}
	}
	var payload struct {
		Error *struct {
			ErrorCode    int    `json:"error_code"`
			ErrorMessage string `json:"error_message"`
		} `json:"error"`
		CountryCode string `json:"country_code"`
		CountryName string `json:"country_name"`
		RegionName  string `json:"region_name"`
		CityName    string `json:"city_name"`
		ASN         string `json:"asn"`
		AS          string `json:"as"`
		IsProxy     *bool  `json:"is_proxy"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			rep.Error = fmt.Sprintf("API Key 无效（HTTP %d）", code)
			return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = "返回格式解析失败"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if payload.Error != nil {
		ec := payload.Error.ErrorCode
		low := strings.ToLower(payload.Error.ErrorMessage)
		if ec == 10007 || strings.Contains(low, "credit") || strings.Contains(low, "limit") || strings.Contains(low, "quota") || strings.Contains(low, "exceeded") {
			rep.Error = "本月查询额度已耗尽"
			return keyAttemptResult{Report: rep, Outcome: outcomeExhausted, RemoteRemaining: 0, ErrorMessage: rep.Error}
		}
		if ec == 10000 || ec == 10001 || strings.Contains(low, "invalid") || strings.Contains(low, "key") || code == http.StatusUnauthorized || code == http.StatusForbidden {
			rep.Error = "API Key 无效或未启用"
			return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
		}
		rep.Error = firstNonEmptyStr(payload.Error.ErrorMessage, fmt.Sprintf("错误码 %d", ec))
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		rep.Error = fmt.Sprintf("API Key 无效（HTTP %d）", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeInvalid, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if code != http.StatusOK {
		rep.Error = fmt.Sprintf("HTTP %d", code)
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
	}
	if payload.CountryCode == "" && payload.CountryName == "" {
		rep.Error = "未命中记录"
		return keyAttemptResult{Report: rep, Outcome: outcomeTransientError, RemoteRemaining: -1, ErrorMessage: rep.Error}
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
	return keyAttemptResult{Report: rep, Outcome: outcomeOK, RemoteRemaining: -1}
}

func (st *ipInspectState) queryIP2Location(ctx context.Context, ip string) IPSourceReport {
	return st.runWithKeyPool(
		ctx,
		providerIP2Location,
		func(ctx context.Context, k store.V2IPIntelKey) keyAttemptResult {
			return st.attemptIP2Location(ctx, ip, k.APIKey)
		},
		func(ctx context.Context) IPSourceReport {
			return st.attemptIP2Location(ctx, ip, "").Report
		},
	)
}

func (st *ipInspectState) testKeyCredential(ctx context.Context, provider, username, apiKey, savedKeyID string) IPKeyTestResult {
	meta, ok := ipProviderCatalog[provider]
	if !ok {
		return IPKeyTestResult{OK: false, Status: "error", Message: "不支持的情报源类型"}
	}
	apiKey = strings.TrimSpace(apiKey)
	username = strings.TrimSpace(username)
	if apiKey == "" {
		return IPKeyTestResult{OK: false, Status: "invalid", Message: "请先输入要测试的 API Key", QuotaLimit: meta.QuotaLimit, QuotaPeriod: meta.QuotaPeriod}
	}
	if meta.RequiresUsername && username == "" {
		return IPKeyTestResult{OK: false, Status: "invalid", Message: "Scamalytics 需要同时填写 API 用户名与 API Key", QuotaLimit: meta.QuotaLimit, QuotaPeriod: meta.QuotaPeriod}
	}

	var attempt keyAttemptResult
	switch provider {
	case providerIPAPIIs:
		attempt = st.attemptIPAPIIs(ctx, ipKeyTestProbeIP, apiKey)
	case providerProxyCheck:
		attempt = st.attemptProxyCheck(ctx, ipKeyTestProbeIP, apiKey)
	case providerScamalytics:
		attempt = st.attemptScamalyticsAPI(ctx, ipKeyTestProbeIP, username, apiKey)
	case providerIP2Location:
		attempt = st.attemptIP2Location(ctx, ipKeyTestProbeIP, apiKey)
	}

	res := IPKeyTestResult{
		LatencyMs:   attempt.Report.LatencyMs,
		QuotaLimit:  meta.QuotaLimit,
		QuotaPeriod: meta.QuotaPeriod,
	}

	switch attempt.Outcome {
	case outcomeOK:
		res.OK = true
		res.Status = "valid"
		var rem int
		var exact bool
		if savedKeyID != "" {
			_, rem, exact = st.recordKeyOutcome(ctx, provider, savedKeyID, attempt)
		} else {
			if attempt.RemoteRemaining >= 0 {
				rem = attempt.RemoteRemaining
				exact = true
			} else {
				rem = meta.QuotaLimit - 1
				if rem < 0 {
					rem = 0
				}
				exact = false
			}
		}
		res.Remaining = intPtr(rem)
		res.QuotaExact = exact
		parts := []string{}
		if attempt.Report.CountryCode != "" {
			parts = append(parts, attempt.Report.CountryCode)
		}
		if attempt.Report.RiskScore != nil {
			parts = append(parts, fmt.Sprintf("风险分 %d", *attempt.Report.RiskScore))
		}
		if attempt.Report.ISP != "" {
			parts = append(parts, attempt.Report.ISP)
		}
		if len(parts) > 0 {
			res.SampleSummary = fmt.Sprintf("探测 %s：%s", ipKeyTestProbeIP, strings.Join(parts, " · "))
		}
		exactTag := "网关估算"
		if exact {
			exactTag = "服务商实时返回"
		}
		res.Message = fmt.Sprintf("Key 有效！剩余 %d / %d 次（%s，%s）", rem, meta.QuotaLimit, periodLabelCN(meta.QuotaPeriod), exactTag)
	case outcomeExhausted:
		if savedKeyID != "" {
			st.recordKeyOutcome(ctx, provider, savedKeyID, attempt)
		}
		res.OK = false
		res.Status = "exhausted"
		res.Remaining = intPtr(0)
		res.QuotaExact = true
		res.Message = "该 Key 本周期额度已耗尽：" + firstNonEmptyStr(attempt.ErrorMessage, "已触发配额上限")
	case outcomeInvalid:
		if savedKeyID != "" {
			st.recordKeyOutcome(ctx, provider, savedKeyID, attempt)
		}
		res.OK = false
		res.Status = "invalid"
		res.Message = "Key 验证失败：" + firstNonEmptyStr(attempt.ErrorMessage, "API Key 无效或未授权")
	default:
		res.OK = false
		res.Status = "error"
		res.Message = "网络或上游服务暂时异常：" + firstNonEmptyStr(attempt.ErrorMessage, attempt.Report.Error, "请稍后重试")
	}
	return res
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

	results := make([]IPSourceReport, 7)
	var wg sync.WaitGroup
	wg.Add(7)
	go func() { defer wg.Done(); results[0] = st.queryScamalytics(ctx, ip) }()
	go func() { defer wg.Done(); results[1] = st.queryProxyCheck(ctx, ip) }()
	go func() { defer wg.Done(); results[2] = st.queryIPQuery(ctx, ip) }()
	go func() { defer wg.Done(); results[3] = st.queryIPAPI(ctx, ip) }()
	go func() { defer wg.Done(); results[4] = st.queryIPAPIIs(ctx, ip) }()
	go func() { defer wg.Done(); results[5] = st.queryIP2Location(ctx, ip) }()
	go func() { defer wg.Done(); results[6] = st.queryIPInfoBlackbox(ctx, ip) }()
	wg.Wait()

	rep := aggregateIPInspectReports(ip, results, st.nowFn())
	if rep.SourcesOK > 0 {
		st.mu.Lock()
		if len(st.cache) >= ipInspectCacheMaxSize {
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
		st.cache[ip] = ipInspectCacheEntry{report: rep, cachedAt: st.nowFn()}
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

	compositeScore := 0
	riskLevel := "low"
	riskLabel := "低风险 · 较纯净"
	if sourcesOK == 0 {
		compositeScore = -1
		riskLevel = "unknown"
		riskLabel = "无法判断 · 情报源均无响应"
	} else {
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

		switch {
		case compositeScore >= 61:
			riskLevel = "high"
			riskLabel = "高风险 · 易触发验证码/风控"
		case compositeScore >= 26:
			riskLevel = "medium"
			riskLabel = "中风险 · 含代理历史或波动"
		}
		if sourcesOK <= 2 {
			riskLabel += "（有效源较少）"
		}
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

func (s *Server) handleIPKeysGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ipInspectState.poolSnapshot())
}

func (s *Server) handleIPKeysPost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string         `json:"provider"`
		Keys     []addIPKeyItem `json:"keys"`
		// Also accept single-item shorthand
		Label    string `json:"label"`
		Username string `json:"username"`
		APIKey   string `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	items := req.Keys
	if len(items) == 0 && strings.TrimSpace(req.APIKey) != "" {
		items = []addIPKeyItem{{Label: req.Label, Username: req.Username, APIKey: req.APIKey}}
	}
	if len(items) == 0 {
		writeErr(w, http.StatusBadRequest, "请至少填写 1 个有效的 API Key")
		return
	}
	added, skipped, err := s.ipInspectState.addKeys(r.Context(), strings.TrimSpace(req.Provider), items)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	snap := s.ipInspectState.poolSnapshot()
	snap.Added = added
	snap.Skipped = skipped
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleIPKeyDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少要删除的 Key ID")
		return
	}
	found, err := s.ipInspectState.deleteKey(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "删除 API Key 失败："+humanizeTunnelError(err))
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, "未找到对应的 API Key")
		return
	}
	writeJSON(w, http.StatusOK, s.ipInspectState.poolSnapshot())
}

func (s *Server) handleIPKeyTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		KeyID    string `json:"key_id"`
		Provider string `json:"provider"`
		Username string `json:"username"`
		APIKey   string `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if id := strings.TrimSpace(req.KeyID); id != "" {
		k, ok := s.ipInspectState.findKeyByID(id)
		if !ok {
			writeErr(w, http.StatusNotFound, "未找到对应的已保存 API Key")
			return
		}
		res := s.ipInspectState.testKeyCredential(r.Context(), k.Provider, k.Username, k.APIKey, k.ID)
		writeJSON(w, http.StatusOK, res)
		return
	}
	res := s.ipInspectState.testKeyCredential(r.Context(), strings.TrimSpace(req.Provider), req.Username, req.APIKey, "")
	writeJSON(w, http.StatusOK, res)
}

// handleIPKeysPut keeps backward compatibility with v2.5.1 single-key clients by appending into the key pool.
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
	if req.ClearIPAPIIs {
		_ = s.ipInspectState.clearProviderKeys(r.Context(), providerIPAPIIs)
	} else if req.IPAPIIsKey != nil && strings.TrimSpace(*req.IPAPIIsKey) != "" {
		_, _, _ = s.ipInspectState.addKeys(r.Context(), providerIPAPIIs, []addIPKeyItem{{APIKey: *req.IPAPIIsKey}})
	}
	if req.ClearProxyCheck {
		_ = s.ipInspectState.clearProviderKeys(r.Context(), providerProxyCheck)
	} else if req.ProxyCheckKey != nil && strings.TrimSpace(*req.ProxyCheckKey) != "" {
		_, _, _ = s.ipInspectState.addKeys(r.Context(), providerProxyCheck, []addIPKeyItem{{APIKey: *req.ProxyCheckKey}})
	}
	if req.ClearScamalytics {
		_ = s.ipInspectState.clearProviderKeys(r.Context(), providerScamalytics)
	} else if req.ScamalyticsUser != nil && req.ScamalyticsKey != nil && strings.TrimSpace(*req.ScamalyticsKey) != "" {
		_, _, _ = s.ipInspectState.addKeys(r.Context(), providerScamalytics, []addIPKeyItem{{Username: *req.ScamalyticsUser, APIKey: *req.ScamalyticsKey}})
	}
	if req.ClearIP2Location {
		_ = s.ipInspectState.clearProviderKeys(r.Context(), providerIP2Location)
	} else if req.IP2LocationKey != nil && strings.TrimSpace(*req.IP2LocationKey) != "" {
		_, _, _ = s.ipInspectState.addKeys(r.Context(), providerIP2Location, []addIPKeyItem{{APIKey: *req.IP2LocationKey}})
	}
	writeJSON(w, http.StatusOK, s.ipInspectState.poolSnapshot())
}
