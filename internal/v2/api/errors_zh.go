package api

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	rePortPrefix = regexp.MustCompile(`port (\d+)`)
	reTargetAddr = regexp.MustCompile(`->([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+:\d+)`)
)

// humanizeTunnelError translates low-level Go/govpn/network English errors into concise,
// user-friendly Simplified Chinese diagnostics for UI toast display.
// Combined dual-protocol errors ("softether: ...; openvpn: ...") are parsed per segment so
// port/target prefixes and timeout keywords never cross-contaminate across protocols.
func humanizeTunnelError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	if raw == "" {
		return ""
	}

	segments := splitErrorSegments(raw)
	var out []string
	seen := make(map[string]bool, len(segments))
	for _, seg := range segments {
		msg := humanizeErrorSegment(seg)
		if msg == "" || seen[msg] {
			continue
		}
		seen[msg] = true
		out = append(out, msg)
	}
	if len(out) > 0 {
		return strings.Join(out, "；")
	}
	return "上游隧道连接异常，请稍后重试或切换节点"
}

func splitErrorSegments(raw string) []string {
	if !strings.Contains(raw, "; ") {
		return []string{raw}
	}
	parts := strings.Split(raw, "; ")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{raw}
	}
	return out
}

func humanizeErrorSegment(seg string) string {
	low := strings.ToLower(seg)

	// Non-protocol high-level messages don't need port/target prefixes.
	switch {
	case strings.Contains(low, "high background broadcast noise") || strings.Contains(low, "high_broadcast_noise"):
		return "上游节点空载广播噪声过高（已自动规避以节省流量）"
	case strings.Contains(low, "speedtest http 403") || strings.Contains(low, "speedtest http 429"):
		return "测速目标站临时触发风控拦截，隧道本身仍在线，请稍后重试"
	case strings.Contains(low, "speedtest http") || strings.Contains(low, "speedtest short body"):
		return "测速目标站响应异常，请稍后重试"
	case strings.Contains(low, "no available candidate"):
		return "当前候选池中暂无可用的非冷却节点，请先刷新或定向补充该国节点"
	case strings.Contains(low, "no ready standby"):
		return "当前暂无就绪的热备隧道"
	case strings.Contains(low, "no active tunnel") || strings.Contains(low, "fail-closed"):
		return "该出口当前暂无在线隧道"
	}

	isOpenVPN := strings.HasPrefix(low, "openvpn:") || strings.Contains(low, "openvpn:")
	var reason string
	switch {
	case strings.Contains(low, "auth_failed") || strings.Contains(low, "authentication failed"):
		reason = "OpenVPN 匿名鉴权被拒（该节点限制或关闭了 OpenVPN 接入）"
	case isOpenVPN && (strings.Contains(low, "i/o timeout") || strings.Contains(low, "deadline exceeded")):
		reason = "OpenVPN 回退拨号超时"
	case strings.Contains(low, "no open softether tcp port"):
		reason = "目标节点候选端口均无法连通（节点可能已离线）"
	case strings.Contains(low, "tls: handshake failure") || strings.Contains(low, "remote error: tls:"):
		reason = "上游节点 TLS 握手被拒（证书或加密套件不兼容）"
	case strings.Contains(low, "tls handshake") && (strings.Contains(low, "deadline exceeded") || strings.Contains(low, "i/o timeout")):
		reason = "SoftEther TLS 握手超时（端口虽开放但上游服务端无响应或负载过高）"
	case strings.Contains(low, "softether: hello") && (strings.Contains(low, "i/o timeout") || strings.Contains(low, "deadline exceeded")):
		reason = "SoftEther 协议握手响应超时（节点当前拥堵或假在线）"
	case strings.Contains(low, "404 not found") || strings.Contains(low, "405 not allowed"):
		reason = "目标端口并非有效的 SoftEther 隧道服务"
	case strings.Contains(low, "resolve dhcp gateway") || strings.Contains(low, "dhcp"):
		reason = "隧道已建立但上游 DHCP 分配内网地址超时"
	case strings.Contains(low, "too many connections") || strings.Contains(low, "too many sessions") || strings.Contains(low, "virtual hub is busy"):
		reason = "上游节点当前连接数已满，拒绝新会话"
	case strings.Contains(low, "no route to host"):
		reason = "上游节点网络路由中断（节点已离线）"
	case strings.Contains(low, "connection refused"):
		reason = "上游端口拒绝连接（服务已关闭）"
	case strings.Contains(low, "connection reset by peer") || strings.Contains(low, "eof"):
		reason = "上游节点主动断开连接"
	case strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "i/o timeout"):
		reason = "节点连接或出口探测超时"
	case strings.Contains(low, "context canceled"):
		reason = "操作已取消"
	default:
		return ""
	}

	prefix := ""
	if m := reTargetAddr.FindStringSubmatch(seg); len(m) == 2 {
		prefix = fmt.Sprintf("目标 %s：", m[1])
	} else if m := rePortPrefix.FindStringSubmatch(seg); len(m) == 2 {
		prefix = fmt.Sprintf("端口 %s：", m[1])
	}
	return prefix + reason
}
