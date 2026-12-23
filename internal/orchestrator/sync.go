package orchestrator

import (
	"context"
	"log"
	"net"
	"strings"
	"time"

	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"github.com/thzyh/aimili-gateway/internal/domain"
)

type runtimeSyncState struct {
	lastSyncedAt       time.Time
	pendingSubSync     bool
	subSyncAttempts    int
	nextSubSyncAt      time.Time
	lastSubSyncError   string
	reconcileCount     int64
	recentEvents       []RuntimeEvent
}

// RuntimeEvent 记录 Gateway 控制面的轻量结构化运行事件（有界环形缓冲）。
type RuntimeEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Target    string    `json:"target"`
	Kind      string    `json:"kind"`
	Detail    string    `json:"detail,omitempty"`
	ErrorCode string    `json:"errorCode,omitempty"`
}

// SyncStatus 向监控接口暴露后台对账与订阅同步状态。
type SyncStatus struct {
	LastSyncedAt            *time.Time     `json:"lastSyncedAt,omitempty"`
	PendingSubscriptionSync bool           `json:"pendingSubscriptionSync"`
	SubscriptionSyncAttempt int            `json:"subscriptionSyncAttempts"`
	LastSubscriptionError   string         `json:"lastSubscriptionError,omitempty"`
	ReconcileCount          int64          `json:"reconcileCount"`
	RecentEvents            []RuntimeEvent `json:"recentEvents,omitempty"`
}

const maxGatewayRuntimeEvents = 100

func (o *Orchestrator) recordEvent(target, kind, detail, errCode string) {
	o.syncMu.Lock()
	defer o.syncMu.Unlock()
	ev := RuntimeEvent{
		Timestamp: o.config.Now().UTC(),
		Target:    target,
		Kind:      kind,
		Detail:    detail,
		ErrorCode: errCode,
	}
	o.syncState.recentEvents = append(o.syncState.recentEvents, ev)
	if len(o.syncState.recentEvents) > maxGatewayRuntimeEvents {
		o.syncState.recentEvents = o.syncState.recentEvents[len(o.syncState.recentEvents)-maxGatewayRuntimeEvents:]
	}
}

func (o *Orchestrator) markSubscriptionSyncPending(err error) {
	o.syncMu.Lock()
	defer o.syncMu.Unlock()
	now := o.config.Now().UTC()
	o.syncState.pendingSubSync = true
	o.syncState.subSyncAttempts++
	o.syncState.lastSubSyncError = errorCode(err)
	backoff := subscriptionRetryBackoff(o.syncState.subSyncAttempts)
	o.syncState.nextSubSyncAt = now.Add(backoff)
	o.syncState.recentEvents = append(o.syncState.recentEvents, RuntimeEvent{
		Timestamp: now,
		Target:    "subscription",
		Kind:      "subscription_sync_failed",
		Detail:    "将在后台按退避策略重试订阅同步",
		ErrorCode: errorCode(err),
	})
	if len(o.syncState.recentEvents) > maxGatewayRuntimeEvents {
		o.syncState.recentEvents = o.syncState.recentEvents[len(o.syncState.recentEvents)-maxGatewayRuntimeEvents:]
	}
}

func (o *Orchestrator) clearSubscriptionSyncPending() {
	o.syncMu.Lock()
	defer o.syncMu.Unlock()
	o.syncState.pendingSubSync = false
	o.syncState.subSyncAttempts = 0
	o.syncState.nextSubSyncAt = time.Time{}
	o.syncState.lastSubSyncError = ""
}

func subscriptionRetryBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 5 * time.Second
	case attempt == 2:
		return 15 * time.Second
	case attempt == 3:
		return 30 * time.Second
	case attempt == 4:
		return 60 * time.Second
	default:
		return 120 * time.Second
	}
}

// SyncStatus 返回当前后台对账与订阅重试状态快照。
func (o *Orchestrator) SyncStatus() SyncStatus {
	o.syncMu.Lock()
	defer o.syncMu.Unlock()
	status := SyncStatus{
		PendingSubscriptionSync: o.syncState.pendingSubSync,
		SubscriptionSyncAttempt: o.syncState.subSyncAttempts,
		LastSubscriptionError:   o.syncState.lastSubSyncError,
		ReconcileCount:          o.syncState.reconcileCount,
	}
	if !o.syncState.lastSyncedAt.IsZero() {
		ts := o.syncState.lastSyncedAt
		status.LastSyncedAt = &ts
	}
	if len(o.syncState.recentEvents) > 0 {
		status.RecentEvents = append([]RuntimeEvent(nil), o.syncState.recentEvents...)
	}
	return status
}

// SyncRuntimeOnce 轻量后台对账：独立于浏览器检测运行态变化（例如热备自动晋升），
// 逐槽收敛 SQLite 持久化记录，并按退避策略重试失败的订阅同步。
func (o *Orchestrator) SyncRuntimeOnce(ctx context.Context) (changed bool) {
	ctx, mutationUnlock := o.lockMutation(ctx)
	defer mutationUnlock()
	now := o.config.Now().UTC()

	// 1. 核对主连接启停状态及是否已由后台热备晋升导致身份漂移
	if mainStore, ok := o.store.(mainEgressStore); ok {
		if status, err := o.aimili.MainStatus(ctx); err == nil {
			if status.Enabled != nil && !*status.Enabled {
				if stored, getErr := mainStore.GetMainEgress(ctx); getErr == nil && stored.Enabled {
					stored.Enabled = false
					stored.LastErrorCode = ""
					stored.UpdatedAt = now
					if saveErr := mainStore.SaveMainEgress(ctx, stored); saveErr == nil {
						changed = true
						o.recordEvent("agw-main", "main_disabled", "主连接关闭状态已自动对账更新", "")
					} else {
						log.Printf("background sync main disable save failed: code=%s", errorCode(saveErr))
					}
				}
			} else if status.Active && status.EgressOK && net.ParseIP(strings.TrimSpace(status.ExitIP)) != nil {
				if stored, getErr := mainStore.GetMainEgress(ctx); getErr == nil {
					shouldEnable := !stored.Enabled && (status.Enabled == nil || *status.Enabled)
					if stored.Enabled || shouldEnable {
						country := strings.ToUpper(strings.TrimSpace(status.Country))
						if len(country) != 2 {
							country = stored.CountryCode
						}
						countryName := strings.TrimSpace(status.CountryName)
						if countryName == "" {
							countryName = stored.CountryName
						}
						proxyType := domain.ProxyType(strings.ToLower(strings.TrimSpace(status.ProxyType)))
						if !proxyType.Valid() {
							proxyType = stored.ProxyType
						}
						candidateID := strings.TrimSpace(status.CandidateID)
						if candidateID == "" {
							candidateID = stored.CandidateID
						}
						if shouldEnable || stored.CandidateID != candidateID || stored.ExitIP != strings.TrimSpace(status.ExitIP) || stored.CountryCode != country || stored.CountryName != countryName || stored.ProxyType != proxyType {
							stored.Enabled = true
							stored.CandidateID = candidateID
							stored.ExitIP = strings.TrimSpace(status.ExitIP)
							stored.CountryCode = country
							stored.CountryName = countryName
							stored.ProxyType = proxyType
							stored.LastCheckedAt = now
							stored.UpdatedAt = now
							stored.LastErrorCode = ""
							if saveErr := mainStore.SaveMainEgress(ctx, stored); saveErr == nil {
								changed = true
								o.recordEvent("agw-main", "reconcile_synced", "主连接运行身份已自动对账更新", "")
							} else {
								log.Printf("background sync main save failed: code=%s", errorCode(saveErr))
							}
						}
					}
				}
			}
		}
	}

	// 2. 逐槽独立核对普通出口（单个故障槽位不阻塞其他健康槽位）
	slots, slotsErr := o.aimili.ListSlots(ctx)
	groups, groupsErr := o.store.ListProxyGroups(ctx)
	if slotsErr == nil && groupsErr == nil && len(groups) > 0 {
		bySlot := make(map[int]aimili.Slot, len(slots))
		for _, slot := range slots {
			bySlot[slot.Number] = slot
		}
		groups = o.synchronizeManualSlotRepairs(ctx, groups, bySlot)
		_, maxSlots := o.capacity()
		for index := range groups {
			group := groups[index]
			if group.AimiliSlot < 0 || !strings.HasPrefix(group.ID, "agw-") {
				continue
			}
			slot, ok := bySlot[group.AimiliSlot]
			if !ok {
				if maxSlots > 0 && group.AimiliSlot >= maxSlots {
					if disableErr := o.Disable(ctx, group.ID); disableErr == nil {
						changed = true
						o.recordEvent(group.ID, "slot_retired", "已自动清理超出容量上限的高编号出口位", "")
					} else {
						log.Printf("background sync retire excess slot failed: id=%s slot=%d code=%s", group.ID, group.AimiliSlot, errorCode(disableErr))
					}
				}
				continue
			}
			if !slot.EgressOK || (slot.Status != "up" && slot.Status != "ready") {
				continue
			}
			candidateID := strings.TrimSpace(slot.NodeID)
			exitIP := strings.TrimSpace(slot.ExitIP)
			country := strings.ToUpper(strings.TrimSpace(slot.Country))
			countryName := strings.TrimSpace(slot.CountryName)
			proxyType := domain.ProxyType(strings.ToLower(strings.TrimSpace(slot.ProxyType)))
			drifted := (candidateID != "" && candidateID != strings.TrimSpace(group.CandidateID)) ||
				(net.ParseIP(exitIP) != nil && exitIP != strings.TrimSpace(group.ExitIP)) ||
				(len(country) == 2 && country != group.CountryCode) ||
				(countryName != "" && countryName != group.CountryName) ||
				(proxyType.Valid() && proxyType != group.ProxyType) ||
				group.Status != domain.ProxyGroupReady
			if !drifted {
				continue
			}
			applySlotSnapshot(&group, slot)
			group.Status = domain.ProxyGroupReady
			group.LastErrorCode = ""
			group.LastCheckedAt = now
			group.UpdatedAt = now
			if saveErr := o.save(ctx, &group); saveErr == nil {
				changed = true
				o.recordEvent(group.ID, "reconcile_synced", "普通出口运行态已自动对账更新", "")
			} else {
				log.Printf("background sync slot save failed: id=%s slot=%d code=%s", group.ID, group.AimiliSlot, errorCode(saveErr))
			}
		}
	}

	// 3. 如有身份变化或存在待重试订阅任务，执行幂等订阅刷新
	o.syncMu.Lock()
	shouldRetrySub := o.syncState.pendingSubSync && !now.Before(o.syncState.nextSubSyncAt)
	o.syncMu.Unlock()

	if changed || shouldRetrySub {
		if subErr := o.refreshDynamicSubscription(ctx); subErr != nil {
			o.markSubscriptionSyncPending(subErr)
		} else {
			o.clearSubscriptionSyncPending()
			if shouldRetrySub {
				o.recordEvent("subscription", "subscription_sync_recovered", "订阅别名已自动重试同步成功", "")
			}
		}
	}

	o.syncMu.Lock()
	o.syncState.lastSyncedAt = now
	o.syncState.reconcileCount++
	o.syncMu.Unlock()
	return changed
}

// StartBackgroundSync 启动独立于浏览器的后台运行态自动对账循环。
func (o *Orchestrator) StartBackgroundSync(ctx context.Context, interval time.Duration) <-chan struct{} {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
				_ = o.SyncRuntimeOnce(syncCtx)
				cancel()
			}
		}
	}()
	return done
}
