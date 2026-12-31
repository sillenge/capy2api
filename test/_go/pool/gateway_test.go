package pool

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type gatewayFixture struct {
	engine  *Engine
	gateway *gatewayHandler
	pool    Pool
	dir     string
	server  *httptest.Server
}

func testHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
func newGateway(t *testing.T, handler http.HandlerFunc) *gatewayFixture {
	return newGatewayAccounts(t, handler, []string{"alice", "bob"})
}
func newGatewayAccounts(t *testing.T, handler http.HandlerFunc, accountIDs []string) *gatewayFixture {
	t.Helper()
	f := &gatewayFixture{dir: t.TempDir(), pool: Pool{Version: 1, Accounts: []Account{}, Keys: []Key{}}}
	for _, id := range accountIDs {
		f.pool.Accounts = append(f.pool.Accounts, Account{ID: id, Groups: []string{"friends"}, Enabled: true, MaxConcurrency: 2, Revision: 1})
	}
	for _, id := range []string{"first", "second"} {
		f.pool.Keys = append(f.pool.Keys, Key{ID: id, Hash: testHash(id), Enabled: true, Group: "friends", MaxConcurrency: 20, RPM: 1000})
	}
	f.engine = newEngine(&Store{db: testState(t, f.dir)}, time.Second)
	f.save(t)
	f.gateway = &gatewayHandler{engine: f.engine, models: newModelCatalog(nil, nil)}
	for _, account := range f.pool.Accounts {
		dir, err := os.MkdirTemp("", "capy-test-")
		if err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(dir, "adapter.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		id := account.ID
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Account", id)
			w.Header().Set("Content-Type", "application/json")
			if handler != nil {
				handler(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"account": id})
		})}
		go server.Serve(listener)
		t.Cleanup(func() { server.Close(); os.RemoveAll(dir) })
		f.engine.states[id] = &State{ID: id, Socket: socket, Secret: "private-" + id, Epoch: "epoch-" + id, Ready: true, Revision: 1, heartbeat: heartbeatState{checkedAt: time.Now()}}
	}
	f.server = httptest.NewServer(f.gateway)
	t.Cleanup(func() { f.server.Close(); f.engine.transport.CloseIdleConnections() })
	return f
}
func (f *gatewayFixture) save(t *testing.T) {
	t.Helper()
	if err := putState(f.engine.Store.db, "", poolDoc, f.pool); err != nil {
		t.Fatal(err)
	}
}
func (f *gatewayFixture) request(t *testing.T, key, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(data)
}
func expectStatus(t *testing.T, got, want int, body string) {
	t.Helper()
	if got != want {
		t.Fatalf("status %d, want %d, body %s", got, want, body)
	}
}

func TestGatewayAuthenticationAndRoutes(t *testing.T) {
	f := newGateway(t, nil)
	for _, tc := range []struct {
		key, method, path, body string
		status                  int
	}{
		{"", "GET", "/v1", "", 401},
		{"first", "GET", "/", "", 200},
		{"first", "GET", "/v1", "", 200},
		{"first", "GET", "/v1/", "", 200},
		{"", "GET", "/health", "", 401},
		{"bad", "GET", "/v1/models", "", 401},
		{"first", "GET", "/health", "", 200},
		{"first", "GET", "/v1/models", "", 200},
		{"first", "GET", "/models", "", 200},
		{"first", "POST", "/chat/completions", `{"messages":[]}`, 200},
		{"first", "POST", "/v1/chat/completions", `{"messages":null}`, 400},
		{"first", "POST", "/v1/chat/completions", `oops`, 400},
		{"first", "POST", "/exec", `{}`, 404},
		{"", "OPTIONS", "/v1/models", "", 204},
	} {
		t.Run(tc.method+tc.path+tc.key+tc.body, func(t *testing.T) {
			code, body := f.request(t, tc.key, tc.method, tc.path, tc.body)
			expectStatus(t, code, tc.status, body)
		})
	}
	req := httptest.NewRequest("GET", "/health", nil)
	req.Header.Set("x-api-key", "first")
	w := httptest.NewRecorder()
	f.gateway.ServeHTTP(w, req)
	expectStatus(t, w.Code, 200, w.Body.String())
}
func TestGatewayAccountAndHeaderIsolation(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer private-alice" {
			t.Errorf("private auth %q", got)
		}
		if r.Header.Get("x-api-key") != "" || r.Header.Get("x-capy-exec") != "" {
			t.Error("client headers forwarded")
		}
		w.Header().Set("Set-Cookie", "secret=private")
		io.WriteString(w, `{"ok":true}`)
	})
	f.pool.Keys[0].AccountID = "alice"
	f.save(t)
	for range 4 {
		req, _ := http.NewRequest("POST", f.server.URL+"/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
		req.Header.Set("Authorization", "Bearer first")
		req.Header.Set("x-api-key", "client-secret")
		req.Header.Set("x-capy-exec", "server")
		res, err := f.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || res.Header.Get("Set-Cookie") != "" {
			t.Fatalf("response headers %v status %d", res.Header, res.StatusCode)
		}
	}
	f.pool.Keys[0].AccountID = ""
	f.pool.Keys[0].Group = "unavailable"
	f.save(t)
	code, body := f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 503, body)
}
func TestGatewayConfigReloadAndRevocation(t *testing.T) {
	f := newGateway(t, nil)
	code, body := f.request(t, "first", "GET", "/health", "")
	expectStatus(t, code, 200, body)
	if _, err := f.engine.Store.db.Exec(`UPDATE state_documents SET payload = ?, version = version + 1 WHERE scope = '' AND name = ?`, []byte("broken"), poolDoc); err != nil {
		t.Fatal(err)
	}
	code, body = f.request(t, "first", "GET", "/health", "")
	expectStatus(t, code, 503, body)
	f.save(t)
	code, body = f.request(t, "first", "GET", "/health", "")
	expectStatus(t, code, 200, body)
	f.pool.Keys[0].Enabled = false
	f.save(t)
	code, body = f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 401, body)
}

type gatedBody struct {
	started chan struct{}
	gate    chan struct{}
	reader  io.Reader
	once    sync.Once
}

func (b *gatedBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started); <-b.gate })
	return b.reader.Read(p)
}
func (b *gatedBody) Close() error { return nil }
func TestGatewayRevocationDuringUpload(t *testing.T) {
	f := newGateway(t, nil)
	body := &gatedBody{started: make(chan struct{}), gate: make(chan struct{}), reader: strings.NewReader(`{"messages":[]}`)}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Body = body
	req.Header.Set("Authorization", "Bearer first")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.gateway.ServeHTTP(w, req) }()
	<-body.started
	f.pool.Keys[0].Enabled = false
	f.save(t)
	close(body.gate)
	<-done
	expectStatus(t, w.Code, 401, w.Body.String())
}
func TestGatewayBodyAndResponseLimits(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		io.CopyN(w, zeroReader{}, responseLimit+1)
	})
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", strings.Repeat("x", bodyLimit+1))
	expectStatus(t, code, 413, body)
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 502, body)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
func TestGatewayConcurrentAccountLimits(t *testing.T) {
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		io.WriteString(w, `{}`)
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
			expectStatus(t, code, 200, body)
		}()
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("accounts did not accept requests")
		}
	}
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 429, body)
	f.engine.mu.Lock()
	for _, s := range f.engine.states {
		if s.Active != 2 {
			t.Errorf("active %d", s.Active)
		}
	}
	f.engine.mu.Unlock()
	close(release)
	wg.Wait()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	for _, s := range f.engine.states {
		if s.Active != 0 {
			t.Errorf("leaked account slot %d", s.Active)
		}
	}
	if f.engine.usage[testHash("first")].Active != 0 {
		t.Error("leaked key slot")
	}
}
func TestSchedulerKeyLimitsAndPriority(t *testing.T) {
	f := newGateway(t, nil)
	p, err := f.engine.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	p.Accounts[0].Priority = 10
	k := p.Keys[0]
	k.MaxConcurrency = 1
	k.RPM = 1
	l, status, _, _ := f.engine.acquire(p, k, chatBody{})
	if status != 0 {
		t.Fatal(status)
	}
	if l.state.ID != "bob" {
		t.Fatal("priority ignored")
	}
	_, status, _, _ = f.engine.acquire(p, k, chatBody{})
	if status != 429 {
		t.Fatal("key concurrency ignored")
	}
	l.release()
	l.release()
	_, status, _, _ = f.engine.acquire(p, k, chatBody{})
	if status != 429 {
		t.Fatal("rpm ignored")
	}
	f.engine.mu.Lock()
	f.engine.usage[k.Hash].Window = time.Now().Add(-2 * time.Minute)
	f.engine.mu.Unlock()
	l, status, _, _ = f.engine.acquire(p, k, chatBody{})
	if status != 0 {
		t.Fatal("rpm window did not reset")
	}
	l.release()
}
func TestSchedulerHeartbeatDoesNotCancelExistingLease(t *testing.T) {
	f := newGateway(t, nil)
	p, err := f.engine.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	k := p.Keys[0]
	bound := k
	bound.AccountID = "alice"
	original, status, _, _ := f.engine.acquire(p, bound, chatBody{})
	if status != 0 {
		t.Fatal(status)
	}
	defer original.release()
	f.engine.mu.Lock()
	f.engine.states["alice"].heartbeat.err = "unhealthy"
	f.engine.states["alice"].addFailScore(time.Now())
	f.engine.mu.Unlock()
	// A scored account is still callable; the bound key keeps using it.
	degraded, status, _, _ := f.engine.acquire(p, bound, chatBody{})
	if status != 0 || degraded.state.ID != "alice" {
		t.Fatalf("bound key rejected or rerouted after heartbeat failure: status=%d account=%v", status, degraded.state)
	}
	degraded.release()
	fallback, status, _, _ := f.engine.acquire(p, k, chatBody{})
	if status != 0 || fallback.state.ID != "bob" {
		t.Fatal("shared key did not prefer the zero-score account", status)
	}
	defer fallback.release()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	if original.state.Active != 1 || original.state.Stopping {
		t.Fatal("existing lease was stopped")
	}
}

func TestSchedulerUpdatesExistingKeysConcurrency(t *testing.T) {
	f := newGateway(t, nil)
	p, _ := f.engine.Store.Load()
	k, _ := p.authenticate("first")
	original, status, _, _ := f.engine.acquire(p, k, chatBody{})
	if status != 0 {
		t.Fatal(status)
	}
	defer original.release()
	f.pool.Keys[0].MaxConcurrency = 1
	f.save(t)
	code, body := f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 200, body)
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 429, body)
	f.pool.Keys[0].MaxConcurrency = 2
	f.save(t)
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 200, body)
}

func TestGatewayCooldowns(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(status)
				io.WriteString(w, `{}`)
			})
			f.pool.Keys[0].AccountID = "alice"
			f.save(t)
			code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
			expectStatus(t, code, status, body)
			code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
			expectStatus(t, code, 429, body)
			f.engine.mu.Lock()
			until := f.engine.states["alice"].CooldownUntil
			f.engine.mu.Unlock()
			if time.Until(until) < 599*time.Second {
				t.Fatal("Retry-After ignored")
			}
		})
	}
}
func TestGatewayClientCancellationReleasesLease(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		name := "before response headers"
		if streaming {
			name = "after first SSE frame"
		}
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{})
			canceled := make(chan struct{})
			const frame = `data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}`
			f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, frame+"\n\n")
					http.NewResponseController(w).Flush()
				}
				close(entered)
				<-r.Context().Done()
				close(canceled)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", strings.NewReader(`{"messages":[],"stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer first")
			if streaming {
				res, err := f.server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				line, err := bufio.NewReader(res.Body).ReadString('\n')
				if err != nil || line != frame+"\n" {
					t.Fatalf("first SSE frame %q: %v", line, err)
				}
			} else {
				go func() {
					if res, err := f.server.Client().Do(req); err == nil {
						res.Body.Close()
					}
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("request did not reach account adapter")
				}
			}
			cancel()
			select {
			case <-canceled:
			case <-time.After(5 * time.Second):
				t.Fatal("account adapter request not canceled")
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				f.engine.mu.Lock()
				active := f.engine.usage[testHash("first")].Active
				for _, state := range f.engine.states {
					active += state.Active
					if !state.CooldownUntil.IsZero() {
						t.Error("client cancellation cooled down account")
					}
				}
				f.engine.mu.Unlock()
				if active == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("lease leaked after disconnect")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}
func TestGatewayUnixConnectionIsolation(t *testing.T) {
	f := newGateway(t, nil)
	seen := map[string]bool{}
	for range 8 {
		code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
		expectStatus(t, code, 200, body)
		seen[body] = true
	}
	if len(seen) != 2 {
		t.Fatalf("connections crossed account boundaries %v", seen)
	}
}
func TestGatewayToolAffinity(t *testing.T) {
	var sequence atomic.Int64
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		id := "call_" + string(rune('a'+sequence.Add(1)))
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"tool_calls": []any{map[string]string{"id": id}}}}}})
	})
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 200, body)
	f.engine.mu.Lock()
	o := f.engine.owners["call_b"]
	f.engine.mu.Unlock()
	if o.AccountID == "" {
		t.Fatal("tool not registered")
	}
	toolBody := `{"messages":[{"role":"tool","tool_call_id":"call_b"}]}`
	// Another key may continue the same tool call.
	code, body = f.request(t, "second", "POST", "/v1/chat/completions", toolBody)
	expectStatus(t, code, 200, body)
	// The original key still works too.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", toolBody)
	expectStatus(t, code, 200, body)
	f.engine.mu.Lock()
	f.engine.states[o.AccountID].Epoch = "restarted"
	f.engine.mu.Unlock()
	// A restarted account must not block the conversation.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", toolBody)
	expectStatus(t, code, 200, body)
	// Unknown tool IDs fall back to a normal request instead of failing.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[{"role":"tool","tool_call_id":"missing"}]}`)
	expectStatus(t, code, 200, body)
}
func TestForwardSSEFrames(t *testing.T) {
	input := "event: message\r\ndata: {\r\ndata: \"choices\": []}\r\n\r\ndata: [DONE]\r\n\r\n"
	var observed [][]byte
	w := httptest.NewRecorder()
	err := forwardSSE(w, bytes.NewBufferString(input), func(data []byte) error { observed = append(observed, bytes.Clone(data)); return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(observed) != 3 || !json.Valid(observed[0]) || !strings.Contains(w.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("frames %q output %q", observed, w.Body.String())
	}
}
func TestStreamToolIDsAndErrors(t *testing.T) {
	f := newGateway(t, nil)
	p, _ := f.engine.Store.Load()
	first, _, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
	defer first.release()
	second, _, _, _ := f.engine.acquire(p, p.Keys[1], chatBody{})
	defer second.release()
	a, b := first.inspector(), second.inspector()
	prefix := []byte(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_"}]}}]}`)
	if err := a(prefix); err != nil {
		t.Fatal(err)
	}
	if err := b(prefix); err != nil {
		t.Fatal("partial IDs falsely collided", err)
	}
	if err := a([]byte(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"alice"}]},"finish_reason":"tool_calls"}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := b([]byte(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"bob"}]},"finish_reason":"tool_calls"}]}`)); err != nil {
		t.Fatal(err)
	}
	if len(f.engine.owners) != 2 || f.engine.owners["call_alice"].Hash != first.key.Hash {
		t.Fatal("incorrect completed IDs", f.engine.owners)
	}
	if err := second.rememberTools([]string{"call_alice"}); err == nil {
		t.Fatal("true collision accepted")
	}
	if err := a([]byte(`{"error":{"type":"authentication_error"}}`)); err != nil {
		t.Fatal(err)
	}
	if time.Until(first.state.CooldownUntil) < 4*time.Minute {
		t.Fatal("SSE auth failure did not cool down account")
	}
	if err := a([]byte("malformed")); err == nil {
		t.Fatal("malformed JSON accepted")
	}
}
func TestGatewayStreamingTools(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_"}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"stream"}]},"finish_reason":"tool_calls"}]}`,
			`[DONE]`,
		} {
			io.WriteString(w, "data: "+frame+"\r\n\r\n")
			w.(http.Flusher).Flush()
		}
	})
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[],"stream":true}`)
	expectStatus(t, code, 200, body)
	if !strings.Contains(body, "[DONE]") {
		t.Fatal("stream truncated")
	}
	f.engine.mu.Lock()
	o, ok := f.engine.owners["call_stream"]
	f.engine.mu.Unlock()
	if !ok || o.Hash != testHash("first") {
		t.Fatal("stream tool not registered")
	}
}

func TestGatewayTransportFailureCooldown(t *testing.T) {
	f := newGateway(t, nil)
	f.pool.Keys[0].AccountID = "alice"
	f.save(t)
	f.engine.states["alice"].Socket = filepath.Join(f.dir, "missing.sock")
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 502, body)
	f.engine.mu.Lock()
	s := f.engine.states["alice"]
	active, cooldown := s.Active, time.Until(s.CooldownUntil)
	keyActive := f.engine.usage[testHash("first")].Active
	f.engine.mu.Unlock()
	if active != 0 || keyActive != 0 || cooldown < 9*time.Second {
		t.Fatalf("transport failure left active=%d keyActive=%d cooldown=%s", active, keyActive, cooldown)
	}
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, 429, body)
}

func TestGatewayLiveAccountScope(t *testing.T) {
	f := newGateway(t, nil)
	for i := range f.pool.Accounts {
		f.pool.Accounts[i].Groups = []string{"private"}
	}
	f.save(t)
	code, body := f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 503, body)
	f.pool.Accounts[0].Groups = []string{"friends"}
	f.save(t)
	code, body = f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 200, body)
	f.pool.Accounts[0].Enabled = false
	f.save(t)
	code, body = f.request(t, "first", "GET", "/models", "")
	expectStatus(t, code, 503, body)
}

func TestToolAffinityBusyAndMixedAccounts(t *testing.T) {
	f := newGateway(t, nil)
	p, _ := f.engine.Store.Load()
	first, _, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
	defer first.release()
	second, _, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
	defer second.release()
	if first.state.ID == second.state.ID {
		t.Fatal("expected load balancing between accounts")
	}
	first.rememberTools([]string{"call_a"})
	second.rememberTools([]string{"call_b"})
	f.engine.mu.Lock()
	first.state.Active = 2
	f.engine.mu.Unlock()
	// The preferred account is full, so the conversation continues on another.
	code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[{"role":"tool","tool_call_id":"call_a"}]}`)
	expectStatus(t, code, 200, body)
	// Tool results from different accounts no longer force a rejection.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[{"role":"tool","tool_call_id":"call_a"},{"role":"tool","tool_call_id":"call_b"}]}`)
	expectStatus(t, code, 200, body)
	// Unknown tool IDs also fall back to normal routing.
	code, body = f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[{"role":"tool","tool_call_id":"missing"}]}`)
	expectStatus(t, code, 200, body)
	f.engine.mu.Lock()
	first.state.Active = 1
	f.engine.mu.Unlock()
}

func TestSSEToolRegistrationAtEOF(t *testing.T) {
	for _, ending := range []string{"", "\n", "\n\n"} {
		t.Run("ending-"+strconv.Itoa(len(ending)), func(t *testing.T) {
			f := newGateway(t, nil)
			p, _ := f.engine.Store.Load()
			l, _, _, _ := f.engine.acquire(p, p.Keys[0], chatBody{})
			defer l.release()
			input := `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_eof"}]}}]}` + ending
			if err := forwardSSE(httptest.NewRecorder(), strings.NewReader(input), l.inspector(), nil); err != nil {
				t.Fatal(err)
			}
			if _, ok := f.engine.owners["call_eof"]; !ok {
				t.Fatal("final unterminated event did not register tool")
			}
		})
	}
}

func TestSweepPreservesActiveUsage(t *testing.T) {
	f := newGateway(t, nil)
	f.engine.owners["expired"] = owner{Expires: time.Now().Add(-time.Second)}
	f.engine.owners["live"] = owner{Expires: time.Now().Add(time.Hour)}
	f.engine.usage["expired"] = &usage{Window: time.Now().Add(-2 * time.Minute)}
	f.engine.usage["active"] = &usage{Active: 1, Window: time.Now().Add(-2 * time.Minute)}
	f.engine.Sweep()
	if len(f.engine.owners) != 1 || len(f.engine.usage) != 1 || f.engine.usage["active"] == nil {
		t.Fatal("incorrect sweep result")
	}
}

func TestGatewayUsageCapturesMetadataTrailerAfterStreamEOF(t *testing.T) {
	input, output, cached := 100, 25, 10
	metadata, err := json.Marshal(requestMetadata{
		tokenUsage: tokenUsage{InputTokens: &input, OutputTokens: &output, CachedInputTokens: &cached},
		Routes:     []proxyRouteUse{{ID: "px-test", Name: "Proxy Test", EgressIP: "203.0.113.7", Attempts: 2, Failures: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Add("Trailer", usageTrailer)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(5 * time.Millisecond)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		w.Header().Set(usageTrailer, string(metadata))
	})

	body := `{"model":"fixture/test-model","messages":[{"role":"user","content":"hello"}],"stream":true}`
	request, err := http.NewRequest(http.MethodPost, f.server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer first")
	response, err := f.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()

	_, rows, _, err := f.engine.Store.db.usageReport(t.Context(), time.Time{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("usage log rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Status != http.StatusOK || row.InputTokens == nil || *row.InputTokens != input || row.OutputTokens == nil || *row.OutputTokens != output || row.CachedInputTokens == nil || *row.CachedInputTokens != cached {
		t.Fatalf("request/token telemetry was not captured: %+v", row)
	}
	if row.FirstTokenMS == nil || len(row.Routes) != 1 || row.Routes[0].ID != "px-test" || row.Routes[0].EgressIP != "203.0.113.7" {
		t.Fatalf("stream timing or route metadata was not captured: %+v", row)
	}
}

func TestGatewayKeepsNonStreamingErrorStatus(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":null,"type":"invalid_request_error"}}`)
	})
	for range 3 {
		code, body := f.request(t, "first", "POST", "/v1/chat/completions", `{"messages":[]}`)
		expectStatus(t, code, 400, body)
	}
}
