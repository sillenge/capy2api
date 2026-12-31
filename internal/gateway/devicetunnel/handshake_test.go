package devicetunnel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capy-proxy/internal/gateway/config"
	"capy-proxy/internal/gateway/pool"
	"capy-proxy/internal/gateway/store"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestDeviceHandshakeGatesChat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cfg := config.Defaults()
	cfg.DeviceTunnel.Enabled = true
	cfg.DeviceTunnel.WorktreeBase = t.TempDir()
	acc := &store.Account{UID: "test", DeviceID: "device-test", DeviceToken: "fixture", Enabled: true}
	p := pool.New(cfg)
	p.SyncManaged([]pool.ManagedAccount{{Account: acc, Group: "test", ID: "a"}})
	caller := pool.WithAccess(ctx, pool.Access{Group: "test"})
	m := NewManager(cfg)
	m.SetOnChange(p.SetDeviceOnline)
	defer m.Stop()
	connected, allow, ready, drop := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		var hello struct{ Type, DeviceID string }
		if wsjson.Read(ctx, c, &hello) != nil || hello.Type != "hello" || hello.DeviceID != acc.DeviceID {
			t.Error("wrong device hello")
			return
		}
		close(connected)
		select {
		case <-allow:
		case <-ctx.Done():
			return
		}
		if err := wsjson.Write(ctx, c, frame{Type: "session-config"}); err != nil {
			t.Error(err)
			return
		}
		for _, want := range []string{"workspaces-changed", "ready"} {
			var f frame
			if wsjson.Read(ctx, c, &f) != nil || f.Type != want {
				t.Errorf("expected %s, got %s", want, f.Type)
				return
			}
		}
		close(ready)
		select {
		case <-drop:
		case <-ctx.Done():
		}
	}))
	defer ws.Close()
	m.startOne(ctx, acc, "ws"+strings.TrimPrefix(ws.URL, "http"))
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if p.HealthyCount() != 0 || m.ReadyFor(acc) {
		t.Fatal("hello alone must not enable chat")
	}
	if err := p.WaitForDevice(caller, "", 5*time.Millisecond); err != pool.ErrTunnelOffline {
		t.Fatalf("unacknowledged device: %v", err)
	}
	result := make(chan error, 1)
	go func() { result <- p.WaitForDevice(caller, "", time.Second) }()
	close(allow)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !m.ReadyFor(acc) || p.HealthyCount() != 1 {
		t.Fatal("handshake did not release account")
	}
	other := *acc
	other.DeviceID = "different"
	if m.ReadyFor(&other) {
		t.Fatal("different device inherited ready state")
	}
	close(drop)
	for p.HealthyCount() != 0 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if ctx.Err() != nil || m.ReadyFor(acc) {
		t.Fatal("disconnected device still selected")
	}
}
