package subscription

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
)

// ClientFormat identifies the subscription output format.
type ClientFormat string

const (
	FormatV2Ray        ClientFormat = "v2ray"
	FormatClash        ClientFormat = "clash"
	FormatShadowrocket ClientFormat = "shadowrocket"
)

// ParseFormat normalizes a query parameter into a supported ClientFormat.
func ParseFormat(raw string) ClientFormat {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "clash", "mihomo", "yaml":
		return FormatClash
	case "shadowrocket", "sr", "rocket":
		return FormatShadowrocket
	default:
		return FormatV2Ray
	}
}

// ParseFormatWithUA respects an explicit ?format= query parameter first, and when omitted
// automatically detects Clash/Mihomo/Stash or Shadowrocket from the HTTP User-Agent header.
func ParseFormatWithUA(rawQuery, userAgent string) ClientFormat {
	if strings.TrimSpace(rawQuery) != "" {
		return ParseFormat(rawQuery)
	}
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	switch {
	case strings.Contains(ua, "clash") || strings.Contains(ua, "mihomo") || strings.Contains(ua, "stash") || strings.Contains(ua, "flclash"):
		return FormatClash
	case strings.Contains(ua, "shadowrocket"):
		return FormatShadowrocket
	default:
		return FormatV2Ray
	}
}

// GenerateRealityKeypair produces a standard X25519 REALITY private/public keypair in RawURLEncoding,
// compatible with sing-box and Xray clients.
func GenerateRealityKeypair() (privateKey, publicKey string, err error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(priv.Bytes()),
		base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		nil
}

// GenerateRandomHex generates n random bytes encoded as lowercase hex (e.g., short_id / token).
func GenerateRandomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// GenerateUUIDv4 generates a standards-compliant random UUID v4 string without extra dependencies.
func GenerateUUIDv4() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// NodeDescriptor binds an inbound slot identity to its current runtime country/protocol metadata.
type NodeDescriptor struct {
	Slot        store.V2InboundSlot
	Host        string
	CFDomain    string // When non-empty and Slot.Protocol == "vless_ws_cf", sets SNI & WS Host header.
	WSPath      string
	Hy2UpMbps   int
	Hy2DownMbps int
	HasValidTLS bool // True when using ACME domain certificate (Hysteria2 skips insecure=1).
	Country     string
	EgressProto string
	SocksUser   string
	SocksPass   string
}

// BuildNodeDescriptors merges persisted inbound slot identities with live SlotRouter status.
// When Cloudflare CDN acceleration is enabled, it appends VLESS+WS+TLS preferred-IP nodes
// alongside the direct nodes (single subscription URL, 4 direct + 4 CF = 8 nodes).
func BuildNodeDescriptors(slots []store.V2InboundSlot, subCfg store.V2SubscriptionConfig, snap router.RouterSnapshot, hasACME bool) []NodeDescriptor {
	host := strings.TrimSpace(subCfg.Domain)
	if host == "" {
		host = strings.TrimSpace(subCfg.PublicHost)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	hy2Up := subCfg.Hy2UpMbps
	if hy2Up <= 0 {
		hy2Up = 100
	}
	hy2Down := subCfg.Hy2DownMbps
	if hy2Down <= 0 {
		hy2Down = 100
	}

	bySlot := make(map[string]router.SlotSnapshot, len(snap.Slots))
	for _, ss := range snap.Slots {
		bySlot[ss.SlotID] = ss
	}

	useCF := subCfg.CFEnabled && strings.TrimSpace(subCfg.CFDomain) != ""
	cfDom := strings.TrimSpace(subCfg.CFDomain)
	cfServer := strings.TrimSpace(subCfg.CFCleanIP)
	if cfServer == "" {
		cfServer = cfDom
	}

	out := make([]NodeDescriptor, 0, len(slots)*2)
	for _, sl := range slots {
		if !sl.Enabled {
			continue
		}
		var country, egressProto string
		if ss, ok := bySlot[sl.SlotID]; ok && ss.Active != nil {
			country = ss.Active.Country
			egressProto = string(ss.Active.Protocol)
		}

		out = append(out, NodeDescriptor{
			Slot:        sl,
			Host:        host,
			Hy2UpMbps:   hy2Up,
			Hy2DownMbps: hy2Down,
			HasValidTLS: hasACME && subCfg.Domain != "",
			Country:     country,
			EgressProto: egressProto,
			SocksUser:   subCfg.SocksUser,
			SocksPass:   subCfg.SocksPass,
		})

		if useCF && sl.UUID != "" {
			cfSlot := sl
			cfSlot.Protocol = "vless_ws_cf"
			cfSlot.PublicPort = 443
			out = append(out, NodeDescriptor{
				Slot:        cfSlot,
				Host:        cfServer,
				CFDomain:    cfDom,
				WSPath:      "/ws/" + sl.SlotID,
				HasValidTLS: true,
				Country:     country,
				EgressProto: egressProto,
			})
		}
	}
	return out
}

func displayName(d NodeDescriptor) string {
	slotLabel := strings.Replace(d.Slot.SlotID, "slot-", "出口 ", 1)
	prefix := countryFlagEmoji(d.Country)
	head := slotLabel
	if prefix != "" {
		head = prefix + " " + slotLabel
	}
	parts := []string{head}
	if d.Country != "" {
		parts = append(parts, countryCN(d.Country))
	}
	switch d.Slot.Protocol {
	case "hysteria2":
		parts = append(parts, "Hy2")
	case "socks5":
		parts = append(parts, "SOCKS5H")
	case "vless_ws_cf":
		parts = append(parts, "CF优选")
	default:
		parts = append(parts, "Vision")
	}
	return strings.Join(parts, " · ")
}

func countryFlagEmoji(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if len(c) != 2 || c[0] < 'A' || c[0] > 'Z' || c[1] < 'A' || c[1] > 'Z' {
		return ""
	}
	r1 := rune(0x1F1E6) + rune(c[0]-'A')
	r2 := rune(0x1F1E6) + rune(c[1]-'A')
	return string([]rune{r1, r2})
}

func countryCN(code string) string {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "JP":
		return "日本"
	case "KR":
		return "韩国"
	case "HK":
		return "香港"
	case "TW":
		return "台湾"
	case "SG":
		return "新加坡"
	case "US":
		return "美国"
	case "GB", "UK":
		return "英国"
	case "DE":
		return "德国"
	case "VN":
		return "越南"
	case "TH":
		return "泰国"
	case "FR":
		return "法国"
	case "CA":
		return "加拿大"
	case "AU":
		return "澳大利亚"
	case "NL":
		return "荷兰"
	case "ID":
		return "印度尼西亚"
	case "MY":
		return "马来西亚"
	case "PH":
		return "菲律宾"
	case "IN":
		return "印度"
	case "BR":
		return "巴西"
	case "RU":
		return "俄罗斯"
	default:
		return strings.ToUpper(strings.TrimSpace(code))
	}
}

// FormatSingleNodeURI returns the share URI for one NodeDescriptor (for single-slot copy & QR).
func FormatSingleNodeURI(n NodeDescriptor, shadowrocket bool) string {
	return formatURI(n, shadowrocket)
}

// FormatSocks5HURI builds a standard socks5h://user:pass@host:port URI for a slot.
func FormatSocks5HURI(host string, port int, user, pass string) string {
	if host == "" {
		host = "127.0.0.1"
	}
	if user != "" {
		return fmt.Sprintf("socks5h://%s:%s@%s:%d", url.QueryEscape(user), url.QueryEscape(pass), host, port)
	}
	return fmt.Sprintf("socks5h://%s:%d", host, port)
}

// Render generates the subscription payload and HTTP Content-Type for the requested client format.
func Render(format ClientFormat, nodes []NodeDescriptor) (body string, contentType string) {
	switch format {
	case FormatClash:
		return renderClashYAML(nodes), "text/yaml; charset=utf-8"
	case FormatShadowrocket:
		return renderBase64URIs(nodes, true), "text/plain; charset=utf-8"
	default:
		return renderBase64URIs(nodes, false), "text/plain; charset=utf-8"
	}
}

// RenderPlainURIs returns the unencoded URI lines (useful for single-node copy / QR codes).
func RenderPlainURIs(nodes []NodeDescriptor, shadowrocket bool) []string {
	lines := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if uri := formatURI(n, shadowrocket); uri != "" {
			lines = append(lines, uri)
		}
	}
	return lines
}

func renderBase64URIs(nodes []NodeDescriptor, shadowrocket bool) string {
	lines := RenderPlainURIs(nodes, shadowrocket)
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n")))
}

func formatURI(n NodeDescriptor, shadowrocket bool) string {
	name := url.QueryEscape(displayName(n))
	name = strings.ReplaceAll(name, "+", "%20")

	switch n.Slot.Protocol {
	case "hysteria2":
		sni := n.Slot.RealitySNI
		if n.HasValidTLS {
			sni = n.Host
		}
		if sni == "" {
			sni = "aimili-gateway.local"
		}
		insecure := "1"
		if n.HasValidTLS {
			insecure = "0"
		}
		q := url.Values{}
		q.Set("sni", sni)
		q.Set("insecure", insecure)
		if n.Hy2UpMbps > 0 {
			q.Set("upmbps", fmt.Sprintf("%d", n.Hy2UpMbps))
		}
		if n.Hy2DownMbps > 0 {
			q.Set("downmbps", fmt.Sprintf("%d", n.Hy2DownMbps))
		}
		if shadowrocket {
			q.Set("peer", sni)
		}
		return fmt.Sprintf("hysteria2://%s@%s:%d?%s#%s",
			url.User(n.Slot.Hy2Password).String(), n.Host, n.Slot.PublicPort, q.Encode(), name)

	case "vless_ws_cf":
		wsPath := n.WSPath
		if wsPath == "" {
			wsPath = "/ws/" + n.Slot.SlotID
		}
		sni := n.CFDomain
		if sni == "" {
			sni = n.Host
		}
		q := url.Values{}
		q.Set("encryption", "none")
		q.Set("security", "tls")
		q.Set("alpn", "http/1.1")
		q.Set("sni", sni)
		q.Set("fp", "chrome")
		q.Set("type", "ws")
		q.Set("host", sni)
		q.Set("path", wsPath+"?ed=2048")
		if shadowrocket {
			q.Set("peer", sni)
		}
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s",
			n.Slot.UUID, n.Host, n.Slot.PublicPort, q.Encode(), name)

	case "socks5":
		auth := ""
		if n.SocksUser != "" {
			auth = base64.StdEncoding.EncodeToString([]byte(n.SocksUser+":"+n.SocksPass)) + "@"
		}
		return fmt.Sprintf("socks://%s%s:%d#%s", auth, n.Host, n.Slot.PublicPort, name)

	default: // vless_reality
		sni := n.Slot.RealitySNI
		if sni == "" {
			sni = "www.microsoft.com"
		}
		q := url.Values{}
		q.Set("encryption", "none")
		q.Set("flow", "xtls-rprx-vision")
		q.Set("security", "reality")
		q.Set("sni", sni)
		q.Set("fp", "chrome")
		q.Set("pbk", n.Slot.RealityPublicKey)
		q.Set("sid", n.Slot.RealityShortID)
		q.Set("type", "tcp")
		if shadowrocket {
			q.Set("peer", sni)
		}
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s",
			n.Slot.UUID, n.Host, n.Slot.PublicPort, q.Encode(), name)
	}
}

func renderClashYAML(nodes []NodeDescriptor) string {
	var b strings.Builder
	b.WriteString("mixed-port: 7890\n")
	b.WriteString("allow-lan: false\n")
	b.WriteString("mode: rule\n")
	b.WriteString("log-level: info\n\n")
	b.WriteString("proxies:\n")

	var names []string
	for _, n := range nodes {
		name := displayName(n)
		names = append(names, name)
		switch n.Slot.Protocol {
		case "hysteria2":
			sni := n.Slot.RealitySNI
			if n.HasValidTLS {
				sni = n.Host
			}
			if sni == "" {
				sni = "aimili-gateway.local"
			}
			skipVerify := !n.HasValidTLS
			fmt.Fprintf(&b, "  - name: %q\n", name)
			b.WriteString("    type: hysteria2\n")
			fmt.Fprintf(&b, "    server: %q\n", n.Host)
			fmt.Fprintf(&b, "    port: %d\n", n.Slot.PublicPort)
			fmt.Fprintf(&b, "    password: %q\n", n.Slot.Hy2Password)
			fmt.Fprintf(&b, "    sni: %q\n", sni)
			fmt.Fprintf(&b, "    skip-cert-verify: %t\n", skipVerify)
			if n.Hy2UpMbps > 0 {
				fmt.Fprintf(&b, "    up: \"%d Mbps\"\n", n.Hy2UpMbps)
			}
			if n.Hy2DownMbps > 0 {
				fmt.Fprintf(&b, "    down: \"%d Mbps\"\n", n.Hy2DownMbps)
			}
			b.WriteString("    udp: true\n")

		case "vless_ws_cf":
			wsPath := n.WSPath
			if wsPath == "" {
				wsPath = "/ws/" + n.Slot.SlotID
			}
			sni := n.CFDomain
			if sni == "" {
				sni = n.Host
			}
			fmt.Fprintf(&b, "  - name: %q\n", name)
			b.WriteString("    type: vless\n")
			fmt.Fprintf(&b, "    server: %q\n", n.Host)
			fmt.Fprintf(&b, "    port: %d\n", n.Slot.PublicPort)
			fmt.Fprintf(&b, "    uuid: %q\n", n.Slot.UUID)
			b.WriteString("    network: ws\n")
			b.WriteString("    tls: true\n")
			b.WriteString("    alpn:\n")
			b.WriteString("      - http/1.1\n")
			b.WriteString("    udp: false\n")
			fmt.Fprintf(&b, "    servername: %q\n", sni)
			b.WriteString("    client-fingerprint: chrome\n")
			b.WriteString("    ws-opts:\n")
			fmt.Fprintf(&b, "      path: %q\n", wsPath)
			b.WriteString("      headers:\n")
			fmt.Fprintf(&b, "        Host: %q\n", sni)
			b.WriteString("      max-early-data: 2048\n")
			b.WriteString("      early-data-header-name: Sec-WebSocket-Protocol\n")

		case "socks5":
			fmt.Fprintf(&b, "  - name: %q\n", name)
			b.WriteString("    type: socks5\n")
			fmt.Fprintf(&b, "    server: %q\n", n.Host)
			fmt.Fprintf(&b, "    port: %d\n", n.Slot.PublicPort)
			if n.SocksUser != "" {
				fmt.Fprintf(&b, "    username: %q\n", n.SocksUser)
				fmt.Fprintf(&b, "    password: %q\n", n.SocksPass)
			}
			b.WriteString("    udp: true\n")

		default:
			sni := n.Slot.RealitySNI
			if sni == "" {
				sni = "www.microsoft.com"
			}
			fmt.Fprintf(&b, "  - name: %q\n", name)
			b.WriteString("    type: vless\n")
			fmt.Fprintf(&b, "    server: %q\n", n.Host)
			fmt.Fprintf(&b, "    port: %d\n", n.Slot.PublicPort)
			fmt.Fprintf(&b, "    uuid: %q\n", n.Slot.UUID)
			b.WriteString("    network: tcp\n")
			b.WriteString("    tls: true\n")
			b.WriteString("    udp: true\n")
			b.WriteString("    flow: xtls-rprx-vision\n")
			fmt.Fprintf(&b, "    servername: %q\n", sni)
			b.WriteString("    client-fingerprint: chrome\n")
			b.WriteString("    reality-opts:\n")
			fmt.Fprintf(&b, "      public-key: %q\n", n.Slot.RealityPublicKey)
			fmt.Fprintf(&b, "      short-id: %q\n", n.Slot.RealityShortID)
		}
	}

	b.WriteString("\nproxy-groups:\n")
	b.WriteString("  - name: \"Aimili 自动优选\"\n")
	b.WriteString("    type: url-test\n")
	b.WriteString("    url: http://www.gstatic.com/generate_204\n")
	b.WriteString("    interval: 180\n")
	b.WriteString("    tolerance: 50\n")
	b.WriteString("    proxies:\n")
	for _, nm := range names {
		fmt.Fprintf(&b, "      - %q\n", nm)
	}
	b.WriteString("  - name: \"Aimili 故障转移\"\n")
	b.WriteString("    type: fallback\n")
	b.WriteString("    url: http://www.gstatic.com/generate_204\n")
	b.WriteString("    interval: 120\n")
	b.WriteString("    proxies:\n")
	for _, nm := range names {
		fmt.Fprintf(&b, "      - %q\n", nm)
	}
	b.WriteString("  - name: \"Aimili 手动选择\"\n")
	b.WriteString("    type: select\n")
	b.WriteString("    proxies:\n")
	b.WriteString("      - \"Aimili 自动优选\"\n")
	b.WriteString("      - \"Aimili 故障转移\"\n")
	for _, nm := range names {
		fmt.Fprintf(&b, "      - %q\n", nm)
	}
	b.WriteString("\nrules:\n")
	b.WriteString("  - MATCH,Aimili 手动选择\n")
	return b.String()
}
