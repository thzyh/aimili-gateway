package api

import (
	"context"
	"path/filepath"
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
