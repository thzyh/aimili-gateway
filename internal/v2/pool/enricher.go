package pool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
)

const (
	defaultIPAPIBatchURL = "http://ip-api.com/batch?fields=status,query,countryCode,regionName,city,isp,org,hosting,proxy,mobile&lang=zh-CN"
	defaultEnrichTTL     = 6 * time.Hour
	maxIPAPIBatchSize    = 100
)

// IPClass categorizes a node's IP purity and residential status.
type IPClass string

const (
	IPClassResidential  IPClass = "residential"
	IPClassDatacenter   IPClass = "datacenter"
	IPClassPublicShared IPClass = "public_shared"
	IPClassUnknown      IPClass = "unknown"
)

// IPEnrichStore is the minimal persistence contract needed for 6h enrichment caching.
type IPEnrichStore interface {
	ListV2IPEnrichSince(ctx context.Context, since time.Time) (map[string]store.V2IPEnrichRecord, error)
	UpsertV2IPEnrich(ctx context.Context, rec store.V2IPEnrichRecord) error
}

// Enricher batches IP lookups against ip-api.com/batch with a 6-hour cache.
type Enricher struct {
	BatchURL string
	TTL      time.Duration
	Client   *http.Client
	Store    IPEnrichStore
	NowFunc  func() time.Time

	mu    sync.RWMutex
	cache map[string]store.V2IPEnrichRecord
}

// NewEnricher creates an IP classifier with 6h caching.
func NewEnricher(batchURL string, client *http.Client, st IPEnrichStore) *Enricher {
	if strings.TrimSpace(batchURL) == "" {
		batchURL = defaultIPAPIBatchURL
	}
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	return &Enricher{
		BatchURL: batchURL,
		TTL:      defaultEnrichTTL,
		Client:   client,
		Store:    st,
		NowFunc:  func() time.Time { return time.Now().UTC() },
		cache:    make(map[string]store.V2IPEnrichRecord),
	}
}

// WarmFromStore loads fresh (<6h) cached enrichment entries from SQLite.
func (e *Enricher) WarmFromStore(ctx context.Context) error {
	if e.Store == nil {
		return nil
	}
	since := e.NowFunc().Add(-e.TTL)
	recs, err := e.Store.ListV2IPEnrichSince(ctx, since)
	if err != nil {
		return err
	}
	e.mu.Lock()
	for ip, rec := range recs {
		e.cache[ip] = rec
	}
	e.mu.Unlock()
	return nil
}

type ipAPIBatchResponse struct {
	Status      string `json:"status"`
	Query       string `json:"query"`
	CountryCode string `json:"countryCode"`
	RegionName  string `json:"regionName"`
	City        string `json:"city"`
	ISP         string `json:"isp"`
	Org         string `json:"org"`
	Hosting     bool   `json:"hosting"`
	Proxy       bool   `json:"proxy"`
	Mobile      bool   `json:"mobile"`
}

// EnrichBatch classifies up to N IPs using cache first and ip-api.com/batch (chunks of 100) for misses.
func (e *Enricher) EnrichBatch(ctx context.Context, ips []string) (map[string]store.V2IPEnrichRecord, error) {
	now := e.NowFunc()
	result := make(map[string]store.V2IPEnrichRecord, len(ips))
	var missing []string
	seenMissing := make(map[string]bool)

	e.mu.RLock()
	for _, ip := range ips {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		if rec, ok := e.cache[ip]; ok && now.Sub(rec.FetchedAt) < e.TTL {
			result[ip] = rec
			continue
		}
		if !seenMissing[ip] {
			seenMissing[ip] = true
			missing = append(missing, ip)
		}
	}
	e.mu.RUnlock()

	var firstErr error
	for start := 0; start < len(missing); start += maxIPAPIBatchSize {
		end := start + maxIPAPIBatchSize
		if end > len(missing) {
			end = len(missing)
		}
		chunk := missing[start:end]
		fetched, err := e.fetchChunk(ctx, chunk, now)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		e.mu.Lock()
		for ip, rec := range fetched {
			e.cache[ip] = rec
			result[ip] = rec
		}
		e.mu.Unlock()
		if e.Store != nil {
			for _, rec := range fetched {
				_ = e.Store.UpsertV2IPEnrich(ctx, rec)
			}
		}
	}
	return result, firstErr
}

func (e *Enricher) fetchChunk(ctx context.Context, ips []string, now time.Time) (map[string]store.V2IPEnrichRecord, error) {
	payload, err := json.Marshal(ips)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.BatchURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ip-api batch http %d", resp.StatusCode)
	}
	var items []ipAPIBatchResponse
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("ip enrichment returned empty response")
	}
	out := make(map[string]store.V2IPEnrichRecord, len(items))
	for _, it := range items {
		if it.Status != "success" || it.Query == "" {
			continue
		}
		out[it.Query] = store.V2IPEnrichRecord{
			IP:          it.Query,
			CountryCode: strings.ToUpper(strings.TrimSpace(it.CountryCode)),
			Region:      strings.TrimSpace(it.RegionName),
			City:        strings.TrimSpace(it.City),
			ISP:         strings.TrimSpace(it.ISP),
			Org:         strings.TrimSpace(it.Org),
			Hosting:     it.Hosting,
			Proxy:       it.Proxy,
			Mobile:      it.Mobile,
			FetchedAt:   now,
		}
	}
	return out, nil
}

var commercialVPNOrHostKeywords = []string{
	"packethub",
	"nordvpn",
	"m247",
	"datacamp",
	"cdn77",
	"surfshark",
	"expressvpn",
	"mullvad",
	"proton",
	"tzulo",
	"vultr",
	"choopa",
	"digitalocean",
	"linode",
	"hetzner",
	"ovh",
	"leaseweb",
	"amazon",
	"google cloud",
	"microsoft corporation",
	"oracle cloud",
	"cloudflare",
}

func isCommercialVPNOrHostProvider(isp, org string) bool {
	hay := strings.ToLower(strings.TrimSpace(isp) + " " + strings.TrimSpace(org))
	if hay == "" {
		return false
	}
	for _, kw := range commercialVPNOrHostKeywords {
		if strings.Contains(hay, kw) {
			return true
		}
	}
	return false
}

// ClassifyIP combines hostname rules, ip-api hosting/proxy flags, and commercial VPN/cloud ISP
// markers into a clear IPClass.
func ClassifyIP(hostName string, rec *store.V2IPEnrichRecord) IPClass {
	if IsPublicSharedHost(hostName) {
		return IPClassPublicShared
	}
	if rec == nil {
		return IPClassUnknown
	}
	if rec.Hosting {
		return IPClassDatacenter
	}
	if rec.Proxy && !rec.Mobile {
		return IPClassDatacenter
	}
	if isCommercialVPNOrHostProvider(rec.ISP, rec.Org) {
		return IPClassDatacenter
	}
	return IPClassResidential
}
