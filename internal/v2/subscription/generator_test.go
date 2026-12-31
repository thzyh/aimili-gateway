package subscription

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
)

func TestRealityKeypairAndMultiClientRender(t *testing.T) {
	priv, pub, err := GenerateRealityKeypair()
	if err != nil || priv == "" || pub == "" || priv == pub {
		t.Fatalf("invalid reality keypair: priv=%q pub=%q err=%v", priv, pub, err)
	}
	uuid, err := GenerateUUIDv4()
	if err != nil || len(uuid) != 36 {
		t.Fatalf("invalid uuid: %q err=%v", uuid, err)
	}
	shortID, err := GenerateRandomHex(4)
	if err != nil || len(shortID) != 8 {
		t.Fatalf("invalid short id: %q err=%v", shortID, err)
	}

	slots := []store.V2InboundSlot{
		{
			SlotID:           "slot-1",
			Protocol:         "vless_reality",
			PublicPort:       24001,
			UUID:             uuid,
			RealityPublicKey: pub,
			RealityShortID:   shortID,
			RealitySNI:       "www.microsoft.com",
			Enabled:          true,
		},
		{
			SlotID:      "slot-2",
			Protocol:    "hysteria2",
			PublicPort:  24002,
			Hy2Password: "hy2secret",
			Enabled:     true,
		},
	}
	subCfg := store.V2SubscriptionConfig{
		Token:      "tok123",
		Domain:     "gw.example.com",
		PublicHost: "203.0.113.5",
	}
	snap := router.RouterSnapshot{
		Slots: []router.SlotSnapshot{
			{SlotID: "slot-1", Active: &router.TunnelSnapshot{Country: "JP", Protocol: "softether"}},
			{SlotID: "slot-2", Active: &router.TunnelSnapshot{Country: "KR", Protocol: "softether"}},
		},
	}

	nodes := BuildNodeDescriptors(slots, subCfg, snap, true)
	if len(nodes) != 2 {
		t.Fatalf("expected 2 descriptors, got %d", len(nodes))
	}

	// 1) v2rayN Base64
	v2Body, ct := Render(FormatV2Ray, nodes)
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	decoded, err := base64.StdEncoding.DecodeString(v2Body)
	if err != nil {
		t.Fatalf("invalid base64: %v", err)
	}
	text := string(decoded)
	if !strings.Contains(text, "vless://"+uuid+"@gw.example.com:24001") ||
		!strings.Contains(text, "flow=xtls-rprx-vision") ||
		!strings.Contains(text, "hysteria2://hy2secret@gw.example.com:24002") ||
		!strings.Contains(text, "insecure=0") {
		t.Fatalf("unexpected v2ray output:\n%s", text)
	}

	// 2) Clash / Mihomo YAML
	clashYAML, ct := Render(FormatClash, nodes)
	if !strings.HasPrefix(ct, "text/yaml") {
		t.Fatalf("unexpected clash content-type: %s", ct)
	}
	if !strings.Contains(clashYAML, "type: vless") ||
		!strings.Contains(clashYAML, "type: hysteria2") ||
		!strings.Contains(clashYAML, "skip-cert-verify: false") ||
		!strings.Contains(clashYAML, "Aimili 自动优选") {
		t.Fatalf("unexpected clash yaml:\n%s", clashYAML)
	}

	// 3) Shadowrocket Base64
	srBody, _ := Render(FormatShadowrocket, nodes)
	srDecoded, err := base64.StdEncoding.DecodeString(srBody)
	if err != nil || !strings.Contains(string(srDecoded), "peer=www.microsoft.com") {
		t.Fatalf("unexpected shadowrocket output: %q err=%v", string(srDecoded), err)
	}
}

func TestParseFormatWithUA(t *testing.T) {
	if got := ParseFormatWithUA("v2ray", "ClashVerge/2.0"); got != FormatV2Ray {
		t.Fatalf("explicit query format must override UA, got %s", got)
	}
	if got := ParseFormatWithUA("", "clash-verge/v2.2.3"); got != FormatClash {
		t.Fatalf("expected Clash format for clash-verge UA, got %s", got)
	}
	if got := ParseFormatWithUA("", "Mihomo/1.19"); got != FormatClash {
		t.Fatalf("expected Clash format for Mihomo UA, got %s", got)
	}
	if got := ParseFormatWithUA("", "Shadowrocket/2200 CFNetwork/1490"); got != FormatShadowrocket {
		t.Fatalf("expected Shadowrocket format, got %s", got)
	}
	if got := ParseFormatWithUA("", "v2rayN/7.10"); got != FormatV2Ray {
		t.Fatalf("expected v2ray format for v2rayN UA, got %s", got)
	}
}

func TestBuildNodeDescriptorsCFPreferredAppendsWithHTTP11ALPN(t *testing.T) {
	u1, _ := GenerateUUIDv4()
	u2, _ := GenerateUUIDv4()
	slots := []store.V2InboundSlot{
		{SlotID: "slot-1", Protocol: "hysteria2", PublicPort: 24001, UUID: u1, Hy2Password: "p1", Enabled: true},
		{SlotID: "slot-2", Protocol: "vless_reality", PublicPort: 24002, UUID: u2, Enabled: true},
	}
	subCfg := store.V2SubscriptionConfig{
		Domain:    "gw.example.com",
		CFEnabled: true,
		CFDomain:  "cdn.example.com",
		CFCleanIP: "172.64.147.35",
	}
	snap := router.RouterSnapshot{
		Slots: []router.SlotSnapshot{
			{SlotID: "slot-1", Active: &router.TunnelSnapshot{Country: "JP", Protocol: "softether"}},
			{SlotID: "slot-2", Active: &router.TunnelSnapshot{Country: "VN", Protocol: "softether"}},
		},
	}

	nodes := BuildNodeDescriptors(slots, subCfg, snap, true)
	if len(nodes) != 4 {
		t.Fatalf("expected 4 nodes (2 direct + 2 CF preferred), got %d", len(nodes))
	}
	if nodes[0].Slot.Protocol != "hysteria2" || nodes[1].Slot.Protocol != "vless_ws_cf" ||
		nodes[2].Slot.Protocol != "vless_reality" || nodes[3].Slot.Protocol != "vless_ws_cf" {
		t.Fatalf("unexpected node order/protocols: %+v", nodes)
	}
	v2Body, _ := Render(FormatV2Ray, nodes)
	decoded, err := base64.StdEncoding.DecodeString(v2Body)
	if err != nil {
		t.Fatalf("decode v2ray: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(decoded)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 URI lines, got %d:\n%s", len(lines), string(decoded))
	}
	if !strings.Contains(lines[1], "@172.64.147.35:443") ||
		!strings.Contains(lines[1], "sni=cdn.example.com") ||
		!strings.Contains(lines[1], "alpn=http%2F1.1") {
		t.Fatalf("unexpected CF URI line (missing alpn=http/1.1): %s", lines[1])
	}
	clashYAML, _ := Render(FormatClash, nodes)
	if !strings.Contains(clashYAML, "alpn:\n      - http/1.1") {
		t.Fatalf("expected Clash YAML CF node to specify alpn http/1.1:\n%s", clashYAML)
	}
}
