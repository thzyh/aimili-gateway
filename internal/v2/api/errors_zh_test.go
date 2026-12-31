package api

import (
	"errors"
	"strings"
	"testing"
)

func TestHumanizeTunnelError(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{
			raw:  "softether: port 1588: softether: hello: read tcp 203.0.113.10:34274->198.51.100.20:1588: i/o timeout; openvpn: read tcp 203.0.113.10:59228->198.51.100.20:1588: i/o timeout",
			want: "SoftEther 协议握手响应超时",
		},
		{
			raw:  "softether: port 1588: softether: TLS handshake: context deadline exceeded; openvpn: openvpn: authentication failed: AUTH_FAILED",
			want: "OpenVPN 匿名鉴权被拒",
		},
		{
			raw:  "no available candidate in pool",
			want: "暂无可用的非冷却节点",
		},
		{
			raw:  "speedtest http 403 (cloudflare)",
			want: "测速目标站临时触发风控拦截",
		},
		{
			raw:  "softether: port 443: softether: hello: HTTP 405 Not Allowed; openvpn: openvpn: authentication failed: AUTH_FAILED",
			want: "端口 443：目标端口并非有效的 SoftEther 隧道服务；OpenVPN 匿名鉴权被拒",
		},
		{
			raw:  "softether: port 443: softether: TLS handshake: remote error: tls: handshake failure; openvpn: read udp 203.0.113.10:41234->50.7.87.164:47024: i/o timeout",
			want: "端口 443：上游节点 TLS 握手被拒（证书或加密套件不兼容）；目标 50.7.87.164:47024：OpenVPN 回退拨号超时",
		},
		{
			raw:  "high background broadcast noise (246.9 kB/s)",
			want: "上游节点空载广播噪声过高（已自动规避以节省流量）",
		},
	}
	for _, tc := range cases {
		got := humanizeTunnelError(errors.New(tc.raw))
		if !strings.Contains(got, tc.want) {
			t.Fatalf("humanizeTunnelError(%q) = %q, want substring %q", tc.raw, got, tc.want)
		}
		if strings.Contains(got, "context deadline exceeded") || strings.Contains(got, "AUTH_FAILED") {
			t.Fatalf("humanizeTunnelError leaked raw English error: %q", got)
		}
	}
}
