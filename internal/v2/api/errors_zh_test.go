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
			raw:  "softether: port 1588: softether: hello: read tcp 206.189.147.96:34274->222.9.70.155:1588: i/o timeout; openvpn: read tcp 206.189.147.96:59228->222.9.70.155:1588: i/o timeout",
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
