package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseCFSourceLinesFiltersNonOfficialProxyIPs(t *testing.T) {
	cidrs := parseIPv4CIDRs(defaultCloudflareIPv4CIDRs)
	body := `
saas.sin.fan:443#CM随机优选 | BestCF.pages.dev
172.66.0.172:443#CF 电信优选 | 172.66.0.172
188.164.248.18:443#CF 电信优选 | 188.164.248.18
188.164.248.143:443#CF 电信优选 | 188.164.248.143
104.17.145.145:443#CF 电信优选 | 104.17.145.145
172.66.0.172:443#重复条目
`
	items, filtered := parseCFSourceLines(body, cfPreferredSource{Name: "090227/电信", DefaultISP: "ct"}, cidrs)
	if filtered != 2 {
		t.Fatalf("expected 2 non-CF ProxyIPs filtered, got %d", filtered)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 unique official CF IPs, got %d (%+v)", len(items), items)
	}
	if items[0].Address != "172.66.0.172" || items[1].Address != "104.17.145.145" {
		t.Fatalf("unexpected items: %+v", items)
	}
	if !items[0].OfficialVerified || items[0].ISP != "ct" || items[0].ISPLabel != "电信" {
		t.Fatalf("unexpected metadata: %+v", items[0])
	}
}

func TestParseCFSourceLinesExtractsSpeedMetricAndCloudFlareYesISP(t *testing.T) {
	cidrs := parseIPv4CIDRs(defaultCloudflareIPv4CIDRs)

	speedBody := "104.18.45.170#CF-77.50MB/s\n172.64.147.35#CF-74.50MB/s\n"
	speedItems, filtered := parseCFSourceLines(speedBody, cfPreferredSource{Name: "ip.164746.xyz", DefaultISP: "speed"}, cidrs)
	if filtered != 0 || len(speedItems) != 2 {
		t.Fatalf("expected 2 speed items and 0 filtered, got len=%d filtered=%d", len(speedItems), filtered)
	}
	if speedItems[0].Metric != "77.50 MB/s" {
		t.Fatalf("expected metric '77.50 MB/s', got %q", speedItems[0].Metric)
	}

	cfYesBody := "198.41.208.248#CM-Default\n198.41.209.61#CU-Default\n198.41.208.91#CT-Default\n"
	cfYesItems, _ := parseCFSourceLines(cfYesBody, cfPreferredSource{Name: "CloudFlareYes", DefaultISP: ""}, cidrs)
	if len(cfYesItems) != 3 {
		t.Fatalf("expected 3 CloudFlareYes items, got %d", len(cfYesItems))
	}
	if cfYesItems[0].ISP != "cmcc" || cfYesItems[1].ISP != "cu" || cfYesItems[2].ISP != "ct" {
		t.Fatalf("unexpected ISP detection: %+v", cfYesItems)
	}
}

func TestHandleCFPreferredIPsAggregationFilterAndCache(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/speed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("104.18.45.170#CF-77.50MB/s\n"))
	})
	mux.HandleFunc("/ct", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("172.66.0.172:443#CF 电信优选\n188.164.248.18:443#伪装代理\n"))
	})
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	srv := NewServer(ServerConfig{})
	srv.cfState.cidrURL = "" // Use built-in official CF CIDRs in offline test.
	srv.cfState.httpClient = upstream.Client()
	srv.cfState.sources = []cfPreferredSource{
		{Name: "ip.164746.xyz", URL: upstream.URL + "/speed", DefaultISP: "speed"},
		{Name: "090227/电信", URL: upstream.URL + "/ct", DefaultISP: "ct"},
		{Name: "失效源", URL: upstream.URL + "/bad", DefaultISP: "cu"},
	}
	srv.cfState.domains = []cfCuratedDomain{
		{Host: "cf.090227.xyz", Source: "自动优选域名", Note: "官方 CF 段"},
		{Host: "fake.example.com", Source: "非官方域名", Note: "应被过滤"},
	}
	srv.cfState.lookupIPv4 = func(ctx context.Context, host string) ([]net.IP, error) {
		if host == "cf.090227.xyz" {
			return []net.IP{net.ParseIP("104.21.71.249"), net.ParseIP("172.67.172.155")}, nil
		}
		return []net.IP{net.ParseIP("23.227.38.33")}, nil
	}

	// First request populates cache.
	req := httptest.NewRequest(http.MethodGet, "/api/v2/cf/preferred-ips", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp CFPreferredResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if resp.Cached {
		t.Fatalf("expected first call Cached=false")
	}
	if resp.FilteredNonCF != 1 {
		t.Fatalf("expected 1 non-CF IP filtered, got %d", resp.FilteredNonCF)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 official IP items, got %d (%+v)", len(resp.Items), resp.Items)
	}
	if len(resp.Domains) != 1 || resp.Domains[0].Address != "cf.090227.xyz" {
		t.Fatalf("expected only official CF domain verified, got %+v", resp.Domains)
	}
	if len(resp.SourcesOK) != 2 || len(resp.SourcesFailed) != 1 {
		t.Fatalf("unexpected source status: ok=%v failed=%v", resp.SourcesOK, resp.SourcesFailed)
	}

	// Second request with isp=ct hits cache and filters.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v2/cf/preferred-ips?isp=ct", nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	var resp2 CFPreferredResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode 2 failed: %v", err)
	}
	if !resp2.Cached {
		t.Fatalf("expected second call Cached=true")
	}
	if len(resp2.Items) != 1 || resp2.Items[0].Address != "172.66.0.172" {
		t.Fatalf("expected filtered ct item 172.66.0.172, got %+v", resp2.Items)
	}
}

func TestHandleCFPreferredIPsAnti1034StaticAndLivePrecheck(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/speed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(
			"173.245.58.226#CF-85.0MB/s\n" + // Known 1034 restricted range
				"104.18.44.240#CF-78.0MB/s\n" + // Clean IP passing live precheck
				"104.21.12.34#CF-70.0MB/s\n" + // Fails live precheck with 1034
				"172.67.20.30#CF-60.0MB/s\n", // Fails live precheck due to timeout
		))
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	srv := NewServer(ServerConfig{})
	srv.cfState.cidrURL = ""
	srv.cfState.httpClient = upstream.Client()
	srv.cfState.sources = []cfPreferredSource{
		{Name: "ip.164746.xyz", URL: upstream.URL + "/speed", DefaultISP: "speed"},
	}
	srv.cfState.domains = []cfCuratedDomain{
		{Host: "good-cf.example", Source: "优选域名", Note: "通过预检"},
		{Host: "restricted-cf.example", Source: "优选域名", Note: "解析到 173.245 受限段"},
	}
	srv.cfState.lookupIPv4 = func(ctx context.Context, host string) ([]net.IP, error) {
		if host == "good-cf.example" {
			return []net.IP{net.ParseIP("104.18.44.240")}, nil
		}
		return []net.IP{net.ParseIP("173.245.58.226")}, nil
	}
	srv.cfState.precheckFn = func(ctx context.Context, ip, cfDomain string) cfPrecheckResult {
		if cfDomain != "cdn.example.com" {
			t.Errorf("unexpected precheck domain: %q", cfDomain)
		}
		switch ip {
		case "104.18.44.240":
			return cfPrecheckResult{ok: true, rttMs: 42}
		case "104.21.12.34":
			return cfPrecheckResult{ok: false, restricted1034: true, rttMs: 30}
		default:
			return cfPrecheckResult{ok: false}
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v2/cf/preferred-ips?domain=cdn.example.com", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp CFPreferredResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if !resp.PrecheckPerformed || resp.PrecheckDomain != "cdn.example.com" {
		t.Fatalf("expected precheck performed for cdn.example.com, got %+v", resp)
	}
	// Static 173.245.58.226 (1 IP + 1 domain) + live 104.21.12.34 (1 IP) => 3 filtered as 1034
	if resp.Filtered1034 != 3 {
		t.Fatalf("expected Filtered1034=3, got %d", resp.Filtered1034)
	}
	if len(resp.Items) != 1 || resp.Items[0].Address != "104.18.44.240" || !resp.Items[0].PrecheckOK || resp.Items[0].PrecheckRTTMs != 42 {
		t.Fatalf("expected only 104.18.44.240 passing precheck, got %+v", resp.Items)
	}
	if len(resp.Domains) != 1 || resp.Domains[0].Address != "good-cf.example" || !resp.Domains[0].PrecheckOK {
		t.Fatalf("expected only good-cf.example passing precheck, got %+v", resp.Domains)
	}
}
