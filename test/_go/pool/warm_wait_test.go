package pool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInitialProbeWindowAndWarmNotification(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(gate) }) }
	started := make(chan struct{}, 4)
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-gate
		w.WriteHeader(204)
	}, []string{"a", "b", "c", "d"})
	e := f.engine
	p, err := e.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	r := runtime{engine: e, pool: p, probeDone: make(chan struct{}, 1)}
	defer r.heartbeatWG.Wait()
	defer unblock()
	for _, s := range e.states {
		s.heartbeat = heartbeatState{}
	}
	e.wakeLocked("d", time.Now())
	k := p.Keys[0]
	k.AccountID = "d"
	bound := e.enqueueLocked(p, k)
	k.AccountID = "c"
	other := e.enqueueLocked(p, k)
	r.scheduleHeartbeats(t.Context())
	for range maxInitialProbes {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("serialized startup probes")
		}
	}
	e.mu.Lock()
	correct := e.initialProbes == maxInitialProbes && e.states["d"].heartbeat.inFlight && !e.states["c"].heartbeat.inFlight
	e.mu.Unlock()
	if !correct {
		t.Fatal("wrong initial probe window or wake priority")
	}
	unblock()
	r.heartbeatWG.Wait()
	if len(bound.changed) != 1 || len(other.changed) != 0 {
		t.Fatal("notification escaped account binding")
	}
	if !e.hasReadyAccount(p, bound.key) || e.hasReadyAccount(p, other.key) {
		t.Fatal("first probe readiness incorrect")
	}
}

func TestWarmWaitCancellationAndRevocation(t *testing.T) {
	f := newGateway(t, nil)
	e := f.engine
	f.pool.Keys[0].AccountID = "alice"
	f.pool.Keys[0].MaxConcurrency = 1
	f.save(t)
	p, err := e.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	k := p.Keys[0]
	s := e.states[k.AccountID]
	s.StartedAt = time.Now()
	s.heartbeat = heartbeatState{}
	for _, revoke := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", nil)
		req.Header.Set("Authorization", "Bearer first")
		done := make(chan *lease, 1)
		go func() { done <- f.gateway.reserve(w, req, p, k, chatBody{}) }()
		deadline := time.Now().Add(time.Second)
		for {
			e.mu.Lock()
			waiting := len(e.waiters) == 1
			e.mu.Unlock()
			if waiting {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("request did not wait")
			}
			time.Sleep(time.Millisecond)
		}
		second := httptest.NewRecorder()
		if f.gateway.reserve(second, req, p, k, chatBody{}) != nil || second.Code != 429 {
			t.Fatal("per-key queue unbounded")
		}
		if revoke {
			f.pool.Keys[0].Enabled = false
			f.save(t)
			e.finishHeartbeat(s, s.heartbeat.generation, "")
		} else {
			cancel()
		}
		select {
		case l := <-done:
			if l != nil || (revoke && w.Code != 401) {
				t.Fatalf("unexpected grant or response: %v %d", l, w.Code)
			}
		case <-time.After(time.Second):
			t.Fatal("waiter did not resume")
		}
		if len(e.waiters) != 0 || e.usage[k.Hash].Requests != 0 || s.Active != 0 {
			t.Fatal("wait leaked a slot or charged RPM")
		}
	}
}

func TestRetryRechecksLiveKey(t *testing.T) {
	started, release := make(chan struct{}, 3), make(chan struct{})
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(204)
			return
		}
		started <- struct{}{}
		<-release
		w.WriteHeader(504)
	})
	defer f.engine.waitHeartbeats()
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
		req.Header.Set("Authorization", "Bearer first")
		w := httptest.NewRecorder()
		f.gateway.ServeHTTP(w, req)
		done <- w.Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("first attempt not started")
	}
	f.pool.Keys[0].Enabled = false
	f.save(t)
	close(release)
	if status := <-done; status != 504 || len(started) != 0 {
		t.Fatal("revoked key was retried")
	}
}
