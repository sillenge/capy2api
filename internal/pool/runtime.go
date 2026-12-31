package pool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"sync"
	"time"

	"capy-proxy/internal/gateway/panel"
	gatewayserver "capy-proxy/internal/gateway/server"
	"capy-proxy/internal/register"
	"capy-proxy/internal/server"
)

type Options struct{ Root, Data, Config string }

type runtime struct {
	panel              *panel.Panel
	gateway            *gatewayserver.Server
	browser            *register.Config
	options            Options
	engine             *Engine
	proxyStore         *ProxyStore
	proxyHealth        *proxyHealthManager
	archive            bool
	strictModel        bool
	realtime           bool
	events             chan event
	done               chan struct{}
	socketDir          string
	reloads            chan reloadRequest
	pool               *Pool
	configurationError bool
	lastView           statusView
	lastStatus         []byte // Accessed only by the supervisor.
	host               string
	port               int
	lastHeartbeatStart time.Time
	probeDone          chan struct{}
	heartbeatWG        sync.WaitGroup
}

func Run(ctx context.Context, options Options) error {
	return run(ctx, options, nil, nil, nil)
}

// RunWithGateway mounts the existing password-protected admin on the same
// listener. Only login and browser jobs use workers in this mode.
func RunWithGateway(ctx context.Context, options Options, httpSrv *http.Server, gw *gatewayserver.Server, ui *panel.Panel) error {
	return run(ctx, options, httpSrv, gw, ui)
}

func run(ctx context.Context, options Options, httpSrv *http.Server, gw *gatewayserver.Server, ui *panel.Panel) error {
	// Pdeathsig follows the creating OS thread. All child launches run on this
	// thread, which stays alive until cleanup has waited for every child.
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()
	root, err := filepath.Abs(options.Root)
	if err != nil {
		return err
	}
	options.Root = root
	assets, err := server.LoadAdminAssets(root)
	if err != nil {
		return fmt.Errorf("加载管理页失败：%w", err)
	}
	if options.Data == "" {
		options.Data = filepath.Join(root, "data")
	}
	options.Data, err = filepath.Abs(options.Data)
	if err != nil {
		return err
	}
	if options.Config == "" {
		options.Config = filepath.Join(root, "config.json")
	}
	config, err := loadRuntimeConfig(options.Config)
	if err != nil {
		return err
	}
	lock, err := lockFile(filepath.Join(options.Data, "pool-runtime.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	db, err := openState(options.Data)
	if err != nil {
		return fmt.Errorf("打开状态数据库失败: %w", err)
	}
	defer db.Close()
	store := &Store{db: db}
	p, err := store.Load()
	if err != nil {
		return err
	}
	proxyStore := &ProxyStore{db: db}
	if _, err := proxyStore.Load(); err != nil {
		return err
	}
	var sockets string
	if gw == nil {
		sockets, err = os.MkdirTemp("", "capy-pool-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(sockets)
	}
	engine := newEngine(store, config.timeout)
	defer engine.transport.CloseIdleConnections()
	r := &runtime{
		panel: ui, gateway: gw, options: options, engine: engine, proxyStore: proxyStore,
		archive: config.archive, strictModel: config.strictModel, realtime: config.realtime, host: config.host, port: config.port,
		events: make(chan event, 256), probeDone: make(chan struct{}, 1), reloads: make(chan reloadRequest), done: make(chan struct{}),
		socketDir: sockets, pool: p,
	}
	if config.browserTest.Enabled {
		cfg := config.browserTest
		r.browser = &register.Config{Root: filepath.Join(options.Data, "ant-temporary"), Server: resolvePluginPath(root, cfg.Server), Chrome: resolvePluginPath(root, cfg.Chrome)}
		if !r.browser.Valid() {
			return errors.New("启用 browserTest 时须指定 server 和 chrome 路径")
		}
		if _, err := os.Stat(r.browser.Root); err == nil {
			cleanCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			if err := r.browser.Recover(cleanCtx); err != nil {
				fmt.Fprintln(os.Stderr, "浏览器临时目录待清理，下次自检时重试")
			}
			cancel()
		}
	}
	defer close(r.done)
	if gw == nil {
		defer r.cleanup()
	}
	probeCtx, cancelProbes := context.WithCancel(ctx)
	r.proxyHealth = newProxyHealthManager(probeCtx, proxyStore)
	defer func() {
		cancelProbes()
		r.proxyHealth.close()
		r.heartbeatWG.Wait()
		r.engine.closeHeartbeats()
	}()
	if err = r.checkDuplicates(); err != nil {
		return err
	}
	addr := net.JoinHostPort(r.host, strconv.Itoa(r.port))
	if gw != nil {
		addr = httpSrv.Addr
		r.host, _, err = net.SplitHostPort(addr)
		if err != nil {
			return err
		}
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	r.port = listener.Addr().(*net.TCPAddr).Port
	adminCtx, cancelAdmin := context.WithCancel(ctx)
	defer cancelAdmin()
	// Only older versions wrote login credentials to this staging directory.
	// Remove any remnants after acquiring the exclusive runtime lock.
	if err := os.RemoveAll(filepath.Join(options.Data, "login-pending")); err != nil {
		return err
	}
	if err := recoverInterruptedLogins(store); err != nil {
		return err
	}
	a, err := newAdmin(adminCtx, r)
	if err != nil {
		return err
	}
	defer func() { cancelAdmin(); a.jobs.close() }()
	if gw != nil {
		if err := r.attachGateway(); err != nil {
			return err
		}
		gw.Start(adminCtx)
		httpSrv.Handler = server.NewHandler(newAdminHandler(a), assets, httpSrv.Handler)
	} else {
		gateway := &gatewayHandler{engine: engine, models: loadModelCatalog(filepath.Join(root, "models.json"), config.modelOptions)}
		httpSrv = &http.Server{Handler: server.NewHandler(newAdminHandler(a), assets, gateway), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	}
	defer func() {
		// Stop accepting requests, cancel active streams, then terminate adapters.
		httpSrv.Close()
	}()
	failures := make(chan error, 1)
	go func() { failures <- httpSrv.Serve(listener) }()
	address := "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.port))
	fmt.Printf("号池入口已启动 %s/v1\n管理网页 %s/admin\n", address, address)
	if a.setup != "" {
		fmt.Printf("首次设置管理员密码，请打开 %s/admin#setup=%s\n", address, a.setup)
	}
	if gw != nil {
		fmt.Println("Go 网关已启动，Capy2api 负责反代。按 Ctrl+C 停止服务。")
		sweep := time.NewTicker(time.Minute)
		defer sweep.Stop()
		for {
			select {
			case <-ctx.Done():
				shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				return httpSrv.Shutdown(shutdown)
			case err := <-failures:
				return err
			case <-sweep.C:
				a.sweep()
			}
		}
	}
	fmt.Println("Go 网关已启动，账号使用独立进程和 Unix socket。按 Ctrl+C 停止全部服务。")
	return r.supervise(ctx, probeCtx, failures, a.sweep)
}

func (r *runtime) cleanup() {
	var wg sync.WaitGroup
	for _, s := range r.engine.states {
		wg.Add(1)
		go func(s *State) { defer wg.Done(); r.stopAccount(s) }(s)
	}

	wg.Wait()
	os.Remove(filepath.Join(r.options.Data, runtimeStatusName))
}
