package inbound

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	boxService "github.com/sagernet/sing-box/adapter/service"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/dns"
	"github.com/sagernet/sing-box/dns/transport/local"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/block"
	"github.com/sagernet/sing-box/protocol/hysteria2"
	"github.com/sagernet/sing-box/protocol/mixed"
	"github.com/sagernet/sing-box/protocol/socks"
	"github.com/sagernet/sing-box/protocol/vless"
	"github.com/sagernet/sing/common/auth"
	"github.com/sagernet/sing/common/json/badoption"

	"github.com/thzyh/aimili-gateway/internal/store"
	v2router "github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
)

// EngineOptions configures the thin embedded sing-box inbound manager.
type EngineOptions struct {
	ListenAddr         string // Defaults to "0.0.0.0" (override to "127.0.0.1" in local tests).
	SocksUser          string
	SocksPass          string
	SocksPublicEnabled bool
	SocksAllowlist     string
	Hy2UpMbps          int
	Hy2DownMbps        int
	CertMgr            *tlsutil.CertManager
}

// Engine manages one ultra-thin sing-box instance per active exit slot so that:
// 1) Exit node swaps happen inside SlotRouter (<1us) with zero listener restarts;
// 2) Per-slot protocol switches (VLESS+REALITY <-> Hysteria2) only reload that single slot,
//    leaving all other active exit slots completely untouched;
// 3) Dedicated SOCKS5H ports run behind SocksGateManager for zero-downtime credential & IP allowlist updates;
// 4) Loopback VLESS+WS ports (26001..2600N) accept reverse-proxied Cloudflare CDN WebSocket traffic from :443.
type Engine struct {
	slotRouter *v2router.SlotRouter
	opts       EngineOptions
	socksGate  *SocksGateManager

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu      sync.Mutex
	boxes   map[string]*box.Box
	cancels map[string]context.CancelFunc
	specs   map[string]store.V2InboundSlot
	wsPorts map[string]int
}

// NewEngine creates an isolated thin sing-box inbound engine backed by SlotRouter.
func NewEngine(sr *v2router.SlotRouter, opts EngineOptions) *Engine {
	if strings.TrimSpace(opts.ListenAddr) == "" {
		opts.ListenAddr = "0.0.0.0"
	}
	if opts.Hy2UpMbps <= 0 {
		opts.Hy2UpMbps = 100
	}
	if opts.Hy2DownMbps <= 0 {
		opts.Hy2DownMbps = 100
	}
	gate := NewSocksGateManager(sr, opts.ListenAddr, SocksPolicy{
		Username:      opts.SocksUser,
		Password:      opts.SocksPass,
		PublicEnabled: opts.SocksPublicEnabled,
		AllowlistRaw:  opts.SocksAllowlist,
	})
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Engine{
		slotRouter: sr,
		opts:       opts,
		socksGate:  gate,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		boxes:      make(map[string]*box.Box),
		cancels:    make(map[string]context.CancelFunc),
		specs:      make(map[string]store.V2InboundSlot),
		wsPorts:    make(map[string]int),
	}
}

// ReloadHysteria2Slots hot-reloads active Hysteria2 listeners so newly issued/renewed ACME certs take effect.
func (e *Engine) ReloadHysteria2Slots() {
	e.mu.Lock()
	var hy2Specs []store.V2InboundSlot
	for _, sp := range e.specs {
		if strings.EqualFold(sp.Protocol, "hysteria2") && sp.Enabled {
			hy2Specs = append(hy2Specs, sp)
		}
	}
	e.mu.Unlock()
	for _, sp := range hy2Specs {
		_ = e.ReloadSlot(e.baseCtx, sp)
	}
}

// UpdateHy2Bandwidth updates Hysteria2 Brutal/BBR bandwidth targets and reloads active Hysteria2 slots.
func (e *Engine) UpdateHy2Bandwidth(ctx context.Context, upMbps, downMbps int) {
	if upMbps <= 0 {
		upMbps = 100
	}
	if downMbps <= 0 {
		downMbps = 100
	}
	e.mu.Lock()
	e.opts.Hy2UpMbps = upMbps
	e.opts.Hy2DownMbps = downMbps
	var hy2Specs []store.V2InboundSlot
	for _, sp := range e.specs {
		if strings.EqualFold(sp.Protocol, "hysteria2") && sp.Enabled {
			hy2Specs = append(hy2Specs, sp)
		}
	}
	e.mu.Unlock()
	for _, sp := range hy2Specs {
		_ = e.ReloadSlot(ctx, sp)
	}
}

// WSPortForSlot returns the loopback VLESS+WebSocket port serving Cloudflare CDN traffic for slotID.
func (e *Engine) WSPortForSlot(slotID string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.wsPorts[slotID]
	return p, ok && p > 0
}

// UpdateSocksPolicy hot-updates SOCKS5H credentials, public exposure, and source IP allowlist.
func (e *Engine) UpdateSocksPolicy(policy SocksPolicy) error {
	if err := e.socksGate.UpdatePolicy(policy); err != nil {
		return err
	}
	e.mu.Lock()
	e.opts.SocksUser = policy.Username
	e.opts.SocksPass = policy.Password
	e.opts.SocksPublicEnabled = policy.PublicEnabled
	e.opts.SocksAllowlist = policy.AllowlistRaw
	e.mu.Unlock()
	return nil
}

// SocksPolicy returns the live SOCKS5H access policy.
func (e *Engine) SocksPolicy() SocksPolicy {
	return e.socksGate.Policy()
}

// SocksBlockedCount returns the count of connections rejected by the SOCKS5H source IP allowlist.
func (e *Engine) SocksBlockedCount() int64 {
	return e.socksGate.BlockedCount()
}

func inboundSpecUnchanged(cur, next store.V2InboundSlot) bool {
	return cur.SlotID == next.SlotID &&
		cur.Protocol == next.Protocol &&
		cur.PublicPort == next.PublicPort &&
		cur.SocksPort == next.SocksPort &&
		cur.UUID == next.UUID &&
		cur.Hy2Password == next.Hy2Password &&
		cur.RealityPrivateKey == next.RealityPrivateKey &&
		cur.RealityPublicKey == next.RealityPublicKey &&
		cur.RealityShortID == next.RealityShortID &&
		cur.RealitySNI == next.RealitySNI &&
		cur.Enabled == next.Enabled
}

// ApplySlots synchronizes all active slot inbounds differentially:
// unchanged live slots are preserved untouched without dropping active connections,
// new or modified slots are reloaded, and disabled/removed slots are cleanly stopped.
func (e *Engine) ApplySlots(ctx context.Context, slots []store.V2InboundSlot) error {
	wanted := make(map[string]store.V2InboundSlot, len(slots))
	for _, s := range slots {
		if s.Enabled {
			wanted[s.SlotID] = s
		}
	}

	e.mu.Lock()
	var toRemove []string
	for id := range e.boxes {
		if _, ok := wanted[id]; !ok {
			toRemove = append(toRemove, id)
		}
	}
	var toReload []store.V2InboundSlot
	for _, s := range slots {
		if !s.Enabled {
			continue
		}
		if cur, running := e.specs[s.SlotID]; running {
			if _, hasBox := e.boxes[s.SlotID]; hasBox && inboundSpecUnchanged(cur, s) {
				continue
			}
		}
		toReload = append(toReload, s)
	}
	e.mu.Unlock()

	for _, id := range toRemove {
		e.StopSlot(id)
	}

	var firstErr error
	for _, s := range toReload {
		if err := e.ReloadSlot(ctx, s); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ReloadSlot starts or cleanly replaces the thin sing-box listener for a single slot
// without affecting any other slot's live connections.
func (e *Engine) ReloadSlot(ctx context.Context, spec store.V2InboundSlot) error {
	if strings.TrimSpace(spec.SlotID) == "" {
		return errors.New("slot_id is required")
	}
	if spec.PublicPort <= 0 || spec.PublicPort > 65535 {
		return fmt.Errorf("invalid public_port %d for %s", spec.PublicPort, spec.SlotID)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if prevCancel, ok := e.cancels[spec.SlotID]; ok {
		prevCancel()
		delete(e.cancels, spec.SlotID)
	}
	if prev, ok := e.boxes[spec.SlotID]; ok {
		_ = prev.Close()
		delete(e.boxes, spec.SlotID)
		delete(e.specs, spec.SlotID)
		delete(e.wsPorts, spec.SlotID)
	}

	if !spec.Enabled {
		e.socksGate.StopSlot(spec.SlotID)
		return nil
	}

	// IMPORTANT: Always bind the long-lived sing-box listener lifecycle to e.baseCtx,
	// NEVER to a transient caller HTTP request context (r.Context()), otherwise QUIC/Hysteria2
	// listener.Accept(s.ctx) exits the millisecond the HTTP API call returns!
	slotCtx, slotCancel := context.WithCancel(e.baseCtx)
	inst, wsPort, err := e.buildAndStartSlotBox(slotCtx, spec)
	if err != nil {
		slotCancel()
		return err
	}
	if spec.SocksPort > 0 && spec.SocksPort <= 65535 && spec.SocksPort != spec.PublicPort {
		if serr := e.socksGate.EnsureSlot(spec.SlotID, spec.SocksPort); serr != nil {
			slotCancel()
			_ = inst.Close()
			return serr
		}
	}
	e.boxes[spec.SlotID] = inst
	e.cancels[spec.SlotID] = slotCancel
	e.specs[spec.SlotID] = spec
	if wsPort > 0 {
		e.wsPorts[spec.SlotID] = wsPort
	}
	return nil
}

// StopSlot closes a single slot's inbound listener.
func (e *Engine) StopSlot(slotID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.socksGate.StopSlot(slotID)
	if cancel, ok := e.cancels[slotID]; ok {
		cancel()
		delete(e.cancels, slotID)
	}
	if b, ok := e.boxes[slotID]; ok {
		_ = b.Close()
		delete(e.boxes, slotID)
		delete(e.specs, slotID)
		delete(e.wsPorts, slotID)
	}
}

// ActiveSlotIDs returns the list of currently running inbound slot IDs.
func (e *Engine) ActiveSlotIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.boxes))
	for id := range e.boxes {
		out = append(out, id)
	}
	return out
}

// Close shuts down all embedded sing-box slot listeners cleanly.
func (e *Engine) Close() error {
	e.baseCancel()
	e.socksGate.Close()
	e.mu.Lock()
	defer e.mu.Unlock()
	var firstErr error
	for id, cancel := range e.cancels {
		cancel()
		delete(e.cancels, id)
	}
	for id, b := range e.boxes {
		if err := b.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		delete(e.boxes, id)
		delete(e.specs, id)
		delete(e.wsPorts, id)
	}
	return firstErr
}

func (e *Engine) newThinBoxContext(ctx context.Context) context.Context {
	inReg := inbound.NewRegistry()
	vless.RegisterInbound(inReg)
	hysteria2.RegisterInbound(inReg)
	socks.RegisterInbound(inReg)
	mixed.RegisterInbound(inReg)

	outReg := outbound.NewRegistry()
	block.RegisterOutbound(outReg)
	registerSlotOutbound(outReg, e.slotRouter)

	epReg := endpoint.NewRegistry()
	dnsReg := dns.NewTransportRegistry()
	local.RegisterTransport(dnsReg)
	svcReg := boxService.NewRegistry()
	certReg := certificate.NewRegistry()

	return box.Context(ctx, inReg, outReg, epReg, dnsReg, svcReg, certReg)
}

func (e *Engine) buildAndStartSlotBox(ctx context.Context, spec store.V2InboundSlot) (*box.Box, int, error) {
	parsedAddr, err := netip.ParseAddr(e.opts.ListenAddr)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid listen addr %q: %w", e.opts.ListenAddr, err)
	}
	listenAddr := badoption.Addr(parsedAddr)
	outboundTag := "agw-out-" + spec.SlotID

	inbounds := make([]option.Inbound, 0, 2)
	pubInbound, err := e.buildPublicInbound(spec, &listenAddr)
	if err != nil {
		return nil, 0, err
	}
	inbounds = append(inbounds, pubInbound)

	// Add loopback VLESS+WS inbound for Cloudflare CDN reverse-proxy via :443 (/ws/slot-N).
	wsPort := 0
	var slotNum int
	if _, serr := fmt.Sscanf(spec.SlotID, "slot-%d", &slotNum); serr == nil && slotNum >= 1 && slotNum <= 64 && spec.UUID != "" {
		wsPort = 26000 + slotNum
		if wsPort == spec.PublicPort || wsPort == spec.SocksPort {
			wsPort = 0
		}
	}
	if wsPort > 0 {
		loAddr := badoption.Addr(netip.MustParseAddr("127.0.0.1"))
		inbounds = append(inbounds, option.Inbound{
			Type: C.TypeVLESS,
			Tag:  "agw-ws-" + spec.SlotID,
			Options: &option.VLESSInboundOptions{
				ListenOptions: option.ListenOptions{
					Listen:     &loAddr,
					ListenPort: uint16(wsPort),
					ReuseAddr:  true,
				},
				Users: []option.VLESSUser{
					{Name: spec.SlotID, UUID: spec.UUID},
				},
				Transport: &option.V2RayTransportOptions{
					Type: C.V2RayTransportTypeWebsocket,
					WebsocketOptions: option.V2RayWebsocketOptions{
						Path:                "/ws/" + spec.SlotID,
						MaxEarlyData:        2048,
						EarlyDataHeaderName: "Sec-WebSocket-Protocol",
					},
				},
			},
		})
	}

	opts := option.Options{
		Log: &option.LogOptions{
			Disabled: true,
		},
		Inbounds: inbounds,
		Outbounds: []option.Outbound{
			{
				Type:    outboundTypeSlot,
				Tag:     outboundTag,
				Options: &slotOutboundOptions{SlotID: spec.SlotID},
			},
		},
		Route: &option.RouteOptions{
			Final: outboundTag,
		},
	}

	boxCtx := e.newThinBoxContext(ctx)
	instance, err := box.New(box.Options{
		Context: boxCtx,
		Options: opts,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("create sing-box for %s: %w", spec.SlotID, err)
	}
	if err := instance.Start(); err != nil {
		_ = instance.Close()
		return nil, 0, fmt.Errorf("start sing-box for %s (port %d): %w", spec.SlotID, spec.PublicPort, err)
	}
	return instance, wsPort, nil
}

func (e *Engine) buildPublicInbound(spec store.V2InboundSlot, listenAddr *badoption.Addr) (option.Inbound, error) {
	tag := "agw-in-" + spec.SlotID
	switch strings.ToLower(strings.TrimSpace(spec.Protocol)) {
	case "hysteria2":
		if e.opts.CertMgr == nil {
			return option.Inbound{}, errors.New("hysteria2 requires CertManager")
		}
		certPath, keyPath := e.opts.CertMgr.CertFiles()
		upMbps := e.opts.Hy2UpMbps
		downMbps := e.opts.Hy2DownMbps
		if upMbps <= 0 {
			upMbps = 100
		}
		if downMbps <= 0 {
			downMbps = 100
		}
		return option.Inbound{
			Type: C.TypeHysteria2,
			Tag:  tag,
			Options: &option.Hysteria2InboundOptions{
				ListenOptions: option.ListenOptions{
					Listen:     listenAddr,
					ListenPort: uint16(spec.PublicPort),
					ReuseAddr:  true,
				},
				UpMbps:                upMbps,
				DownMbps:              downMbps,
				BBRProfile:            "aggressive",
				IgnoreClientBandwidth: false,
				Users: []option.Hysteria2User{
					{Name: spec.SlotID, Password: spec.Hy2Password},
				},
				InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
					TLS: &option.InboundTLSOptions{
						Enabled:         true,
						CertificatePath: certPath,
						KeyPath:         keyPath,
					},
				},
			},
		}, nil

	case "socks5":
		return e.buildSocksInbound(tag, listenAddr, uint16(spec.PublicPort)), nil

	default: // vless_reality
		sni := strings.TrimSpace(spec.RealitySNI)
		if sni == "" {
			sni = "www.microsoft.com"
		}
		return option.Inbound{
			Type: C.TypeVLESS,
			Tag:  tag,
			Options: &option.VLESSInboundOptions{
				ListenOptions: option.ListenOptions{
					Listen:     listenAddr,
					ListenPort: uint16(spec.PublicPort),
					ReuseAddr:  true,
				},
				Users: []option.VLESSUser{
					{Name: spec.SlotID, UUID: spec.UUID, Flow: "xtls-rprx-vision"},
				},
				InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
					TLS: &option.InboundTLSOptions{
						Enabled:    true,
						ServerName: sni,
						Reality: &option.InboundRealityOptions{
							Enabled: true,
							Handshake: option.InboundRealityHandshakeOptions{
								ServerOptions: option.ServerOptions{
									Server:     sni,
									ServerPort: 443,
								},
							},
							PrivateKey: spec.RealityPrivateKey,
							ShortID:    badoption.Listable[string]{spec.RealityShortID},
						},
					},
				},
			},
		}, nil
	}
}

func (e *Engine) buildSocksInbound(tag string, listenAddr *badoption.Addr, port uint16) option.Inbound {
	var users []auth.User
	if strings.TrimSpace(e.opts.SocksUser) != "" {
		users = []auth.User{{Username: e.opts.SocksUser, Password: e.opts.SocksPass}}
	}
	return option.Inbound{
		Type: C.TypeSOCKS,
		Tag:  tag,
		Options: &option.SocksInboundOptions{
			ListenOptions: option.ListenOptions{
				Listen:     listenAddr,
				ListenPort: port,
				ReuseAddr:  true,
			},
			Users: users,
		},
	}
}
