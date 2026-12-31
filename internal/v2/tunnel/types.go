package tunnel

import (
	"context"
	"net"
	"time"
)

// ProtocolKind identifies the underlying VPN transport used for a tunnel session.
type ProtocolKind string

const (
	ProtocolSoftEther ProtocolKind = "softether"
	ProtocolOpenVPN   ProtocolKind = "openvpn"
)

// CandidateNode holds the minimal connection descriptor for dialing a VPN Gate node.
type CandidateNode struct {
	ID         string `json:"id"`
	HostName   string `json:"host_name"`
	IP         string `json:"ip"`
	Country    string `json:"country"`
	Region     string `json:"region,omitempty"`
	City       string `json:"city,omitempty"`
	OVPNConfig string `json:"ovpn_config,omitempty"`
	OVPNProto  string `json:"ovpn_proto,omitempty"`
	OVPNPort   int    `json:"ovpn_port,omitempty"`
	SEPort     int    `json:"se_port,omitempty"`
	Score      int    `json:"score,omitempty"`
	IsHome     bool   `json:"is_home,omitempty"`
	Favorite   bool   `json:"favorite,omitempty"`
}

// TunnelInfo describes an established userspace VPN tunnel.
type TunnelInfo struct {
	NodeID        string       `json:"node_id"`
	HostName      string       `json:"host_name"`
	IP            string       `json:"ip"`
	Country       string       `json:"country"`
	Protocol      ProtocolKind `json:"protocol"`
	RemotePort    int          `json:"remote_port"`
	ExitIP        string       `json:"exit_ip,omitempty"`
	EstablishedAt time.Time    `json:"established_at"`
}

// ProbeResult is the result of a fail-closed live traffic probe through a tunnel.
type ProbeResult struct {
	ExitIP    string        `json:"exit_ip"`
	TTFB      time.Duration `json:"ttfb"`
	CheckedAt time.Time     `json:"checked_at"`
}

// SpeedtestResult is the result of an on-demand streaming download & upload test through a tunnel.
type SpeedtestResult struct {
	ExitIP         string        `json:"exit_ip"`
	TTFB           time.Duration `json:"ttfb"`
	DownloadMbps   float64       `json:"download_mbps"`
	UploadMbps     float64       `json:"upload_mbps"`
	BytesRead      int64         `json:"bytes_read"`
	BytesUploaded  int64         `json:"bytes_uploaded"`
	Duration       time.Duration `json:"duration"`
	UploadDuration time.Duration `json:"upload_duration"`
	CheckedAt      time.Time     `json:"checked_at"`
}

// Session represents a live isolated userspace VPN tunnel session.
type Session interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
	ListenPacket(network, address string) (net.PacketConn, error)
	Info() TunnelInfo
	Close() error
}

// WireStatsProvider is optionally implemented by sessions that track raw upstream
// wire-level RX/TX bytes (including SoftEther L2 broadcasts and framing overhead).
type WireStatsProvider interface {
	WireStats() (rxBytes, txBytes int64)
}

// Provider dials VPN nodes and performs live verification/speedtest over established sessions.
type Provider interface {
	Dial(ctx context.Context, node CandidateNode) (Session, error)
	VerifyExit(ctx context.Context, session Session) (ProbeResult, error)
	Speedtest(ctx context.Context, session Session, bytes int) (SpeedtestResult, error)
}
