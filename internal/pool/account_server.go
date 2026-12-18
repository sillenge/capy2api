package pool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"capy-proxy/internal/server"
)

// accountRuntimeConfig is written by the supervisor and contains only the
// settings consumed by an isolated account process.
type accountRuntimeConfig struct {
	LocalKey    string `json:"localKey"`
	TimeoutMS   int64  `json:"timeoutMs"`
	StrictModel bool   `json:"strictModel"`
	Realtime    bool   `json:"realtime"`
	Archive     bool   `json:"archive"`
}

type accountServer struct {
	localKey    string
	capy        *capyClient
	timeout     time.Duration
	strictModel bool
	realtime    bool
	archive     bool
	mu          sync.Mutex
	scopes      map[string]privateToolScope
	hub         *accountToolHub
}

func RunAccount(ctx context.Context) error {
	socket := os.Getenv("CAPY_LISTEN_SOCKET")
	accountID := os.Getenv(accountEnv)
	configFile := os.Getenv("CAPY_CONFIG_FILE")
	if socket == "" || !validID.MatchString(accountID) || configFile == "" || os.Getenv(stateDBEnv) == "" {
		return errors.New("账号接口必须由 Go 监督器启动")
	}
	cfg := accountRuntimeConfig{TimeoutMS: 180_000, StrictModel: true, Archive: true}
	if err := readJSON(configFile, &cfg); err != nil {
		return fmt.Errorf("读取账号配置失败: %w", err)
	}
	if cfg.LocalKey == "" {
		return errors.New("缺少内部账号接口密钥")
	}
	db, err := connectState(os.Getenv(stateDBEnv))
	if err != nil {
		return err
	}
	defer db.Close()
	capy, err := newCapyClient(db, accountID)
	if err != nil {
		return err
	}
	timeout := 180 * time.Second
	if cfg.TimeoutMS > 0 && cfg.TimeoutMS <= int64((24*time.Hour)/time.Millisecond) {
		timeout = time.Duration(cfg.TimeoutMS) * time.Millisecond
	}
	a := &accountServer{localKey: cfg.LocalKey, capy: capy, timeout: timeout, strictModel: cfg.StrictModel, realtime: cfg.Realtime, archive: cfg.Archive, scopes: map[string]privateToolScope{}, hub: newAccountToolHub()}
	_ = os.Remove(socket)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer func() { ln.Close(); os.Remove(socket) }()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	srv := &http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	go accountEvent(map[string]any{"type": "listening"})
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Keep one owner for the inherited descriptor across reconnects. A discarded
// os.File wrapper could otherwise close the event pipe during a GC cycle.
var accountEventPipe = sync.OnceValue(func() *os.File { return os.NewFile(3, "events") })

func accountEvent(value any) {
	if os.Getenv("CAPY_EVENT_FD") != "3" {
		return
	}
	f := accountEventPipe()
	if f == nil {
		return
	}
	b, _ := json.Marshal(value)
	_, _ = f.Write(append(b, '\n'))
}

func (a *accountServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
		w.WriteHeader(204)
		return
	}
	if r.URL.Path == "/internal/hold" && r.Method == http.MethodPost {
		a.holdHandler(w, r)
		return
	}
	if r.URL.Path == "/internal/heartbeat" && r.Method == http.MethodGet {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		status, _, err := a.capy.status(ctx)
		if err != nil {
			var ce *capyError
			if errors.As(err, &ce) {
				status = ce.Status
			} else {
				status = http.StatusBadGateway
			}
		}
		if status >= 200 && status < 300 {
			status = http.StatusNoContent
		} else if status < 100 || status > 599 {
			status = http.StatusBadGateway
		}
		w.WriteHeader(status)
		return
	}
	if key := requestKey(r); key != a.localKey {
		a.oaiError(w, 401, "本地密钥不匹配（账号内部接口）", "authentication_error")
		return
	}
	if (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/chat/completions") && r.Method == http.MethodPost {
		a.chat(w, r)
		return
	}
	a.oaiError(w, 404, "没有这个路由："+r.URL.Path, "invalid_request_error")
}

func requestKey(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(v), "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return r.Header.Get("X-Api-Key")
}

func (a *accountServer) oaiError(w http.ResponseWriter, status int, message, kind string) {
	if status == 0 {
		status = 500
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	server.JSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": kind, "code": nil, "param": nil}})
}
