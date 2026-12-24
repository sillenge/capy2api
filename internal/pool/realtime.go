package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const defaultRealtimeURL = "wss://realtime-production.cloud.capy.ai/realtime"

type realtimeDelta struct{ kind, text string }

type realtimeEvent struct {
	Type, ID, Name, Text string
	Input                json.RawMessage
}

type realtimeFrame struct {
	Type, JamID string
	Delta       struct {
		Type  string
		Event realtimeEvent
	}
}

// Realtime is optional: failures only close the delta channel. Never send a
// custom deployment's account token to the production realtime gateway.
func (c *capyClient) streamJam(ctx context.Context, jamID string) <-chan realtimeDelta {
	endpoint := os.Getenv("CAPY_REALTIME_URL")
	if endpoint == "" {
		if c.appBase != defaultAppBase {
			return nil
		}
		endpoint = defaultRealtimeURL
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || (u.Scheme != "wss" && !(u.Scheme == "ws" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil
	}
	out := make(chan realtimeDelta, 32)
	go func() {
		defer close(out)
		c.readRealtime(ctx, endpoint, jamID, out)
	}()
	return out
}

func (c *capyClient) readRealtime(ctx context.Context, endpoint, jamID string, out chan<- realtimeDelta) {
	dialer := websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 10 * time.Second}
	dialStarted := time.Now()
	conn, resp, err := dialer.DialContext(ctx, endpoint, http.Header{"Origin": {"https://capy.ai"}})
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return
	}
	defer conn.Close()
	connected := time.Since(dialStarted).Milliseconds()
	telemetryFromContext(ctx).update(func(m *attemptMetrics) { m.WSConnectedMS = &connected })
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	subscribe := func(renew bool) bool {
		token, err := c.jwtToken(ctx, renew)
		if err != nil || token == "" {
			return false
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return conn.WriteJSON(map[string]string{"type": "auth", "token": token}) == nil &&
			conn.WriteJSON(map[string]any{"type": "subscribe", "scopes": []string{"jam:" + jamID}}) == nil
	}
	if !subscribe(false) {
		return
	}
	go func() {
		ticker := time.NewTicker(45 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !subscribe(true) {
					cancel()
					return
				}
			}
		}
	}()
	var message realtimeMessage
	for {
		var frame realtimeFrame
		if conn.ReadJSON(&frame) != nil || frame.Type == "error" {
			return
		}
		if frame.Type != "delta" || (frame.JamID != "" && frame.JamID != jamID) || frame.Delta.Type != "llm-event" {
			continue
		}
		delta := message.parse(frame.Delta.Event)
		if frame.Delta.Event.Type == "tool-call" {
			if delta.text != "" {
				delta.kind = "message_final"
			} else {
				delta.kind = "tool_ready"
			}
		} else if delta.text == "" {
			continue
		}
		select {
		case out <- delta:
		case <-ctx.Done():
			return
		}
	}
}

// Only message_user is visible text. Other tool input remains private until
// the HTTP events have been checked against the caller's declared tool scope.
type realtimeMessage struct {
	id       string
	input    strings.Builder
	overflow bool
}

func (m *realtimeMessage) parse(e realtimeEvent) realtimeDelta {
	switch e.Type {
	case "text-delta", "reasoning-delta":
		return realtimeDelta{e.Type, e.Text}
	case "tool-input-start":
		if e.Name == "message_user" {
			*m = realtimeMessage{id: e.ID}
		}
	case "tool-input-delta":
		if e.Name == "message_user" && m.id != e.ID {
			*m = realtimeMessage{id: e.ID}
		}
		if e.ID != "" && e.ID == m.id && (e.Name == "" || e.Name == "message_user") {
			// After an oversized fragment wait for the canonical tool-call; never
			// splice later input onto a truncated prefix.
			if m.overflow || m.input.Len()+len(e.Text) > 64<<10 {
				m.overflow = true
				return realtimeDelta{}
			}
			m.input.WriteString(e.Text)
			return realtimeDelta{"message_user", partialMessage(m.input.String())}
		}
	case "tool-call":
		if e.Name == "message_user" {
			var args struct{ State, Text string }
			if text := rawString(e.Input); text != "" {
				e.Input = []byte(text)
			}
			if json.Unmarshal(e.Input, &args) == nil && (args.State == "" || args.State == "final") {
				return realtimeDelta{"message_user", args.Text}
			}
		}
	}
	return realtimeDelta{}
}

var messagePrefix = regexp.MustCompile(`^\s*\{\s*(?:"state"\s*:\s*"final"\s*,\s*)?"text"\s*:\s*"`)

// JSON string escapes can straddle frames. An incomplete escape (including a
// split UTF-16 pair) waits for another delta or the complete tool-call event.
func partialMessage(raw string) string {
	prefix := messagePrefix.FindString(raw)
	if prefix == "" {
		return ""
	}
	s := raw[len(prefix)-1:]
	var text string
	if json.NewDecoder(strings.NewReader(s+`"`)).Decode(&text) != nil || strings.HasSuffix(text, "\ufffd") {
		return ""
	}
	return text
}
