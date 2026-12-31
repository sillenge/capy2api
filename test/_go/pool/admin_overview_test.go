package pool

import (
	"strings"
	"testing"

	gwpool "capy-proxy/internal/gateway/pool"
)

func TestGatewayAccountHint(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap gwpool.Snapshot
		want string
	}{
		{"offline", gwpool.Snapshot{LastKind: "device_offline", BreakFor: "2m5s"}, "设备离线，请让该账号绑定的设备上线 · 剩余冷却 2m5s"},
		{"retryable", gwpool.Snapshot{LastKind: "device_offline", Healthy: true, Fails: 1}, "冷却已结束"},
		{"connected", gwpool.Snapshot{LastKind: "device_offline", Healthy: true, DeviceKnown: true, DeviceOnline: true}, ""},
		{"tunnel", gwpool.Snapshot{DeviceKnown: true}, "设备隧道未连接"},
		{"rate limit", gwpool.Snapshot{LastKind: "rate_limited", BreakFor: "10s"}, "上游限流"},
		{"auth", gwpool.Snapshot{AuthInvalid: true, DeviceKnown: true}, "凭据失效"},
		{"success", gwpool.Snapshot{Healthy: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.snap.LastErr = "private upstream data"
			got := gatewayAccountHint(tc.snap)
			if strings.Contains(got, tc.snap.LastErr) || !strings.Contains(got, tc.want) || (tc.want == "" && got != "") {
				t.Fatalf("unexpected hint %q", got)
			}
		})
	}
}
