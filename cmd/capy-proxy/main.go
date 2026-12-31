// Command server runs the capy2api gateway: an OpenAI-compatible API in front
// of a pool of Capy desktop accounts.
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"capy-proxy/internal/gateway/capyauth"
	"capy-proxy/internal/gateway/config"
	"capy-proxy/internal/gateway/devicetunnel"
	"capy-proxy/internal/gateway/netutil"
	"capy-proxy/internal/gateway/panel"
	"capy-proxy/internal/gateway/pool"
	"capy-proxy/internal/gateway/reqlog"
	"capy-proxy/internal/gateway/server"
	"capy-proxy/internal/gateway/store"
	"capy-proxy/internal/gateway/upstream"
	admin "capy-proxy/internal/pool"
	"capy-proxy/internal/register"
)

func main() {
	if err := register.ExecWindowChrome(); err != nil {
		log.Fatal("无法启动窗口浏览器")
	}
	reset := flag.Bool("reset-admin-password", false, "离线重置后台密码（请用 ./reset-admin-password.sh）")
	role := flag.String("role", "", "内部管理任务")
	adminConfig := flag.String("admin-config", os.Getenv("CAPY_ADMIN_CONFIG"), "管理后台及注册测试配置")
	root := flag.String("root", ".", "项目根目录")
	data := flag.String("data", os.Getenv("CAPY_RELAY_DATA"), "数据目录")
	configPath := flag.String("config", os.Getenv("CAPY_CONFIG_FILE"), "capy2api 配置文件")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("不接受子命令")
	}
	if *role != "" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		var err error
		switch *role {
		case "login":
			err = admin.RunLogin(ctx)
		case "register":
			err = register.Worker(ctx, os.Stdin, os.Stdout)
		default:
			log.Fatal("无效的内部进程角色")
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := os.Chdir(*root); err != nil {
		log.Fatal(err)
	}
	if *data == "" {
		*data = "data"
	}
	if *reset {
		password, err := io.ReadAll(io.LimitReader(os.Stdin, 1025))
		if err != nil {
			log.Fatal("无法读取新密码")
		}
		if err := admin.ResetAdminPassword(*data, string(password)); err != nil {
			log.Fatal(err)
		}
		log.Print("管理员密码已重置，旧登录会话已撤销。请重新启动服务。")
		return
	}
	project, err := os.Getwd()
	if err != nil {
		log.Fatal(err)
	}
	if *adminConfig == "" {
		*adminConfig = "config.json"
	}
	adminPath, err := filepath.Abs(*adminConfig)
	if err != nil {
		log.Fatal(err)
	}
	home, err := filepath.Abs(filepath.Join(*data, "gateway"))
	if err != nil {
		log.Fatal(err)
	}
	if *configPath == "" {
		*configPath = filepath.Join(home, "config.json")
	}
	abs, err := filepath.Abs(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		log.Fatal(err)
	}
	if err := os.Chdir(home); err != nil {
		log.Fatal(err)
	}
	lock, err := os.OpenFile("gateway.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		log.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		log.Fatalf("无法独占网关数据目录 %s: %v", home, err)
	}
	cfg, generated, err := config.Load(abs)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		log.Fatal("需要 capy2api 格式的配置及非空 api_key；请勿使用旧版 config.json")
	}
	if generated {
		log.Printf("已生成网关配置 %s，管理后台使用 /admin 密码登录", abs)
	}

	// Mirror the standard logger into an in-memory ring so the panel can show
	// recent activity without shelling into the host. stderr stays attached:
	// journald is still the durable record.
	logRing := panel.NewRing(1000)
	log.SetOutput(io.MultiWriter(os.Stderr, logRing))
	proxySource, err := netutil.ConfigureProxyEnvironment()
	if err != nil {
		log.Fatal("无法设置网关出站代理环境")
	}
	if proxySource != "" {
		log.Printf("网关出站代理：%s", proxySource)
	}

	// Per-request metrics are always on; the JSONL archive is opt-in.
	reqLog := reqlog.New(reqlog.Config{
		Dir:           filepath.Join(cfg.DataDir, "logs"),
		Enabled:       cfg.Log.Archive,
		RetentionDays: cfg.Log.RetentionDays,
		MaxBytes:      int64(cfg.Log.MaxMB) << 20,
	})
	defer reqLog.Close()

	st, err := store.Open(cfg.AuthDir)
	if err != nil {
		log.Fatalf("open auth dir: %v", err)
	}

	p := pool.New(cfg)
	if err := p.Sync(st); err != nil {
		log.Fatalf("sync pool: %v", err)
	}

	authMgr := capyauth.NewManager(cfg)
	client := upstream.NewClient(cfg)
	srv := server.New(cfg, p, authMgr, client)
	srv.SetRequestLog(reqLog)

	// Hold a device tunnel per account that has one, so Capy considers those
	// devices online and will run threads on them. Tunnel connectivity is fed
	// into the pool so an offline device leaves rotation immediately and a
	// reconnect puts it back without waiting for a breaker to expire.
	tunnels := devicetunnel.NewManager(cfg)
	tunnels.SetOnChange(func(uid string, online bool) {
		p.SetDeviceOnline(uid, online)
	})
	srv.SetTunnels(tunnels)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	accounts, err := st.List()
	if err != nil {
		log.Fatal(err)
	}
	tunnels.Start(rootCtx, accounts)
	defer tunnels.Stop()
	if cfg.DeviceTunnel.Enabled {
		log.Printf("device tunnel: enabled (allow_bash=%v, worktree_base=%s, worktree_ttl=%s, worktree_max_mb=%d)",
			cfg.DeviceTunnel.AllowBash, cfg.DeviceTunnel.WorktreeBase,
			cfg.DeviceTunnel.WorktreeTTL.Std(), cfg.DeviceTunnel.WorktreeMaxMB)
	}

	panelUI := panel.New(panel.Deps{
		Tunnels:     tunnels,
		Logs:        logRing,
		RequestLog:  reqLog,
		APIKey:      cfg.APIKey,
		Keys:        srv,
		Status:      srv,
		Models:      srv,
		Store:       st,
		Pool:        p,
		Auth:        authMgr,
		Client:      client,
		Cfg:         cfg,
		ConfigPath:  abs,
		SaveConfig:  func(c *config.Config) error { return c.Save(abs) },
		ClientCache: srv,
	})

	mux := http.NewServeMux()
	srv.Routes(mux)
	panelUI.Routes(mux)
	registerAliases(mux)
	listen := cfg.Listen
	if addr := os.Getenv("CAPY_PROXY_BIND"); addr != "" {
		listen = addr
	}

	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           mux,
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout.Std(),
		IdleTimeout:       120 * time.Second,
		// No global WriteTimeout: long SSE streams would be killed.
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := admin.Options{Root: project, Data: filepath.Dir(home), Config: adminPath}
	err = admin.RunWithGateway(ctx, opts, httpSrv, srv, panelUI)
	rootCancel()
	srv.WaitForPersistence()
	if err != nil {
		log.Fatal(err)
	}
}

// Keep old client URLs on the same handlers and key guards as /v1.
func registerAliases(mux *http.ServeMux) {
	for pattern, path := range map[string]string{"GET /health": "/healthz", "GET /models": "/v1/models", "POST /chat/completions": "/v1/chat/completions"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path, r.URL.RawPath = path, ""
			mux.ServeHTTP(w, r)
		})
	}
}
