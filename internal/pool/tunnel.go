package pool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	tunnelChunk        = 65536
	tunnelStreamWindow = 262144
	tunnelTotalWindow  = 2097152
	tunnelMaxStreams   = 256
)

type tunnel struct {
	conn          *websocket.Conn
	writeMu       sync.Mutex
	mu            sync.Mutex
	streams       map[uint32]*tunnelStream
	budget        int
	notify        chan struct{}
	closed        chan struct{}
	closeOnce     sync.Once
	closeCode     atomic.Int32
	configured    chan struct{}
	configureOnce sync.Once
	handler       func(context.Context, deviceRequest) (deviceResponse, error)
}

type tunnelStream struct {
	id                                         uint32
	method, path                               string
	headers                                    map[string]string
	body                                       []byte
	bodyReady                                  chan struct{}
	bodyOnce                                   sync.Once
	received, window                           int
	remoteClosed, localClosed, responded, dead bool
	opened                                     time.Time
}

type deviceRequest struct {
	Method, Path string
	Headers      map[string]string
	Body         []byte
}

type deviceResponse struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

type tunnelFrame struct {
	Type            string            `json:"type"`
	StreamID        uint32            `json:"streamId,omitempty"`
	Bytes           int               `json:"bytes,omitempty"`
	Reason          string            `json:"reason,omitempty"`
	ContractVersion int               `json:"contractVersion,omitempty"`
	DeviceID        string            `json:"deviceId,omitempty"`
	Hostname        string            `json:"hostname,omitempty"`
	OS              string            `json:"os,omitempty"`
	Workspaces      []any             `json:"workspaces,omitzero"`
	WorktreeBase    string            `json:"worktreeBase,omitempty"`
	ClientVersion   string            `json:"clientVersion,omitempty"`
	Drive           *bool             `json:"drive,omitempty"`
	Kind            string            `json:"kind,omitempty"`
	Method          string            `json:"method,omitempty"`
	Path            string            `json:"path,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Status          int               `json:"status,omitempty"`
	ServiceMS       int64             `json:"serviceMs,omitempty"`
	SinceOpenMS     int64             `json:"sinceOpenMs,omitempty"`
}

// Zero is the connection-level stream ID for credit, but is not a field
// on hello, workspace announcements, ready or keepalive frames.
func (f tunnelFrame) MarshalJSON() ([]byte, error) {
	type wire tunnelFrame
	if f.Type == "response" {
		return json.Marshal(struct {
			wire
			ServiceMS   int64 `json:"serviceMs"`
			SinceOpenMS int64 `json:"sinceOpenMs"`
		}{wire(f), f.ServiceMS, f.SinceOpenMS})
	}
	if f.Type == "credit" {
		return json.Marshal(struct {
			wire
			StreamID uint32 `json:"streamId"`
		}{wire(f), f.StreamID})
	}
	return json.Marshal(wire(f))
}

func connectTunnel(ctx context.Context, endpoint, token, deviceID, root string, handler func(context.Context, deviceRequest) (deviceResponse, error)) (*tunnel, error) {
	header := http.Header{"Authorization": []string{"Bearer " + token}, "Origin": []string{"https://capy.ai"}}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment}
	conn, resp, err := dialer.DialContext(ctx, endpoint, header)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, errors.New("tunnel 连接失败")
	}
	conn.SetReadLimit(1 << 20)
	t := &tunnel{conn: conn, streams: map[uint32]*tunnelStream{}, budget: tunnelTotalWindow, notify: make(chan struct{}), closed: make(chan struct{}), configured: make(chan struct{}), handler: handler}
	if err = t.send(tunnelFrame{Type: "hello", ContractVersion: 2, DeviceID: deviceID, Hostname: tunnelHostname(), OS: "linux", Workspaces: []any{}, WorktreeBase: root, ClientVersion: "0.1.0", Drive: new(bool)}); err != nil {
		conn.Close()
		return nil, err
	}
	go t.heartbeat(ctx)
	go t.readLoop(ctx)
	return t, nil
}

func tunnelHostname() string { h, _ := os.Hostname(); return h }
func (t *tunnel) send(frame tunnelFrame) error {
	b, e := json.Marshal(frame)
	if e != nil {
		return e
	}
	if len(b) > 65536 {
		return errors.New("设备隧道控制帧超限")
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	select {
	case <-t.closed:
		return errors.New("隧道已关闭")
	default:
	}
	_ = t.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return t.conn.WriteMessage(websocket.TextMessage, b)
}

func (t *tunnel) heartbeat(ctx context.Context) {
	timer := time.NewTicker(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			t.close()
			return
		case <-t.closed:
			return
		case <-timer.C:
			if err := t.send(tunnelFrame{Type: "ping"}); err != nil {
				t.close()
				return
			}
		}
	}
}

func (t *tunnel) readLoop(ctx context.Context) {
	defer t.close()
	for {
		kind, msg, err := t.conn.ReadMessage()
		if err != nil {
			if ce, ok := err.(*websocket.CloseError); ok {
				t.closeCode.Store(int32(ce.Code))
			}
			return
		}
		if kind == websocket.TextMessage {
			t.control(ctx, msg)
		} else if kind == websocket.BinaryMessage {
			t.binary(msg)
		}
	}
}

func (t *tunnel) close() {
	t.closeOnce.Do(func() {
		close(t.closed)
		t.mu.Lock()
		t.releaseNotifyLocked()
		for _, s := range t.streams {
			s.dead = true
			s.bodyOnce.Do(func() { close(s.bodyReady) })
		}
		t.streams = map[uint32]*tunnelStream{}
		t.mu.Unlock()
		_ = t.conn.Close()
	})
}

func (t *tunnel) releaseNotifyLocked() { close(t.notify); t.notify = make(chan struct{}) }
