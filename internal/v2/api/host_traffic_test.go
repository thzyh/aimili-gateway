package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/store"
)

func TestHostTrafficTrackerDailyAndQuotaAccounting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed 2 previous days inside the same billing cycle (reset day 1).
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	_ = st.AddV2HostTrafficDelta(ctx, "2026-12-29", 10*1000*1000*1000, 9*1000*1000*1000, now)
	_ = st.AddV2HostTrafficDelta(ctx, "2026-12-30", 12*1000*1000*1000, 11*1000*1000*1000, now)

	var curRX int64 = 1000
	var curTX int64 = 1000
	tr := &HostTrafficTracker{
		store:   st,
		nowFunc: func() time.Time { return now },
		readFn:  func() (string, int64, int64, bool) { return "eth0", curRX, curTX, true },
	}
	tr.Sample(ctx) // baseline

	// Advance 60 seconds and add 1 GB RX + 1 GB TX today.
	now = now.Add(60 * time.Second)
	curRX += 1 * 1000 * 1000 * 1000
	curTX += 1 * 1000 * 1000 * 1000
	tr.Sample(ctx)

	snap := tr.Snapshot(ctx)
	if !snap.Available || snap.Iface != "eth0" {
		t.Fatalf("expected available eth0 traffic snapshot, got %+v", snap)
	}
	if snap.Day1.RXBytes != 1_000_000_000 || snap.Day1.TXBytes != 1_000_000_000 || snap.Day1.Ratio != 1.0 {
		t.Fatalf("unexpected day1 stats: %+v", snap.Day1)
	}
	if snap.Day7.RXBytes != 23_000_000_000 || snap.Day7.TXBytes != 21_000_000_000 || snap.Day7.DaysCounted != 3 {
		t.Fatalf("unexpected day7 stats: %+v", snap.Day7)
	}
	// Default quota = 500 GB bidirectional -> used = 44 GB, remaining = 456 GB.
	if snap.Cycle.UsedBytes != 44_000_000_000 || snap.Cycle.RemainingBytes != 456_000_000_000 {
		t.Fatalf("unexpected bidirectional cycle quota: %+v", snap.Cycle)
	}

	// Switch to outbound-only 500 GB quota -> used = 21 GB, remaining = 479 GB.
	cfg, _ := st.GetV2RouterSettings(ctx)
	cfg.TrafficBillingMode = "outbound"
	cfg.TrafficQuotaGB = 500
	_ = st.SaveV2RouterSettings(ctx, cfg)

	snap2 := tr.Snapshot(ctx)
	if snap2.Cycle.BillingMode != "outbound" || snap2.Cycle.UsedBytes != 21_000_000_000 || snap2.Cycle.RemainingBytes != 479_000_000_000 {
		t.Fatalf("unexpected outbound cycle quota: %+v", snap2.Cycle)
	}
}

func TestEvoxtOfficialTrafficFetchAndCache(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "evoxt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, _ = EnsureSubscriptionConfig(ctx, st, "", "198.51.100.77")

	var gotAuth, gotUser, gotServerIP, gotServiceID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/listserver" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotUser = r.URL.Query().Get("username")
		gotServerIP = r.URL.Query().Get("serverip")
		gotServiceID = r.URL.Query().Get("serviceid")
		if gotAuth != "Basic "+base64.StdEncoding.EncodeToString([]byte("pub_demo:priv_demo")) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 1012638,
			"name": "VM-0.5 | Hong Kong",
			"bandwidth": "250",
			"used_bandwidth": "12.45",
			"nextduedate": "2027-01-31",
			"status": "Active"
		}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	tr := &HostTrafficTracker{
		store:        st,
		nowFunc:      func() time.Time { return now },
		readFn:       func() (string, int64, int64, bool) { return "eth0", 100, 100, true },
		httpClient:   srv.Client(),
		evoxtBaseURL: srv.URL,
	}

	// 1. Blank ServerID should auto-fallback to gateway public_host as serverip.
	res := tr.TestOfficialTraffic(ctx, OfficialTrafficConfig{
		Provider:   "evoxt",
		Username:   "demo@example.com",
		PublicKey:  "pub_demo",
		PrivateKey: "priv_demo",
	}, true)
	if !res.Available || res.Provider != "evoxt" {
		t.Fatalf("expected available evoxt result, got %+v", res)
	}
	if gotUser != "demo@example.com" || gotServerIP != "198.51.100.77" || gotServiceID != "" {
		t.Fatalf("unexpected query params: user=%q ip=%q sid=%q", gotUser, gotServerIP, gotServiceID)
	}
	if res.QuotaGB != 250 || res.UsedGB != 12.45 || res.RemainingGB != 237.55 || res.UsedPercent != 5.0 || res.NextResetDate != "2027-01-31" {
		t.Fatalf("unexpected parsed evoxt numbers: %+v", res)
	}

	// 2. Numeric ServerID should use serviceid query param.
	_ = tr.TestOfficialTraffic(ctx, OfficialTrafficConfig{
		Provider:   "evoxt",
		Username:   "demo@example.com",
		PublicKey:  "pub_demo",
		PrivateKey: "priv_demo",
		ServerID:   "1012638",
	}, false)
	if gotServiceID != "1012638" || gotServerIP != "" {
		t.Fatalf("expected serviceid=1012638, got sid=%q ip=%q", gotServiceID, gotServerIP)
	}

	// 3. Wrong secret should return localized Chinese 401 message.
	bad := tr.TestOfficialTraffic(ctx, OfficialTrafficConfig{
		Provider:   "evoxt",
		Username:   "demo@example.com",
		PublicKey:  "pub_demo",
		PrivateKey: "wrong_secret",
	}, false)
	if bad.Available || !strings.Contains(bad.Error, "401") {
		t.Fatalf("expected Chinese 401 error, got %+v", bad)
	}
}

func TestFormatSubscriptionUserinfoOfficialAndLocal(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	// 1. Official Evoxt API figures take priority and preserve exact GiB quota + reset date.
	officialHdr := FormatSubscriptionUserinfo(HostTrafficSummary{
		Available: true,
		Cycle:     TrafficCycleSummary{RXBytes: 150_000_000, TXBytes: 50_000_000, ResetDay: 1},
		Official: &OfficialTrafficSummary{
			Configured:    true,
			Available:     true,
			Provider:      "evoxt",
			QuotaGB:       250,
			UsedGB:        0.5,
			NextResetDate: "2027-01-31",
		},
	}, now)
	if !strings.Contains(officialHdr, "total=268435456000") || !strings.Contains(officialHdr, "expire=") {
		t.Fatalf("unexpected official Subscription-Userinfo: %q", officialHdr)
	}

	// 2. Local NIC outbound-only mode puts TX into upload and download=0 so upload+download == billable outbound.
	localOut := FormatSubscriptionUserinfo(HostTrafficSummary{
		Available: true,
		Cycle: TrafficCycleSummary{
			BillingMode: "outbound",
			QuotaGB:     500,
			ResetDay:    1,
			RXBytes:     150_000_000_000,
			TXBytes:     60_000_000_000,
		},
	}, now)
	if !strings.Contains(localOut, "upload=60000000000; download=0; total=500000000000; expire=") {
		t.Fatalf("unexpected local outbound Subscription-Userinfo: %q", localOut)
	}
}
