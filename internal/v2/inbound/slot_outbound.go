package inbound

import (
	"context"
	"net"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	v2router "github.com/thzyh/aimili-gateway/internal/v2/router"
)

const outboundTypeSlot = "agw-slot"

// slotOutboundOptions holds the target slot ID for a custom SlotOutbound instance.
type slotOutboundOptions struct {
	SlotID string `json:"slot_id"`
}

// SlotOutbound bridges thin sing-box inbounds directly into Aimili's lock-free SlotRouter.
// Every connection is strictly fail-closed and routed through the slot's active govpn tunnel.
type SlotOutbound struct {
	outbound.Adapter
	slotID     string
	slotRouter *v2router.SlotRouter
}

// registerSlotOutbound registers the custom agw-slot outbound type into an isolated outbound.Registry.
func registerSlotOutbound(registry *outbound.Registry, sr *v2router.SlotRouter) {
	outbound.Register[slotOutboundOptions](registry, outboundTypeSlot, func(
		ctx context.Context,
		r adapter.Router,
		logger log.ContextLogger,
		tag string,
		options slotOutboundOptions,
	) (adapter.Outbound, error) {
		return &SlotOutbound{
			Adapter:    outbound.NewAdapter(outboundTypeSlot, tag, []string{N.NetworkTCP, N.NetworkUDP}, nil),
			slotID:     options.SlotID,
			slotRouter: sr,
		}, nil
	})
}

func (o *SlotOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return o.slotRouter.RouteDialContext(ctx, o.slotID, network, destination.String())
}

func (o *SlotOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return o.slotRouter.RouteListenPacket(ctx, o.slotID)
}
