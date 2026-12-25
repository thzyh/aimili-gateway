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
	dnsCache      *tunnelDNSCache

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
		lastCheckedAt: now,
		dnsCache:      newTunnelDNSCache(),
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
	slot      *exitSlot
	releaseFl func()
	once      sync.Once
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.slot != nil {
		c.slot.rxBytes.Add(int64(n))
	}
	return n, err
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 && c.slot != nil {
		c.slot.txBytes.Add(int64(n))
	}
	return n, err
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
	id               string
	mu               sync.Mutex
	desiredCountry   string
	active           atomic.Pointer[liveTunnel]
	standby          atomic.Pointer[liveTunnel]
	health           SlotHealthState
	consecFailures   int
	lastError        string
	lastCheckAt      time.Time
	lastTrafficBytes int64
	txBytes          atomic.Int64
	rxBytes          atomic.Int64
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
	net4 := forceIPv4Network(network)
	resolvedAddr := resolveAddressThroughTunnel(ctx, lt, address, r.now())
	conn, err := lt.session.DialContext(ctx, net4, resolvedAddr)
	if err != nil {
		lt.releaseConn()
		releaseFlow()
		return nil, err
	}
	return &trackedConn{Conn: conn, lt: lt, slot: slot, releaseFl: releaseFlow}, nil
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
	pc, err := lt.session.ListenPacket("udp4", "")
	if err != nil {
		lt.releaseConn()
		releaseFlow()
		return nil, err
	}
	return &trackedPacketConn{PacketConn: pc, lt: lt, slot: slot, releaseFl: releaseFlow}, nil
}

type trackedPacketConn struct {
	net.PacketConn
	lt        *liveTunnel
	slot      *exitSlot
	releaseFl func()
	once      sync.Once
}

func (c *trackedPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if n > 0 && c.slot != nil {
		c.slot.rxBytes.Add(int64(n))
	}
	return n, addr, err
}

func (c *trackedPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(p, addr)
	if n > 0 && c.slot != nil {
		c.slot.txBytes.Add(int64(n))
	}
	return n, err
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
// and the old active (if healthy) is returned to the shared pool or retired gracefully.
func (r *SlotRouter) SwapWithStandby(slotID string) (TunnelSnapshot, error) {
	return r.SwapWithStandbyNode(slotID, "")
}

// SwapWithStandbyNode performs an instant (<1us) zero-dial swap between an active slot and a specific
// shared standby node (when targetStandbyNodeID != ""), or the best matching standby when empty.
func (r *SlotRouter) SwapWithStandbyNode(slotID, targetStandbyNodeID string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	mode := r.standbyMode
	sharedCap := r.sharedStandbySize
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	slot.mu.Lock()
	defer slot.mu.Unlock()

	targetID := strings.TrimSpace(targetStandbyNodeID)

	// Dedicated standby takes precedence when present and no specific shared node was requested.
	if targetID == "" {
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
	}

	// Shared standby pool swap (exact node match when targetID != "").
	var promoted *liveTunnel
	if targetID != "" {
		promoted = r.popSharedStandbyByID(targetID)
	} else {
		promoted = r.popSharedStandby(slot.desiredCountry, false)
	}
	if promoted == nil {
		return TunnelSnapshot{}, ErrNoStandbyAvailable
	}

	wasHealthy := slot.health == HealthHealthy
	oldActive := slot.active.Swap(promoted)
	slot.health = HealthHealthy
	slot.consecFailures = 0
	slot.lastError = ""
	slot.lastCheckAt = r.now()

	// True swap: return healthy previous active tunnel into the shared standby pool if space allows.
	if oldActive != nil && mode == StandbyModeShared && wasHealthy && r.now().Sub(oldActive.establishedAt) < r.opts.MaxSessionAge {
		r.mu.Lock()
		returned := false
		if len(r.sharedStandbys) < sharedCap {
			r.sharedStandbys = append(r.sharedStandbys, oldActive)
			returned = true
		}
		r.mu.Unlock()
		if !returned {
			r.retireTunnel(oldActive)
		}
	} else {
		r.retireTunnel(oldActive)
	}
	return promoted.snapshot(r.now()), nil
}

func (r *SlotRouter) popSharedStandbyByID(nodeID string) *liveTunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, st := range r.sharedStandbys {
		if st != nil && st.node.ID == nodeID {
			r.sharedStandbys = append(r.sharedStandbys[:i], r.sharedStandbys[i+1:]...)
			return st
		}
	}
	return nil
}

func (r *SlotRouter) popSharedStandby(preferredCountry string, strictCountry bool) *liveTunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sharedStandbys) == 0 {
		return nil
	}
	pickIdx := -1
	if preferredCountry != "" {
		for i, st := range r.sharedStandbys {
			if strings.EqualFold(st.node.Country, preferredCountry) {
				pickIdx = i
				break
			}
		}
		if pickIdx < 0 && strictCountry {
			return nil
		}
	}
	if pickIdx < 0 {
		pickIdx = 0
	}
	picked := r.sharedStandbys[pickIdx]
	r.sharedStandbys = append(r.sharedStandbys[:pickIdx], r.sharedStandbys[pickIdx+1:]...)
	return picked
}

// promoteStrictCountryStandby promotes a ready standby ONLY if it matches the slot's locked desired_country
// (or any standby when desired_country is empty), preventing failover from overwriting a JP-locked slot with KR.
func (r *SlotRouter) promoteStrictCountryStandby(slotID, desiredCountry string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	mode := r.standbyMode
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}

	slot.mu.Lock()
	defer slot.mu.Unlock()

	if st := slot.standby.Load(); st != nil {
		if desiredCountry == "" || strings.EqualFold(st.node.Country, desiredCountry) {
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
	}

	promoted := r.popSharedStandby(desiredCountry, desiredCountry != "")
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

// DesiredCountries returns all unique non-empty preferred country codes across active slots.
func (r *SlotRouter) DesiredCountries() []string {
	r.mu.RLock()
	order := append([]string(nil), r.slotOrder...)
	slots := make([]*exitSlot, 0, len(order))
	for _, id := range order {
		if sl, ok := r.slots[id]; ok {
			slots = append(slots, sl)
		}
	}
	r.mu.RUnlock()

	seen := make(map[string]bool)
	var out []string
	for _, sl := range slots {
		sl.mu.Lock()
		cc := sl.desiredCountry
		sl.mu.Unlock()
		if cc != "" && !seen[cc] {
			seen[cc] = true
			out = append(out, cc)
		}
	}
	return out
}

// DialThroughAnyActive dials a TCP/UDP connection through the first healthy active exit tunnel.
// Used as an automatic residential fallback path if upstream catalog servers block datacenter IPs.
func (r *SlotRouter) DialThroughAnyActive(ctx context.Context, network, address string) (net.Conn, error) {
	r.mu.RLock()
	order := append([]string(nil), r.slotOrder...)
	r.mu.RUnlock()

	var lastErr error
	for _, id := range order {
		conn, err := r.RouteDialContext(ctx, id, network, address)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrSlotUnavailable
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
		slot.mu.Lock()
		desired := slot.desiredCountry
		slot.mu.Unlock()
		// Try instant matching-country standby promotion first, then supplier dial.
		if _, err := r.promoteStrictCountryStandby(slotID, desired); err == nil {
			return
		}
		if r.opts.Supplier != nil {
			if cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs()); err == nil {
				_, _ = r.ReplaceSlot(ctx, slotID, cand)
				return
			}
		}
		// Final fallback if desired country has zero candidates anywhere.
		_, _ = r.SwapWithStandby(slotID)
		return
	}

	// Check proactive anti-aging refresh (45m default) before hitting 60m/120m server stall windows.
	r.mu.RLock()
	maxAge := r.opts.MaxSessionAge
	healthyInt := r.opts.HealthyInterval
	degradedInt := r.opts.DegradedInterval
	failThresh := r.opts.FailThreshold
	r.mu.RUnlock()

	if now.Sub(active.establishedAt) >= maxAge {
		// Prefer seamless same-node session refresh to preserve exit IP & country unless desired country changed.
		slot.mu.Lock()
		desired := slot.desiredCountry
		slot.mu.Unlock()
		if desired == "" || strings.EqualFold(active.node.Country, desired) {
			if _, err := r.ReplaceSlot(ctx, slotID, active.node); err == nil {
				return
			}
		}
		// Fallback to matching candidate or hot standby if same-node re-dial failed.
		if r.opts.Supplier != nil && desired != "" {
			if cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs()); err == nil {
				if _, err := r.ReplaceSlot(ctx, slotID, cand); err == nil {
					return
				}
			}
		}
		if _, err := r.SwapWithStandby(slotID); err == nil {
			return
		}
	}

	// Adaptive health check cadence.
	slot.mu.Lock()
	interval := healthyInt
	if slot.health != HealthHealthy {
		interval = degradedInt
	}
	due := slot.lastCheckAt.IsZero() || now.Sub(slot.lastCheckAt) >= interval
	slot.mu.Unlock()
	if !due {
		return
	}

	probe, err := r.provider.VerifyExit(ctx, active.session)
	if err == nil {
		curTraffic := slot.txBytes.Load() + slot.rxBytes.Load()
		slot.mu.Lock()
		active.exitIP = probe.ExitIP
		active.ttfb = probe.TTFB
		active.lastCheckedAt = probe.CheckedAt
		slot.health = HealthHealthy
		slot.consecFailures = 0
		slot.lastError = ""
		slot.lastCheckAt = now
		slot.lastTrafficBytes = curTraffic
		slot.mu.Unlock()
		if r.opts.OnNodeSucceeded != nil && active.node.ID != "" {
			r.opts.OnNodeSucceeded(active.node.ID, probe.ExitIP, probe.TTFB)
		}
		return
	}

	// Probe failed: check whether real user traffic is still actively flowing through this tunnel
	// (preventing false-positive failover while a heavy download/stream temporarily saturates the link).
	isHardDead := strings.Contains(strings.ToLower(err.Error()), "no route to host")
	curTraffic := slot.txBytes.Load() + slot.rxBytes.Load()
	slot.mu.Lock()
	trafficDelta := curTraffic - slot.lastTrafficBytes
	slot.lastTrafficBytes = curTraffic
	if !isHardDead && active.activeConns.Load() > 0 && trafficDelta >= 16*1024 {
		// Real user payload is moving smoothly; do not tear down a live residential exit.
		slot.lastCheckAt = now
		slot.mu.Unlock()
		return
	}
	slot.consecFailures++
	slot.lastError = err.Error()
	slot.lastCheckAt = now
	slot.health = HealthDegraded
	needFailover := isHardDead || slot.consecFailures >= failThresh
	desired := slot.desiredCountry
	failedNode := active.node
	slot.mu.Unlock()

	if !needFailover {
		return
	}

	// 1) Same-node Make-Before-Break self-heal FIRST when not hard-dead and country still matches:
	// residential home routers often reset idle/long TCP sessions even though the node itself is healthy.
	if !isHardDead && (desired == "" || strings.EqualFold(failedNode.Country, desired)) {
		healCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		_, healErr := r.ReplaceSlot(healCtx, slotID, failedNode)
		cancel()
		if healErr == nil {
			return
		}
	}

	if r.opts.OnNodeFailed != nil && failedNode.ID != "" {
		r.opts.OnNodeFailed(failedNode.ID, "healthcheck: "+err.Error())
	}

	// 2) Try instant standby promotion strictly respecting desiredCountry.
	if _, serr := r.promoteStrictCountryStandby(slotID, desired); serr == nil {
		return
	}
	// 3) Try fresh candidate from supplier matching desiredCountry.
	if r.opts.Supplier != nil {
		if cand, perr := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs()); perr == nil {
			if _, rerr := r.ReplaceSlot(ctx, slotID, cand); rerr == nil {
				return
			}
		}
	}
	// 4) Last resort: any ready standby if no country-matched candidate succeeded.
	if _, serr := r.SwapWithStandby(slotID); serr == nil {
		return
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
	// Evict aged OR dead zombie standbys first, and send lightweight L3 keepalive probes
	// on healthyInterval cadence so idle standbys never silently rot before promotion!
	r.mu.Lock()
	current := append([]*liveTunnel(nil), r.sharedStandbys...)
	healthyInt := r.opts.HealthyInterval
	maxAge := r.opts.MaxSessionAge
	r.mu.Unlock()

	var kept []*liveTunnel
	var expired []*liveTunnel
	for _, st := range current {
		if now.Sub(st.establishedAt) >= maxAge {
			expired = append(expired, st)
			continue
		}
		if r.provider != nil && (st.lastCheckedAt.IsZero() || now.Sub(st.lastCheckedAt) >= healthyInt) {
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			probe, perr := r.provider.VerifyExit(probeCtx, st.session)
			cancel()
			if perr != nil {
				expired = append(expired, st)
				if r.opts.OnNodeFailed != nil && st.node.ID != "" {
					r.opts.OnNodeFailed(st.node.ID, "standby_healthcheck: "+perr.Error())
				}
				continue
			}
			st.exitIP = probe.ExitIP
			st.ttfb = probe.TTFB
			st.lastCheckedAt = now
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
	desiredList := r.DesiredCountries()
	for {
		if ctx.Err() != nil {
			return
		}
		r.mu.RLock()
		curLen := len(r.sharedStandbys)
		hasCountry := make(map[string]bool, curLen)
		for _, st := range r.sharedStandbys {
			hasCountry[strings.ToUpper(st.node.Country)] = true
		}
		r.mu.RUnlock()
		if curLen >= target {
			return
		}
		// Prefer pre-warming a country that at least one active slot is locked to (e.g. JP).
		wantCountry := ""
		for _, cc := range desiredList {
			if !hasCountry[cc] {
				wantCountry = cc
				break
			}
		}
		cand, err := r.opts.Supplier.PickCandidate(ctx, wantCountry, r.UsedNodeIDs())
		if err != nil {
			return
		}
		if _, err := r.AddSharedStandby(ctx, cand); err != nil {
			return
		}
	}
}

func (r *SlotRouter) refillDedicatedStandbys(ctx context.Context, order []string, now time.Time) {
	r.mu.RLock()
	healthyInt := r.opts.HealthyInterval
	maxAge := r.opts.MaxSessionAge
	r.mu.RUnlock()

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
		if st != nil && now.Sub(st.establishedAt) >= maxAge {
			// Refresh aged standby Make-Before-Break.
			if _, err := r.SetDedicatedStandby(ctx, id, st.node); err == nil {
				continue
			}
		}
		if st != nil && r.provider != nil && (st.lastCheckedAt.IsZero() || now.Sub(st.lastCheckedAt) >= healthyInt) {
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			probe, perr := r.provider.VerifyExit(probeCtx, st.session)
			cancel()
			if perr == nil {
				st.exitIP = probe.ExitIP
				st.ttfb = probe.TTFB
				st.lastCheckedAt = now
				continue
			}
			// Retire dead dedicated standby and refill cleanly below.
			deadID := st.node.ID
			if slot.standby.CompareAndSwap(st, nil) {
				r.retireTunnel(st)
				st = nil
			}
			if r.opts.OnNodeFailed != nil && deadID != "" {
				r.opts.OnNodeFailed(deadID, "standby_healthcheck: "+perr.Error())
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
		MaxSessionAgeMin:  int(r.opts.MaxSessionAge.Minutes()),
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
			TxBytes:        slot.txBytes.Load(),
			RxBytes:        slot.rxBytes.Load(),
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

// ReplaceSharedStandby performs a Make-Before-Break replacement of a specific tunnel inside the shared standby pool.
func (r *SlotRouter) ReplaceSharedStandby(ctx context.Context, targetNodeID string, candidate tunnel.CandidateNode) (TunnelSnapshot, error) {
	newLT, err := r.dialAndVerify(ctx, candidate)
	if err != nil {
		return TunnelSnapshot{}, err
	}

	var oldLT *liveTunnel
	r.mu.Lock()
	replaced := false
	for i, st := range r.sharedStandbys {
		if st != nil && st.node.ID == targetNodeID {
			oldLT = st
			r.sharedStandbys[i] = newLT
			replaced = true
			break
		}
	}
	if !replaced {
		r.sharedStandbys = append(r.sharedStandbys, newLT)
		for len(r.sharedStandbys) > r.sharedStandbySize && len(r.sharedStandbys) > 1 {
			oldLT = r.sharedStandbys[0]
			r.sharedStandbys = r.sharedStandbys[1:]
		}
	}
	r.mu.Unlock()

	r.retireTunnel(oldLT)
	return newLT.snapshot(r.now()), nil
}

// SpeedtestSlot runs a live download+upload speedtest directly over the slot's active tunnel
// (no extra re-dialing, reflecting the real throughput of the running tunnel).
func (r *SlotRouter) SpeedtestSlot(ctx context.Context, slotID string) (tunnel.SpeedtestResult, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return tunnel.SpeedtestResult{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	active := slot.active.Load()
	if active == nil {
		return tunnel.SpeedtestResult{}, fmt.Errorf("%w: %s", ErrSlotUnavailable, slotID)
	}
	res, err := r.provider.Speedtest(ctx, active.session, 2500000)
	if err != nil {
		return tunnel.SpeedtestResult{}, err
	}
	slot.mu.Lock()
	active.exitIP = res.ExitIP
	active.ttfb = res.TTFB
	active.lastCheckedAt = res.CheckedAt
	slot.health = HealthHealthy
	slot.consecFailures = 0
	slot.lastError = ""
	slot.lastCheckAt = r.now()
	slot.mu.Unlock()
	return res, nil
}

// SpeedtestSharedStandby runs a live download+upload speedtest over a specific shared standby tunnel.
func (r *SlotRouter) SpeedtestSharedStandby(ctx context.Context, nodeID string) (tunnel.SpeedtestResult, error) {
	r.mu.RLock()
	var target *liveTunnel
	for _, st := range r.sharedStandbys {
		if st != nil && st.node.ID == nodeID {
			target = st
			break
		}
	}
	r.mu.RUnlock()
	if target == nil {
		return tunnel.SpeedtestResult{}, ErrNoStandbyAvailable
	}
	res, err := r.provider.Speedtest(ctx, target.session, 1500000)
	if err != nil {
		return tunnel.SpeedtestResult{}, err
	}
	target.ttfb = res.TTFB
	target.lastCheckedAt = res.CheckedAt
	return res, nil
}

// CheckSlot runs an on-demand lightweight connectivity verification without replacing the tunnel.
func (r *SlotRouter) CheckSlot(ctx context.Context, slotID string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	active := slot.active.Load()
	if active == nil {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotUnavailable, slotID)
	}
	probe, err := r.provider.VerifyExit(ctx, active.session)
	now := r.now()
	if err != nil {
		slot.mu.Lock()
		slot.consecFailures++
		slot.lastError = err.Error()
		slot.lastCheckAt = now
		slot.health = HealthDegraded
		slot.mu.Unlock()
		return TunnelSnapshot{}, err
	}
	slot.mu.Lock()
	active.exitIP = probe.ExitIP
	active.ttfb = probe.TTFB
	active.lastCheckedAt = probe.CheckedAt
	slot.health = HealthHealthy
	slot.consecFailures = 0
	slot.lastError = ""
	slot.lastCheckAt = now
	slot.mu.Unlock()
	return active.snapshot(now), nil
}

// ForceRefreshSlot proactively executes a Make-Before-Break session refresh on the slot.
func (r *SlotRouter) ForceRefreshSlot(ctx context.Context, slotID string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	active := slot.active.Load()
	if active != nil {
		if snap, err := r.ReplaceSlot(ctx, slotID, active.node); err == nil {
			return snap, nil
		}
	}
	if r.opts.Supplier != nil {
		slot.mu.Lock()
		desired := slot.desiredCountry
		slot.mu.Unlock()
		cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs())
		if err == nil {
			return r.ReplaceSlot(ctx, slotID, cand)
		}
	}
	return r.SwapWithStandby(slotID)
}

// SpeedtestDedicatedStandby runs a speedtest directly over a slot's 1:1 dedicated standby tunnel.
func (r *SlotRouter) SpeedtestDedicatedStandby(ctx context.Context, slotID string) (tunnel.SpeedtestResult, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return tunnel.SpeedtestResult{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	st := slot.standby.Load()
	if st == nil {
		return tunnel.SpeedtestResult{}, ErrNoStandbyAvailable
	}
	res, err := r.provider.Speedtest(ctx, st.session, 1500000)
	if err != nil {
		return tunnel.SpeedtestResult{}, err
	}
	st.ttfb = res.TTFB
	st.lastCheckedAt = res.CheckedAt
	return res, nil
}

// RetryDedicatedStandby refills or replaces a slot's 1:1 dedicated standby tunnel immediately.
func (r *SlotRouter) RetryDedicatedStandby(ctx context.Context, slotID string) (TunnelSnapshot, error) {
	r.mu.RLock()
	slot, ok := r.slots[slotID]
	r.mu.RUnlock()
	if !ok {
		return TunnelSnapshot{}, fmt.Errorf("%w: %s", ErrSlotNotFound, slotID)
	}
	if r.opts.Supplier == nil {
		return TunnelSnapshot{}, errors.New("candidate supplier is unavailable")
	}
	slot.mu.Lock()
	desired := slot.desiredCountry
	slot.mu.Unlock()
	cand, err := r.opts.Supplier.PickCandidate(ctx, desired, r.UsedNodeIDs())
	if err != nil {
		return TunnelSnapshot{}, err
	}
	return r.SetDedicatedStandby(ctx, slotID, cand)
}

// UpdateRecoveryPolicy updates anti-aging & health check thresholds at runtime.
func (r *SlotRouter) UpdateRecoveryPolicy(p RecoveryPolicy) {
	r.mu.Lock()
	if p.MaxSessionAgeMin >= 15 && p.MaxSessionAgeMin <= 120 {
		r.opts.MaxSessionAge = time.Duration(p.MaxSessionAgeMin) * time.Minute
	}
	if p.HealthyIntervalSec >= 30 && p.HealthyIntervalSec <= 600 {
		r.opts.HealthyInterval = time.Duration(p.HealthyIntervalSec) * time.Second
	}
	if p.DegradedIntervalSec >= 10 && p.DegradedIntervalSec <= 180 {
		r.opts.DegradedInterval = time.Duration(p.DegradedIntervalSec) * time.Second
	}
	if p.FailThreshold >= 1 && p.FailThreshold <= 10 {
		r.opts.FailThreshold = p.FailThreshold
	}
	r.mu.Unlock()
}

// RecoveryPolicy returns the active recovery/anti-aging policy.
func (r *SlotRouter) RecoveryPolicy() RecoveryPolicy {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return RecoveryPolicy{
		MaxSessionAgeMin:    int(r.opts.MaxSessionAge.Minutes()),
		HealthyIntervalSec:  int(r.opts.HealthyInterval.Seconds()),
		DegradedIntervalSec: int(r.opts.DegradedInterval.Seconds()),
		FailThreshold:       r.opts.FailThreshold,
	}
}
