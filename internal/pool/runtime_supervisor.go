package pool

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type reloadRequest struct {
	ids    []string
	result chan error
}

func (r *runtime) supervise(ctx, probeCtx context.Context, failures <-chan error, sweepSessions func()) error {
	if err := r.reconcile(); err != nil {
		return err
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	sweep := time.NewTicker(time.Minute)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failures:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case ev := <-r.events:
			r.handle(ev)
			if ev.Type == "tunnel" && ev.Ready {
				r.scheduleHeartbeats(probeCtx)
			}
		case <-r.probeDone:
			r.scheduleHeartbeats(probeCtx)
		case <-r.engine.demand:
			// Coalesce full status file writes on the normal tick during bursts.
			r.reconcileWorkers()
		case request := <-r.reloads:
			if err := r.reconcile(); err != nil {
				return err
			}
			var pauseErr error
			// Only the supervisor can acknowledge that the previous adapter has
			// stopped. Do not infer that from a stale status file or an empty map.
			stopped := !r.configurationError
			for _, id := range request.ids {
				if r.engine.states[id] != nil {
					stopped = false
					break
				}
			}
			if !stopped {
				pauseErr = errors.New("账号仍未停止，请检查号池配置后重试")
			}
			request.result <- pauseErr
		case <-tick.C:
			if err := r.reconcile(); err != nil {
				return err
			}
			r.scheduleHeartbeats(probeCtx)
		case <-sweep.C:
			r.engine.Sweep()
			sweepSessions()
		}
	}
}

func (r *runtime) waitStopped(ctx context.Context, ids ...string) error {
	// Managed accounts have already been withdrawn synchronously after commit.
	if r.gateway != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request := reloadRequest{ids: ids, result: make(chan error, 1)}
	select {
	case r.reloads <- request:
	case <-ctx.Done():
		return errors.New("等待账号停止超时，请重试")
	}
	select {
	case err := <-request.result:
		return err
	case <-ctx.Done():
		return errors.New("等待账号停止超时，请重试")
	}
}

func (r *runtime) checkDuplicates() error {
	devices := map[string]bool{}
	for _, a := range r.pool.Accounts {
		var device struct {
			ID string `json:"deviceId"`
		}
		err := readState(r.engine.Store.db, a.ID, deviceDoc, &device)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if device.ID != "" && devices[device.ID] {
			return errors.New("多个账号使用同一设备身份，请为每个账号分别注册设备")
		}
		devices[device.ID] = true
	}
	return nil
}

func (r *runtime) startAccount(a Account) {
	s := &State{ID: a.ID, Revision: a.Revision, Epoch: randomHex(24), Socket: filepath.Join(r.socketDir, randomHex(8)+".sock"), Secret: randomHex(24), StartedAt: time.Now(), Error: "正在启动"}
	r.engine.mu.Lock()
	delete(r.engine.cold, a.ID)
	r.engine.restoreLocked(s)
	r.engine.states[a.ID] = s
	r.engine.live = liveIndex{}
	r.engine.mu.Unlock()
	if _, _, _, err := loadCredentials(r.engine.Store.db, a.ID); err != nil {
		r.fault(s, "账号凭据不可用，请重新登录或查看账号日志")
		return
	}
	config := accountRuntimeConfig{
		LocalKey:    s.Secret,
		TimeoutMS:   r.engine.timeout.Milliseconds(),
		StrictModel: r.strictModel,
		Realtime:    r.realtime,
		Archive:     r.archive,
	}

	err := writePrivateJSON(s.Socket+".json", config)
	if err == nil {
		err = r.launchAccount(s, "account")
	}
	if err != nil {
		r.fault(s, "账号进程启动失败，请查看账号日志")
	}
}

func (r *runtime) fault(s *State, message string) {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	if s.Stopping || s.Failed {
		return
	}
	s.Ready = false
	s.Failed = true
	s.Error = message
	s.RetryAt = time.Now().Add(10 * time.Second)
	r.engine.notifyLocked(s.ID)
}

func (r *runtime) handle(ev event) {
	s := ev.state
	if s == nil {
		return
	}
	r.engine.mu.Lock()
	live := r.engine.states[s.ID] == s && !s.Stopping && !s.Failed
	r.engine.mu.Unlock()
	if !live {
		return
	}
	if ev.exited {
		r.fault(s, ev.role+" 已退出，请查看账号日志")
		return
	}
	if ev.role == "account" && ev.Type == "listening" {
		r.engine.mu.Lock()
		already := s.ServerReady
		s.ServerReady = true
		r.engine.mu.Unlock()
		if !already {
			if err := r.launchAccount(s, "worker"); err != nil {
				r.fault(s, "设备进程启动失败，请查看账号日志")
			}
		}
	}
	if ev.role == "worker" && ev.Type == "tunnel" {
		r.engine.mu.Lock()
		ready := ev.Ready && s.ServerReady
		if s.Ready != ready {
			s.heartbeat.generation++
			s.heartbeat.checkedAt = time.Time{}
			s.heartbeat.err = ""
			if !ready {
				s.heartbeat.failures = 0
			}
		}
		s.Ready = ready
		s.Error = "设备通道正在重连"
		if s.Ready {
			s.Error = ""
		}
		r.engine.mu.Unlock()
	}
}

func (r *runtime) stopAccount(s *State) {
	r.engine.mu.Lock()
	s.Stopping = true
	s.Ready = false
	r.engine.mu.Unlock()
	stopChildren(s.children)
	r.engine.mu.Lock()
	s.children = nil
	r.engine.mu.Unlock()
	os.Remove(s.Socket)
	os.Remove(s.Socket + ".json")
}

func (r *runtime) reconcile() error {
	r.reconcileWorkers()
	return r.status()
}

func (r *runtime) reconcileWorkers() {
	p, err := r.engine.Store.Load()
	if err != nil {
		if !r.configurationError {
			r.engine.mu.Lock()
			r.engine.notifyLocked("")
			r.engine.mu.Unlock()
			fmt.Fprintln(os.Stderr, "号池配置无法读取，新请求将被拒绝。请检查 SQLite 数据库。")
		}
		r.configurationError = true
		return
	}
	if r.configurationError {
		fmt.Println("号池配置已恢复")
	}
	r.configurationError = false
	if len(r.lastStatus) == 0 || r.pool == nil || r.pool.MinWarmAccounts != p.MinWarmAccounts || r.pool.MaxWarmAccounts != p.MaxWarmAccounts ||
		r.pool.MinColdAccounts != p.MinColdAccounts || r.pool.MaxColdAccounts != p.MaxColdAccounts || r.pool.ColdIdleMinutes != p.ColdIdleMinutes {
		logEvent("pool_limits", "min", p.MinWarmAccounts, "max", p.MaxWarmAccounts, "configured", len(p.Accounts),
			"minCold", p.MinColdAccounts, "maxCold", p.MaxColdAccounts, "coldIdleMinutes", p.ColdIdleMinutes)
	}
	changed := r.pool != p
	r.pool = p
	accounts := p.routing().byID
	var stopping []*State
	r.engine.mu.Lock()
	if changed {
		r.engine.notifyLocked("")
	}
	now := time.Now()
	for id, old := range r.engine.coldScores {
		expired := old.failures == 0 && !old.cooldown.After(now) && now.Sub(old.scoreAt)/failScoreDecay >= time.Duration(old.score)
		if a, ok := accounts[id]; expired || !ok || !a.Enabled || a.Revision != old.revision {
			delete(r.engine.coldScores, id)
		}
	}
	r.engine.trimColdLocked(p, accounts, now)
	keep, starts := r.engine.warmPlanLocked(p, now)
	for id, s := range r.engine.states {
		a, exists := accounts[id]
		if !s.ServerReady && !s.Failed && time.Since(s.StartedAt) > 15*time.Second {
			s.Failed = true
			s.Ready = false
			s.Error = "账号接口启动超时，请查看账号日志"
			s.RetryAt = time.Now().Add(10 * time.Second)
		}
		if !keep[id] && !s.Failed && exists && a.Enabled && s.Revision == a.Revision {
			r.engine.parkLocked(s)
		}
		if !keep[id] || !exists || !a.Enabled || s.Revision != a.Revision || s.Failed {
			s.Ready = false
			stopping = append(stopping, s)
		}
	}
	r.engine.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range stopping {
		if !s.Stopping {
			wg.Add(1)
			go func(s *State) { defer wg.Done(); r.stopAccount(s) }(s)
		}
	}
	wg.Wait()
	r.engine.mu.Lock()
	for _, s := range stopping {
		a, exists := accounts[s.ID]
		if !exists || !a.Enabled || a.Revision != s.Revision || !time.Now().Before(s.RetryAt) {
			delete(r.engine.states, s.ID)
			r.engine.live = liveIndex{}
			r.engine.notifyLocked(s.ID)
			if !keep[s.ID] && !s.Failed && exists && a.Enabled && s.Revision == a.Revision {
				r.engine.standbyLocked(p, a, time.Now())
			}
		}
	}
	r.engine.mu.Unlock()
	for _, a := range starts {
		r.engine.mu.Lock()
		exists := r.engine.states[a.ID] != nil
		r.engine.mu.Unlock()
		if a.Enabled && !exists {
			r.startAccount(a)
			logEvent("pool_warm", "account", a.ID)
		}
	}
}
