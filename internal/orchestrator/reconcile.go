package orchestrator

import (
	"context"
	"errors"
	"log"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"github.com/thzyh/aimili-gateway/internal/domain"
	"github.com/thzyh/aimili-gateway/internal/store"
)

type ReconcileResult struct {
	Discovered int `json:"discovered"`
	Ready      int `json:"ready"`
	Failed     int `json:"failed"`
}

type candidateReassignmentStore interface {
	ReassignProxyGroupCandidates(context.Context, map[string]string, time.Time) error
}

// Reconcile converges every safe Aimili candidate into an independently usable proxy entry.
// A single candidate failure is isolated so healthy candidates can still become ready.
func (o *Orchestrator) Reconcile(ctx context.Context) ReconcileResult {
	ctx, mutationUnlock := o.lockMutation(ctx)
	defer mutationUnlock()
	unlock := o.locks.lock("activation")
	defer unlock()
	result := ReconcileResult{}
	candidates, err := o.aimili.Candidates(ctx)
	if err != nil {
		result.Failed = 1
		return result
	}
	groups, err := o.store.ListProxyGroups(ctx)
	if err != nil {
		result.Failed = 1
		return result
	}
	if _, maxSlots := o.capacity(); maxSlots > 0 {
		if slots, slotsErr := o.aimili.ListSlots(ctx); slotsErr == nil {
			liveSlots := make(map[int]struct{}, len(slots))
			for _, slot := range slots {
				liveSlots[slot.Number] = struct{}{}
			}
			retiredAny := false
			for _, group := range groups {
				if group.AimiliSlot >= maxSlots {
					if _, stillLive := liveSlots[group.AimiliSlot]; !stillLive {
						if disableErr := o.Disable(ctx, group.ID); disableErr != nil {
							log.Printf("reconcile retire excess slot failed: id=%s slot=%d code=%s", group.ID, group.AimiliSlot, errorCode(disableErr))
							result.Failed++
						} else {
							retiredAny = true
						}
					}
				}
			}
			if retiredAny {
				if reloaded, reloadErr := o.store.ListProxyGroups(ctx); reloadErr == nil {
					groups = reloaded
				}
			}
		}
	}
	groups = o.adoptLegacyGroups(ctx, groups, candidates)
	groups, historyFailures := o.degradeHistoricalDuplicateExits(ctx, groups)
	result.Failed += historyFailures
	groups, adoptionFailures := o.adoptUnmanagedSlots(ctx, groups)
	result.Failed += adoptionFailures
	groups = o.refreshAssignedGroups(ctx, groups)
	existing := make(map[string]domain.ProxyGroup, len(groups))
	byExit := make(map[string]domain.ProxyGroup, len(groups))
	activeCount := len(groups)
	for _, group := range groups {
		if group.CandidateID != "" {
			existing[group.CandidateID] = group
		}
		if group.Status == domain.ProxyGroupReady {
			if normalized, ok := normalizeExitIP(group.ExitIP); ok {
				byExit[normalized] = group
			}
		}
	}
	for _, candidate := range candidates {
		candidate.ID = strings.TrimSpace(candidate.ID)
		proxyType := domain.ProxyType(candidate.ProxyType)
		if candidate.ID == "" || candidate.ProbeStatus != "available" || !proxyType.Valid() {
			continue
		}
		result.Discovered++
		if group, ok := existing[candidate.ID]; ok {
			if group.Status != domain.ProxyGroupReady {
				result.Failed++
			}
			continue
		}
		maxGroups, _ := o.capacity()
		if activeCount >= maxGroups {
			continue
		}
		group, enableErr := o.Enable(ctx, EnableRequest{
			CountryCode: candidate.CountryCode, ProxyType: proxyType,
			CandidateID: candidate.ID, CandidateIP: candidate.IP, CandidateLatencyMS: candidate.LatencyMS,
		})
		if enableErr != nil || group.Status != domain.ProxyGroupReady {
			result.Failed++
			continue
		}
		existing[candidate.ID] = group
		activeCount++
		normalizedExit, _ := normalizeExitIP(group.ExitIP)
		if current, duplicate := byExit[normalizedExit]; duplicate && current.ID != group.ID {
			keep, remove := current, group
			if egressScore(group) < egressScore(current) {
				keep, remove = group, current
			}
			if disableErr := o.Disable(ctx, remove.ID); disableErr != nil {
				result.Failed++
			} else {
				activeCount--
				delete(existing, remove.CandidateID)
				byExit[normalizedExit] = keep
			}
		} else {
			byExit[normalizedExit] = group
		}
	}
	if finalGroups, listErr := o.store.ListProxyGroups(ctx); listErr == nil {
		for _, group := range finalGroups {
			if group.Status == domain.ProxyGroupReady {
				result.Ready++
			}
		}
	}
	// Subscription convergence is intentionally best-effort here. Reconcile's
	// group result remains useful when 3x-ui subscription support is temporarily
	// unavailable; the authenticated subscription endpoint surfaces that error.
	_, _ = o.Subscription(ctx)
	return result
}

// refreshAssignedGroups revalidates degraded fixed groups against their current
// AimiliVPN slot. A slot can legitimately switch to a different candidate while
// retaining its number; without this pass Reconcile would keep the stale
// candidate ID forever and report slot_not_found on every subsequent run.
func (o *Orchestrator) refreshAssignedGroups(ctx context.Context, groups []domain.ProxyGroup) []domain.ProxyGroup {
	slots, slotsErr := o.aimili.ListSlots(ctx)
	bySlot := make(map[int]aimili.Slot, len(slots))
	if slotsErr == nil {
		for _, slot := range slots {
			bySlot[slot.Number] = slot
		}
		groups = o.synchronizeManualSlotRepairs(ctx, groups, bySlot)
	}
	drifted := make(map[string]struct{})
	if slotsErr == nil && len(groups) > 0 {
		// 逐槽独立核对健康槽位的候选漂移，避免单个故障槽位连坐阻断其他健康槽位对账。
		healthyAssignments := make(map[string]string, len(groups))
		seenCandidates := make(map[string]struct{}, len(groups))
		duplicateFound := false
		for _, group := range groups {
			slot, ok := bySlot[group.AimiliSlot]
			candidateID := strings.TrimSpace(slot.NodeID)
			if !ok || !slot.EgressOK || (slot.Status != "up" && slot.Status != "ready") || candidateID == "" {
				continue
			}
			if _, duplicate := seenCandidates[candidateID]; duplicate {
				duplicateFound = true
				continue
			}
			seenCandidates[candidateID] = struct{}{}
			if candidateID != strings.TrimSpace(group.CandidateID) {
				healthyAssignments[group.ID] = candidateID
				drifted[group.ID] = struct{}{}
			}
		}
		if !duplicateFound && len(healthyAssignments) > 0 {
			persistence, ok := o.store.(candidateReassignmentStore)
			if !ok {
				drifted = map[string]struct{}{}
			} else if err := persistence.ReassignProxyGroupCandidates(ctx, healthyAssignments, o.config.Now().UTC()); err != nil {
				log.Printf("reconcile candidate reassignment failed: code=%s", errorCode(err))
				drifted = map[string]struct{}{}
			} else if reloaded, err := o.store.ListProxyGroups(ctx); err == nil {
				groups = reloaded
			} else {
				log.Printf("reconcile candidate reload failed: code=%s", errorCode(err))
				drifted = map[string]struct{}{}
			}
		} else if duplicateFound {
			drifted = map[string]struct{}{}
		}
	}
	for index := range groups {
		group := groups[index]
		missingManagedResources := group.PublicInboundID <= 0 || group.MixedInboundID <= 0
		_, assignmentDrift := drifted[group.ID]
		runtimeRecovered := false
		if slot, ok := bySlot[group.AimiliSlot]; ok {
			runtimeRecovered = slot.EgressOK && (slot.Status == "up" || slot.Status == "ready") &&
				(group.Status == domain.ProxyGroupDegraded ||
					group.LastErrorCode == "managed_resource_drift" || group.LastErrorCode == "rollback_failed")
		}
		refreshable := assignmentDrift || runtimeRecovered || group.LastErrorCode == "slot_not_found" || (group.LastErrorCode == "protocol_failed" && missingManagedResources)
		if (group.Status == domain.ProxyGroupReady && !assignmentDrift) || !refreshable || group.AimiliSlot < 0 || !strings.HasPrefix(group.ID, "agw-") {
			continue
		}
		if missingManagedResources && slotsErr == nil {
			if slot, ok := bySlot[group.AimiliSlot]; ok && slot.EgressOK {
				policy, credentials, inputsErr := o.runtimeInputs(ctx)
				if inputsErr == nil {
					applySlotSnapshot(&group, slot)
					refreshed, provisionErr := o.provisionGroupForSlot(ctx, group, slot, policy, credentials, false)
					if provisionErr == nil {
						groups[index] = refreshed
						continue
					}
					log.Printf("reconcile assigned group reprovision failed: id=%s slot=%d code=%s", group.ID, group.AimiliSlot, errorCode(provisionErr))
				}
			}
		}
		refreshed, err := o.Check(ctx, group.ID)
		if refreshed.ID != "" {
			groups[index] = refreshed
		}
		if err != nil {
			log.Printf("reconcile assigned group refresh failed: id=%s slot=%d code=%s", group.ID, group.AimiliSlot, errorCode(err))
		}
	}
	return groups
}

// synchronizeManualSlotRepairs copies a terminal repair result already recorded
// by AimiliVPN into Gateway's durable view. This deliberately uses the passive
// ListSlots snapshot instead of CheckSlot so reconciliation cannot claim another
// automatic-repair attempt.
func (o *Orchestrator) synchronizeManualSlotRepairs(ctx context.Context, groups []domain.ProxyGroup, bySlot map[int]aimili.Slot) []domain.ProxyGroup {
	for index := range groups {
		current := groups[index]
		slot, ok := bySlot[current.AimiliSlot]
		if !ok || slot.EgressOK || slot.RepairStatus != "manual_required" || current.AimiliSlot < 0 || !strings.HasPrefix(current.ID, "agw-") {
			continue
		}
		updated := current
		applySlotSnapshot(&updated, slot)
		updated.AutoRepairPerformed = current.AutoRepairPerformed
		updated.Status = domain.ProxyGroupDegraded
		updated.LastErrorCode = strings.TrimSpace(slot.LastErrorCode)
		if updated.LastErrorCode == "" {
			updated.LastErrorCode = "manual_replacement_required"
		}
		if updated == current {
			continue
		}
		updated.LastCheckedAt = o.config.Now().UTC()
		updated.UpdatedAt = updated.LastCheckedAt
		if err := o.save(ctx, &updated); err != nil {
			log.Printf("reconcile manual repair synchronization failed: id=%s slot=%d code=%s", current.ID, current.AimiliSlot, errorCode(err))
			continue
		}
		groups[index] = updated
	}
	return groups
}

func (o *Orchestrator) adoptUnmanagedSlots(ctx context.Context, groups []domain.ProxyGroup) ([]domain.ProxyGroup, int) {
	slots, err := o.aimili.ListSlots(ctx)
	if err != nil {
		return groups, 1
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].Number < slots[j].Number })
	claimedSlots := make(map[int]struct{}, len(groups))
	claimedCandidates := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		claimedSlots[group.AimiliSlot] = struct{}{}
		if candidateID := strings.TrimSpace(group.CandidateID); candidateID != "" {
			claimedCandidates[candidateID] = struct{}{}
		}
	}
	failures := 0
	for _, slot := range slots {
		candidateID := strings.TrimSpace(slot.NodeID)
		maxGroups, maxSlots := o.capacity()
		if (maxSlots > 0 && slot.Number >= maxSlots) || len(groups) >= maxGroups || candidateID == "" || !slot.EgressOK || (slot.Status != "up" && slot.Status != "ready") {
			continue
		}
		if _, claimed := claimedSlots[slot.Number]; claimed {
			continue
		}
		if _, claimed := claimedCandidates[candidateID]; claimed {
			continue
		}
		group, adoptErr := o.adoptExistingSlot(ctx, slot, groups)
		if adoptErr != nil {
			log.Printf("reconcile slot adoption failed: slot=%d code=%s", slot.Number, errorCode(adoptErr))
			failures++
			continue
		}
		groups = append(groups, group)
		claimedSlots[group.AimiliSlot] = struct{}{}
		claimedCandidates[group.CandidateID] = struct{}{}
	}
	return groups, failures
}

func (o *Orchestrator) degradeHistoricalDuplicateExits(ctx context.Context, groups []domain.ProxyGroup) ([]domain.ProxyGroup, int) {
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].CreatedAt.Equal(groups[j].CreatedAt) {
			return groups[i].ID < groups[j].ID
		}
		return groups[i].CreatedAt.Before(groups[j].CreatedAt)
	})
	seen := make(map[string]string, len(groups))
	failures := 0
	for index := range groups {
		group := &groups[index]
		if group.Status != domain.ProxyGroupReady {
			continue
		}
		normalized, ok := normalizeExitIP(group.ExitIP)
		if !ok {
			continue
		}
		if _, duplicate := seen[normalized]; !duplicate {
			seen[normalized] = group.ID
			continue
		}
		group.Status = domain.ProxyGroupDegraded
		group.LastErrorCode = "duplicate_exit_ip"
		group.UpdatedAt = o.config.Now().UTC()
		if err := o.save(ctx, group); err != nil {
			failures++
		}
	}
	return groups, failures
}

// Pool merges the safe Aimili candidate catalog with the bounded set of live
// groups. Entries beyond live capacity are visible but contain no live-only
// ports, verified exit IP, or connection material.
func (o *Orchestrator) Pool(ctx context.Context) ([]domain.ProxyGroup, error) {
	candidates, err := o.aimili.Candidates(ctx)
	if err != nil {
		return nil, operationError(err)
	}
	groups, err := o.store.ListProxyGroups(ctx)
	if err != nil {
		return nil, &Error{Code: "storage_failed"}
	}
	groups = o.overlayLiveSlotSnapshots(ctx, groups)
	byCandidate := make(map[string]domain.ProxyGroup, len(groups))
	byIdentity := make(map[string]domain.ProxyGroup, len(groups))
	legacy := make([]domain.ProxyGroup, 0)
	for _, group := range groups {
		if strings.TrimSpace(group.CandidateID) == "" {
			legacy = append(legacy, group)
			continue
		}
		byCandidate[group.CandidateID] = group
		byIdentity[group.ID] = group
	}
	result := make([]domain.ProxyGroup, 0, len(candidates)+len(legacy))
	seen := make(map[string]struct{}, len(candidates))
	seenGroups := make(map[string]struct{}, len(groups))
	appendUnique := func(group domain.ProxyGroup) {
		if _, ok := seenGroups[group.ID]; ok {
			return
		}
		seenGroups[group.ID] = struct{}{}
		result = append(result, group)
	}
	for _, group := range legacy {
		appendUnique(group)
	}
	for _, candidate := range candidates {
		candidate.ID = strings.TrimSpace(candidate.ID)
		proxyType := domain.ProxyType(candidate.ProxyType)
		if candidate.ID == "" || candidate.ProbeStatus != "available" || !proxyType.Valid() {
			continue
		}
		seen[candidate.ID] = struct{}{}
		if group, ok := byCandidate[candidate.ID]; ok {
			appendUnique(group)
			continue
		}
		standby, identityErr := domain.NewProxyGroupIdentity(candidate.CountryCode, proxyType, candidate.ID)
		if identityErr != nil {
			continue
		}
		if group, ok := byIdentity[standby.ID]; ok {
			appendUnique(group)
			continue
		}
		standby.CountryName = candidate.CountryName
		standby.IPQuality = strings.ToLower(strings.TrimSpace(candidate.IPQuality))
		standby.QualityScore = candidate.QualityScore
		if len(candidate.QualityReasons) > 0 {
			standby.QualityReasons = strings.Join(candidate.QualityReasons, ",")
		}
		standby.Proto = strings.ToLower(strings.TrimSpace(candidate.Proto))
		standby.IsFavorite = candidate.IsFavorite
		standby.FavoriteID = candidate.FavoriteID
		standby.FavoriteNote = candidate.FavoriteNote
		standby.CandidateIP = candidate.IP
		if normalizedExit, ok := normalizeExitIP(candidate.ExitIP); ok {
			standby.ExitIP = normalizedExit
			standby.ExitIPCheckedAt = candidate.ExitIPCheckedAt
		}
		standby.CandidateLatencyMS = candidate.LatencyMS
		standby.TTFBMS = candidate.TTFBMS
		standby.DownloadBPS = candidate.DownloadBPS
		standby.SpeedTestedAt = candidate.SpeedTestedAt
		standby.SpeedDiagnosis = strings.TrimSpace(candidate.SpeedDiagnosis)
		standby.Status = domain.ProxyGroupStandby
		appendUnique(standby)
	}
	for candidateID, group := range byCandidate {
		if _, ok := seen[candidateID]; !ok {
			appendUnique(group)
		}
	}
	main, mainErr := o.aimili.MainStatus(ctx)
	storedMain, storedMainErr := store.MainEgress{}, error(store.ErrProxyGroupNotFound)
	if source, ok := o.store.(mainEgressStore); ok {
		storedMain, storedMainErr = source.GetMainEgress(ctx)
	}
	mainDisabled := mainErr == nil && main.Enabled != nil && !*main.Enabled
	if !mainDisabled && ((mainErr == nil && (main.Active || main.RepairStatus == "manual_required")) || (storedMainErr == nil && storedMain.Enabled)) {
		proxyType := storedMain.ProxyType
		country, countryName := storedMain.CountryCode, storedMain.CountryName
		candidateID, exitIP := storedMain.CandidateID, storedMain.ExitIP
		publicPort, mixedPort := storedMain.PublicPort, storedMain.MixedPort
		if mainErr == nil && main.Active {
			// A recovered tunnel can be reported before its node metadata has
			// been repopulated. Keep the last durable identity in that window;
			// exposing an invented ZZ country makes a healthy main connection
			// look broken and prevents the user from distinguishing metadata
			// lag from a real egress failure.
			if validObservedMainIdentity(main) || storedMainErr != nil || strings.TrimSpace(storedMain.CandidateID) != strings.TrimSpace(main.CandidateID) {
				proxyType = domain.ProxyType(main.ProxyType)
				if !proxyType.Valid() {
					proxyType = storedMain.ProxyType
				}
				country = strings.ToUpper(strings.TrimSpace(main.Country))
				countryName, candidateID, exitIP = main.CountryName, main.CandidateID, main.ExitIP
			} else {
				candidateID = main.CandidateID
				if net.ParseIP(main.ExitIP) != nil {
					exitIP = main.ExitIP
				}
			}
			publicPort, mixedPort = 8443, o.config.MainMixedPort
		}
		if !proxyType.Valid() {
			proxyType = domain.ProxyTypeDatacenter
		}
		if len(country) != 2 {
			country = "ZZ"
		}
		if publicPort == 0 {
			publicPort = 8443
		}
		if mixedPort == 0 {
			mixedPort = o.config.MainMixedPort
		}
		status, lastError := domain.ProxyGroupDegraded, "egress_unavailable"
		if mainErr == nil && main.RepairStatus == "manual_required" {
			lastError = "manual_replacement_required"
		} else if mainErr == nil && egressRecoveryInProgress(main.RepairStatus, main.LastErrorCode) {
			status, lastError = domain.ProxyGroupRotating, "recovery_pending"
		} else if mainErr == nil && main.Active && main.EgressOK {
			status, lastError = domain.ProxyGroupReady, ""
		}
		mainGroup := domain.ProxyGroup{ID: "agw-main", ResourceName: "agw-main", CountryCode: country, CountryName: countryName, ProxyType: proxyType, IPQuality: strings.ToLower(strings.TrimSpace(main.IPQuality)), QualityScore: main.QualityScore, QualityReasons: strings.Join(main.QualityReasons, ","), Proto: strings.ToLower(strings.TrimSpace(main.Proto)), IsFavorite: main.IsFavorite, FavoriteID: main.FavoriteID, FavoriteNote: main.FavoriteNote, CandidateID: candidateID, TTFBMS: main.TTFBMS, DownloadBPS: main.DownloadBPS, SpeedTestedAt: main.SpeedTestedAt, DNSTimeouts15m: main.DNSTimeouts15m, SpeedDiagnosis: strings.TrimSpace(main.SpeedDiagnosis), Status: status, EgressSource: domain.EgressSourceMain, AimiliSlot: -1, PublicPort: publicPort, MixedPort: mixedPort, ExitIP: exitIP, LastErrorCode: lastError, Version: 1, LastCheckedAt: o.config.Now().UTC()}
		if storedMainErr == nil {
			mainGroup.CandidateLatencyMS = storedMain.CandidateLatencyMS
			mainGroup.VLESSLatencyMS = storedMain.VLESSLatencyMS
			mainGroup.SOCKSLatencyMS = storedMain.SOCKSLatencyMS
			mainGroup.LastCheckedAt = storedMain.LastCheckedAt
			// A persisted error belongs to the candidate that was last fully
			// validated. Ignore it after a live standby promotion changed the
			// candidate; otherwise a healthy runtime is shown as a permanent
			// fault until a user manually clicks Check. Keep it when the live
			// candidate is unchanged because that error may still describe a
			// protocol path that MainStatus does not probe.
			if storedMain.LastErrorCode != "" && lastError == "" &&
				strings.TrimSpace(storedMain.CandidateID) == strings.TrimSpace(main.CandidateID) {
				mainGroup.LastErrorCode = storedMain.LastErrorCode
				mainGroup.Status = domain.ProxyGroupDegraded
			}
		}
		for _, group := range result {
			if group.Status == domain.ProxyGroupReady && group.ExitIP != "" && group.ExitIP == mainGroup.ExitIP {
				mainGroup.Status = domain.ProxyGroupDegraded
				mainGroup.LastErrorCode = "duplicate_exit_ip"
			}
		}
		result = append([]domain.ProxyGroup{mainGroup}, result...)
	}
	if err := o.attachProtocolModes(ctx, result); err != nil {
		return nil, err
	}
	return result, nil
}

// overlayLiveSlotSnapshots keeps the read-only pool view aligned with the
// current AimiliVPN runtime after a dedicated standby is promoted. The local
// proxy port and Gateway-owned inbounds do not change during that handoff, so
// no resource rebuild is required. Durable convergence remains Reconcile's
// responsibility; a GET request must not write the database.
func (o *Orchestrator) overlayLiveSlotSnapshots(ctx context.Context, groups []domain.ProxyGroup) []domain.ProxyGroup {
	slots, err := o.aimili.ListSlots(ctx)
	if err != nil || len(slots) == 0 || len(groups) == 0 {
		return groups
	}
	byNumber := make(map[int]aimili.Slot, len(slots))
	for _, slot := range slots {
		if slot.Number < 0 {
			continue
		}
		byNumber[slot.Number] = slot
	}
	result := append([]domain.ProxyGroup(nil), groups...)
	for index := range result {
		group := &result[index]
		if group.AimiliSlot < 0 || !strings.HasPrefix(group.ID, "agw-") {
			continue
		}
		if slot, ok := byNumber[group.AimiliSlot]; ok {
			// Overlay both healthy and recovering slots. Previously the read-only
			// pool skipped every slot with EgressOK=false, so a group that had
			// entered waiting_standby kept its old database status (often ready or
			// a stale fault) until a later reconcile pass.
			applySlotSnapshot(group, slot)
			applyLiveSlotHealth(group, slot)
		}
	}
	return result
}

// applyLiveSlotHealth keeps the pool response aligned with the egress repair
// state without writing the store. A recovery in progress is a transitional
// state and must not be presented as a terminal link failure. The protocol
// mode pass runs after this helper and may still promote a real protocol error
// to repair_required.
func applyLiveSlotHealth(group *domain.ProxyGroup, slot aimili.Slot) {
	if group == nil {
		return
	}
	if slot.RepairStatus == "manual_required" {
		group.Status = domain.ProxyGroupDegraded
		group.LastErrorCode = strings.TrimSpace(slot.LastErrorCode)
		if group.LastErrorCode == "" {
			group.LastErrorCode = "manual_replacement_required"
		}
		return
	}
	if egressRecoveryInProgress(slot.RepairStatus, slot.LastErrorCode) {
		group.Status = domain.ProxyGroupRotating
		group.LastErrorCode = "recovery_pending"
		group.ExitIP = ""
		group.ExitIPCheckedAt = 0
		return
	}
	if slot.EgressOK && (slot.Status == "up" || slot.Status == "ready") {
		group.Status = domain.ProxyGroupReady
		group.LastErrorCode = ""
		return
	}
	// 服务刚启动或槽位刚拉起、尚未执行首次真实出口检测（CheckedAt==0 且无故障码）时，
	// 属于正常初始化过渡态，绝不能误报为“故障”。
	if !slot.EgressOK && slot.CheckedAt == 0 && strings.TrimSpace(slot.LastErrorCode) == "" &&
		(slot.Status == "up" || slot.Status == "starting" || slot.Status == "checking" || slot.Status == "pending") {
		group.Status = domain.ProxyGroupProvisioning
		group.LastErrorCode = ""
		return
	}
	if !slot.EgressOK {
		group.Status = domain.ProxyGroupDegraded
		group.LastErrorCode = strings.TrimSpace(slot.LastErrorCode)
		if group.LastErrorCode == "" {
			group.LastErrorCode = "egress_unavailable"
		}
		group.ExitIP = ""
		group.ExitIPCheckedAt = 0
	}
}

func (o *Orchestrator) attachProtocolModes(ctx context.Context, groups []domain.ProxyGroup) error {
	persistence, ok := o.store.(protocolModeStore)
	if !ok {
		return &Error{Code: "not_configured"}
	}
	for index := range groups {
		group := &groups[index]
		if group.Status == domain.ProxyGroupStandby || !strings.HasPrefix(group.ID, "agw-") {
			continue
		}
		state, err := persistence.GetEgressProtocolMode(ctx, group.ID)
		if err != nil {
			if !errors.Is(err, store.ErrEgressProtocolNotFound) {
				return &Error{Code: "storage_failed"}
			}
			if group.ID == "agw-main" && group.LastErrorCode == "manual_replacement_required" {
				continue
			}
			group.Status = domain.ProxyGroupRepairRequired
			group.ProtocolState = domain.ProtocolRepairRequired
			group.ProtocolLastErrorCode = "protocol_state_missing"
			continue
		}
		if !state.ActiveMode.Valid() || !state.DesiredMode.Valid() || !state.State.Valid() {
			group.Status = domain.ProxyGroupRepairRequired
			group.ProtocolState = domain.ProtocolRepairRequired
			group.ProtocolLastErrorCode = "protocol_state_invalid"
			continue
		}
		group.ProtocolMode = state.ActiveMode
		group.DesiredProtocolMode = state.DesiredMode
		group.ProtocolState = state.State
		group.ProtocolLastErrorCode = state.LastErrorCode
		if state.State == domain.ProtocolRepairRequired {
			group.Status = domain.ProxyGroupRepairRequired
		}
	}
	return nil
}

func (o *Orchestrator) adoptLegacyGroups(ctx context.Context, groups []domain.ProxyGroup, candidates []aimili.Candidate) []domain.ProxyGroup {
	hasLegacy := false
	claimed := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		if strings.TrimSpace(group.CandidateID) == "" {
			hasLegacy = true
		} else {
			claimed[group.CandidateID] = struct{}{}
		}
	}
	if !hasLegacy {
		return groups
	}
	slots, err := o.aimili.ListSlots(ctx)
	if err != nil {
		return groups
	}
	bySlot := make(map[int]aimili.Slot, len(slots))
	for _, slot := range slots {
		bySlot[slot.Number] = slot
	}
	byCandidate := make(map[string]aimili.Candidate, len(candidates))
	for _, candidate := range candidates {
		candidate.ID = strings.TrimSpace(candidate.ID)
		if candidate.ID != "" && candidate.ProbeStatus == "available" {
			byCandidate[candidate.ID] = candidate
		}
	}
	for index := range groups {
		group := &groups[index]
		if strings.TrimSpace(group.CandidateID) != "" || group.Status != domain.ProxyGroupReady {
			continue
		}
		slot, ok := bySlot[group.AimiliSlot]
		if !ok || !slot.EgressOK || strings.TrimSpace(slot.NodeID) == "" {
			continue
		}
		candidate, ok := byCandidate[strings.TrimSpace(slot.NodeID)]
		if !ok || strings.ToUpper(candidate.CountryCode) != group.CountryCode || domain.ProxyType(candidate.ProxyType) != group.ProxyType {
			continue
		}
		if _, duplicate := claimed[candidate.ID]; duplicate {
			continue
		}
		group.CandidateID = candidate.ID
		group.CandidateIP = candidate.IP
		group.CandidateLatencyMS = candidate.LatencyMS
		if slot.CheckedAt > 0 {
			group.ExitIPCheckedAt = slot.CheckedAt
		}
		group.LastSeenAt = o.config.Now().UTC()
		group.UpdatedAt = group.LastSeenAt
		if err := o.save(ctx, group); err != nil {
			group.CandidateID = ""
			continue
		}
		claimed[candidate.ID] = struct{}{}
	}
	return groups
}

func egressScore(group domain.ProxyGroup) int {
	if group.VLESSLatencyMS > 0 || group.SOCKSLatencyMS > 0 {
		return group.VLESSLatencyMS + group.SOCKSLatencyMS
	}
	if group.CandidateLatencyMS > 0 {
		return group.CandidateLatencyMS * 2
	}
	return int(^uint(0) >> 1)
}
