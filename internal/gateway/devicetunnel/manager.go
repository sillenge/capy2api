package devicetunnel

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"capy-proxy/internal/gateway/config"
	"capy-proxy/internal/gateway/store"
)

// Manager keeps one tunnel per enrolled device.
//
// Each account is a separate Capy identity, so each needs its own device and
// its own tunnel connection; they cannot share credentials. The manager starts
// them when the gateway boots and after an account gains a device, and reports
// per-account status back to the panel.
type Manager struct {
	cfg *config.Config

	// base is the process-lifetime context the tunnels run under. It must not
	// be an HTTP request context: a request context is cancelled as soon as the
	// handler returns, which would tear the tunnel down milliseconds after the
	// operator clicked "bind device".
	base context.Context

	mu         sync.Mutex
	runtimes   map[string]*Runtime
	cancels    map[string]context.CancelFunc
	online     map[string]bool
	lastErr    map[string]string
	everOnline map[string]bool
	onChange   func(uid string, online bool)
	reconnects atomic.Uint64
}

// Stats summarizes tunnel health for status/metrics.
type Stats struct {
	Enabled    bool   `json:"enabled"`
	Online     int    `json:"online"`
	Active     int    `json:"active"`
	Reconnects uint64 `json:"reconnects"`
}

// NewManager builds a manager.
func NewManager(cfg *config.Config) *Manager {
	return &Manager{
		cfg:        cfg,
		base:       context.Background(),
		runtimes:   map[string]*Runtime{},
		cancels:    map[string]context.CancelFunc{},
		online:     map[string]bool{},
		lastErr:    map[string]string{},
		everOnline: map[string]bool{},
	}
}

// SetOnChange registers a callback fired whenever an account's tunnel
// connectivity flips. It is called after the manager's lock is released, so
// the callback may call back into Status.
func (m *Manager) SetOnChange(fn func(uid string, online bool)) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

// Stats reports how many tunnels are connected and how often they reconnected.
func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := Stats{Enabled: m.Enabled(), Active: len(m.runtimes), Reconnects: m.reconnects.Load()}
	for _, on := range m.online {
		if on {
			out.Online++
		}
	}
	return out
}

// Enabled reports whether the tunnel feature is on.
func (m *Manager) Enabled() bool { return m.cfg.DeviceTunnel.Enabled }

// worktreeBase resolves the sandbox root, defaulting under the data dir.
func (m *Manager) worktreeBase() string {
	if v := strings.TrimSpace(m.cfg.DeviceTunnel.WorktreeBase); v != "" {
		return v
	}
	return filepath.Join(m.cfg.DataDir, "worktrees")
}

// Start brings up tunnels for every account that has a device token.
func (m *Manager) Start(ctx context.Context, accounts []*store.Account) {
	if !m.Enabled() {
		return
	}
	if ctx != nil {
		m.mu.Lock()
		m.base = ctx
		m.mu.Unlock()
	}
	for _, a := range accounts {
		if !a.Enabled || !a.HasTunnelBinding() {
			continue
		}
		m.startOne(m.base, a, DefaultURL)
	}
	go m.gcLoop(m.base)
}

// Ensure starts (or restarts) the tunnel for one account, so the panel can turn
// a freshly enrolled device online without a restart.
//
// It deliberately takes no context: the caller is an HTTP handler whose context
// dies with the response, and the tunnel has to outlive it.
func (m *Manager) Ensure(a *store.Account) {
	if !m.Enabled() || !a.Enabled || !a.HasTunnelBinding() {
		return
	}
	m.mu.Lock()
	if rt := m.runtimes[a.UID]; rt != nil && rt.opts.DeviceID == a.DeviceID && rt.opts.Token == a.DeviceToken {
		m.mu.Unlock()
		return // Already running, including automatic reconnects.
	}
	base := m.base
	m.mu.Unlock()
	m.startOne(base, a, DefaultURL)
}

// StopOne tears down one account's tunnel (used after removal).
func (m *Manager) StopOne(uid string) {
	m.mu.Lock()
	cancel := m.cancels[uid]
	delete(m.cancels, uid)
	delete(m.runtimes, uid)
	prev := m.online[uid]
	delete(m.online, uid)
	delete(m.everOnline, uid)
	delete(m.lastErr, uid)
	fn := m.onChange
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if prev && fn != nil {
		fn(uid, false)
	}
}

// notifyOnline records a connectivity flip and fires the callback.
func (m *Manager) notifyOnline(uid string, rt *Runtime, online bool, lastErr string) {
	m.mu.Lock()
	// A cancelled tunnel can exit after its replacement has come online.
	if m.runtimes[uid] != rt {
		m.mu.Unlock()
		return
	}
	m.lastErr[uid] = lastErr
	prev, had := m.online[uid]
	m.online[uid] = online
	if online && (!had || !prev) {
		if m.everOnline[uid] {
			m.reconnects.Add(1)
		}
		m.everOnline[uid] = true
	}
	changed := !had || prev != online
	fn := m.onChange
	m.mu.Unlock()
	if changed && fn != nil {
		fn(uid, online)
	}
}

// Stop tears everything down.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.cancels))
	for _, c := range m.cancels {
		cancels = append(cancels, c)
	}
	m.cancels = map[string]context.CancelFunc{}
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
}

func (m *Manager) startOne(parent context.Context, a *store.Account, endpoint string) {
	ctx, cancel := context.WithCancel(parent)
	host := a.DeviceName
	if host == "" {
		host, _ = os.Hostname()
	}
	rt := New(Options{
		URL:               endpoint,
		DeviceID:          a.DeviceID,
		Token:             a.DeviceToken,
		Hostname:          host,
		OS:                deviceOS(),
		Arch:              deviceArch(),
		WorktreeBase:      filepath.Join(m.worktreeBase(), sanitize(a.UID)),
		WorktreeQuotaBase: m.worktreeBase(),
		WorktreeMaxBytes:  m.worktreeMaxBytes(),
		AllowBash:         m.cfg.DeviceTunnel.AllowBash,
		Logger:            log.Default(),
	})

	rt.onState = func(online bool, lastErr string) {
		m.notifyOnline(a.UID, rt, online, lastErr)
	}
	m.mu.Lock()
	old := m.cancels[a.UID]
	m.runtimes[a.UID] = rt
	m.cancels[a.UID] = cancel
	m.mu.Unlock()
	if old != nil {
		old()
	}
	// Clear a previous device's readiness before starting its replacement.
	m.notifyOnline(a.UID, rt, false, "")
	go rt.Run(ctx)
}

func (m *Manager) worktreeMaxBytes() int64 {
	mb := m.cfg.DeviceTunnel.WorktreeMaxMB
	if mb <= 0 {
		return 0
	}
	return int64(mb) << 20
}

// ReadyFor verifies the exact binding, not just the account UID. A device
// can be replaced while a request is preparing its prompt or uploading files.
func (m *Manager) ReadyFor(a *store.Account) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt := m.runtimes[a.UID]
	return rt != nil && rt.opts.DeviceID == a.DeviceID && rt.opts.Token == a.DeviceToken && rt.Online()
}

// Status reports tunnel state for one account.
func (m *Manager) Status(uid string) (online bool, lastErr string, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.online[uid], m.lastErr[uid], m.Enabled()
}

// deviceOS and deviceArch mirror the values Capy expects in the hello frame.
func deviceOS() string { return "linux" }

func deviceArch() string {
	switch os.Getenv("GOARCH") {
	case "arm64":
		return "arm64"
	}
	return "x86_64"
}

func sanitize(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_':
			return r
		}
		return '_'
	}, s)
	if out == "" {
		return "device"
	}
	return out
}
