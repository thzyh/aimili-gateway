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
func humanizeTunnelError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	low := strings.ToLower(raw)

	var reasons []string
	add := func(s string) {
		for _, r := range reasons {
			if r == s {
				return
			}
		}
		reasons = append(reasons, s)
	}

	switch {
	case strings.Contains(low, "no open softether tcp port"):
		add("目标节点候选端口均无法连通（节点可能已离线）")
	case strings.Contains(low, "tls handshake") && (strings.Contains(low, "deadline exceeded") || strings.Contains(low, "i/o timeout")):
		add("SoftEther TLS 握手超时（端口虽开放但上游服务端无响应或负载过高）")
	case strings.Contains(low, "tls: handshake failure") || strings.Contains(low, "remote error: tls:"):
		add("上游节点 TLS 握手被拒（证书或加密套件不兼容）")
	case strings.Contains(low, "softether: hello") && (strings.Contains(low, "i/o timeout") || strings.Contains(low, "deadline exceeded")):
		add("SoftEther 协议握手响应超时（节点当前拥堵或假在线）")
	case strings.Contains(low, "404 not found"):
		add("目标端口并非有效的 SoftEther 隧道服务")
	case strings.Contains(low, "resolve dhcp gateway") || strings.Contains(low, "dhcp"):
		add("隧道已建立但上游 DHCP 分配内网地址超时")
	case strings.Contains(low, "too many connections") || strings.Contains(low, "too many sessions") || strings.Contains(low, "virtual hub is busy"):
		add("上游节点当前连接数已满，拒绝新会话")
	case strings.Contains(low, "no route to host"):
		add("上游节点网络路由中断（节点已离线）")
	case strings.Contains(low, "connection refused"):
		add("上游端口拒绝连接（服务已关闭）")
	case strings.Contains(low, "connection reset by peer") || strings.Contains(low, "eof"):
		add("上游节点主动断开连接")
	}

	if strings.Contains(low, "auth_failed") || strings.Contains(low, "authentication failed") {
		add("OpenVPN 匿名鉴权被拒（该节点限制或关闭了 OpenVPN 接入）")
	} else if strings.Contains(low, "openvpn:") && (strings.Contains(low, "i/o timeout") || strings.Contains(low, "deadline exceeded")) {
		add("OpenVPN 回退拨号超时")
	}

	if len(reasons) == 0 {
		switch {
		case strings.Contains(low, "no available candidate"):
			return "当前候选池中暂无可用的非冷却节点，请先刷新或定向补充该国节点"
		case strings.Contains(low, "no ready standby"):
			return "当前暂无就绪的热备隧道"
		case strings.Contains(low, "no active tunnel") || strings.Contains(low, "fail-closed"):
			return "该出口当前暂无在线隧道"
		case strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "i/o timeout"):
			add("节点连接或出口探测超时")
		case strings.Contains(low, "context canceled"):
			add("操作已取消")
		default:
			return "上游隧道连接异常，该节点已自动进入冷却保护"
		}
	}

	prefix := ""
	if m := reTargetAddr.FindStringSubmatch(raw); len(m) == 2 {
		prefix = fmt.Sprintf("目标 %s：", m[1])
	} else if m := rePortPrefix.FindStringSubmatch(raw); len(m) == 2 {
		prefix = fmt.Sprintf("端口 %s：", m[1])
	}
	return prefix + strings.Join(reasons, "；")
}
