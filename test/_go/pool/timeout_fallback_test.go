package pool

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func privateAccountFromRequest(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer private-")
}

func TestGatewayTimeoutRetriesOnNewAccounts(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		if id == "alice" || id == "bob" {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"account": id})
	}, []string{"alice", "bob", "carol"})
	defer f.engine.waitHeartbeats()

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusOK, body)
	if !strings.Contains(body, `"carol"`) {
		t.Fatalf("retry did not succeed on the third account: %s", body)
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if strings.Join(got, ",") != "alice,bob,carol" {
		t.Fatalf("attempt accounts = %v, want alice,bob,carol", got)
	}
	for _, id := range []string{"alice", "bob"} {
		u, err := loadAccountUsage(f.engine.Store.db, id)
		if err != nil || u.Failures != 1 || len(u.Recent) != 1 || u.Recent[0].Status != 504 {
			t.Fatalf("retry usage for %s: %+v, %v", id, u, err)
		}
	}
	if u, err := loadAccountUsage(f.engine.Store.db, "carol"); err != nil || u.Failures != 0 {
		t.Fatalf("successful fallback: %+v, %v", u, err)
	}
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if f.engine.usage[testHash("first")].Requests != 1 {
		t.Fatal("timeout retries charged the API key RPM more than once")
	}
	for _, s := range f.engine.states {
		if s.Active != 0 {
			t.Fatalf("account %s leaked active slot %d", s.ID, s.Active)
		}
	}
}

func TestGatewayTimeoutDoesNotReuseAccountWhenExhausted(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		w.WriteHeader(http.StatusGatewayTimeout)
		io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
	})
	defer f.engine.waitHeartbeats()

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusGatewayTimeout, body)
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if len(got) != 2 || got[0] == got[1] {
		t.Fatalf("attempt accounts = %v, want two distinct accounts", got)
	}
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if f.engine.usage[testHash("first")].Active != 0 {
		t.Fatal("key slot leaked after timeout fallback")
	}
}

func TestTimeoutTriggersHeartbeatAndFailedProbeScoresAccount(t *testing.T) {
	var probes atomic.Int32
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			probes.Add(1)
			if privateAccountFromRequest(r) == "alice" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if privateAccountFromRequest(r) == "alice" {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	})
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusOK, body)
	f.engine.waitHeartbeats()
	if probes.Load() == 0 {
		t.Fatal("timeout did not trigger a heartbeat probe")
	}
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	alice := f.engine.states["alice"]
	if alice.heartbeat.failures != 1 || alice.heartbeat.err == "" {
		t.Fatalf("failed heartbeat was not counted: %+v", alice.heartbeat)
	}
	if alice.failScore != 1 {
		t.Fatalf("failed heartbeat did not add a failure point: %d", alice.failScore)
	}
	if until := time.Until(alice.CooldownUntil); until <= 2*time.Minute || until > timeoutCooldown+time.Second {
		t.Fatalf("timed-out account cooldown = %s, want about %s", until, timeoutCooldown)
	}
	if f.engine.states["bob"].failScore != 0 {
		t.Fatal("healthy account inherited a failure score")
	}
}

func TestFailedHeartbeatScoresAccountWithoutPausingScheduling(t *testing.T) {
	f := newGateway(t, nil)
	p, err := f.engine.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	f.engine.mu.Lock()
	alice := f.engine.states["alice"]
	generation := alice.heartbeat.generation
	f.engine.mu.Unlock()

	f.engine.finishHeartbeat(alice, generation, "心跳探测：上游拒绝访问（403）")
	f.engine.mu.Lock()
	if alice.failScore != 1 || alice.heartbeat.failures != 1 || alice.heartbeat.err == "" {
		t.Fatalf("failed heartbeat did not score and count independently: score=%d heartbeat=%+v", alice.failScore, alice.heartbeat)
	}
	f.engine.mu.Unlock()

	// The scored account stays callable for a key bound to it, while a shared
	// key prefers the zero-score account.
	bound := p.Keys[0]
	bound.AccountID = "alice"
	degraded, status, _, _ := f.engine.acquire(p, bound, chatBody{})
	if status != 0 || degraded.state.ID != "alice" {
		t.Fatalf("scored account was paused: status=%d account=%v", status, degraded.state)
	}
	degraded.release()
	preferred, status, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
	if status != 0 || preferred.state.ID != "bob" {
		t.Fatalf("zero-score account was not preferred: status=%d account=%v", status, preferred.state)
	}
	preferred.release()

	f.engine.finishHeartbeat(alice, generation, "")
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if alice.heartbeat.failures != 0 || alice.failScore != 1 {
		t.Fatalf("success reset the wrong counter: score=%d failures=%d", alice.failScore, alice.heartbeat.failures)
	}
}

func TestFailScoreRanksAccountsAndDecays(t *testing.T) {
	f := newGateway(t, nil)
	p, err := f.engine.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.engine.mu.Lock()
	alice, bob := f.engine.states["alice"], f.engine.states["bob"]
	alice.addFailScore(now)
	alice.addFailScore(now)
	if alice.failScore != 2 || bob.failScore != 0 {
		t.Fatalf("scores alice=%d bob=%d, want 2 and 0", alice.failScore, bob.failScore)
	}
	f.engine.mu.Unlock()

	// A zero-score account is preferred even when the scored one was used last.
	lease, status, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
	if status != 0 || lease.state.ID != "bob" {
		t.Fatalf("scheduler ignored the failure score: status=%d account=%v", status, lease.state)
	}
	lease.release()

	// One point decays per ten minutes, and the account returns to the front.
	f.engine.mu.Lock()
	alice.scoreAt = alice.scoreAt.Add(-failScoreDecay)
	alice.decayScore(time.Now())
	score := alice.failScore
	f.engine.mu.Unlock()
	if score != 1 {
		t.Fatalf("score after one decay period = %d, want 1", score)
	}
	f.engine.mu.Lock()
	alice.scoreAt = alice.scoreAt.Add(-failScoreDecay)
	alice.decayScore(time.Now())
	score, scoreAt := alice.failScore, alice.scoreAt
	f.engine.mu.Unlock()
	if score != 0 || !scoreAt.IsZero() {
		t.Fatalf("score did not decay to zero: %d %v", score, scoreAt)
	}
	lease, status, _, _ = f.engine.acquire(p, p.Keys[0], chatBody{})
	if status != 0 || lease.state.ID != "alice" {
		t.Fatalf("recovered account was not preferred: status=%d account=%v", status, lease.state)
	}
	lease.release()
}

func TestGatewayTimeoutRetriesFiveTimes(t *testing.T) {
	ids := []string{"a1", "a2", "a3", "a4", "a5", "a6"}
	var mu sync.Mutex
	var calls []string
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		if id != "a6" {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}, ids)
	defer f.engine.waitHeartbeats()

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusOK, body)
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if len(got) != 6 {
		t.Fatalf("attempts = %v, want one initial attempt plus five retries", got)
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("account %s was retried twice: %v", id, got)
		}
		seen[id] = true
	}
}

func TestGatewayNoResponseTimeoutScoresAndFailsOver(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	canceled := make(chan struct{})
	var once sync.Once
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		if id == "alice" {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			once.Do(func() { close(canceled) })
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	})
	defer f.engine.waitHeartbeats()
	f.engine.responseTimeout = 40 * time.Millisecond

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusOK, body)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("timed-out account session was not closed")
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if strings.Join(got, ",") != "alice,bob" {
		t.Fatalf("attempt accounts = %v, want alice,bob", got)
	}
	f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if f.engine.states["alice"].failScore != 1 {
		t.Fatalf("timed-out account failure score = %d, want 1 (probe must not double-score)", f.engine.states["alice"].failScore)
	}
	if f.engine.states["bob"].failScore != 0 {
		t.Fatalf("healthy fallback inherited a failure score: %d", f.engine.states["bob"].failScore)
	}
}

func TestGatewayStreamingNoResponseTimeoutFailsOver(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	canceled := make(chan struct{})
	var once sync.Once
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		if id == "alice" {
			io.Copy(io.Discard, r.Body)
			sse := newAccountSSE(w, "alice", 0, "fixture")
			sse.ping()
			<-r.Context().Done()
			once.Do(func() { close(canceled) })
			return
		}
		sse := newAccountSSE(w, "bob", 0, "fixture")
		sse.content("ok")
		sse.done()
	})
	defer f.engine.waitHeartbeats()
	f.engine.responseTimeout = 40 * time.Millisecond

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[],"stream":true}`)
	expectStatus(t, code, http.StatusOK, body)
	if !strings.Contains(body, `"content":"ok"`) || !strings.Contains(body, "[DONE]") || strings.Contains(body, `"error"`) {
		t.Fatalf("stream did not fail over cleanly: %s", body)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("timed-out streaming session was not closed")
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if strings.Join(got, ",") != "alice,bob" {
		t.Fatalf("attempt accounts = %v, want alice,bob", got)
	}
	f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if f.engine.states["alice"].failScore != 1 {
		t.Fatalf("timed-out streaming account score = %d, want 1", f.engine.states["alice"].failScore)
	}
}

func TestTimeoutConfigurationDefaults(t *testing.T) {
	f := newGateway(t, nil)
	if timeoutRetries != 5 {
		t.Fatalf("timeout retries = %d, want 5", timeoutRetries)
	}
	if defaultResponseTimeout != 38*time.Second || f.engine.answerTimeout() != 38*time.Second {
		t.Fatalf("response timeout = %s, want 38s", f.engine.answerTimeout())
	}
	if timeoutCooldown != 3*time.Minute {
		t.Fatalf("timeout cooldown = %s, want 3m", timeoutCooldown)
	}
	if failScoreDecay != 10*time.Minute {
		t.Fatalf("failure score decay = %s, want 10m", failScoreDecay)
	}
}

func TestTimedOutAccountIsNotReselectedDuringCooldown(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if privateAccountFromRequest(r) == "alice" {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	})
	defer f.engine.waitHeartbeats()
	f.pool.Keys[0].AccountID = "alice"
	f.save(t)

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusGatewayTimeout, body)
	f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	alice := f.engine.states["alice"]
	until := time.Until(alice.CooldownUntil)
	score := alice.failScore
	f.engine.mu.Unlock()
	if until <= 2*time.Minute || until > timeoutCooldown+time.Second {
		t.Fatalf("timeout cooldown = %s, want about 3m", until)
	}
	if score != 1 {
		t.Fatalf("timeout score = %d, want 1", score)
	}

	// Even the key bound to the account must not pick it during the 3 minutes.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusTooManyRequests, body)

	// Once the cooldown expires, the account is eligible again.
	f.engine.mu.Lock()
	alice.CooldownUntil = time.Now().Add(-time.Second)
	f.engine.mu.Unlock()
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	// Alice still times out, but the point is that it was selected again.
	expectStatus(t, code, http.StatusGatewayTimeout, body)
}

func TestTimeoutRetryUsesHighestPriorityAccount(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		if id != "mid" {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}, []string{"low", "mid", "high"})
	defer f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	// A smaller priority value ranks higher. high(0) times out, then mid(5) succeeds.
	f.pool.Accounts[0].Priority = 10
	f.pool.Accounts[1].Priority = 5
	f.pool.Accounts[2].Priority = 0
	f.engine.mu.Unlock()
	f.save(t)

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusOK, body)
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if strings.Join(got, ",") != "high,mid" {
		t.Fatalf("attempt accounts = %v, want high,mid", got)
	}
}

func TestGatewayTimeoutReturnsErrorAfterFiveRetries(t *testing.T) {
	ids := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"}
	var mu sync.Mutex
	var calls []string
	f := newGatewayAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := privateAccountFromRequest(r)
		mu.Lock()
		calls = append(calls, id)
		mu.Unlock()
		w.WriteHeader(http.StatusGatewayTimeout)
		io.WriteString(w, `{"error":{"message":"timeout","code":504}}`)
	}, ids)

	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusGatewayTimeout, body)
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if strings.Join(got, ",") != "a1,a2,a3,a4,a5,a6" {
		t.Fatalf("attempt accounts = %v, want one initial attempt plus five retries", got)
	}
	f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	for _, id := range []string{"a1", "a2", "a3", "a4", "a5", "a6"} {
		if score := f.engine.states[id].failScore; score != 1 {
			t.Fatalf("timed-out account %s score = %d, want 1", id, score)
		}
	}
	if score := f.engine.states["a7"].failScore; score != 0 {
		t.Fatalf("unused account acquired a failure score: %d", score)
	}
}

func TestConsecutiveHeartbeatFailuresMarkLoginFailed(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var probes atomic.Int32
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/heartbeat" {
			probes.Add(1)
			if fail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusGatewayTimeout)
	})
	f.engine.mu.Lock()
	state := f.engine.states["alice"]
	f.engine.mu.Unlock()
	trigger := func() {
		f.engine.triggerTimeoutHeartbeat(state)
		f.engine.waitHeartbeats()
	}
	failedAccount := func() (Account, bool) {
		p, err := f.engine.Store.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range p.Accounts {
			if a.ID == "alice" {
				return a, true
			}
		}
		return Account{}, false
	}

	for range 4 {
		trigger()
	}
	f.engine.mu.Lock()
	failures, errText := state.heartbeat.failures, state.heartbeat.err
	f.engine.mu.Unlock()
	if failures != 4 || errText == "" {
		t.Fatalf("failures=%d err=%q, want four consecutive failures", failures, errText)
	}
	account, _ := failedAccount()
	if !account.Enabled || account.LoginStatus == accountLoginFailed {
		t.Fatalf("account failed before the fifth probe: %+v", account)
	}
	f.engine.mu.Lock()
	if state.failScore != 4 || !state.readyFor(account) {
		t.Fatalf("failed probes should add scores without pausing the account: score=%d ready=%v", state.failScore, state.readyFor(account))
	}
	f.engine.mu.Unlock()

	fail.Store(false)
	trigger()
	f.engine.mu.Lock()
	failures, score := state.heartbeat.failures, state.failScore
	f.engine.mu.Unlock()
	if failures != 0 || score != 4 {
		t.Fatalf("successful heartbeat should reset only the failure streak: failures=%d score=%d", failures, score)
	}

	fail.Store(true)
	for range 4 {
		trigger()
	}
	account, _ = failedAccount()
	if !account.Enabled || account.LoginStatus == accountLoginFailed {
		t.Fatalf("account failed before the new fifth consecutive probe: %+v", account)
	}
	trigger()
	f.engine.mu.Lock()
	if state.failScore != 9 {
		t.Fatalf("each failed probe should add one score: score=%d, want 9", state.failScore)
	}
	f.engine.mu.Unlock()
	account, _ = failedAccount()
	if account.Enabled || account.LoginStatus != accountLoginFailed || !strings.Contains(account.LoginError, "心跳") {
		t.Fatalf("fifth consecutive failure did not mark the login failed: %+v", account)
	}
	if probes.Load() != 10 {
		t.Fatalf("probe count = %d, want 10", probes.Load())
	}
}
