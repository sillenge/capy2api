package pool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTunnelHandshakeRequestBodyAndFlowControl(t *testing.T) {
	connections := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Origin") != "https://capy.ai" {
			t.Errorf("origin header = %q", r.Header.Get("Origin"))
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		connections <- conn
	}))
	t.Cleanup(server.Close)

	type captured struct {
		path string
		body []byte
	}
	requests := make(chan captured, 2)
	largeBody := make([]byte, 500*1024)
	for i := range largeBody {
		largeBody[i] = 'r'
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tunnelClient, err := connectTunnel(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), "test-token", "device_test", "/tmp/worktrees", func(_ context.Context, req deviceRequest) (deviceResponse, error) {
		requests <- captured{path: req.Path, body: append([]byte(nil), req.Body...)}
		if req.Path == "/large" {
			return deviceResponse{Status: http.StatusOK, Body: largeBody}, nil
		}
		return deviceResponse{Status: http.StatusNoContent}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tunnelClient.close)
	peer := <-connections
	t.Cleanup(func() { _ = peer.Close() })
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))

	if got := readTunnelFrame(t, peer); got.Type != "hello" || got.ContractVersion != 2 || got.DeviceID != "device_test" || got.OS != "linux" || got.Workspaces == nil || got.Drive == nil || *got.Drive {
		t.Fatalf("unexpected hello: %+v", got)
	}
	select {
	case <-tunnelClient.configured:
		t.Fatal("device reported ready before session-config")
	default:
	}
	writeTunnelFrame(t, peer, tunnelFrame{Type: "session-config"})
	if got := readTunnelFrame(t, peer); got.Type != "workspaces-changed" || got.Workspaces == nil {
		t.Fatalf("first session config reply = %q, want workspaces-changed", got.Type)
	}
	if got := readTunnelFrame(t, peer); got.Type != "ready" {
		t.Fatalf("second session config reply = %q, want ready", got.Type)
	}

	select {
	case <-tunnelClient.configured:
	case <-time.After(time.Second):
		t.Fatal("device never became ready")
	}

	// The request's first binary frame follows open immediately. The stream
	// must already be registered before its handler starts waiting for body.
	const requestStream = uint32(4)
	writeTunnelFrame(t, peer, tunnelFrame{Type: "open", StreamID: requestStream, Kind: "invoke", Method: "POST", Path: "/body"})
	requestBody := make([]byte, 400*1024)
	for i := range requestBody {
		requestBody[i] = 'q'
	}
	for offset := 0; offset < len(requestBody); offset += tunnelChunk {
		end := min(offset+tunnelChunk, len(requestBody))
		frame := make([]byte, 4+end-offset)
		binary.BigEndian.PutUint32(frame[:4], requestStream)
		copy(frame[4:], requestBody[offset:end])
		if err := peer.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}
	writeTunnelFrame(t, peer, tunnelFrame{Type: "close", StreamID: requestStream})
	select {
	case got := <-requests:
		if got.path != "/body" || len(got.body) != len(requestBody) {
			t.Fatalf("request handler got path %q and %d bytes, want /body and %d", got.path, len(got.body), len(requestBody))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request handler did not receive the complete body")
	}
	waitForTunnelClose(t, peer, requestStream)

	const responseStream = uint32(2)
	writeTunnelFrame(t, peer, tunnelFrame{Type: "open", StreamID: responseStream, Method: "GET", Path: "/large"})
	if got := readTunnelFrame(t, peer); got.Type != "response" || got.StreamID != responseStream {
		t.Fatalf("large response did not start with response frame: %+v", got)
	}
	var firstBytes int
	for firstBytes < tunnelStreamWindow {
		kind, data, err := peer.ReadMessage()
		if err != nil {
			t.Fatalf("reading response data: %v", err)
		}
		if kind != websocket.BinaryMessage || len(data) < 5 {
			t.Fatalf("expected response data frame, got kind=%d len=%d", kind, len(data))
		}
		if gotID := binary.BigEndian.Uint32(data[:4]); gotID != responseStream {
			t.Fatalf("response frame stream id = %d", gotID)
		}
		if len(data)-4 > tunnelChunk {
			t.Fatalf("response chunk is oversized: %d", len(data)-4)
		}
		firstBytes += len(data) - 4
	}
	if firstBytes != tunnelStreamWindow {
		t.Fatalf("first response window = %d, want %d", firstBytes, tunnelStreamWindow)
	}
	// The sender must wait here because the stream window is exhausted; give
	// it the next window only after exactly four 64 KiB frames were observed.
	writeTunnelFrame(t, peer, tunnelFrame{Type: "credit", StreamID: responseStream, Bytes: tunnelStreamWindow})
	writeTunnelFrame(t, peer, tunnelFrame{Type: "credit", StreamID: 0, Bytes: tunnelStreamWindow})
	remaining := 0
	for remaining < len(largeBody)-tunnelStreamWindow {
		kind, data, err := peer.ReadMessage()
		if err != nil {
			t.Fatalf("reading credited response data: %v", err)
		}
		if kind != websocket.BinaryMessage || len(data) < 5 {
			t.Fatalf("expected credited binary data frame, got kind=%d len=%d", kind, len(data))
		}
		if gotID := binary.BigEndian.Uint32(data[:4]); gotID != responseStream || len(data)-4 > tunnelChunk {
			t.Fatalf("invalid credited response frame id=%d size=%d", gotID, len(data)-4)
		}
		remaining += len(data) - 4
	}
	if remaining != len(largeBody)-tunnelStreamWindow {
		t.Fatalf("credited response bytes = %d, want %d", remaining, len(largeBody)-tunnelStreamWindow)
	}
	if got := readTunnelFrame(t, peer); got.Type != "close" || got.StreamID != responseStream {
		t.Fatalf("response terminator = %+v", got)
	}
}

func writeTunnelFrame(t *testing.T, conn *websocket.Conn, frame tunnelFrame) {
	t.Helper()
	if err := conn.WriteJSON(frame); err != nil {
		t.Fatal(err)
	}
}

func readTunnelFrame(t *testing.T, conn *websocket.Conn) tunnelFrame {
	t.Helper()
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("reading tunnel control frame: %v", err)
		}
		if kind != websocket.TextMessage {
			continue
		}
		var frame tunnelFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("decoding tunnel frame %q: %v", data, err)
		}
		return frame
	}
}

func waitForTunnelClose(t *testing.T, conn *websocket.Conn, streamID uint32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(deadline)
		frame := readTunnelFrame(t, conn)
		if frame.Type == "close" && frame.StreamID == streamID {
			return
		}
	}
	t.Fatal(fmt.Sprintf("did not receive close for stream %d", streamID))
}
