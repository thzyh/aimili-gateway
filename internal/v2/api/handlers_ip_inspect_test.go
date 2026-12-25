package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
		if r.URL.Query().Get("key") != "" {
			_, _ = w.Write([]byte(`{"ip":"221.29.9.12","is_datacenter":false,"is_proxy":false,"is_vpn":false,"company":{"name":"SOFTBANK Corp.","abuser_score":"0.0120 (Low)"},"asn":{"asn":17676,"org":"SoftBank Corp.","abuser_score":"0.0200 (Low)"},"location":{"country":"Japan","country_code":"JP","state":"Tokyo","city":"Tokyo"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ip":"221.29.9.12","hostname":"softbank221029009012.bbtec.net","company":"SOFTBANK Corp.","asn":"AS17676 SoftBank Mobile Corp.","city":"Tokyo","region":"Tokyo","country":"Japan"}`))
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

	// Reject private IP cleanly in Chinese.
	badReq := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=127.0.0.1", nil)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for loopback IP, got %d", badRec.Code)
	}

	// Query valid public IP.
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

	// Second call hits 6h cache.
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

	// Configure ipapi.is free key via PUT /api/v2/ip/keys -> clears cache & unlocks 4th risk score!
	putReq := httptest.NewRequest(http.MethodPut, "/api/v2/ip/keys", strings.NewReader(`{"ipapi_is_key":"free-demo-key"}`))
	putRec := httptest.NewRecorder()
	srv.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/v2/ip/keys, got %d: %s", putRec.Code, putRec.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodGet, "/api/v2/ip/inspect?ip=221.29.9.12", nil)
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	var rep3 IPInspectReport
	if err := json.Unmarshal(rec3.Body.Bytes(), &rep3); err != nil {
		t.Fatalf("decode 3 failed: %v", err)
	}
	if rep3.Cached {
		t.Fatalf("expected cache invalidated after updating API keys")
	}
	// Now 4 risk scores: scamalytics(3), proxycheck(66), ipquery(0), ipapi.is(2) -> (3+66+0+2)/4 = 17
	if rep3.CompositeRiskScore != 17 {
		t.Fatalf("expected 4-source average risk 17 after ipapi.is key enabled, got %d", rep3.CompositeRiskScore)
	}
}
