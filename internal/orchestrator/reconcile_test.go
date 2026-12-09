package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"github.com/thzyh/aimili-gateway/internal/domain"
	"github.com/thzyh/aimili-gateway/internal/store"
)

func TestReserveAimiliSlotDoesNotExpandBoundedDeployment(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.createdSlots = map[int]aimili.Slot{0: {Number: 0}, 1: {Number: 1}}
	orchestrator := fixture.orchestratorWithMax(t, 4)
	orchestrator.config.MaxAimiliSlots = 2
	if _, err := orchestrator.reserveAimiliSlot(context.Background(), nil); codeOf(err) != "slot_capacity_exceeded" {
		t.Fatalf("expected slot capacity error, got %v", err)
	}
}

func TestCapacityCannotRemoveAnOccupiedHighNumberedSlot(t *testing.T) {
	fixture := newFixture()
	fixture.store.groups["agw-high"] = domain.ProxyGroup{ID: "agw-high", AimiliSlot: 3}
	orchestrator := fixture.orchestratorWithMax(t, 4)
	if err := orchestrator.CanSetCapacity(3); codeOf(err) != "capacity_below_active" {
		t.Fatalf("high slot was allowed to disappear: %v", err)
	}
	if err := orchestrator.SetCapacity(4); err != nil {
		t.Fatalf("same capacity rejected: %v", err)
	}
}

func TestReconcileDoesNotAdoptSlotOutsideBound(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.createdSlots = map[int]aimili.Slot{4: {
		Number: 4, NodeID: "extra-node", Country: "JP", CountryName: "日本",
		ProxyType: "datacenter", Status: "up", EgressOK: true, ExitIP: "203.0.113.44",
	}}
	orchestrator := fixture.orchestratorWithMax(t, 4)
	orchestrator.config.MaxAimiliSlots = 4
	orchestrator.Reconcile(context.Background())
	groups, err := fixture.store.ListProxyGroups(context.Background())
	if err != nil || len(groups) != 0 {
		t.Fatalf("out of range slot adopted: groups=%#v err=%v", groups, err)
	}
}

func TestReconcileCreatesEveryAvailableCandidateEvenWithinOneClassification(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "jp-one", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10", ProxyType: "datacenter", LatencyMS: 21, ProbeStatus: "available"},
		{ID: "jp-two", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.11", ProxyType: "datacenter", LatencyMS: 35, ProbeStatus: "available"},
	}
	fixture.aimili.slotsByCandidate = map[string]aimili.Slot{
		"jp-one": {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17928, Status: "up", NodeID: "jp-one", CandidateIP: "198.51.100.10", ExitIP: "203.0.113.10", EgressOK: true},
		"jp-two": {Number: 1, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17929, Status: "up", NodeID: "jp-two", CandidateIP: "198.51.100.11", ExitIP: "203.0.113.11", EgressOK: true},
	}
	orchestrator := fixture.orchestratorWithMax(t, 4)

	result := orchestrator.Reconcile(context.Background())

	if result.Discovered != 2 || result.Ready != 2 || result.Failed != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	groups, _ := fixture.store.ListProxyGroups(context.Background())
	if len(groups) != 2 || groups[0].CandidateID == groups[1].CandidateID {
		t.Fatalf("candidate groups were not independently created: %#v", groups)
	}
}

func TestReconcileLeavesCandidatesBeyondCapacityOnStandby(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "jp-one", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10", ProxyType: "datacenter", LatencyMS: 21, ProbeStatus: "available"},
		{ID: "kr-two", CountryCode: "KR", CountryName: "韩国", IP: "198.51.100.11", ProxyType: "residential", LatencyMS: 35, ProbeStatus: "available"},
	}
	fixture.aimili.slotsByCandidate = map[string]aimili.Slot{
		"jp-one": {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17928, Status: "up", NodeID: "jp-one", ExitIP: "203.0.113.10", EgressOK: true},
		"kr-two": {Number: 1, Country: "KR", CountryName: "韩国", ProxyType: "residential", Port: 17929, Status: "up", NodeID: "kr-two", ExitIP: "203.0.113.11", EgressOK: true},
	}
	orchestrator := fixture.orchestratorWithMax(t, 1)

	result := orchestrator.Reconcile(context.Background())
	pool, err := orchestrator.Pool(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Discovered != 2 || result.Ready != 1 || result.Failed != 0 {
		t.Fatalf("unexpected capacity-limited result: %#v", result)
	}
	if len(pool) != 2 || pool[0].Status != domain.ProxyGroupReady || pool[1].Status != domain.ProxyGroupStandby {
		t.Fatalf("standby candidate was not retained in the visible pool: %#v", pool)
	}
	if pool[0].ID == pool[1].ID || pool[1].ExitIP != "" || pool[1].PublicPort != 0 || pool[1].MixedPort != 0 {
		t.Fatalf("standby entry exposed live-only data: %#v", pool[1])
	}
}

func TestPoolPrefersLiveGroupWhenReplacementIdentityMatchesCatalogCandidate(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{{
		ID: "th-new", CountryCode: "TH", CountryName: "泰国", IP: "198.51.100.22",
		ProxyType: "residential", LatencyMS: 4, ProbeStatus: "available",
	}}
	identity, err := domain.NewProxyGroupIdentity("TH", domain.ProxyTypeResidential, "th-new")
	if err != nil {
		t.Fatal(err)
	}
	fixture.store.groups[identity.ID] = domain.ProxyGroup{
		ID: identity.ID, ResourceName: identity.ID, CandidateID: "th-old",
		CountryCode: "TH", CountryName: "泰国", ProxyType: domain.ProxyTypeResidential,
		Status: domain.ProxyGroupReady, ExitIP: "203.0.113.22", PublicPort: 20001,
		MixedPort: 30001, Version: 2,
	}

	pool, err := fixture.orchestratorWithMax(t, 4).Pool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || pool[0].ID != identity.ID || pool[0].CandidateID != "th-old" || pool[0].Status == domain.ProxyGroupStandby {
		t.Fatalf("replacement identity emitted duplicate standby: %#v", pool)
	}
}

func TestPoolOverlaysHealthyRuntimeSlotAfterDedicatedStandbyPromotion(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "old-node", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10", ProxyType: "datacenter", LatencyMS: 21, ProbeStatus: "available", ExitIP: "203.0.113.10"},
		{ID: "promoted-standby", CountryCode: "MY", CountryName: "马来西亚", IP: "198.51.100.20", ProxyType: "residential", LatencyMS: 12, ProbeStatus: "available", ExitIP: "203.0.113.20"},
	}
	group, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeDatacenter, "old-node")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupReady
	group.CountryName = "日本"
	group.AimiliSlot = 0
	group.PublicPort = 20000
	group.MixedPort = 30000
	group.ExitIP = "203.0.113.10"
	fixture.store.groups[group.ID] = group
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {
			Number: 0, Country: "MY", CountryName: "马来西亚", ProxyType: "residential",
			Status: "up", NodeID: "promoted-standby", CandidateIP: "198.51.100.20",
			ExitIP: "203.0.113.20", EgressOK: true, CheckedAt: 1_700_000_020,
		},
	}

	pool, err := fixture.orchestratorWithMax(t, 4).Pool(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var live *domain.ProxyGroup
	liveRows := 0
	for index := range pool {
		row := &pool[index]
		if row.ID == group.ID {
			live = row
			liveRows++
		}
	}
	if live == nil || live.CandidateID != "promoted-standby" || live.CountryCode != "MY" || live.CountryName != "马来西亚" || live.ExitIP != "203.0.113.20" {
		t.Fatalf("pool kept stale slot metadata after standby promotion: %#v", live)
	}
	if liveRows != 1 {
		t.Fatalf("runtime overlay emitted duplicate live rows: %#v", pool)
	}
	if stored := fixture.store.groups[group.ID]; stored.CandidateID != "old-node" || stored.ExitIP != "203.0.113.10" {
		t.Fatalf("read-only pool view persisted runtime overlay: %#v", stored)
	}
}

func TestPoolShowsSlotRecoveryAsRotatingWhileWaitingForStandby(t *testing.T) {
	for _, repairStatus := range []string{"waiting_standby", "repairing", "retry_wait"} {
		t.Run(repairStatus, func(t *testing.T) {
			fixture := newFixture()
			group, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeResidential, "jp-old")
			if err != nil {
				t.Fatal(err)
			}
			group.Status = domain.ProxyGroupReady
			group.AimiliSlot = 0
			group.PublicPort = 20000
			group.MixedPort = 30000
			group.ExitIP = "203.0.113.10"
			fixture.store.groups[group.ID] = group
			fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
				EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
				DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
			}
			fixture.aimili.candidates = []aimili.Candidate{{
				ID: "jp-old", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10",
				ProxyType: "residential", ProbeStatus: "available",
			}}
			fixture.aimili.createdSlots = map[int]aimili.Slot{
				0: {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "residential",
					Status: "up", NodeID: "jp-old", EgressOK: false,
					RepairStatus: repairStatus, LastErrorCode: "recovery_pending"},
			}

			pool, err := fixture.orchestratorWithMax(t, 2).Pool(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(pool) != 1 || pool[0].Status != domain.ProxyGroupRotating || pool[0].LastErrorCode != "recovery_pending" {
				t.Fatalf("slot %s recovery was reported as a terminal fault or stale ready state: %#v", repairStatus, pool)
			}
			if pool[0].ExitIP != "" {
				t.Fatalf("recovering slot exposed stale exit IP: %#v", pool[0])
			}
		})
	}
}

func TestPoolKeepsSlotManualRepairAsDegraded(t *testing.T) {
	fixture := newFixture()
	group, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeResidential, "jp-old")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupReady
	group.AimiliSlot = 0
	group.PublicPort = 20000
	group.MixedPort = 30000
	fixture.store.groups[group.ID] = group
	fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
		EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
		DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
	}
	fixture.aimili.candidates = []aimili.Candidate{{
		ID: "jp-old", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10",
		ProxyType: "residential", ProbeStatus: "available",
	}}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "residential",
			Status: "disconnected", NodeID: "jp-old", EgressOK: false,
			RepairStatus: "manual_required", LastErrorCode: "no_usable_candidate"},
	}

	pool, err := fixture.orchestratorWithMax(t, 2).Pool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || pool[0].Status != domain.ProxyGroupDegraded || pool[0].LastErrorCode != "no_usable_candidate" {
		t.Fatalf("manual repair state was not preserved: %#v", pool)
	}
}

func TestActivateStandbyCandidateReplacesTheSingleActiveGroup(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "jp-one", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10", ProxyType: "datacenter", LatencyMS: 21, ProbeStatus: "available"},
		{ID: "kr-two", CountryCode: "KR", CountryName: "韩国", IP: "198.51.100.11", ProxyType: "residential", LatencyMS: 35, ProbeStatus: "available"},
	}
	fixture.aimili.slotsByCandidate = map[string]aimili.Slot{
		"jp-one": {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17928, Status: "up", NodeID: "jp-one", ExitIP: "203.0.113.10", EgressOK: true},
		"kr-two": {Number: 1, Country: "KR", CountryName: "韩国", ProxyType: "residential", Port: 17929, Status: "up", NodeID: "kr-two", ExitIP: "203.0.113.11", EgressOK: true},
	}
	orchestrator := fixture.orchestratorWithMax(t, 1)
	orchestrator.Reconcile(context.Background())
	standby, _ := domain.NewProxyGroupIdentity("KR", domain.ProxyTypeResidential, "kr-two")

	activated, err := orchestrator.Activate(context.Background(), standby.ID)
	if err != nil {
		t.Fatal(err)
	}
	groups, _ := fixture.store.ListProxyGroups(context.Background())

	if activated.CandidateID != "kr-two" || activated.Status != domain.ProxyGroupReady {
		t.Fatalf("wrong candidate activated: %#v", activated)
	}
	if len(groups) != 1 || groups[0].CandidateID != "kr-two" {
		t.Fatalf("single-active capacity was not enforced: %#v", groups)
	}
	if !contains(fixture.calls, "slot.delete") || !contains(fixture.calls, "xui.delete") {
		t.Fatalf("previous active resources were not retired: %#v", fixture.calls)
	}
}

func TestReconcileAdoptsV1BLegacyGroupFromItsExistingSlot(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "jp-existing", CountryCode: "JP", CountryName: "日本", IP: "198.51.100.10", ProxyType: "datacenter", LatencyMS: 21, ProbeStatus: "available"},
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17928, Status: "up", NodeID: "jp-existing", CandidateIP: "198.51.100.10", ExitIP: "203.0.113.10", EgressOK: true},
	}
	legacy, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeDatacenter)
	if err != nil {
		t.Fatal(err)
	}
	legacy.CountryName = "日本"
	legacy.Status = domain.ProxyGroupReady
	legacy.AimiliSlot = 0
	legacy.PublicPort = 20000
	legacy.MixedPort = 30000
	legacy.ExitIP = "203.0.113.10"
	legacy.CreatedAt = time.Unix(1699999000, 0).UTC()
	legacy.UpdatedAt = legacy.CreatedAt
	fixture.store.groups[legacy.ID] = legacy

	result := fixture.orchestratorWithMax(t, 1).Reconcile(context.Background())
	adopted := fixture.store.groups[legacy.ID]

	if result.Discovered != 1 || result.Ready != 1 || result.Failed != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if adopted.CandidateID != "jp-existing" || adopted.CandidateIP != "198.51.100.10" || adopted.CandidateLatencyMS != 21 {
		t.Fatalf("legacy group was not adopted: %#v", adopted)
	}
	if contains(fixture.calls, "slot.create") || contains(fixture.calls, "xui.ensure") {
		t.Fatalf("legacy adoption rebuilt live resources: %#v", fixture.calls)
	}
}

func TestReconcileAdoptsHealthyPrecreatedSlotsWithoutRecreatingThem(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {Number: 0, Country: "KR", CountryName: "韩国", ProxyType: "residential", Port: 17928, Status: "up", NodeID: "runtime-slot-zero", CandidateIP: "198.51.100.10", ExitIP: "203.0.113.10", EgressOK: true, CheckedAt: 1_700_000_000},
		1: {Number: 1, Country: "KR", CountryName: "韩国", ProxyType: "residential", Port: 17929, Status: "up", NodeID: "runtime-slot-one", CandidateIP: "198.51.100.11", ExitIP: "203.0.113.11", EgressOK: true, CheckedAt: 1_700_000_001},
		2: {Number: 2, Country: "JP", CountryName: "日本", ProxyType: "residential", Port: 17930, Status: "up", NodeID: "runtime-slot-two", CandidateIP: "198.51.100.12", ExitIP: "203.0.113.12", EgressOK: true, CheckedAt: 1_700_000_002},
	}

	result := fixture.orchestratorWithMax(t, 3).Reconcile(context.Background())
	groups, err := fixture.store.ListProxyGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Ready != 3 || result.Failed != 0 || len(groups) != 3 {
		t.Fatalf("precreated slots were not adopted: result=%#v groups=%#v", result, groups)
	}
	bySlot := make(map[int]domain.ProxyGroup, len(groups))
	for _, group := range groups {
		bySlot[group.AimiliSlot] = group
	}
	for slot := 0; slot < 3; slot++ {
		group, ok := bySlot[slot]
		if !ok || group.Status != domain.ProxyGroupReady || group.CandidateID == "" || group.PublicPort != 20000+slot || group.MixedPort != 30000+slot {
			t.Fatalf("adopted group %d is incomplete: %#v", slot, group)
		}
	}
	if contains(fixture.calls, "slot.create") || contains(fixture.calls, "slot.delete") {
		t.Fatalf("precreated slots were recreated or deleted: %#v", fixture.calls)
	}
}

func TestReconcileContinuesAfterOneCandidateFails(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "broken", CountryCode: "JP", CountryName: "日本", ProxyType: "datacenter", ProbeStatus: "available"},
		{ID: "healthy", CountryCode: "KR", CountryName: "韩国", ProxyType: "datacenter", ProbeStatus: "available"},
	}
	fixture.aimili.createErrors = map[string]error{"broken": &aimili.AdapterError{Code: "slot_create_failed"}}
	fixture.aimili.slotsByCandidate = map[string]aimili.Slot{
		"healthy": {Number: 1, Country: "KR", CountryName: "韩国", ProxyType: "datacenter", Port: 17929, Status: "up", NodeID: "healthy", ExitIP: "203.0.113.20", EgressOK: true},
	}

	result := fixture.orchestratorWithMax(t, 4).Reconcile(context.Background())

	if result.Ready != 1 || result.Failed != 1 {
		t.Fatalf("unexpected partial result: %#v", result)
	}
}

func TestReconcileRefreshesDegradedGroupAfterItsSlotChangesCandidate(t *testing.T) {
	fixture := newFixture()
	group, err := domain.NewProxyGroupIdentity("KR", domain.ProxyTypeDatacenter, "old-node")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupDegraded
	group.LastErrorCode = "slot_not_found"
	group.AimiliSlot = 3
	group.PublicPort = 20003
	group.MixedPort = 30003
	group.PublicInboundID = 7
	group.MixedInboundID = 8
	fixture.store.groups[group.ID] = group
	fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
		EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
		DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
	}
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "new-node", CountryCode: "TH", CountryName: "泰国", IP: "198.51.100.23", ProxyType: "residential", LatencyMS: 18, ProbeStatus: "available"},
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		3: {Number: 3, Country: "TH", CountryName: "泰国", ProxyType: "residential", Port: 17931, Status: "up", NodeID: "new-node", CandidateIP: "198.51.100.23", ExitIP: "203.0.113.23", EgressOK: true, CheckedAt: 1_700_000_023},
	}

	result := fixture.orchestratorWithMax(t, 5).Reconcile(context.Background())
	refreshed := fixture.store.groups[group.ID]

	if result.Ready != 1 || result.Failed != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if refreshed.Status != domain.ProxyGroupReady || refreshed.CandidateID != "new-node" || refreshed.AimiliSlot != 3 || refreshed.LastErrorCode != "" {
		t.Fatalf("degraded group was not refreshed from its current slot: %#v", refreshed)
	}
	if !contains(fixture.calls, "slot.check") {
		t.Fatalf("current slot was not checked: %#v", fixture.calls)
	}
}

func TestReconcileRefreshesStaleManagedResourceFailureAfterSlotRecovers(t *testing.T) {
	for _, errorCode := range []string{"managed_resource_drift", "rollback_failed"} {
		t.Run(errorCode, func(t *testing.T) {
			fixture := newFixture()
			group, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeDatacenter, "jp-node")
			if err != nil {
				t.Fatal(err)
			}
			group.Status = domain.ProxyGroupDegraded
			group.LastErrorCode = errorCode
			group.AimiliSlot = 1
			group.PublicPort = 20001
			group.MixedPort = 30001
			group.PublicInboundID = 7
			group.MixedInboundID = 8
			fixture.store.groups[group.ID] = group
			fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
				EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
				DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
			}
			fixture.aimili.candidates = []aimili.Candidate{{ID: "jp-node", CountryCode: "JP", CountryName: "日本", ProxyType: "datacenter", ProbeStatus: "available"}}
			fixture.aimili.createdSlots = map[int]aimili.Slot{
				1: {Number: 1, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17929, Status: "up", NodeID: "jp-node", ExitIP: "203.0.113.21", EgressOK: true},
			}

			result := fixture.orchestratorWithMax(t, 3).Reconcile(context.Background())
			refreshed := fixture.store.groups[group.ID]
			if result.Ready != 1 || result.Failed != 0 || refreshed.Status != domain.ProxyGroupReady || refreshed.LastErrorCode != "" {
				t.Fatalf("healthy runtime did not clear stale failure: result=%#v group=%#v", result, refreshed)
			}
			if !contains(fixture.calls, "slot.check") {
				t.Fatalf("healthy runtime was not revalidated: %#v", fixture.calls)
			}
		})
	}
}

func TestReconcileClearsTransientEgressFailureAfterSlotProbeRecovers(t *testing.T) {
	fixture := newFixture()
	group, err := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeResidential, "jp-node")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupDegraded
	group.LastErrorCode = "egress_check_failed"
	group.AimiliSlot = 2
	group.PublicPort = 20002
	group.MixedPort = 30002
	group.PublicInboundID = 7
	group.MixedInboundID = 8
	fixture.store.groups[group.ID] = group
	fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
		EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
		DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
	}
	fixture.aimili.candidates = []aimili.Candidate{{ID: "jp-node", CountryCode: "JP", CountryName: "日本", ProxyType: "residential", ProbeStatus: "available"}}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		2: {Number: 2, Country: "JP", CountryName: "日本", ProxyType: "residential", Port: 17930, Status: "up", NodeID: "jp-node", ExitIP: "203.0.113.22", EgressOK: true},
	}

	result := fixture.orchestratorWithMax(t, 4).Reconcile(context.Background())
	refreshed := fixture.store.groups[group.ID]
	if result.Ready != 1 || result.Failed != 0 || refreshed.Status != domain.ProxyGroupReady || refreshed.LastErrorCode != "" {
		t.Fatalf("transient egress failure was not cleared: result=%#v group=%#v", result, refreshed)
	}
	if !contains(fixture.calls, "slot.check") {
		t.Fatalf("recovered runtime was not rechecked: %#v", fixture.calls)
	}
}

func TestReconcilePassivelySynchronizesManualRepairStateWithoutCheckingAgain(t *testing.T) {
	fixture := newFixture()
	group, err := domain.NewProxyGroupIdentity("RU", domain.ProxyTypeDatacenter, "ru-old")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupDegraded
	group.LastErrorCode = "egress_check_failed"
	group.AimiliSlot = 0
	group.PublicPort = 20000
	group.MixedPort = 30000
	group.PublicInboundID = 7
	group.MixedInboundID = 8
	fixture.store.groups[group.ID] = group
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "ru-old", CountryCode: "RU", CountryName: "俄罗斯", ProxyType: "datacenter", ProbeStatus: "available"},
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {
			Number: 0, Country: "RU", CountryName: "俄罗斯", ProxyType: "datacenter",
			Status: "disconnected", NodeID: "ru-old", EgressOK: false,
			RepairStatus: "manual_required", AutoRepairAttempted: true,
			LastErrorCode: "no_same_country_candidate",
		},
	}

	result := fixture.orchestratorWithMax(t, 3).Reconcile(context.Background())
	refreshed := fixture.store.groups[group.ID]

	if result.Ready != 0 || result.Failed != 1 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if refreshed.Status != domain.ProxyGroupDegraded || refreshed.LastErrorCode != "no_same_country_candidate" {
		t.Fatalf("manual repair state was not synchronized: %#v", refreshed)
	}
	if contains(fixture.calls, "slot.check") {
		t.Fatalf("passive synchronization triggered another repair-capable check: %#v", fixture.calls)
	}
	version := refreshed.Version
	fixture.calls = nil
	fixture.orchestratorWithMax(t, 3).Reconcile(context.Background())
	if again := fixture.store.groups[group.ID]; again.Version != version {
		t.Fatalf("unchanged manual repair state was written again: before=%d after=%d", version, again.Version)
	}
	if contains(fixture.calls, "slot.check") {
		t.Fatalf("repeat reconciliation triggered another repair-capable check: %#v", fixture.calls)
	}
}

func TestReconcileRefreshesReadyGroupsAfterRuntimeCandidateSwap(t *testing.T) {
	fixture := newFixture()
	first, _ := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeDatacenter, "candidate-one")
	second, _ := domain.NewProxyGroupIdentity("KR", domain.ProxyTypeDatacenter, "candidate-two")
	for index, group := range []*domain.ProxyGroup{&first, &second} {
		group.Status = domain.ProxyGroupReady
		group.AimiliSlot = index
		group.PublicPort = 20000 + index
		group.MixedPort = 30000 + index
		group.PublicInboundID = int64(10 + index*2)
		group.MixedInboundID = int64(11 + index*2)
		group.Version = 1
		fixture.store.groups[group.ID] = *group
		fixture.store.protocolModes[group.ID] = domain.EgressProtocolMode{
			EgressID: group.ID, ActiveMode: domain.ProtocolVLESSTCPRealityVision,
			DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
		}
	}
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "candidate-one", CountryCode: "JP", ProxyType: "datacenter", ProbeStatus: "available"},
		{ID: "candidate-two", CountryCode: "KR", ProxyType: "datacenter", ProbeStatus: "available"},
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		0: {Number: 0, Country: "KR", CountryName: "韩国", ProxyType: "datacenter", Status: "up", NodeID: "candidate-two", ExitIP: "203.0.113.20", EgressOK: true},
		1: {Number: 1, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Status: "up", NodeID: "candidate-one", ExitIP: "203.0.113.21", EgressOK: true},
	}

	result := fixture.orchestratorWithMax(t, 2).Reconcile(context.Background())
	updatedFirst := fixture.store.groups[first.ID]
	updatedSecond := fixture.store.groups[second.ID]
	if result.Failed != 0 || result.Ready != 2 || updatedFirst.CandidateID != "candidate-two" || updatedSecond.CandidateID != "candidate-one" {
		t.Fatalf("result=%#v first=%#v second=%#v", result, updatedFirst, updatedSecond)
	}
	if !contains(fixture.calls, "slot.check") {
		t.Fatalf("runtime-swapped groups were not checked: %#v", fixture.calls)
	}
}

func TestPoolShowsMainRecoveryAsRotatingWhileWaitingForStandby(t *testing.T) {
	fixture := newFixture()
	fixture.store.mainEgress = store.MainEgress{
		ResourceName: "agw-main", CountryCode: "JP", CountryName: "日本",
		ProxyType: domain.ProxyTypeResidential, CandidateID: "jp-old", ExitIP: "203.0.113.20",
		PublicInboundID: 1, MixedInboundID: 2, PublicPort: 8443, MixedPort: 31000,
		Enabled: true, LastCheckedAt: fixture.now(), UpdatedAt: fixture.now(),
	}
	fixture.aimili.mainStatus = aimili.MainStatus{
		CandidateID: "jp-old", Country: "JP", CountryName: "日本", ProxyType: "residential",
		Port: 7928, Active: false, EgressOK: false, RepairStatus: "waiting_standby",
		LastErrorCode: "recovery_pending",
	}
	fixture.store.protocolModes["agw-main"] = domain.EgressProtocolMode{
		EgressID: "agw-main", ActiveMode: domain.ProtocolVLESSTCPRealityVision,
		DesiredMode: domain.ProtocolVLESSTCPRealityVision, State: domain.ProtocolReady,
		Version: 1, UpdatedAt: fixture.now(),
	}

	pool, err := fixture.orchestratorWithMax(t, 3).Pool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) == 0 || pool[0].ID != "agw-main" || pool[0].Status != domain.ProxyGroupRotating || pool[0].LastErrorCode != "recovery_pending" {
		t.Fatalf("main standby recovery was reported as a fault: %#v", pool)
	}
}

func TestReconcileReprovisionsMissingManagedResourcesForCurrentSlot(t *testing.T) {
	fixture := newFixture()
	group, err := domain.NewProxyGroupIdentity("KR", domain.ProxyTypeDatacenter, "old-node")
	if err != nil {
		t.Fatal(err)
	}
	group.Status = domain.ProxyGroupDegraded
	group.LastErrorCode = "protocol_failed"
	group.AimiliSlot = 4
	group.PublicPort = 20004
	group.MixedPort = 30004
	fixture.store.groups[group.ID] = group
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "current-node", CountryCode: "VN", CountryName: "越南", IP: "198.51.100.24", ProxyType: "residential", LatencyMS: 12, ProbeStatus: "available"},
	}
	fixture.aimili.createdSlots = map[int]aimili.Slot{
		4: {Number: 4, Country: "VN", CountryName: "越南", ProxyType: "residential", Port: 17932, Status: "up", NodeID: "current-node", CandidateIP: "198.51.100.24", ExitIP: "203.0.113.24", EgressOK: true, CheckedAt: 1_700_000_024},
	}

	result := fixture.orchestratorWithMax(t, 5).Reconcile(context.Background())
	refreshed := fixture.store.groups[group.ID]

	if result.Ready != 1 || result.Failed != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if refreshed.Status != domain.ProxyGroupReady || refreshed.CandidateID != "current-node" || refreshed.PublicInboundID <= 0 || refreshed.MixedInboundID <= 0 {
		t.Fatalf("missing managed resources were not reprovisioned: %#v", refreshed)
	}
	mode, ok := fixture.store.protocolModes[group.ID]
	if !ok || mode.State != domain.ProtocolReady {
		t.Fatalf("protocol state was not initialized: %#v", mode)
	}
}

func TestReconcileRotatesANewDuplicateExitInsteadOfRemovingEitherCandidate(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "jp-fast", CountryCode: "JP", CountryName: "日本", ProxyType: "datacenter", LatencyMS: 10, ProbeStatus: "available"},
		{ID: "jp-slow", CountryCode: "JP", CountryName: "日本", ProxyType: "datacenter", LatencyMS: 90, ProbeStatus: "available"},
	}
	fixture.aimili.slotsByCandidate = map[string]aimili.Slot{
		"jp-fast": {Number: 0, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17928, Status: "up", NodeID: "jp-fast", ExitIP: "203.0.113.50", EgressOK: true},
		"jp-slow": {Number: 1, Country: "JP", CountryName: "日本", ProxyType: "datacenter", Port: 17929, Status: "up", NodeID: "jp-slow", ExitIP: "203.0.113.50", EgressOK: true},
	}

	result := fixture.orchestratorWithMax(t, 4).Reconcile(context.Background())
	groups, _ := fixture.store.ListProxyGroups(context.Background())

	if result.Ready != 2 || len(groups) != 2 || groups[0].ExitIP == groups[1].ExitIP || !contains(fixture.calls, "slot.rotate") {
		t.Fatalf("new duplicate exit was not rotated: result=%#v groups=%#v calls=%#v", result, groups, fixture.calls)
	}
}

func TestReconcileDegradesOnlyTheNewerHistoricalDuplicate(t *testing.T) {
	fixture := newFixture()
	fixture.aimili.candidates = []aimili.Candidate{
		{ID: "older", CountryCode: "JP", CountryName: "日本", ProxyType: "datacenter", ProbeStatus: "available"},
		{ID: "newer", CountryCode: "US", CountryName: "美国", ProxyType: "datacenter", ProbeStatus: "available"},
	}
	older, _ := domain.NewProxyGroupIdentity("JP", domain.ProxyTypeDatacenter, "older")
	older.Status = domain.ProxyGroupReady
	older.ExitIP = "203.0.113.80"
	older.CreatedAt = time.Unix(1_699_999_000, 0).UTC()
	older.UpdatedAt = older.CreatedAt
	newer, _ := domain.NewProxyGroupIdentity("US", domain.ProxyTypeDatacenter, "newer")
	newer.Status = domain.ProxyGroupReady
	newer.ExitIP = "203.0.113.80"
	newer.CreatedAt = time.Unix(1_699_999_500, 0).UTC()
	newer.UpdatedAt = newer.CreatedAt
	fixture.store.groups[older.ID] = older
	fixture.store.groups[newer.ID] = newer

	result := fixture.orchestratorWithMax(t, 3).Reconcile(context.Background())
	storedOlder := fixture.store.groups[older.ID]
	storedNewer := fixture.store.groups[newer.ID]
	if result.Ready != 1 || result.Failed != 1 || storedOlder.Status != domain.ProxyGroupReady || storedNewer.Status != domain.ProxyGroupDegraded || storedNewer.LastErrorCode != "duplicate_exit_ip" {
		t.Fatalf("result=%#v older=%#v newer=%#v", result, storedOlder, storedNewer)
	}
	if contains(fixture.calls, "slot.delete") || contains(fixture.calls, "xui.delete") {
		t.Fatalf("historical duplicate resources were deleted: %#v", fixture.calls)
	}
}

func TestApplyLiveSlotHealthTreatsUncheckedFreshSlotAsProvisioningNotFault(t *testing.T) {
	fresh := domain.ProxyGroup{ID: "agw-slot-1", AimiliSlot: 1, Status: domain.ProxyGroupReady}
	applyLiveSlotHealth(&fresh, aimili.Slot{Number: 1, Status: "up", EgressOK: false, CheckedAt: 0})
	if fresh.Status != domain.ProxyGroupProvisioning || fresh.LastErrorCode != "" {
		t.Fatalf("expected provisioning for fresh unchecked up slot, got status=%s err=%s", fresh.Status, fresh.LastErrorCode)
	}

	failed := domain.ProxyGroup{ID: "agw-slot-2", AimiliSlot: 2, Status: domain.ProxyGroupReady}
	applyLiveSlotHealth(&failed, aimili.Slot{Number: 2, Status: "up", EgressOK: false, CheckedAt: 1_700_000_010})
	if failed.Status != domain.ProxyGroupDegraded || failed.LastErrorCode != "egress_unavailable" {
		t.Fatalf("expected degraded for checked failed slot, got status=%s err=%s", failed.Status, failed.LastErrorCode)
	}
}

func TestApplySlotSnapshotCopiesQualityScoreAndProto(t *testing.T) {
	group := domain.ProxyGroup{
		ID:         "agw-jp-res-1",
		AimiliSlot: 0,
	}
	applySlotSnapshot(&group, aimili.Slot{
		Number:         0,
		NodeID:         "jp_udp_1",
		Country:        "JP",
		ProxyType:      "residential",
		QualityScore:   84.5,
		QualityReasons: []string{"proto:udp", "ip:residential"},
		Proto:          "UDP",
		EgressOK:       true,
	})
	if group.QualityScore != 84.5 {
		t.Fatalf("expected QualityScore 84.5, got %v", group.QualityScore)
	}
	if group.QualityReasons != "proto:udp,ip:residential" {
		t.Fatalf("expected joined QualityReasons, got %q", group.QualityReasons)
	}
	if group.Proto != "udp" {
		t.Fatalf("expected lowercase proto udp, got %q", group.Proto)
	}
}
