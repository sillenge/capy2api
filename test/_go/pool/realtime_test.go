package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRealtimeMessageFragments(t *testing.T) {
	var m realtimeMessage
	for _, tc := range []struct {
		e    realtimeEvent
		want string
	}{
		{realtimeEvent{Type: "tool-input-start", ID: "a", Name: "message_user"}, ""},
		{realtimeEvent{Type: "tool-input-delta", ID: "b", Name: "file_read", Text: `{"text":"private"}`}, ""},
		{realtimeEvent{Type: "tool-input-delta", ID: "a", Text: `{"text":"答`}, "答"},
		{realtimeEvent{Type: "tool-input-delta", ID: "a", Text: `\n\ud83d`}, ""},
		{realtimeEvent{Type: "tool-input-delta", ID: "a", Text: `\ude03\"`}, "答\n😃\""},
		{realtimeEvent{Type: "tool-call", Name: "message_user", Input: json.RawMessage(`{"text":"done"}`)}, "done"},
		{realtimeEvent{Type: "tool-call", Name: "message_user", Input: json.RawMessage(`"{\"text\":\"end\"}"`)}, "end"},
	} {
		if got := m.parse(tc.e); got.text != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.e.Type, got.text, tc.want)
		}
	}
}

func TestRealtimeCancelClosesIdleConnection(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	subscribed := make(chan struct{})
	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for range 2 {
			if _, _, err = conn.ReadMessage(); err != nil {
				t.Error(err)
				return
			}
		}
		close(subscribed)
		if _, _, err = conn.ReadMessage(); err != nil {
			close(closed)
		}
	}))
	defer server.Close()
	client := &capyClient{appBase: server.URL, jwt: "fixture", jwtExpiry: time.Now().Add(time.Minute)}
	t.Setenv("CAPY_REALTIME_URL", "")
	if client.streamJam(t.Context(), "jam_test") != nil {
		t.Fatal("custom API must not automatically use production realtime")
	}
	t.Setenv("CAPY_REALTIME_URL", "ws"+strings.TrimPrefix(server.URL, "http"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deltas := client.streamJam(ctx, "jam_test")
	select {
	case <-subscribed:
	case <-time.After(2 * time.Second):
		t.Fatal("no subscription")
	}
	cancel()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("idle socket still open after cancellation")
	}
	select {
	case _, ok := <-deltas:
		if ok {
			t.Fatal("unexpected delta")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reader not released")
	}
}
