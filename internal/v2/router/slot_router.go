package router

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

var (
	// ErrSlotNotFound is returned when an unknown slot ID is requested.
	ErrSlotNotFound = errors.New("exit slot not found")
	// ErrSlotUnavailable is returned when a slot has no live tunnel (fail-closed, never direct).
	ErrSlotUnavailable = errors.New("exit slot has no active tunnel (fail-closed)")
	// ErrNoStandbyAvailable is returned when a swap/failover cannot find a ready standby.
	ErrNoStandbyAvailable = errors.New("no ready standby tunnel available")
)

type liveTunnel struct {
	generation    uint64
	node          tunnel.CandidateNode
	session       tunnel.Session
	info          tunnel.TunnelInfo
	exitIP        string
	ttfb          time.Duration
	establishedAt time.Time
	lastCheckedAt time.Time

	activeConns atomic.Int64
	draining    atomic.Bool
	drainedCh   chan struct{}
	drainOnce   sync.Once
	closeOnce   sync.Once
}

func newLiveTunnel(gen uint64, node tunnel.CandidateNode, sess tunnel.Session, probe tunnel.ProbeResult, now time.Time) *liveTunnel {
	info := sess.Info()
	if info.EstablishedAt.IsZero() {
		info.EstablishedAt = now
	}
	info.ExitIP = probe.ExitIP
	return &liveTunnel{
		generation:    gen,
		node:          node,
		session:       sess,
		info:          info,
		exitIP:        probe.ExitIP,
		ttfb:          probe.TTFB,
		establishedAt: now,
		lastCheckedAt: probe.CheckedAt,
		drainedCh:     make(chan struct{}),
	}
}

func (lt *liveTunnel) markDraining() {
	lt.draining.Store(true)
	if lt.activeConns.Load() == 0 {
		lt.drainOnce.Do(func() { close(lt.drainedCh) })
	}
}

func (lt *liveTunnel) acquireConn() bool {
	if lt.draining.Load() {
		return false
	}
	lt.activeConns.Add(1)
	if lt.draining.Load() {
		lt.releaseConn()
		return false
	}
	return true
}

func (lt *liveTunnel) releaseConn() {
	if lt.activeConns.Add(-1) <= 0 && lt.draining.Load() {
		lt.drainOnce.Do(func() { close(lt.drainedCh) })
	}
}

func (lt *liveTunnel) closeSession() {
	lt.closeOnce.Do(func() {
		if lt.session != nil {
			_ = lt.session.Close()
		}
	})
}

func (lt *liveTunnel) snapshot(now time.Time) TunnelSnapshot {
	age := int64(now.Sub(lt.establishedAt).Seconds())
	if age < 0 {
		age = 0
	}
	return TunnelSnapshot{
		Generation:    lt.generation,
		NodeID:        lt.node.ID,
		HostName:      lt.node.HostName,
		IP:            lt.node.IP,
		Country:       lt.node.Country,
		Protocol:      lt.info.Protocol,
		RemotePort:    lt.info.RemotePort,
		ExitIP:        lt.exitIP,
		TTFBMs:        lt.ttfb.Milliseconds(),
		ActiveConns:   lt.activeConns.Load(),
		EstablishedAt: lt.establishedAt,
		LastCheckedAt: lt.lastCheckedAt,
		AgeSeconds:    age,
	}
}

type trackedConn struct {
	net.Conn
	lt        *liveTunnel
	releaseFl func()
	once      sync.Once
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.lt.releaseConn()
		if c.releaseFl != nil {
			c.releaseFl()
		}
	})
	return err
}

type exitSlot struct {
	id             string
	mu             sync.Mutex
	desiredCountry string
	active         atomic.Pointer[liveTunnel]
	standby        atomic.Pointer[liveTunnel]
	health         SlotHealthState
	consecFailures int
	lastError      string
	lastCheckAt    time.Time
}

// SlotRouter manages active exit slots, hot-standby pools, atomic pointer swaps,
// bounded connection draining, and proactive 45-minute anti-aging refreshes.
type SlotRouter struct {
	provider tunnel.Provider
	opts     Options

	mu                sync.RWMutex
	standbyMode       StandbyMode
	sharedStandbySize int
	slots             map[string]*exitSlot
	slotOrder         []string
	sharedStandbys    []*liveTunnel

	genSeq        atomic.Uint64
	drainingCount atomic.Int64
	drainWG       sync.WaitGroup
}

// NewSlotRouter initializes a SlotRouter with default 4 active exit slots.
func NewSlotRouter(provider tunnel.Provider, opts Options) *SlotRouter {
	if opts.DefaultSlotCount <= 0 {
		opts.DefaultSlotCount = 4
	}
	if opts.StandbyMode != StandbyModeDedicated && opts.StandbyMode != StandbyModeShared {
		opts.StandbyMode = StandbyModeShared
	}
	if opts.SharedStandbySize <= 0 {
		opts.SharedStandbySize = 2
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 15 * time.Second
	}
	if opts.MaxSessionAge <= 0 {
		opts.MaxSessionAge = 45 * time.Minute
	}
	if opts.HealthyInterval <= 0 {
		opts.HealthyInterval = 90 * time.Second
	}
	if opts.DegradedInterval <= 0 {
		opts.DegradedInterval = 20 * time.Second
	}
	if opts.FailThreshold <= 0 {
		opts.FailThreshold = 2
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}

	r := &SlotRouter{
		provider:          provider,
		opts:              opts,
		standbyMode:       opts.StandbyMode,
		sharedStandbySize: opts.SharedStandbySize,
		slots:             make(map[string]*exitSlot, opts.DefaultSlotCount),
		slotOrder:         make([]string, 0, opts.DefaultSlotCount),
	}
	for i := 1; i <= opts.DefaultSlotCount; i++ {
		id := fmt.Sprintf("slot-%d", i)
		r.slots[id] = &exitSlot{id: id, health: HealthOffline}
		r.slotOrder = append(r.slotOrder, id)
	}
	return r
}

func (r *SlotRouter) now() time.Time {
	return r.opts.NowFunc()
}

// RouteDialContext forwards a TCP/UDP dial through the slot's current active tunnel atomically.
// It is strictly fail-closed: if no live tunnel exists, it returns ErrSlotUnavailable.
func (r *SlotRouter) RouteDialContext(ctx context.Context, slotID, network, address string) (net.Conn, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	lt := slot.active.Load()
	if lt == nil || !lt.acquireConn() {
		return nil, fmt.Errorf("%w: %s", ErrSlotUnavailable, slotID)
	}
	releaseFlow := r.opts.Limiter.TrackFlow()
	conn, err := lt.session.DialContext(ctx, network, address)
	if err != nil {
		lt.releaseConn()
		releaseFlow()
		return nil, err
	}
	return &trackedConn{Conn: conn, lt: lt, releaseFl: releaseFlow}, nil
}

// RouteListenPacket opens a UDP packet socket inside the slot's current active userspace tunnel (fail-closed).
func (r *SlotRouter) RouteListenPacket(ctx context.Context, slotID string) (net.PacketConn, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	lt := slot.active.Load()
	if lt == nil || !lt.acquireConn() {
		return nil, fmt.Errorf("%w: %s", ErrSlotUnavailable, slotID)
	}
	releaseFlow := r.opts.Limiter.TrackFlow()
	pc, err := lt.session.ListenPacket("udp", "")
	if err != nil {
		lt.releaseConn()
		releaseFlow()
		return nil, err
	}
	return &trackedPacketConn{PacketConn: pc, lt: lt, releaseFl: releaseFlow}, nil
}

type trackedPacketConn struct {
	net.PacketConn
	lt        *liveTunnel
	releaseFl func()
	once      sync.Once
}

func (c *trackedPacketConn) Close() error {
	err := c.PacketConn.Close()
	c.once.Do(func() {
		c.lt.releaseConn()
		if c.releaseFl != nil {
			c.releaseFl()
		}
	})
	return err
}

// dialAndVerify dials a candidate and runs a fail-closed live exit probe before returning a liveTunnel.
func (r *SlotRouter) dialAndVerify(ctx context.Context, node tunnel.CandidateNode) (*liveTunnel, error) {
	if r.provider == nil {
		return nil, errors.New("tunnel provider is nil")
	}
	sess, err := r.provider.Dial(ctx, node)
	if err != nil {
		if r.opts.OnNodeFailed != nil && node.ID != "" {
			r.opts.OnNodeFailed(node.ID, err.Error())
		}
		return nil, err
	}
	probe, err := r.provider.VerifyExit(ctx, sess)
	if err != nil {
		_ = sess.Close()
		if r.opts.OnNodeFailed != nil && node.ID != "" {
			r.opts.OnNodeFailed(node.ID, "verify: "+err.Error())
		}
		return nil, fmt.Errorf("verify exit: %w", err)
	}
	if r.opts.OnNodeSucceeded != nil && node.ID != "" {
		r.opts.OnNodeSucceeded(node.ID, probe.ExitIP, probe.TTFB)
	}
	gen := r.genSeq.Add(1)
	return newLiveTunnel(gen, node, sess, probe, r.now()), nil
}

// retireTunnel marks a retired tunnel as draining and closes its session once all in-flight
// connections finish or DrainTimeout elapses.
func (r *SlotRouter) retireTunnel(lt *liveTunnel) {
	if lt == nil {
		return
	}
	lt.markDraining()
	if lt.activeConns.Load() == 0 {
		lt.closeSession()
		return
	}
	r.drainingCount.Add(1)
	r.drainWG.Add(1)
	go func() {
		defer r.drainWG.Done()
		defer r.drainingCount.Add(-1)
		timer := time.NewTimer(r.opts.DrainTimeout)
		defer timer.Stop()
		select {
		case <-lt.drainedCh:
		case <-timer.C:
		}
		lt.closeSession()
	}()
}

// ReplaceSlot performs a true Make-Before-Break replacement on an active exit slot.
// If dialing or verifying the candidate fails, the existing healthy tunnel remains untouched.
func (r *SlotRouter) ReplaceSlot(ctx context.Context, slotID string, candidate tunnel.CandidateNode) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	newLT, err := r.dialAndVerify(ctx, candidate)
	if err != nil {
		return TunnelSnapshot{}, err
	}

	slot.mu.Lock()
	oldLT := slot.active.Swap(newLT)
	slot.health = HealthHealthy
	slot.consecFailures = 0
	slot.lastError = ""
	slot.lastCheckAt = r.now()
	slot.mu.Unlock()

	r.retireTunnel(oldLT)
	return newLT.snapshot(r.now()), nil
}

// SetDedicatedStandby dials and assigns a 1:1 dedicated standby tunnel to a slot (Make-Before-Break).
func (r *SlotRouter) SetDedicatedStandby(ctx context.Context, slotID string, candidate tunnel.CandidateNode) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	newLT, err := r.dialAndVerify(ctx, candidate)
	if err != nil {
		return TunnelSnapshot{}, err
	}

	slot.mu.Lock()
	oldStandby := slot.standby.Swap(newLT)
	slot.mu.Unlock()

	r.retireTunnel(oldStandby)
	return newLT.snapshot(r.now()), nil
}

// AddSharedStandby dials and appends a pre-warmed standby tunnel to the shared standby pool.
func (r *SlotRouter) AddSharedStandby(ctx context.Context, candidate tunnel.CandidateNode) (TunnelSnapshot, error) {
	newLT, err := r.dialAndVerify(ctx, candidate)
	if err != nil {
		return TunnelSnapshot{}, err
	}
	r.mu.Lock()
	r.sharedStandbys = append(r.sharedStandbys, newLT)
	r.mu.Unlock()
	return newLT.snapshot(r.now()), nil
}

// SwapWithStandby performs an instant (<1us) zero-dial swap between an active slot and a ready standby.
// In dedicated mode, active and dedicated standby trade places; in shared mode, a shared standby is promoted
// and the old active (if healthy) is retired gracefully.
func (r *SlotRouter) SwapWithStandby(slotID string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	mode := r.standbyMode
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	slot.mu.Lock()
	defer slot.mu.Unlock()

	// Dedicated standby takes precedence when present.
	if st := slot.standby.Load(); st != nil {
		oldActive := slot.active.Swap(st)
		if mode == StandbyModeDedicated && oldActive != nil && slot.health == HealthHealthy {
			slot.standby.Store(oldActive)
		} else {
			slot.standby.Store(nil)
			r.retireTunnel(oldActive)
		}
		slot.health = HealthHealthy
		slot.consecFailures = 0
		slot.lastError = ""
		slot.lastCheckAt = r.now()
		return st.snapshot(r.now()), nil
	}

	// Fallback to shared standby pool.
	promoted := r.popSharedStandby(slot.desiredCountry)
	if promoted == nil {
		return TunnelSnapshot{}, ErrNoStandbyAvailable
	}
	oldActive := slot.active.Swap(promoted)
	slot.health = HealthHealthy
	slot.consecFailures = 0
	slot.lastError = ""
	slot.lastCheckAt = r.now()
	r.retireTunnel(oldActive)
	return promoted.snapshot(r.now()), nil
}

func (r *SlotRouter) popSharedStandby(preferredCountry string) *liveTunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sharedStandbys) == 0 {
		return nil
	}
	pickIdx := 0
	if preferredCountry != "" {
		for i, st := range r.sharedStandbys {
			if strings.EqualFold(st.node.Country, preferredCountry) {
				pickIdx = i
				break
			}
		}
	}
	picked := r.sharedStandbys[pickIdx]
	r.sharedStandbys = append(r.sharedStandbys[:pickIdx], r.sharedStandbys[pickIdx+1:]...)
	return picked
}

// SetStandbyMode switches between shared hot-standby pool and 1:1 dedicated standby mode live,
// without interrupting any active exit slot.
func (r *SlotRouter) SetStandbyMode(mode StandbyMode, sharedSize int) error {
	if mode != StandbyModeShared && mode != StandbyModeDedicated {
		return fmt.Errorf("invalid standby mode: %q", mode)
	}
	if sharedSize <= 0 {
		sharedSize = 2
	}

	var toRetire []*liveTunnel
	r.mu.Lock()
	r.standbyMode = mode
	r.sharedStandbySize = sharedSize
	if mode == StandbyModeShared {
		// Move existing dedicated standbys into the shared pool up to sharedSize; retire extras.
		for _, id := range r.slotOrder {
			slot := r.slots[id]
			if st := slot.standby.Swap(nil); st != nil {
				if len(r.sharedStandbys) < sharedSize {
					r.sharedStandbys = append(r.sharedStandbys, st)
				} else {
					toRetire = append(toRetire, st)
				}
			}
		}
		for len(r.sharedStandbys) > sharedSize {
			last := r.sharedStandbys[len(r.sharedStandbys)-1]
			r.sharedStandbys = r.sharedStandbys[:len(r.sharedStandbys)-1]
			toRetire = append(toRetire, last)
		}
	} else {
		// Dedicated mode: assign pooled shared standbys to slots missing a dedicated standby.
		for _, id := range r.slotOrder {
			slot := r.slots[id]
			if slot.standby.Load() == nil && len(r.sharedStandbys) > 0 {
				st := r.sharedStandbys[0]
				r.sharedStandbys = r.sharedStandbys[1:]
				slot.standby.Store(st)
			}
		}
		toRetire = append(toRetire, r.sharedStandbys...)
		r.sharedStandbys = nil
	}
	r.mu.Unlock()

	for _, lt := range toRetire {
		r.retireTunnel(lt)
	}
	return nil
}

// SetSlotCount dynamically adjusts active exit slot count (1..8) without disrupting retained slots.
func (r *SlotRouter) SetSlotCount(count int) error {
	if count < 1 || count > 8 {
		return fmt.Errorf("slot count must be between 1 and 8, got %d", count)
	}
	var toRetire []*liveTunnel
	r.mu.Lock()
	cur := len(r.slotOrder)
	if count > cur {
		for i := cur + 1; i <= count; i++ {
			id := fmt.Sprintf("slot-%d", i)
			r.slots[id] = &exitSlot{id: id, health: HealthOffline}
			r.slotOrder = append(r.slotOrder, id)
		}
	} else if count < cur {
		for _, id := range r.slotOrder[count:] {
			if slot, ok := r.slots[id]; ok {
				if a := slot.active.Swap(nil); a != nil {
					toRetire = append(toRetire, a)
				}
				if s := slot.standby.Swap(nil); s != nil {
					toRetire = append(toRetire, s)
				}
				delete(r.slots, id)
			}
		}
		r.slotOrder = r.slotOrder[:count]
	}
	r.mu.Unlock()

	for _, lt := range toRetire {
		r.retireTunnel(lt)
	}
	return nil
}

// SetSlotDesiredCountry updates a slot's preferred country filter.
func (r *SlotRouter) SetSlotDesiredCountry(slotID, country string) error {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	slot.mu.Lock()
	slot.desiredCountry = strings.ToUpper(strings.TrimSpace(country))
	slot.mu.Unlock()
	return nil
}

// UsedNodeIDs returns all node IDs currently occupying active slots or standby pools.
func (r *SlotRouter) UsedNodeIDs() map[string]bool {
	used := make(map[string]bool)
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.slotOrder {
		slot := r.slots[id]
		if a := slot.active.Load(); a != nil && a.node.ID != "" {
			used[a.node.ID] = true
		}
		if s := slot.standby.Load(); s != nil && s.node.ID != "" {
			used[s.node.ID] = true
		}
	}
	for _, st := range r.sharedStandbys {
		if st != nil && st.node.ID != "" {
			used[st.node.ID] = true
		}
	}
	return used
}

// MaintainOnce runs one cycle of:
// 1) Adaptive health checks + fast failover on consecutive failures or "no route to host";
// 2) Proactive Make-Before-Break anti-aging refresh once a tunnel reaches MaxSessionAge (default 45m);
// 3) Standby replenishment (respecting MemoryGuard).
func (r *SlotRouter) MaintainOnce(ctx context.Context) {
	now := r.now()
	r.mu.RLock()
	order := append([]string(nil), r.slotOrder...)
	mode := r.standbyMode
	sharedTarget := r.sharedStandbySize
	r.mu.RUnlock()

	for _, id := range order {
		if ctx.Err() != nil {
			return
		}
		r.maintainSlot(ctx, id, now)
	}

	// Maintain shared standbys (age refresh & refill) when in shared mode.
	if mode == StandbyModeShared {
		r.maintainSharedStandbys(ctx, sharedTarget, now)
	} else {
		r.refillDedicatedStandbys(ctx, order, now)
	}
}

func (r *SlotRouter) maintainSlot(ctx context.Context, slotID string, now time.Time) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return
	}

	active := slot.active.Load()
	if active == nil {
		// Try instant standby promotion first, then supplier dial.
		if _, err := r.SwapWithStandby(slotID); err == nil {
			return
		}
		if r.opts.Supplier != nil {
			slot.mu.Lock()
			desired := slot.desiredCountry
			slot.mu.Unlock()
			if cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs()); err == nil {
				_, _ = r.ReplaceSlot(ctx, slotID, cand)
			}
		}
		return
	}

	// Check proactive anti-aging refresh (45m default) before hitting 60m/120m server stall windows.
	if now.Sub(active.establishedAt) >= r.opts.MaxSessionAge {
		// Prefer seamless same-node session refresh to preserve exit IP & country.
		if _, err := r.ReplaceSlot(ctx, slotID, active.node); err == nil {
			return
		}
		// Fallback to hot standby if same-node re-dial failed.
		if _, err := r.SwapWithStandby(slotID); err == nil {
			return
		}
	}

	// Adaptive health check cadence.
	slot.mu.Lock()
	interval := r.opts.HealthyInterval
	if slot.health != HealthHealthy {
		interval = r.opts.DegradedInterval
	}
	due := slot.lastCheckAt.IsZero() || now.Sub(slot.lastCheckAt) >= interval
	slot.mu.Unlock()
	if !due {
		return
	}

	probe, err := r.provider.VerifyExit(ctx, active.session)
	if err == nil {
		slot.mu.Lock()
		active.exitIP = probe.ExitIP
		active.ttfb = probe.TTFB
		active.lastCheckedAt = probe.CheckedAt
		slot.health = HealthHealthy
		slot.consecFailures = 0
		slot.lastError = ""
		slot.lastCheckAt = now
		slot.mu.Unlock()
		return
	}

	// Probe failed: fast-failover immediately on "no route to host" or once FailThreshold is reached.
	isHardDead := strings.Contains(strings.ToLower(err.Error()), "no route to host")
	slot.mu.Lock()
	slot.consecFailures++
	slot.lastError = err.Error()
	slot.lastCheckAt = now
	slot.health = HealthDegraded
	needFailover := isHardDead || slot.consecFailures >= r.opts.FailThreshold
	desired := slot.desiredCountry
	failedNodeID := active.node.ID
	slot.mu.Unlock()

	if !needFailover {
		return
	}
	if r.opts.OnNodeFailed != nil && failedNodeID != "" {
		r.opts.OnNodeFailed(failedNodeID, "healthcheck: "+err.Error())
	}

	// 1) Try instant standby promotion.
	if _, serr := r.SwapWithStandby(slotID); serr == nil {
		return
	}
	// 2) Try fresh candidate from supplier.
	if r.opts.Supplier != nil {
		if cand, perr := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs()); perr == nil {
			if _, rerr := r.ReplaceSlot(ctx, slotID, cand); rerr == nil {
				return
			}
		}
	}
	// If still unrecoverable and hard dead, clear broken pointer (fail-closed).
	if isHardDead {
		slot.mu.Lock()
		if slot.active.CompareAndSwap(active, nil) {
			slot.health = HealthOffline
			r.retireTunnel(active)
		}
		slot.mu.Unlock()
	}
}

func (r *SlotRouter) maintainSharedStandbys(ctx context.Context, target int, now time.Time) {
	// Evict aged or unhealthy standbys first.
	r.mu.Lock()
	current := append([]*liveTunnel(nil), r.sharedStandbys...)
	r.mu.Unlock()

	var kept []*liveTunnel
	var expired []*liveTunnel
	for _, st := range current {
		if now.Sub(st.establishedAt) >= r.opts.MaxSessionAge {
			expired = append(expired, st)
			continue
		}
		kept = append(kept, st)
	}
	if len(expired) > 0 {
		r.mu.Lock()
		r.sharedStandbys = kept
		r.mu.Unlock()
		for _, lt := range expired {
			r.retireTunnel(lt)
		}
	}

	if r.opts.Supplier == nil || r.opts.MemoryGuard.AllowLowPriority() != nil {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		r.mu.RLock()
		curLen := len(r.sharedStandbys)
		r.mu.RUnlock()
		if curLen >= target {
			return
		}
		cand, err := r.opts.Supplier.PickCandidate(ctx, "", r.UsedNodeIDs())
		if err != nil {
			return
		}
		if _, err := r.AddSharedStandby(ctx, cand); err != nil {
			return
		}
	}
}

func (r *SlotRouter) refillDedicatedStandbys(ctx context.Context, order []string, now time.Time) {
	for _, id := range order {
		if ctx.Err() != nil {
			return
		}
		r.mu.RLock()
		slot, ok := r.slots[id]
		r.mu.RUnlock()
		if !ok {
			continue
		}
		st := slot.standby.Load()
		if st != nil && now.Sub(st.establishedAt) >= r.opts.MaxSessionAge {
			// Refresh aged standby Make-Before-Break.
			if _, err := r.SetDedicatedStandby(ctx, id, st.node); err == nil {
				continue
			}
		}
		if st != nil || r.opts.Supplier == nil || r.opts.MemoryGuard.AllowLowPriority() != nil {
			continue
		}
		slot.mu.Lock()
		desired := slot.desiredCountry
		slot.mu.Unlock()
		cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs())
		if err != nil {
			continue
		}
		_, _ = r.SetDedicatedStandby(ctx, id, cand)
	}
}

// Snapshot returns a thread-safe snapshot of all slots and standby pools.
func (r *SlotRouter) Snapshot() RouterSnapshot {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()

	snap := RouterSnapshot{
		StandbyMode:       r.standbyMode,
		SharedStandbySize: r.sharedStandbySize,
		ActiveSlotCount:   len(r.slotOrder),
		Slots:             make([]SlotSnapshot, 0, len(r.slotOrder)),
		SharedStandbys:    make([]TunnelSnapshot, 0, len(r.sharedStandbys)),
		DrainingCount:     r.drainingCount.Load(),
		UpdatedAt:         now,
	}
	for _, id := range r.slotOrder {
		slot := r.slots[id]
		slot.mu.Lock()
		ss := SlotSnapshot{
			SlotID:         slot.id,
			DesiredCountry: slot.desiredCountry,
			Health:         slot.health,
			ConsecFailures: slot.consecFailures,
			LastError:      slot.lastError,
		}
		if a := slot.active.Load(); a != nil {
			as := a.snapshot(now)
			ss.Active = &as
		}
		if s := slot.standby.Load(); s != nil {
			ds := s.snapshot(now)
			ss.DedicatedStandby = &ds
		}
		slot.mu.Unlock()
		snap.Slots = append(snap.Slots, ss)
	}
	for _, st := range r.sharedStandbys {
		if st != nil {
			snap.SharedStandbys = append(snap.SharedStandbys, st.snapshot(now))
		}
	}
	sort.Slice(snap.SharedStandbys, func(i, j int) bool {
		return snap.SharedStandbys[i].TTFBMs < snap.SharedStandbys[j].TTFBMs
	})
	return snap
}

// Close retires all active and standby tunnels and waits for bounded draining goroutines to exit.
func (r *SlotRouter) Close() {
	var all []*liveTunnel
	r.mu.Lock()
	for _, id := range r.slotOrder {
		if slot, ok := r.slots[id]; ok {
			if a := slot.active.Swap(nil); a != nil {
				all = append(all, a)
			}
			if s := slot.standby.Swap(nil); s != nil {
				all = append(all, s)
			}
		}
	}
	all = append(all, r.sharedStandbys...)
	r.sharedStandbys = nil
	r.mu.Unlock()

	for _, lt := range all {
		lt.markDraining()
		lt.closeSession()
	}
	r.drainWG.Wait()
}
