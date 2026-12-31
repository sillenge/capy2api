package pool

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"

	"capy-proxy/internal/server"
)

const inputLimit = 65536

type adminEndpoint func(http.ResponseWriter, *http.Request) error

type adminHandler struct {
	routes   *http.ServeMux
	notFound http.Handler
}

func newAdminHandler(a *admin) http.Handler {
	mux := http.NewServeMux()
	public := func(method, route string, endpoint adminEndpoint) {
		mux.Handle(method+" "+server.AdminAPIPrefix+route, endpoint)
	}
	private := func(method, route string, endpoint adminEndpoint) {
		public(method, route, a.requireSession(endpoint))
	}
	public(http.MethodGet, "session", a.sessionStatus)
	public(http.MethodPost, "setup", func(w http.ResponseWriter, r *http.Request) error { return a.authenticate(w, r, true) })
	public(http.MethodPost, "login", func(w http.ResponseWriter, r *http.Request) error { return a.authenticate(w, r, false) })

	private(http.MethodPost, "logout", a.logout)
	private(http.MethodGet, "overview", func(w http.ResponseWriter, _ *http.Request) error { return a.overview(w) })
	private(http.MethodGet, "usage", a.usage)
	private(http.MethodPost, "settings", a.updateSettings)
	private(http.MethodPost, "mailbox-test", a.mailboxTest)
	private(http.MethodGet, "mailbox-profiles", a.listMailboxProfiles)
	private(http.MethodPost, "mailbox-profiles/import", a.importMailboxProfiles)
	private(http.MethodPost, "mailbox-profiles/remove", a.removeMailboxProfiles)
	private(http.MethodPost, "browser-test", a.browserTest)
	if a.jobs != nil && a.jobs.runtime != nil && a.jobs.runtime.panel != nil {
		a.jobs.runtime.panel.RegisterAPI(func(method, path string, handler http.HandlerFunc) {
			private(method, "gateway/"+path, func(w http.ResponseWriter, r *http.Request) error {
				handler(w, r)
				return nil
			})
		})
	}
	registerAccountRoutes(private, a)
	registerKeyRoutes(private, a)
	registerProxyRoutes(private, a)
	notFound := a.requireSession(func(http.ResponseWriter, *http.Request) error { return reject(404, "接口不存在") })
	mux.Handle("/", notFound)
	return &adminHandler{routes: mux, notFound: notFound}
}

type registerAdminRoute func(method, route string, endpoint adminEndpoint)

func registerAccountRoutes(register registerAdminRoute, a *admin) {
	register(http.MethodGet, "accounts/{id}/failures", withRecordID(a.accountFailures))
	register(http.MethodPost, "accounts/batch", func(w http.ResponseWriter, r *http.Request) error { return a.batchRecords(w, r, true) })
	register(http.MethodPost, "accounts/{id}/toggle", withRecordID(a.toggleAccount))
	register(http.MethodPost, "accounts/{id}/heartbeat", withRecordID(a.testHeartbeat))
	register(http.MethodPost, "account-login", a.enqueueLogin)
	register(http.MethodPost, "account-import", a.importAccounts)
	register(http.MethodPost, "account-groups", a.updateAccountGroups)
	register(http.MethodPost, "account-groups/delete", a.deleteAccountGroup)
	register(http.MethodPost, "accounts/move", a.moveAccounts)
	register(http.MethodPost, "account-import-signup", a.importSignupAccounts)
	register(http.MethodGet, "jobs/{id}", a.loginJob)
	register(http.MethodGet, "jobs/{id}/qr", a.loginQR)
	register(http.MethodPost, "jobs/{id}/code", a.submitLoginCode)
	register(http.MethodPost, "jobs/{id}/profile", a.submitLoginProfile)
	register(http.MethodPost, "jobs/{id}/cancel", a.cancelLogin)
}

func registerKeyRoutes(register registerAdminRoute, a *admin) {
	register(http.MethodPost, "keys", a.createKey)
	register(http.MethodPost, "keys/batch", func(w http.ResponseWriter, r *http.Request) error { return a.batchRecords(w, r, false) })
	for _, action := range []string{"secret", "toggle", "limits", "group", "delete"} {
		register(http.MethodPost, "keys/{id}/"+action, withRecordID(func(w http.ResponseWriter, r *http.Request, id string) error {
			return a.keyAction(w, r, id, action)
		}))
	}
}

func registerProxyRoutes(register registerAdminRoute, a *admin) {
	register(http.MethodPost, "proxy-health/probe", a.probeProxies)
	register(http.MethodPost, "proxies", a.createProxy)
	register(http.MethodPost, "proxies/{id}/toggle", withRecordID(a.toggleProxy))
	register(http.MethodPost, "proxies/{id}/delete", withRecordID(func(w http.ResponseWriter, _ *http.Request, id string) error { return a.deleteProxy(w, id) }))
}

func withRecordID(endpoint func(http.ResponseWriter, *http.Request, string) error) adminEndpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id := r.PathValue("id")
		if !validID.MatchString(id) {
			return reject(404, "接口不存在")
		}
		return endpoint(w, r, id)
	}
}

func (h *adminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	server.AdminHeaders(w)
	switch r.Method {
	case http.MethodPost:
		if err := validateAdminOrigin(r); err != nil {
			writeAdminError(w, err)
			return
		}
	case http.MethodGet:
	default:
		writeAdminError(w, reject(405, "不支持此请求方法"))
		return
	}
	// Keep matching the original decoded path, without ServeMux issuing
	// redirects for malformed paths before the session check.
	if path.Clean(r.URL.Path) != r.URL.Path {
		h.notFound.ServeHTTP(w, r)
		return
	}
	if r.URL.RawPath != "" {
		r = r.WithContext(r.Context())
		u := *r.URL
		u.RawPath = ""
		r.URL = &u
	}
	h.routes.ServeHTTP(w, r)
}

func (h adminEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		writeAdminError(w, err)
	}
}

func writeAdminError(w http.ResponseWriter, err error) {
	var known apiError
	if errors.As(err, &known) {
		server.JSON(w, known.status, map[string]string{"error": known.message})
		return
	}
	server.JSON(w, http.StatusInternalServerError, map[string]string{"error": "管理操作失败，请检查数据目录和权限"})
}

func validateAdminOrigin(r *http.Request) error {
	if r.Header.Get("X-Capy-Admin") != "1" {
		return reject(403, "管理请求校验失败")
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return reject(403, "请从管理网页提交请求")
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "http" && u.Scheme != "https") {
			return reject(403, "请求来源不匹配")
		}
	}
	return nil
}

func (a *admin) requireSession(next adminEndpoint) adminEndpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		current, authenticated := a.session(r)
		if !authenticated {
			return reject(401, "请先登录管理员")
		}
		if r.Method == http.MethodPost && !matches(r.Header.Get("X-Csrf-Token"), current.CSRF) {
			return reject(403, "登录校验已失效，请刷新页面")
		}
		return next(w, r)
	}
}

func (a *admin) sessionStatus(w http.ResponseWriter, r *http.Request) error {
	current, authenticated := a.session(r)
	exists, err := stateExists(a.db, "", adminDoc)
	if err != nil {
		return err
	}
	out := map[string]any{"setup": !exists, "authenticated": authenticated}
	if authenticated {
		out["csrf"] = current.CSRF
	}
	server.JSON(w, http.StatusOK, out)
	return nil
}

func (a *admin) logout(w http.ResponseWriter, r *http.Request) error {
	if err := a.replaceSession(adminSessionID(r), "", session{}); err != nil {
		return err
	}
	adminCookie(w, r, "", -1)
	writeOK(w)
	return nil
}

func (p *Pool) adminSettings() map[string]any {
	return map[string]any{
		"minColdAccounts": p.MinColdAccounts, "maxColdAccounts": p.MaxColdAccounts, "coldIdleMinutes": p.ColdIdleMinutes,
		"minWarmAccounts": p.MinWarmAccounts, "maxWarmAccounts": p.MaxWarmAccounts,
		"heartbeatIntervalSeconds": p.HeartbeatIntervalSeconds, "developerMode": p.DeveloperMode,
		"loginConcurrency": p.LoginConcurrency, "registrationConcurrency": p.RegistrationConcurrency,
	}
}

func (a *admin) requireDeveloperMode() error {
	p, err := a.engine.Store.Load()
	if err != nil {
		return err
	}
	if !p.DeveloperMode {
		return reject(409, "请先在设置中开启开发者模式")
	}
	return nil
}

func (a *admin) updateSettings(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		MinColdAccounts, MaxColdAccounts, ColdIdleMinutes *int
		MinWarmAccounts, MaxWarmAccounts                  *int
		HeartbeatIntervalSeconds                          int
		DeveloperMode                                     *bool // Older clients only update the heartbeat interval.
		LoginConcurrency                                  *int
		RegistrationConcurrency                           *int
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if in.HeartbeatIntervalSeconds < 1 || in.HeartbeatIntervalSeconds > 86400 {
		return reject(400, "心跳间隔须为 1–86400 秒的整数")
	}
	if in.LoginConcurrency != nil && (*in.LoginConcurrency < 1 || *in.LoginConcurrency > maxPoolConcurrency) {
		return reject(400, "登录池并发数须为 1–16 的整数")
	}
	if in.RegistrationConcurrency != nil && (*in.RegistrationConcurrency < 1 || *in.RegistrationConcurrency > maxPoolConcurrency) {
		return reject(400, "注册池并发数须为 1–16 的整数")
	}
	var settings map[string]any
	if err := a.engine.Store.Edit(func(p *Pool) error {
		if in.MinColdAccounts != nil {
			p.MinColdAccounts = *in.MinColdAccounts
		}
		if in.MaxColdAccounts != nil {
			p.MaxColdAccounts = *in.MaxColdAccounts
		}
		if in.ColdIdleMinutes != nil {
			p.ColdIdleMinutes = *in.ColdIdleMinutes
		}
		if !p.validColdLimits() {
			return reject(400, coldLimitsError)
		}
		if in.MinWarmAccounts != nil {
			p.MinWarmAccounts = *in.MinWarmAccounts
		}
		if in.MaxWarmAccounts != nil {
			p.MaxWarmAccounts = *in.MaxWarmAccounts
		}
		if !p.validWarmLimits() {
			return reject(400, "热池上下限须满足 1 ≤ 下限 ≤ 上限")
		}
		p.HeartbeatIntervalSeconds = in.HeartbeatIntervalSeconds
		if in.DeveloperMode != nil {
			p.DeveloperMode = *in.DeveloperMode
		}
		if in.LoginConcurrency != nil {
			p.LoginConcurrency = *in.LoginConcurrency
		}
		if in.RegistrationConcurrency != nil {
			p.RegistrationConcurrency = *in.RegistrationConcurrency
		}
		settings = p.adminSettings()
		return nil
	}); err != nil {
		return err
	}
	a.jobs.mu.Lock()
	a.jobs.pump()
	a.jobs.mu.Unlock()
	server.JSON(w, http.StatusOK, settings)
	return nil
}

func writeOK(w http.ResponseWriter) {
	server.JSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func readInput(w http.ResponseWriter, r *http.Request, limit int64, out any) error {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		return reject(415, "请求需要使用 JSON")
	}
	if r.ContentLength > limit {
		return reject(413, "请求内容过大")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return reject(413, "请求内容过大")
	}
	if err != nil {
		return reject(400, "连接已断开")
	}
	if len(data) == 0 || !strings.HasPrefix(strings.TrimSpace(string(data)), "{") || json.Unmarshal(data, out) != nil {
		return reject(400, "JSON 格式错误")
	}
	return nil
}
