package pool

import (
	"testing"
	"time"
)

func TestHeartbeatSpacing(t *testing.T) {
	now := time.Now()
	a, b := &State{Ready: true}, &State{Ready: true}
	r := runtime{engine: &Engine{states: map[string]*State{"a": a, "b": b}}, pool: &Pool{HeartbeatIntervalSeconds: 1800, Accounts: []Account{{ID: "a", Enabled: true}, {ID: "b", Enabled: true}}}, lastHeartbeatStart: now}
	if r.nextHeartbeat(now) != a {
		t.Fatal("first probe should not wait for a regular slot")
	}
	a.heartbeat.checkedAt = now.Add(-time.Hour)
	b.heartbeat.checkedAt = now.Add(-2 * time.Hour)
	if r.nextHeartbeat(now.Add(15*time.Minute-time.Millisecond)) != nil {
		t.Fatal("backlog caused an early probe")
	}
	if r.nextHeartbeat(now.Add(15*time.Minute)) != b {
		t.Fatal("expected oldest probe first")
	}
	b.Ready = false
	if r.nextHeartbeat(now.Add(15*time.Minute)) != nil {
		t.Fatal("offline account shortened spacing")
	}
	a.heartbeat.checkedAt = now.Add(time.Second)
	if r.nextHeartbeat(now.Add(30*time.Minute)) != nil {
		t.Fatal("probed before full interval since completion")
	}
	if r.nextHeartbeat(now.Add(30*time.Minute+time.Second)) != a {
		t.Fatal("missed due probe")
	}
}
