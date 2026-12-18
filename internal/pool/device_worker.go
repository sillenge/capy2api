package pool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultTunnelURL = "wss://device-tunnel-production.cloud.capy.ai/tunnel"

type worker struct {
	root, socket string
	wait         time.Duration
	mu           sync.Mutex
	jobs         map[string]*invocationJob
	aborters     map[string]context.CancelFunc
	gitMu        sync.Mutex // Independent of the invocation registry.
	workspace    string
	epoch        string
	seq          int
	repos        map[string]map[string]any
	logMu        sync.Mutex
}

func RunWorker(ctx context.Context) error {
	root := os.Getenv("CAPY_WORKTREE_ROOT")
	socket := os.Getenv("CAPY_RELAY_SOCKET")
	accountID := os.Getenv(accountEnv)
	if root == "" || socket == "" || !validID.MatchString(accountID) || os.Getenv(stateDBEnv) == "" {
		return errors.New("设备 worker 必须由 Go 监督器启动")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	wait := 300 * time.Second
	if raw := os.Getenv("CAPY_CLIENT_TOOL_WAIT_MS"); raw != "" {
		if n, e := strconv.Atoi(raw); e == nil && n > 0 {
			wait = time.Duration(n) * time.Millisecond
		}
	}
	w := &worker{root: root, socket: socket, wait: wait, jobs: map[string]*invocationJob{}, aborters: map[string]context.CancelFunc{}, epoch: "e" + strconv.FormatInt(time.Now().UnixMilli(), 36), repos: map[string]map[string]any{}}
	db, err := connectState(os.Getenv(stateDBEnv))
	if err != nil {
		return err
	}
	defer db.Close()
	c, err := newCapyClient(db, accountID)
	if err != nil {
		return err
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		endpoint := envOr("CAPY_TUNNEL_URL", defaultTunnelURL)
		tun, err := connectTunnel(ctx, endpoint, c.device.Token, c.device.ID, root, w.handleRequest)
		if err == nil {
			// A WebSocket upgrade alone does not mean the device was accepted.
			select {
			case <-tun.configured:
				backoff = time.Second
				accountEvent(map[string]any{"type": "tunnel", "ready": true})
				w.log("✓ 设备通道已建立，等待云端下发任务")
				select {
				case <-ctx.Done():
				case <-tun.closed:
				}
			case <-ctx.Done():
			case <-tun.closed:
			case <-time.After(15 * time.Second):
				w.log("设备通道等待 session-config 超时")
			}
			accountEvent(map[string]any{"type": "tunnel", "ready": false})
			code := tun.closeCode.Load()
			tun.close()
			if ctx.Err() != nil {
				return nil
			}
			delay := backoff
			if code == 4002 {
				delay = 60 * time.Second
				w.log("设备身份被另一条连接顶掉（4002），60 秒后重连")
			} else if code != 0 {
				w.log("设备通道断开（WebSocket 关闭码 %d），稍后重连", code)
			} else {
				w.log("设备通道断开，稍后重连")
			}
			if err := sleepContext(ctx, delay); err != nil {
				return nil
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		probe, cancel := context.WithTimeout(ctx, 8*time.Second)
		status, _, _ := c.status(probe)
		cancel()
		delay := backoff
		if status == 403 {
			delay = 30 * time.Second
			w.log("账号侧拒绝访问（403），30 秒后重试")
		} else {
			w.log("设备通道连接失败，稍后重试")
		}
		if sleepContext(ctx, delay) != nil {
			return nil
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (w *worker) log(format string, args ...any) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	fmt.Fprintf(os.Stdout, "[%s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (w *worker) handleRequest(ctx context.Context, req deviceRequest) (deviceResponse, error) {
	method := strings.ToUpper(req.Method)
	u, err := url.ParseRequestURI(req.Path)
	if err != nil {
		return deviceResponse{Status: 400, Body: []byte(`{"error":"bad path"}`)}, nil
	}
	if strings.HasPrefix(u.Path, "/v1/git/") {
		body := map[string]any{}
		_ = json.Unmarshal(req.Body, &body)
		if out, ok := w.gitRoute(method, u, body); ok {
			return jsonResponse(200, out), nil
		}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "v1" || parts[1] != "invocations" {
		return jsonResponse(404, map[string]any{"status": 404, "body": map[string]any{"code": "Vm.NotFound", "message": "Unknown path"}}), nil
	}
	if method == http.MethodPost && len(parts) == 4 && parts[3] == "cancel" {
		return w.cancelInvocation(parts[2])
	}
	if method == http.MethodGet && len(parts) == 3 {
		ms := queryMillis(u, "wait", 0)
		snap := w.waitJob(ctx, parts[2], ms)
		if snap == nil {
			return jsonResponse(404, map[string]any{"status": 404, "body": map[string]any{"code": "Vm.UnknownInvocation", "message": "Unknown invocation id"}}), nil
		}
		return jsonResponse(200, snap), nil
	}
	if method == http.MethodPost && len(parts) == 2 {
		return w.startInvocation(ctx, u, req.Body)
	}
	return jsonResponse(404, map[string]any{"status": 404, "body": map[string]any{"code": "Vm.NotFound", "message": "Unknown path"}}), nil
}

func jsonResponse(status int, value any) deviceResponse {
	b, _ := json.Marshal(value)
	return deviceResponse{Status: status, Headers: map[string]string{"content-type": "application/json"}, Body: b}
}

func queryMillis(u *url.URL, key string, fallback int) int {
	raw := u.Query().Get(key)
	if raw == "" {
		return fallback
	}
	n, e := strconv.Atoi(raw)
	if e != nil || n < 0 {
		return fallback
	}
	if n > 60000 {
		return 60000
	}
	return n
}
