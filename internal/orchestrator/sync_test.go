package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"github.com/thzyh/aimili-gateway/internal/adapters/xui"
	"github.com/thzyh/aimili-gateway/internal/domain"
	"github.com/thzyh/aimili-gateway/internal/store"
)

func TestRepairMainCandidateDoesNotRollbackCommittedMainOnSubscriptionFailure(t *testing.T) {
	fixture := newFixture()
	now := fixture.now()
	fixture.store.subscription = store.GatewaySubscription{
		ResourceName: "aimili-gateway-subscription", ClientID: 42, SubscriptionID: "stable-sub", UpdatedAt: now,
	}
	fixture.store.mainEgress = store.MainEgress{
		ResourceName: "agw-main", Enabled: true, PublicInboundID: 1, MixedInboundID: 98,
		PublicPort: 8443, MixedPort: 31000, CandidateID: "old-main", CountryCode: "US", CountryName: "美国",
		ProxyType: domain.ProxyTypeDatacenter, ExitIP: "203.0.113.10", UpdatedAt: now,
	}
	fixture.store.groups["agw-slot-0"] = domain.ProxyGroup{
		ID: "agw-slot-0", ResourceName: "agw-slot-0", Status: domain.ProxyGroupReady,
		AimiliSlot: 0, PublicInboundID: 2, MixedInboundID: 102, PublicPort: 20000, MixedPort: 30000,
		CountryCode: "JP", CountryName: "日本", ProxyType: domain.ProxyTypeDatacenter,
		CandidateID: "slot0-cand", ExitIP: "203.0.113.21", Version: 1,
	}
	fixture.xui.snapshot = xui.Snapshot{
		Inbounds: []xui.Inbound{
			{ID: 1, Tag: "aimili-reality", Protocol: "vless", Port: 8443, Remark: "Aimili Reality"},
			{ID: 2, Tag: "agw-slot-0-vless", Protocol: "vless", Port: 20000},
		},
	}
	fixture.aimili.mainAssignment = aimili.MainAssignmentStatus{
		OperationID: "op-repair-1", State: "pending_commit",
		OldCandidateID: "old-main", NewCandidateID: "new-main",
		Country: "JP", ProxyType: "datacenter", Port: 7928,
		DNSVerified: true, ExitVerified: true, Available: true,
	}
	fixture.aimili.mainStatus = aimili.MainStatus{
		CandidateID: "new-main", Country: "JP", CountryName: "日本",
		ProxyType: "datacenter", ExitIP: "203.0.113.20", Port: 7928,
		EgressOK: true, Active: true,
	}
	// 提交后动态刷新订阅时模拟 3x-ui 失败
	fixture.xui.ensureSubscriptionErrors = []error{errors.New("xui_temporarily_unavailable")}

	orch := fixture.orchestrator(t)
	orch.config.Now = func() time.Time { return now }
	group, err := orch.ReplaceCandidate(context.Background(), "new-main", "agw-main")
	if err != nil {
		t.Fatalf("post-commit subscription failure should not fail repair: %v", err)
	}
	if group.CandidateID != "new-main" || group.ExitIP != "203.0.113.20" {
		t.Fatalf("unexpected main group: %#v", group)
	}
	for _, call := range fixture.calls {
		if call == "main.rollback" {
			t.Fatalf("must never rollback an already committed main assignment, calls=%#v", fixture.calls)
		}
	}
	status := orch.SyncStatus()
	if !status.PendingSubscriptionSync {
		t.Fatalf("expected PendingSubscriptionSync=true after deferred failure, got %#v", status)
	}

	// 恢复 3x-ui 后，推进时钟执行后台自动对账，待重试订阅应自动收敛
	now = now.Add(10 * time.Second)
	orch.SyncRuntimeOnce(context.Background())
	after := orch.SyncStatus()
	if after.PendingSubscriptionSync {
		t.Fatalf("expected PendingSubscriptionSync=false after retry recovery, got %#v", after)
	}
}

func TestSyncRuntimeOnceUpdatesHealthySlotAndMainIndependentlyOfDegradedSlot(t *testing.T) {
	fixture := newFixture()
	now := fixture.now()
	fixture.store.mainEgress = store.MainEgress{
		ResourceName: "agw-main", Enabled: true, PublicInboundID: 1, MixedInboundID: 98,
		PublicPort: 8443, MixedPort: 31000, CandidateID: "old-main", CountryCode: "US", CountryName: "美国",
		ProxyType: domain.ProxyTypeDatacenter, ExitIP: "203.0.113.10", UpdatedAt: now,
	}
	fixture.store.groups["agw-slot-0"] = domain.ProxyGroup{
		ID: "agw-slot-0", ResourceName: "agw-slot-0", Status: domain.ProxyGroupReady,
		AimiliSlot: 0, PublicInboundID: 2, MixedInboundID: 102, PublicPort: 20000, MixedPort: 30000,
		CountryCode: "JP", CountryName: "日本", ProxyType: domain.ProxyTypeDatacenter,
		CandidateID: "slot0-old", ExitIP: "203.0.113.11", Version: 1,
	}
	fixture.store.groups["agw-slot-1"] = domain.ProxyGroup{
		ID: "agw-slot-1", ResourceName: "agw-slot-1", Status: domain.ProxyGroupReady,
		AimiliSlot: 1, PublicInboundID: 3, MixedInboundID: 103, PublicPort: 20001, MixedPort: 30001,
		CountryCode: "KR", CountryName: "韩国", ProxyType: domain.ProxyTypeResidential,
		CandidateID: "slot1-old", ExitIP: "203.0.113.12", Version: 1,
	}
	fixture.aimili.mainStatus = aimili.MainStatus{
		CandidateID: "main-promoted", Country: "JP", CountryName: "日本",
		ProxyType: "residential", ExitIP: "203.0.113.90", Port: 7928,
		EgressOK: true, Active: true,
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {Number: 0, Port: 17928, NodeID: "slot0-old", Country: "JP", CountryName: "日本", ProxyType: "datacenter", Status: "degraded", EgressOK: false},
		1: {Number: 1, Port: 17929, NodeID: "slot1-promoted", Country: "JP", CountryName: "日本", ProxyType: "residential", Status: "up", EgressOK: true, ExitIP: "203.0.113.91"},
	}

	orch := fixture.orchestrator(t)
	changed := orch.SyncRuntimeOnce(context.Background())
	if !changed {
		t.Fatalf("expected SyncRuntimeOnce to detect drift")
	}
	if fixture.store.mainEgress.CandidateID != "main-promoted" || fixture.store.mainEgress.ExitIP != "203.0.113.90" {
		t.Fatalf("main was not synced: %#v", fixture.store.mainEgress)
	}
	slot1 := fixture.store.groups["agw-slot-1"]
	if slot1.CandidateID != "slot1-promoted" || slot1.ExitIP != "203.0.113.91" || slot1.CountryCode != "JP" {
		t.Fatalf("healthy slot 1 was blocked by degraded slot 0: %#v", slot1)
	}
	if orch.SyncStatus().ReconcileCount < 1 {
		t.Fatalf("expected ReconcileCount >= 1")
	}
}

func TestReplaceCandidateSkipsRollbackWhenMBBPreservedPreviousHealthySlot(t *testing.T) {
	fixture := newFixture()
	now := fixture.now()
	fixture.store.groups["agw-slot-1"] = domain.ProxyGroup{
		ID: "agw-slot-1", ResourceName: "agw-slot-1", Status: domain.ProxyGroupReady,
		AimiliSlot: 1, PublicInboundID: 3, MixedInboundID: 103, PublicPort: 20001, MixedPort: 30001,
		CountryCode: "JP", CountryName: "日本", ProxyType: domain.ProxyTypeResidential,
		CandidateID: "jp-old-healthy", ExitIP: "115.179.206.241", Version: 1,
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		1: {
			Number: 1, Port: 17929, NodeID: "jp-old-healthy",
			Country: "JP", CountryName: "日本", ProxyType: "residential",
			Status: "up", EgressOK: true, ExitIP: "115.179.206.241",
		},
	}
	fixture.aimili.candidates = []aimili.Candidate{
		{
			ID: "jp-bad-timeout", IP: "123.1.29.235", CountryCode: "JP", CountryName: "日本",
			ProxyType: "residential", ProbeStatus: "available", LatencyMS: 180,
		},
	}
	fixture.aimili.assignErrors = []error{
		&aimili.AdapterError{Code: "candidate_dial_failed", CandidateRejected: true},
	}

	orch := fixture.orchestrator(t)
	orch.config.Now = func() time.Time { return now }
	_, err := orch.ReplaceCandidate(context.Background(), "jp-bad-timeout", "agw-slot-1")
	if err == nil {
		t.Fatalf("expected replacement error when candidate dial fails")
	}
	if errorCode(err) != "candidate_dial_failed" {
		t.Fatalf("expected candidate_dial_failed, got %q (%v)", errorCode(err), err)
	}
	if len(fixture.aimili.assignRequests) != 1 {
		t.Fatalf("expected no redundant rollback AssignSlotNode call when MBB preserved healthy previous slot, got %d requests: %#v", len(fixture.aimili.assignRequests), fixture.aimili.assignRequests)
	}
	if fixture.aimili.assignRequests[0].CandidateID != "jp-bad-timeout" {
		t.Fatalf("unexpected assign request: %#v", fixture.aimili.assignRequests[0])
	}
	saved := fixture.store.groups["agw-slot-1"]
	if saved.Status != domain.ProxyGroupReady || saved.CandidateID != "jp-old-healthy" {
		t.Fatalf("previous healthy group should remain intact: %#v", saved)
	}
}
