package pool

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdaptivePollDelay(t *testing.T) {
	for _, tt := range []struct {
		seconds    int
		live, tool bool
		ms         int
	}{
		{0, false, false, 400}, {2, false, false, 800}, {5, false, false, 1500}, {15, false, false, 2500}, {20, true, false, 3000}, {20, true, true, 400},
	} {
		if got := pollDelay(time.Duration(tt.seconds)*time.Second, tt.live, tt.tool); got != time.Duration(tt.ms)*time.Millisecond {
			t.Errorf("%+v: got %s", tt, got)
		}
	}
	activity := &pollActivity{wake: make(chan struct{}, 1)}
	activity.last.Store(5)
	activity.immediate()
	activity.immediate()
	if activity.last.Load() != 0 || len(activity.wake) != 1 {
		t.Fatal("disconnect did not coalesce refreshes")
	}
}

func TestSharedRetryBreaker(t *testing.T) {
	var b retryBreaker
	now := time.Now()
	if b.timeout("a", now) || b.timeout("a", now) || b.timeout("b", now) || b.timeout("c", now.Add(91*time.Second)) {
		t.Fatal("duplicates or expired failures counted")
	}
	now = now.Add(92 * time.Second)
	if b.timeout("a", now) || !b.timeout("d", now) {
		t.Fatal("three accounts should trip breaker")
	}
	b.success(now.Add(-time.Second))
	if !b.open(now) || b.open(now.Add(31*time.Second)) {
		t.Fatal("expiry or stale probe")
	}
	b.success(now.Add(time.Second))
	if b.open(now.Add(2 * time.Second)) {
		t.Fatal("successful probe did not close breaker")
	}
}

func TestBreakerPreservesFirstAttemptAndRecordsBudget(t *testing.T) {
	var calls atomic.Int32
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(204)
			return
		}
		calls.Add(1)
		w.WriteHeader(504)
	}, []string{"a", "b", "c", "d", "e", "f"})
	defer f.engine.waitHeartbeats()
	for range 2 {
		code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
		expectStatus(t, code, 504, body)
	}
	if calls.Load() != 4 {
		t.Fatalf("wanted 3 then 1 attempts, got %d", calls.Load())
	}
	_, rows, _, err := f.engine.Store.db.usageReport(t.Context(), time.Time{}, 2, 0)
	if err != nil || len(rows) != 2 || !rows[0].RetryBlocked || rows[0].AccountAttempts != 1 || rows[1].AccountAttempts != 3 || rows[0].RequestID == "" || rows[0].RequestID == rows[1].RequestID {
		t.Fatalf("%v %+v", err, rows)
	}
}

func TestWarmPlanLimitsAndProtection(t *testing.T) {
	data, _ := json.Marshal(validPoolJSON(t))
	p, err := decodePool(data)
	if err != nil || p.MinWarmAccounts != 10 || p.MaxWarmAccounts != 30 {
		t.Fatalf("legacy settings: %+v %v", p, err)
	}
	p.MinWarmAccounts, p.MaxWarmAccounts = 1, 2
	now := time.Now()
	p.Accounts = nil
	e := &Engine{states: map[string]*State{}}
	for _, id := range []string{"a", "b", "c"} {
		p.Accounts = append(p.Accounts, Account{ID: id, Enabled: true, MaxConcurrency: 1, Groups: []string{"g"}})
	}
	keep, _ := e.warmPlanLocked(p, now)
	if len(keep) != 1 || !keep["a"] {
		t.Fatal(keep)
	}
	a := &State{ID: "a", StartedAt: now, Ready: true}
	e.states["a"] = a
	if !e.requestWarmLocked(p, Key{AccountID: "c", Group: "g"}, now) {
		t.Fatal("cold account not requested")
	}
	keep, _ = e.warmPlanLocked(p, now)
	if len(keep) != 2 || !keep["c"] || !keep["a"] {
		t.Fatal(keep)
	}
	c := &State{ID: "c", StartedAt: now, Ready: true}
	e.states["c"] = c
	a.Active = 1
	c.toolUntil = now.Add(time.Minute)
	p.MaxWarmAccounts = 1
	keep, _ = e.warmPlanLocked(p, now)
	if len(keep) != 2 {
		t.Fatal("active or tool waiter evicted")
	}
	a.Active = 0
	a.heartbeat.inFlight = true
	keep, _ = e.warmPlanLocked(p, now)
	if len(keep) != 2 {
		t.Fatal("probe evicted")
	}
	a.heartbeat.inFlight = false
	p.MaxWarmAccounts = 2
	keep, _ = e.warmPlanLocked(p, now.Add(warmIdle))
	if len(keep) != 1 {
		t.Fatal("idle pool did not shrink")
	}
	a.CooldownUntil = now.Add(time.Minute)
	a.failScore = 2
	a.heartbeat.failures = 3
	e.parkLocked(a)
	restored := &State{ID: "a"}
	e.restoreLocked(restored)
	if restored.Ready || restored.failScore != 2 || restored.heartbeat.failures != 3 || restored.CooldownUntil != a.CooldownUntil {
		t.Fatal("lost parked state")
	}
}
