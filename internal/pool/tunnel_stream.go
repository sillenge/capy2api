package pool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func (t *tunnel) control(ctx context.Context, data []byte) {
	var f tunnelFrame
	if json.Unmarshal(data, &f) != nil {
		return
	}
	switch f.Type {
	case "ping":
		_ = t.send(tunnelFrame{Type: "pong"})
	case "pong":
	case "session-config":
		if t.send(tunnelFrame{Type: "workspaces-changed", Workspaces: []any{}}) != nil ||
			t.send(tunnelFrame{Type: "ready"}) != nil {
			t.close()
			return
		}
		t.configureOnce.Do(func() { close(t.configured) })
	case "credit":
		if f.Bytes < 1 {
			return
		}
		t.mu.Lock()
		if f.StreamID == 0 {
			t.budget = min(tunnelTotalWindow, t.budget+f.Bytes)
		} else if s := t.streams[f.StreamID]; s != nil {
			s.window = min(tunnelStreamWindow, s.window+f.Bytes)
		}
		t.releaseNotifyLocked()
		t.mu.Unlock()
	case "open":
		if f.StreamID > 0 {
			t.mu.Lock()
			if len(t.streams) < tunnelMaxStreams && t.streams[f.StreamID] == nil {
				s := &tunnelStream{id: f.StreamID, method: f.Method, path: f.Path, headers: f.Headers, bodyReady: make(chan struct{}), window: tunnelStreamWindow, opened: time.Now()}
				if s.headers == nil {
					s.headers = map[string]string{}
				}
				t.streams[f.StreamID] = s
				go t.open(ctx, s)
			}
			t.mu.Unlock()
		}
	case "close":
		t.mu.Lock()
		if s := t.streams[f.StreamID]; s != nil {
			s.remoteClosed = true
			s.bodyOnce.Do(func() { close(s.bodyReady) })
			if s.localClosed {
				t.releaseLocked(s)
			}
		}
		t.mu.Unlock()
	case "reset":
		t.mu.Lock()
		if s := t.streams[f.StreamID]; s != nil {
			s.dead = true
			s.bodyOnce.Do(func() { close(s.bodyReady) })
			delete(t.streams, f.StreamID)
			t.releaseNotifyLocked()
		}
		t.mu.Unlock()
	}
}

func (t *tunnel) binary(data []byte) {
	if len(data) < 5 {
		return
	}
	id := binary.BigEndian.Uint32(data[:4])
	payload := data[4:]
	if id == 0 || len(payload) == 0 {
		return
	}
	t.mu.Lock()
	s := t.streams[id]
	if s == nil {
		t.mu.Unlock()
		// A late tail from a closed stream still consumed connection-level
		// window, so return those bytes without granting stream credit.
		_ = t.send(tunnelFrame{Type: "credit", StreamID: 0, Bytes: len(payload)})
		return
	}
	s.received += len(payload)
	overflow := len(payload) > tunnelChunk || s.received > tunnelStreamWindow || len(s.body)+len(payload) > bodyLimit
	if !overflow {
		s.body = append(s.body, payload...)
		// Each WebSocket data frame is consumed immediately. The counter tracks
		// unacknowledged bytes, not the lifetime size of the request body.
		ack := s.received
		s.received = 0
		t.mu.Unlock()
		_ = t.send(tunnelFrame{Type: "credit", StreamID: id, Bytes: ack})
		_ = t.send(tunnelFrame{Type: "credit", StreamID: 0, Bytes: ack})
		return
	}
	s.dead = true
	s.bodyOnce.Do(func() { close(s.bodyReady) })
	delete(t.streams, id)
	t.releaseNotifyLocked()
	t.mu.Unlock()
	_ = t.send(tunnelFrame{Type: "reset", StreamID: id, Reason: "overflow"})
	_ = t.send(tunnelFrame{Type: "credit", StreamID: 0, Bytes: len(payload)})
}

func (t *tunnel) open(ctx context.Context, s *tunnelStream) {
	noBody := strings.EqualFold(s.method, "GET") || strings.EqualFold(s.method, "HEAD") || strings.EqualFold(s.method, "OPTIONS")
	if noBody {
		s.bodyOnce.Do(func() { close(s.bodyReady) })
	} else {
		timer := time.NewTimer(1500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-t.closed:
			timer.Stop()
			return
		case <-s.bodyReady:
			timer.Stop()
		case <-timer.C:
		}
	}
	t.mu.Lock()
	body := append([]byte(nil), s.body...)
	dead := s.dead
	t.mu.Unlock()
	if dead {
		return
	}
	req := deviceRequest{Method: s.method, Path: s.path, Headers: s.headers, Body: body}
	started := time.Now()
	resp, err := t.handler(ctx, req)
	if err != nil {
		resp = deviceResponse{Status: 500, Headers: map[string]string{"content-type": "application/json"}, Body: jsonBytes(map[string]string{"error": err.Error()})}
	}
	if resp.Status == 0 {
		resp.Status = 200
	}
	if resp.Headers == nil {
		resp.Headers = map[string]string{"content-type": "application/json"}
	}
	if e := t.respond(s, resp, time.Since(started)); e != nil {
		t.close()
	}
}

func (t *tunnel) respond(s *tunnelStream, resp deviceResponse, elapsed time.Duration) error {
	t.mu.Lock()
	if s.dead || s.responded || s.localClosed {
		t.mu.Unlock()
		return nil
	}
	s.responded = true
	t.mu.Unlock()
	if err := t.send(tunnelFrame{Type: "response", StreamID: s.id, Status: resp.Status, Headers: resp.Headers, ServiceMS: elapsed.Milliseconds(), SinceOpenMS: time.Since(s.opened).Milliseconds()}); err != nil {
		return err
	}
	if len(resp.Body) == 0 {
		return t.closeLocal(s)
	}
	if err := t.writeBody(s, resp.Body); err != nil {
		return err
	}
	return nil
}

func (t *tunnel) writeBody(s *tunnelStream, body []byte) error {
	for off := 0; off < len(body); {
		t.mu.Lock()
		if s.dead || s.localClosed {
			t.mu.Unlock()
			return nil
		}
		n := min(tunnelChunk, len(body)-off, s.window, t.budget)
		if n <= 0 {
			notify := t.notify
			t.mu.Unlock()
			select {
			case <-t.closed:
				return nil
			case <-notify:
				continue
			}
		}
		s.window -= n
		t.budget -= n
		t.mu.Unlock()
		frame := make([]byte, 4+n)
		binary.BigEndian.PutUint32(frame[:4], s.id)
		copy(frame[4:], body[off:off+n])
		t.writeMu.Lock()
		_ = t.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		err := t.conn.WriteMessage(websocket.BinaryMessage, frame)
		t.writeMu.Unlock()
		if err != nil {
			return err
		}
		off += n
	}
	return t.closeLocal(s)
}

func (t *tunnel) closeLocal(s *tunnelStream) error {
	t.mu.Lock()
	if s.localClosed {
		t.mu.Unlock()
		return nil
	}
	s.localClosed = true
	remote := s.remoteClosed
	t.mu.Unlock()
	if err := t.send(tunnelFrame{Type: "close", StreamID: s.id}); err != nil {
		return err
	}
	if remote {
		t.mu.Lock()
		t.releaseLocked(s)
		t.mu.Unlock()
	}
	return nil
}

func (t *tunnel) releaseLocked(s *tunnelStream) {
	s.dead = true
	delete(t.streams, s.id)
	t.releaseNotifyLocked()
}
