package router

import (
	"context"
	"time"

	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

// StandbyMode controls whether hot standbys are pooled globally or bound 1:1 per active slot.
type StandbyMode string

const (
	StandbyModeShared    StandbyMode = "shared"
	StandbyModeDedicated StandbyMode = "dedicated"
)

// SlotHealthState summarizes a slot's runtime health.
type SlotHealthState string

const (
	HealthHealthy  SlotHealthState = "healthy"
	HealthDegraded SlotHealthState = "degraded"
	HealthOffline  SlotHealthState = "offline"
)

// CandidateSupplier provides prioritized candidate nodes to refill slots or standby pools.
type CandidateSupplier interface {
	PickCandidate(ctx context.Context, preferredCountry string, excludeIDs map[string]bool) (tunnel.CandidateNode, error)
}

// CandidateLookup optionally resolves a specific node by ID so slots can restore their
// exact persisted residential node across restarts without sliding across slots.
type CandidateLookup interface {
	GetCandidateByID(nodeID string) (tunnel.CandidateNode, bool)
}

// RecoveryPolicy holds dynamically tunable anti-aging, failover, and idle noise thresholds.
type RecoveryPolicy struct {
	MaxSessionAgeMin    int   `json:"max_session_age_min"`
	HealthyIntervalSec  int   `json:"healthy_interval_sec"`
	DegradedIntervalSec int   `json:"degraded_interval_sec"`
	FailThreshold       int   `json:"fail_threshold"`
	MaxIdleNoiseKBps    int   `json:"max_idle_noise_kbps"`
	PreferOpenVPN       *bool `json:"prefer_openvpn,omitempty"`
}

// Options configures SlotRouter behavior and timers.
type Options struct {
	DefaultSlotCount  int
	StandbyMode       StandbyMode
	SharedStandbySize int
	DrainTimeout      time.Duration
	MaxSessionAge           time.Duration // Proactive Make-Before-Break refresh threshold (default 45m).
	HealthyInterval         time.Duration // Adaptive check interval when healthy (default 90s).
	DegradedInterval        time.Duration // Adaptive check interval when degraded (default 20s).
	FailThreshold           int           // Consecutive failures before failover (default 3).
	IdleNoiseCheckDuration  time.Duration // Post-VerifyExit idle wire-RX sampling window for auto-dial admission (0 disables).
	MaxIdleNoiseBytesPerSec int64         // Max tolerated background broadcast RX rate in bytes/sec (default 16 KiB/s).
	Limiter                 *tunnel.ConcurrencyLimiter
	MemoryGuard       *tunnel.MemoryGuard
	Supplier          CandidateSupplier
	OnNodeFailed      func(nodeID string, reason string)
	OnNodeSucceeded   func(nodeID string, exitIP string, ttfb time.Duration)
	OnSlotNodeBound   func(slotID, nodeID, exitIP, reason string)
	OnTunnelRetired   func(nodeID string, lifeSeconds int64)
	NowFunc           func() time.Time
}

// TunnelSnapshot is a read-only JSON-serializable view of a live tunnel.
type TunnelSnapshot struct {
	Generation    uint64              `json:"generation"`
	NodeID        string              `json:"node_id"`
	HostName      string              `json:"host_name"`
	IP            string              `json:"ip"`
	Country       string              `json:"country"`
	Region        string              `json:"region,omitempty"`
	City          string              `json:"city,omitempty"`
	Protocol      tunnel.ProtocolKind `json:"protocol"`
	RemotePort    int                 `json:"remote_port"`
	ExitIP        string              `json:"exit_ip"`
	TTFBMs        int64               `json:"ttfb_ms"`
	ActiveConns      int64               `json:"active_conns"`
	OfficialSessions int                 `json:"official_sessions,omitempty"`
	WireRXBytes      int64               `json:"wire_rx_bytes,omitempty"`
	WireTXBytes   int64               `json:"wire_tx_bytes,omitempty"`
	NoiseKBps     float64             `json:"noise_kbps"`
	EstablishedAt time.Time           `json:"established_at"`
	LastCheckedAt time.Time           `json:"last_checked_at"`
	AgeSeconds    int64               `json:"age_seconds"`
}

// SlotSnapshot describes one active exit slot and its optional dedicated standby.
type SlotSnapshot struct {
	SlotID           string          `json:"slot_id"`
	DesiredCountry   string          `json:"desired_country,omitempty"`
	Health           SlotHealthState `json:"health"`
	ConsecFailures   int             `json:"consec_failures"`
	LastError        string          `json:"last_error,omitempty"`
	TxBytes          int64           `json:"tx_bytes"`
	RxBytes          int64           `json:"rx_bytes"`
	Active           *TunnelSnapshot `json:"active,omitempty"`
	DedicatedStandby *TunnelSnapshot `json:"dedicated_standby,omitempty"`
}

// RouterSnapshot describes the full runtime state of SlotRouter for telemetry/UI/SSE.
type RouterSnapshot struct {
	StandbyMode       StandbyMode      `json:"standby_mode"`
	SharedStandbySize int              `json:"shared_standby_size"`
	ActiveSlotCount   int              `json:"active_slot_count"`
	MaxSessionAgeMin  int              `json:"max_session_age_min"`
	MaxIdleNoiseKBps  int              `json:"max_idle_noise_kbps"`
	Slots             []SlotSnapshot   `json:"slots"`
	SharedStandbys    []TunnelSnapshot `json:"shared_standbys"`
	DrainingCount     int64            `json:"draining_count"`
	UpdatedAt         time.Time        `json:"updated_at"`
}
