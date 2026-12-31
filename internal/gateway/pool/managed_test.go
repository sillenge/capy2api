package pool

import (
	"context"
	"errors"
	"testing"
	"time"

	"capy-proxy/internal/gateway/config"
	"capy-proxy/internal/gateway/store"
)

func TestManagedAccessAndSync(t *testing.T) {
	cfg := config.Defaults()
	cfg.Pool.QueueMax = 0
	p := New(cfg)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&store.Account{UID: "native", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	accounts := []ManagedAccount{
		{Account: &store.Account{UID: "alice", Enabled: true}, ID: "a", Group: "red", MaxConcurrency: 1},
		{Account: &store.Account{UID: "bob", Enabled: true}, ID: "b", Group: "blue", MaxConcurrency: 2},
	}
	p.SyncManaged(accounts)
	if err := p.Sync(st); err != nil {
		t.Fatal(err)
	}
	native := context.Background()
	red := WithAccess(native, Access{Group: "red"})
	bound := WithAccess(native, Access{AccountID: "a", Group: "red"})
	check := func(ctx context.Context, preferred, want string) {
		t.Helper()
		lease, err := p.AcquireModelPinnedAffinity(ctx, nil, "", "", preferred, preferred, time.Second)
		if want == "" && errors.Is(err, ErrNoAccount) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		if got := lease.Acc.UID; got != want {
			t.Fatalf("picked %q, want %q", got, want)
		}
	}
	check(native, "alice", "native")
	check(red, "native", "alice")
	check(bound, "bob", "alice")
	check(WithAccess(native, Access{Group: "red", AccountID: "b"}), "bob", "")
	lease, err := p.Acquire(red, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if lease.EffectiveLimit() != 1 {
		t.Fatal("admin concurrency cap ignored")
	}
	check(red, "bob", "")
	next := append([]ManagedAccount(nil), accounts...)
	next[1].Group = "red"
	p.SyncManaged(next)
	check(red, "bob", "bob")
	check(bound, "bob", "")
	lease.Release()
	check(bound, "bob", "alice")
	next[0].Revision++
	removed, added := p.SyncManaged(next)
	if len(removed) != 1 || len(added) != 1 || p.Get("alice") == lease.Entry {
		t.Fatal("credential change should replace only the changed account")
	}
	p.SyncManaged(next[1:])
	check(bound, "alice", "")
	check(native, "bob", "native")
}

func TestManagedTunnelRequiresOnlineDevice(t *testing.T) {
	cfg := config.Defaults()
	cfg.DeviceTunnel.Enabled = true
	p := New(cfg)
	accounts := []ManagedAccount{{Account: &store.Account{UID: "alice", DeviceID: "device", DeviceToken: "fixture", Enabled: true}, ID: "a", Group: "red", MaxConcurrency: 1}}
	p.SyncManaged(accounts)
	if p.HealthyCount() != 0 {
		t.Fatal("must wait for a device connection")
	}
	p.SetDeviceOnline("alice", true)
	if p.HealthyCount() != 1 {
		t.Fatal("connected account should be usable")
	}
	p.SyncManaged(nil)
	p.SyncManaged(accounts)
	if p.HealthyCount() != 0 {
		t.Fatal("stale device state reused")
	}
}

func TestDeviceWaitRespectsScopeAndMissingCredentials(t *testing.T) {
	cfg := config.Defaults()
	cfg.DeviceTunnel.Enabled = true
	p := New(cfg)
	p.SyncManaged([]ManagedAccount{
		{Account: &store.Account{UID: "red", Enabled: true, DeviceID: "r", DeviceToken: "fixture"}, Group: "red", ID: "1"},
		{Account: &store.Account{UID: "blue", Enabled: true, DeviceID: "b", DeviceToken: "fixture"}, Group: "blue", ID: "2"},
		{Account: &store.Account{UID: "empty", Enabled: true, DeviceID: "empty"}, Group: "red", ID: "3"},
	})
	p.SetDeviceOnline("blue", true)
	ctx := WithAccess(context.Background(), Access{Group: "red"})
	if err := p.WaitForDevice(ctx, "", time.Millisecond); err != ErrTunnelOffline {
		t.Fatalf("cross-group wakeup: %v", err)
	}
	missing := WithAccess(ctx, Access{Group: "red", AccountID: "3"})
	if err := p.WaitForDevice(missing, "", time.Second); err != ErrDeviceUnbound {
		t.Fatalf("missing credential: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := p.WaitForDevice(canceled, "", time.Second); err != context.Canceled {
		t.Fatalf("canceled: %v", err)
	}
}
