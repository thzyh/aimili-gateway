package tunnel

import (
	"bufio"
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
)

var (
	// ErrMemoryPressure indicates host available memory is below the configured threshold.
	ErrMemoryPressure = errors.New("host available memory below safety threshold")
	// ErrHighTrafficThrottled indicates low-priority background work is deferred during heavy traffic.
	ErrHighTrafficThrottled = errors.New("background probe deferred due to active traffic load")
)

// ConcurrencyLimiter enforces 1-vCPU-friendly concurrency caps for background dialing and speedtests.
type ConcurrencyLimiter struct {
	dialSem      chan struct{}
	speedtestSem chan struct{}
	activeFlows  atomic.Int64
	busyThresh   int64
}

// NewConcurrencyLimiter creates a limiter with sensible defaults for 1 vCPU / 512 MiB VPS.
func NewConcurrencyLimiter(maxDial, maxSpeedtest int, busyFlowThreshold int64) *ConcurrencyLimiter {
	if maxDial <= 0 {
		maxDial = 2
	}
	if maxSpeedtest <= 0 {
		maxSpeedtest = 1
	}
	if busyFlowThreshold <= 0 {
		busyFlowThreshold = 32
	}
	return &ConcurrencyLimiter{
		dialSem:      make(chan struct{}, maxDial),
		speedtestSem: make(chan struct{}, maxSpeedtest),
		busyThresh:   busyFlowThreshold,
	}
}

// AcquireDial acquires a slot for dialing a tunnel. If lowPriority is true and active traffic
// exceeds busyFlowThreshold, it returns ErrHighTrafficThrottled immediately.
func (l *ConcurrencyLimiter) AcquireDial(ctx context.Context, lowPriority bool) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	if lowPriority && l.activeFlows.Load() >= l.busyThresh {
		return nil, ErrHighTrafficThrottled
	}
	select {
	case l.dialSem <- struct{}{}:
		var released atomic.Bool
		return func() {
			if released.CompareAndSwap(false, true) {
				<-l.dialSem
			}
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AcquireSpeedtest acquires the single-concurrency slot for streaming download speedtests.
func (l *ConcurrencyLimiter) AcquireSpeedtest(ctx context.Context) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	select {
	case l.speedtestSem <- struct{}{}:
		var released atomic.Bool
		return func() {
			if released.CompareAndSwap(false, true) {
				<-l.speedtestSem
			}
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TrackFlow increments active forwarding flow count and returns a release closure.
func (l *ConcurrencyLimiter) TrackFlow() func() {
	if l == nil {
		return func() {}
	}
	l.activeFlows.Add(1)
	var done atomic.Bool
	return func() {
		if done.CompareAndSwap(false, true) {
			l.activeFlows.Add(-1)
		}
	}
}

// ActiveFlows returns the current number of active forwarded connections.
func (l *ConcurrencyLimiter) ActiveFlows() int64 {
	if l == nil {
		return 0
	}
	return l.activeFlows.Load()
}

// MemoryGuard checks Linux /proc/meminfo MemAvailable against a minimum safety floor.
type MemoryGuard struct {
	MinAvailableMiB int64
	readMemInfo     func() (int64, bool)
}

// NewMemoryGuard creates a MemoryGuard; default floor is 96 MiB on 512 MiB VPS.
func NewMemoryGuard(minAvailableMiB int64) *MemoryGuard {
	if minAvailableMiB <= 0 {
		minAvailableMiB = 96
	}
	return &MemoryGuard{
		MinAvailableMiB: minAvailableMiB,
		readMemInfo:     readLinuxMemAvailableMiB,
	}
}

// AllowLowPriority returns nil when host available memory is safely above MinAvailableMiB
// (or on non-Linux hosts where /proc/meminfo does not exist).
func (g *MemoryGuard) AllowLowPriority() error {
	if g == nil || g.readMemInfo == nil {
		return nil
	}
	avail, ok := g.readMemInfo()
	if !ok {
		return nil
	}
	if avail < g.MinAvailableMiB {
		return ErrMemoryPressure
	}
	return nil
}

// AvailableMiB returns current MemAvailable in MiB and whether it was readable.
func (g *MemoryGuard) AvailableMiB() (int64, bool) {
	if g == nil || g.readMemInfo == nil {
		return 0, false
	}
	return g.readMemInfo()
}

func readLinuxMemAvailableMiB() (int64, bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb / 1024, true
				}
			}
		}
	}
	return 0, false
}
