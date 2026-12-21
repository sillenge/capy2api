package pool

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testJamAccount(t *testing.T, handler http.HandlerFunc) *accountServer {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c := &capyClient{appBase: s.URL, http: s.Client(), jwt: "fixture", jwtExpiry: time.Now().Add(time.Minute), authOrg: "test"}
	return &accountServer{capy: c, timeout: time.Second, hub: newAccountToolHub(), scopes: map[string]privateToolScope{}}
}

func TestJamCommittedAnswerPaginationAndUsage(t *testing.T) {
	a := testJamAccount(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/events") {
			io.WriteString(w, `{"status":"active","runStatus":"done"}`)
			return
		}
		if r.URL.Query().Get("cursor") == "next+page" {
			io.WriteString(w, `{"items":[{"id":"1","kind":"assistant","state":"committed","payload":{"usage":{"outputTokens":2}}},{"id":"2","kind":"assistant","state":"committed","payload":{"blocks":[{"type":"text","text":"answer"},{"type":"text","text":"!"}],"usage":{"inputTokens":15,"outputTokens":6}}}]}`)
			return
		}
		io.WriteString(w, `{"items":[{"id":"0","kind":"assistant","state":"pending","payload":{"blocks":[{"type":"tool_use","toolName":"message_user","args":{"text":"draft"}}]}},{"id":"1","kind":"assistant","state":"committed","payload":{"blocks":[{"type":"tool_use","toolName":"message_user","args":{"state":"progress","text":"working"}}],"usage":{"inputTokens":6,"outputTokens":2}}}],"cursor":"next+page"}`)
	})
	got, err := a.follow(t.Context(), "jam_test", "test", privateToolScope{}, nil, nil)
	if err != nil || got.text != "answer!" || got.usage.responseObject()["total_tokens"] != 23 {
		t.Fatalf("result %+v, error %v", got, err)
	}
}

func TestJamTimeoutAndFailureAreNotCompletions(t *testing.T) {
	for _, tc := range []struct {
		name, events, jam string
		status            int
	}{
		{"timeout", `{"items":[]}`, `{"runStatus":"working"}`, 504},
		{"failed", `{"items":[]}`, `{"runStatus":"failed"}`, 502},
		{"event", `{"items":[{"kind":"error","payload":{"message":"private"}}]}`, `{"runStatus":"working"}`, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testJamAccount(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/events") {
					io.WriteString(w, tc.events)
					return
				}
				io.WriteString(w, tc.jam)
			})
			a.timeout = 250 * time.Millisecond
			_, err := a.follow(t.Context(), "jam_test", "test", privateToolScope{}, nil, nil)
			if err == nil || errors.Is(err, context.DeadlineExceeded) != (tc.status == 504) {
				t.Fatalf("unexpected error: %v", err)
			}
			w := httptest.NewRecorder()
			a.upstreamError(w, nil, err)
			if w.Code != tc.status || strings.Contains(w.Body.String(), "private") {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestSSETimeoutRecordedAsFailure(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		newAccountSSE(w, "test", 0, "fixture").writeError(chatErrorPayload(504, "timeout", ""))
	})
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[],"stream":true}`))
	req.Header.Set("Authorization", "Bearer first")
	w := httptest.NewRecorder()
	f.gateway.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"code":504`) || !strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatal(w.Body.String())
	}
	_, rows, _, err := f.engine.Store.db.usageReport(t.Context(), time.Time{}, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].Status != 504 || rows[0].FirstTokenMS != nil {
		t.Fatalf("%+v %v", rows, err)
	}
	f.engine.waitHeartbeats()
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	state := f.engine.states[rows[0].AccountID]
	if state.failScore != 1 {
		t.Fatalf("SSE timeout score = %d, want 1", state.failScore)
	}
	if until := time.Until(state.CooldownUntil); until <= 2*time.Minute || until > timeoutCooldown+time.Second {
		t.Fatalf("SSE timeout cooldown = %s, want about %s", until, timeoutCooldown)
	}
}

func TestRegionUnsupportedDoesNotCoolDownAccount(t *testing.T) {
	// In production a committed error and runStatus=failed can arrive together.
	// The event should win, and neither JSON nor SSE should penalize the next request.
	a := testJamAccount(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			io.WriteString(w, `{"items":[{"kind":"message","state":"failed"},{"kind":"error","state":"committed","payload":{"code":"region_unsupported","message":"private"}}]}`)
			return
		}
		io.WriteString(w, `{"runStatus":"failed"}`)
	})
	_, err := a.follow(t.Context(), "jam_test", "test", privateToolScope{}, nil, nil)
	var ce *capyError
	if !errors.As(err, &ce) || ce.Code != regionUnsupported || ce.Status != http.StatusBadRequest {
		t.Fatalf("unexpected failure: %v", err)
	}
	for _, stream := range []bool{false, true} {
		f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
			var s *accountSSE
			if stream {
				s = newAccountSSE(w, "test", 0, "fixture")
			}
			a.upstreamError(w, s, err)
		})
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
		req.Header.Set("Authorization", "Bearer first")
		w := httptest.NewRecorder()
		f.gateway.ServeHTTP(w, req)
		body := w.Body.String()
		if !strings.Contains(body, `"upstream_code":"region_unsupported"`) || !strings.Contains(body, `"code":400`) || strings.Contains(body, "private") {
			t.Fatal(body)
		}
		if stream {
			if w.Code != 200 || !strings.Contains(body, "[DONE]") {
				t.Fatal(w.Code, body)
			}
		} else if w.Code != 400 {
			t.Fatal(w.Code, body)
		}
		_, rows, _, e := f.engine.Store.db.usageReport(t.Context(), time.Time{}, 1, 0)
		if e != nil || len(rows) != 1 || rows[0].Status != 400 || !f.engine.states[rows[0].AccountID].CooldownUntil.IsZero() {
			t.Fatalf("bad status or cooldown: %+v %v", rows, e)
		}
	}
}

func TestEventCursorWithoutIDs(t *testing.T) {
	var seq int64
	base := []capyEvent{{Kind: "assistant", Seq: &seq}, {Kind: "assistant"}, {Kind: "assistant", ID: "0", State: "pending"}}
	cursor := eventCursorSet(base)
	if !cursor[base[0].cursorKey(4)] || !cursor[base[1].cursorKey(1)] || cursor[base[2].cursorKey(2)] || cursor[base[1].cursorKey(3)] {
		t.Fatalf("unexpected cursor: %v", cursor)
	}
}
