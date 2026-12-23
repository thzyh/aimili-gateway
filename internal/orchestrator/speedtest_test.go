package orchestrator

import (
	"context"
	"testing"

	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"github.com/thzyh/aimili-gateway/internal/domain"
)

func TestSyncRuntimeOnceConvergesSlotProxyTypeDrift(t *testing.T) {
	fixture := newFixture()
	fixture.store.groups["agw-jp-dc-slot2"] = domain.ProxyGroup{
		ID: "agw-jp-dc-slot2", ResourceName: "agw-jp-dc-slot2", Status: domain.ProxyGroupReady,
		AimiliSlot: 2, PublicInboundID: 4, MixedInboundID: 104, PublicPort: 20002, MixedPort: 30002,
		CountryCode: "JP", CountryName: "日本", ProxyType: domain.ProxyTypeDatacenter,
		CandidateID: "jp-asahi-res", ExitIP: "131.129.255.200", Version: 1,
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		2: {
			Number: 2, Port: 17930, NodeID: "jp-asahi-res",
			Country: "JP", CountryName: "日本", ProxyType: "residential",
			Status: "up", EgressOK: true, ExitIP: "131.129.255.200",
			TTFBMS: 480, DownloadBPS: 1840000, SpeedTestedAt: 1700000000, SpeedDiagnosis: "healthy",
		},
	}

	orch := fixture.orchestrator(t)
	changed := orch.SyncRuntimeOnce(context.Background())
	if !changed {
		t.Fatalf("expected SyncRuntimeOnce to detect proxy_type drift from datacenter to residential")
	}
	updated := fixture.store.groups["agw-jp-dc-slot2"]
	if updated.ProxyType != domain.ProxyTypeResidential {
		t.Fatalf("expected ProxyType=%q, got %q", domain.ProxyTypeResidential, updated.ProxyType)
	}
	if updated.TTFBMS != 480 || updated.DownloadBPS != 1840000 || updated.SpeedDiagnosis != "healthy" {
		t.Fatalf("expected speedtest fields applied on snapshot, got %#v", updated)
	}
}
