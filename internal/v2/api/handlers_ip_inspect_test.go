package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
)

func TestHandleIPInspectCrossVerificationAndCache(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ipapi-com", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","country":"日本","countryCode":"JP","regionName":"东京都","city":"Minato","isp":"SoftBank Corp.","as":"AS17676 SoftBank Corp.","mobile":false,"proxy":false,"hosting":false}`))
	})
	mux.HandleFunc("/proxycheck", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","221.29.9.12":{"asn":"AS17676","hostname":"softbank221029009012.bbtec.net","provider":"SoftBank Corp.","country":"Japan","isocode":"JP","region":"Tokyo","city":"Tokyo","proxy":"yes","type":"Shadowsocks","risk":66}}`))
	})
	mux.HandleFunc("/ipquery", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ip":"221.29.9.12","isp":{"asn":"AS17676","isp":"SoftBank Corp."},"location":{"country":"Japan","country_code":"JP","state":"Tokyo","city":"Tokyo"},"risk":{"is_mobile":false,"is_vpn":false,"is_tor":false,"is_proxy":false,"is_datacenter":false,"risk_score":0}}`))
	})
	mux.HandleFunc("/ipapi-is", func(w http.ResponseWriter, r *http.Request) {
		k := r.URL.Query().Get("key")
		switch k {
		case "exhausted-key-1111":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"daily quota exceeded"}`))
			return
		case "invalid-key-9999":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid api key"}`))
			return
		case "backup-key-2222", "free-demo-key":
			w.Header().Set("X-Quota-Remaining", "888")
			_, _ = w.Write([]byte(`{"ip":"221.29.9.12","is_datacenter":false,"is_proxy":false,"is_vpn":false,"company":{"name":"SOFTBANK Corp.","abuser_score":"0.0120 (Low)"},"asn":{"asn":17676,"org":"SoftBank Corp.","abuser_score":"0.0200 (Low)"},"location":{"country":"Japan","country_code":"JP","state":"Tokyo","city":"Tokyo"}}`))
			return
		default:
			_, _ = w.Write([]byte(`{"ip":"221.29.9.12","hostname":"softbank221029009012.bbtec.net","company":"SOFTBANK Corp.","asn":"AS17676 SoftBank Mobile Corp.","city":"Tokyo","region":"Tokyo","country":"Japan"}`))
		}
	})
	mux.HandleFunc("/ip2loc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ip":"221.29.9.12","country_code":"JP","country_name":"Japan","region_name":"Tokyo","city_name":"Tokyo","asn":"17676","as":"SoftBank Corp.","is_proxy":false}`))
	})
	mux.HandleFunc("/scamalytics", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><pre>{"ip":"221.29.9.12","score":"3","risk":"low"}</pre></html>`))
	})
	mux.HandleFunc("/ipinfo-bb", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("N"))
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	srv := NewServer(ServerConfig{})
	srv.ipInspectState.httpClient = upstream.Client()
	srv.ipInspectState.endpoints = ipInspectEndpoints{
		ipAPI:       func(string) string { return upstream.URL + "/ipapi-com" },
		proxyCheck:  func(ip, key string) string { return upstream.URL + "/proxycheck?key=" + key },
		ipQuery:     func(string) string { return upstream.URL + "/ipquery" },
		scamalytics: func(string) string { return upstream.URL + "/scamalytics" },
		ipAPIIs:     func(ip, key string) string { return upstream.URL + "/ipapi-is?key=" + key },
		ip2Location: func(ip, key string) string { return upstream.URL + "/ip2loc?key=" + key },
		ipInfoBB:    func(string) string { return upstream.URL + "/ipinfo-bb" },
	}

	// 1. Reject private IP cleanly in Chinese.
	badReq := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=127.0.0.1", nil)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for loopback IP, got %d", badRec.Code)
	}

	// 2. Query valid public IP in keyless mode.
	req := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=221.29.9.12", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var rep IPInspectReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if rep.Cached {
		t.Fatalf("expected Cached=false on first call")
	}
	if rep.SourcesOK != 7 || rep.ConsensusCountryCode != "JP" || rep.ConsensusCountry != "日本" {
		t.Fatalf("unexpected consensus: %+v", rep)
	}
	if rep.NetworkType != "residential" {
		t.Fatalf("expected residential network_type, got %q", rep.NetworkType)
	}
	if rep.CompositeRiskScore != 23 || rep.RiskLevel != "low" {
		t.Fatalf("expected 3-source average risk (3+66+0)/3=23 low, got score=%d level=%s", rep.CompositeRiskScore, rep.RiskLevel)
	}
	if rep.GeoConsistent {
		t.Fatalf("expected GeoConsistent=false due to Minato vs Tokyo city divergence")
	}
	if rep.ProxyHits != 1 {
		t.Fatalf("expected 1 proxy hit, got %d", rep.ProxyHits)
	}
	for _, s := range rep.Sources {
		if s.UsedAPIKey {
			t.Fatalf("expected UsedAPIKey=false in keyless mode for %s", s.Source)
		}
	}

	// 3. Second call hits 6h cache.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=221.29.9.12", nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	var rep2 IPInspectReport
	if err := json.Unmarshal(rec2.Body.Bytes(), &rep2); err != nil {
		t.Fatalf("decode 2 failed: %v", err)
	}
	if !rep2.Cached {
		t.Fatalf("expected Cached=true on second call")
	}

	// 4. Test draft keys via POST /api/v2/ip/keys/test (valid + invalid).
	testGoodReq := httptest.NewRequest(http.MethodPost, "/api/v2/ip/keys/test", strings.NewReader(`{"provider":"ipapi_is","api_key":"backup-key-2222"}`))
	testGoodRec := httptest.NewRecorder()
	srv.ServeHTTP(testGoodRec, testGoodReq)
	if testGoodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on test valid key, got %d: %s", testGoodRec.Code, testGoodRec.Body.String())
	}
	var testGood IPKeyTestResult
	if err := json.Unmarshal(testGoodRec.Body.Bytes(), &testGood); err != nil {
		t.Fatalf("decode testGood failed: %v", err)
	}
	if !testGood.OK || testGood.Status != "valid" || testGood.Remaining == nil || *testGood.Remaining != 888 || !testGood.QuotaExact {
		t.Fatalf("unexpected valid key test result: %+v", testGood)
	}

	testBadReq := httptest.NewRequest(http.MethodPost, "/api/v2/ip/keys/test", strings.NewReader(`{"provider":"ipapi_is","api_key":"invalid-key-9999"}`))
	testBadRec := httptest.NewRecorder()
	srv.ServeHTTP(testBadRec, testBadReq)
	var testBad IPKeyTestResult
	_ = json.Unmarshal(testBadRec.Body.Bytes(), &testBad)
	if testBad.OK || testBad.Status != "invalid" {
		t.Fatalf("expected invalid status for bad key, got %+v", testBad)
	}

	// 5. Add 2 keys for ipapi_is (Key 1 exhausted, Key 2 healthy) + 1 duplicate to test dedupe.
	addReq := httptest.NewRequest(http.MethodPost, "/api/v2/ip/keys", strings.NewReader(`{
		"provider": "ipapi_is",
		"keys": [
			{"label": "主号", "api_key": "exhausted-key-1111"},
			{"label": "备号", "api_key": "backup-key-2222"},
			{"label": "重复", "api_key": "backup-key-2222"}
		]
	}`))
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /api/v2/ip/keys, got %d: %s", addRec.Code, addRec.Body.String())
	}
	var poolResp IPKeysPoolResponse
	if err := json.Unmarshal(addRec.Body.Bytes(), &poolResp); err != nil {
		t.Fatalf("decode poolResp failed: %v", err)
	}
	if poolResp.Added != 2 || poolResp.Skipped != 1 || poolResp.TotalKeys != 2 {
		t.Fatalf("expected Added=2 Skipped=1 TotalKeys=2, got %+v", poolResp)
	}
	// Ensure raw API key is NEVER leaked in response JSON.
	if strings.Contains(addRec.Body.String(), "backup-key-2222") || strings.Contains(addRec.Body.String(), "exhausted-key-1111") {
		t.Fatalf("raw API key leaked in GET/POST /api/v2/ip/keys response!")
	}

	// 6. Inspect IP -> Key 1 hits 429, auto-marks exhausted, seamlessly rotates to Key 2 in same request!
	req3 := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=221.29.9.12", nil)
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	var rep3 IPInspectReport
	if err := json.Unmarshal(rec3.Body.Bytes(), &rep3); err != nil {
		t.Fatalf("decode 3 failed: %v", err)
	}
	if rep3.Cached {
		t.Fatalf("expected cache invalidated after adding API keys")
	}
	// Now 4 risk scores: scamalytics(3), proxycheck(66), ipquery(0), ipapi.is(2) -> (3+66+0+2)/4 = 17
	if rep3.CompositeRiskScore != 17 {
		t.Fatalf("expected 4-source average risk 17 after ipapi.is key enabled, got %d", rep3.CompositeRiskScore)
	}
	var ipapiSrc *IPSourceReport
	for i := range rep3.Sources {
		if rep3.Sources[i].Source == "ipapi.is" {
			ipapiSrc = &rep3.Sources[i]
			break
		}
	}
	if ipapiSrc == nil || !ipapiSrc.OK {
		t.Fatalf("expected ipapi.is source OK, got %+v", ipapiSrc)
	}
	if !ipapiSrc.UsedAPIKey || !ipapiSrc.RotatedFromExhausted || !strings.Contains(ipapiSrc.KeyLabel, "备号") {
		t.Fatalf("expected automatic rotation to backup key, got %+v", ipapiSrc)
	}
	if ipapiSrc.QuotaRemaining == nil || *ipapiSrc.QuotaRemaining != 888 || !ipapiSrc.QuotaExact || ipapiSrc.QuotaLimit != 1000 {
		t.Fatalf("expected exact remaining quota 888/1000, got %+v", ipapiSrc)
	}

	// 7. Verify pool snapshot reflects Key 1 = exhausted and Key 2 = valid with remaining 888.
	getKeysReq := httptest.NewRequest(http.MethodGet, "/api/v2/ip/keys", nil)
	getKeysRec := httptest.NewRecorder()
	srv.ServeHTTP(getKeysRec, getKeysReq)
	var snap IPKeysPoolResponse
	_ = json.Unmarshal(getKeysRec.Body.Bytes(), &snap)
	var prov *IPProviderPoolView
	for i := range snap.Providers {
		if snap.Providers[i].Provider == providerIPAPIIs {
			prov = &snap.Providers[i]
			break
		}
	}
	if prov == nil || prov.ExhaustedKeys != 1 || prov.ActiveKeys != 1 || prov.TotalRemaining != 888 {
		t.Fatalf("expected 1 exhausted + 1 active with 888 remaining, got %+v", prov)
	}

	// 8. Delete both keys and verify return to keyless mode.
	for _, k := range prov.Keys {
		delReq := httptest.NewRequest(http.MethodDelete, "/api/v2/ip/keys/"+k.ID, nil)
		delRec := httptest.NewRecorder()
		srv.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusOK {
			t.Fatalf("expected 200 deleting key %s, got %d", k.ID, delRec.Code)
		}
	}
	req4 := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=221.29.9.12", nil)
	rec4 := httptest.NewRecorder()
	srv.ServeHTTP(rec4, req4)
	var rep4 IPInspectReport
	_ = json.Unmarshal(rec4.Body.Bytes(), &rep4)
	for _, s := range rep4.Sources {
		if s.Source == "ipapi.is" && s.UsedAPIKey {
			t.Fatalf("expected ipapi.is back to keyless mode after deleting all keys")
		}
	}
}

func TestIPInspectAllSourcesFailedReturnsUnknownAndDeletedLegacyKeyNeverResurrects(t *testing.T) {
	// 1) All 7 sources fail -> risk_level must be "unknown" and score -1 (never fake "low" risk 0)
	now := time.Now().UTC()
	failedSources := []IPSourceReport{
		{Source: "scamalytics.com", OK: false, Error: "timeout"},
		{Source: "proxycheck.io", OK: false, Error: "timeout"},
		{Source: "ipquery.io", OK: false, Error: "timeout"},
		{Source: "ip-api.com", OK: false, Error: "timeout"},
		{Source: "ipapi.is", OK: false, Error: "timeout"},
		{Source: "ip2location.io", OK: false, Error: "timeout"},
		{Source: "blackbox.ipinfo.app", OK: false, Error: "timeout"},
	}
	rep := aggregateIPInspectReports("198.51.100.55", failedSources, now)
	if rep.SourcesOK != 0 || rep.RiskLevel != "unknown" || rep.CompositeRiskScore != -1 {
		t.Fatalf("expected unknown/-1 when all sources fail, got level=%q score=%d ok=%d", rep.RiskLevel, rep.CompositeRiskScore, rep.SourcesOK)
	}

	// 2) Legacy single-key column migrated on boot is wiped so deleting key persists across restart
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "legacy_keys.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.SaveV2SubscriptionConfig(ctx, store.V2SubscriptionConfig{
		Token:      "tok123",
		SocksUser:  "u",
		SocksPass:  "p",
		IPAPIIsKey: "legacy-ipapi-key-xyz",
	}); err != nil {
		t.Fatal(err)
	}

	// First boot migrates legacy key and wipes old column
	s1 := newIPInspectState()
	s1.loadFromStore(st)
	snap1 := s1.poolSnapshot()
	var keyID string
	for _, p := range snap1.Providers {
		if p.Provider == providerIPAPIIs && len(p.Keys) == 1 {
			keyID = p.Keys[0].ID
		}
	}
	if keyID == "" {
		t.Fatalf("expected legacy ipapi.is key migrated on first boot, got %+v", snap1)
	}

	// Delete migrated key
	deleted, err := s1.deleteKey(ctx, keyID)
	if err != nil || !deleted {
		t.Fatalf("deleteKey failed: deleted=%v err=%v", deleted, err)
	}

	// Simulate restart: new state loading from same SQLite store MUST NOT resurrect deleted key
	s2 := newIPInspectState()
	s2.loadFromStore(st)
	snap2 := s2.poolSnapshot()
	if snap2.TotalKeys != 0 {
		t.Fatalf("deleted legacy key resurrected after restart: %+v", snap2)
	}
}
