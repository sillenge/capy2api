package pool

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"time"
)

const (
	heartbeatParallelism = 8
	heartbeatTimeout     = 10 * time.Second
	// Consecutive failed probes indicate that the stored login is no longer valid.
	heartbeatFailureLimit = 5
)

type heartbeatState struct {
	checkedAt  time.Time
	err        string
	failures   int
	inFlight   bool
	generation uint64
}

func (h heartbeatState) healthy() bool { return !h.checkedAt.IsZero() && h.err == "" }
func (h heartbeatState) probed() bool  { return !h.checkedAt.IsZero() }

// Called by the supervisor after reconciliation. I/O runs outside the runtime
// loop so a slow provider cannot delay process events or config reloads.
func (r *runtime) scheduleHeartbeats(ctx context.Context) {
	if r.configurationError || ctx.Err() != nil {
		return
	}
	now := time.Now()
	interval := time.Duration(r.pool.HeartbeatIntervalSeconds) * time.Second
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	available := heartbeatParallelism - r.heartbeatActive
	if available <= 0 {
		return
	}
	var due []*State
	for _, a := range r.pool.Accounts {
		s := r.engine.states[a.ID]
		if a.Enabled && s != nil && s.Revision == a.Revision && s.Ready && !s.Failed && !s.Stopping && !s.heartbeat.inFlight &&
			(s.heartbeat.checkedAt.IsZero() || now.Sub(s.heartbeat.checkedAt) >= interval) {
			due = append(due, s)
		}
	}
	// Service the oldest samples first so frequently checked accounts cannot
	// starve the rest of the pool when probe concurrency is saturated.
	sort.SliceStable(due, func(i, j int) bool { return due[i].heartbeat.checkedAt.Before(due[j].heartbeat.checkedAt) })
	for _, s := range due[:min(len(due), available)] {
		s.heartbeat.inFlight = true
		generation := s.heartbeat.generation
		r.heartbeatActive++
		r.heartbeatWG.Add(1)
		go func() {
			defer r.heartbeatWG.Done()
			message := r.engine.probeHeartbeat(ctx, s)
			r.engine.mu.Lock()
			r.heartbeatActive--
			r.engine.mu.Unlock()
			if ctx.Err() == nil {
				r.engine.finishHeartbeat(s, generation, message)
			} else {
				r.engine.mu.Lock()
				s.heartbeat.inFlight = false
				r.engine.mu.Unlock()
			}
		}()
	}
}

func (e *Engine) probeHeartbeat(ctx context.Context, s *State) string {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, socketContextKey{}, s.Socket)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Epoch+"/internal/heartbeat", nil)
	if err != nil {
		return "无法建立心跳请求"
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	res, err := e.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "心跳探测超时"
		}
		return "心跳探测无法连接账号服务"
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return ""
	case http.StatusUnauthorized:
		return "心跳探测：账号登录已失效或认证失败"
	case http.StatusForbidden:
		return "心跳探测：上游拒绝访问（403）"
	case http.StatusTooManyRequests:
		return "心跳探测：上游限流（429）"
	case http.StatusGatewayTimeout:
		return "心跳探测超时"
	default:
		return "心跳探测：上游不可用"
	}
}

// finishHeartbeat records one completed probe. A successful probe clears the
// failure streak. A failed probe adds one point to the account's failure score,
// which lowers its scheduling rank until the point decays; after
// heartbeatFailureLimit consecutive failures the stored login is marked failed.
func (e *Engine) finishHeartbeat(s *State, generation uint64, message string) {
	e.finishHeartbeatScore(s, generation, message, true)
}

// finishHeartbeatWithoutScore is used for the diagnostic probe started by a
// chat timeout: the timed-out request already added its own failure point.
func (e *Engine) finishHeartbeatWithoutScore(s *State, generation uint64, message string) {
	e.finishHeartbeatScore(s, generation, message, false)
}

func (e *Engine) finishHeartbeatScore(s *State, generation uint64, message string, addScore bool) {
	now := time.Now()
	e.mu.Lock()
	s.heartbeat.inFlight = false
	if e.states[s.ID] != s || !s.Ready || s.Stopping || s.Failed || s.heartbeat.generation != generation {
		e.mu.Unlock()
		return
	}
	s.heartbeat.checkedAt = now
	s.heartbeat.err = message
	if message == "" {
		s.heartbeat.failures = 0
		e.mu.Unlock()
		return
	}
	s.heartbeat.failures++
	if addScore {
		s.addFailScore(now)
	}
	failed := s.heartbeat.failures >= heartbeatFailureLimit
	e.mu.Unlock()
	if failed {
		e.failLoginForHeartbeat(s.ID, message)
	}
}

// triggerTimeoutHeartbeat probes an account once right after a request timed
// out on it. It does not delay the gateway's retry or final response.
func (e *Engine) triggerTimeoutHeartbeat(s *State) {
	e.triggerTimeoutHeartbeatMode(s, true)
}

func (e *Engine) triggerTimeoutHeartbeatWithoutScore(s *State) {
	e.triggerTimeoutHeartbeatMode(s, false)
}

func (e *Engine) triggerTimeoutHeartbeatMode(s *State, addScore bool) {
	if s == nil {
		return
	}
	e.mu.Lock()
	if e.heartbeatClosed || e.states[s.ID] != s || !s.Ready || s.Stopping || s.Failed || s.heartbeat.inFlight {
		e.mu.Unlock()
		return
	}
	s.heartbeat.inFlight = true
	generation := s.heartbeat.generation
	e.heartbeatWG.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.heartbeatWG.Done()
		message := e.probeHeartbeat(context.Background(), s)
		if addScore {
			e.finishHeartbeat(s, generation, message)
		} else {
			e.finishHeartbeatWithoutScore(s, generation, message)
		}
	}()
}

func (e *Engine) failLoginForHeartbeat(id, reason string) {
	if e.Store == nil || e.Store.db == nil {
		return
	}
	message := fmt.Sprintf("连续 %d 次心跳测试失败，账号登录已失效，请重新登录（%s）", heartbeatFailureLimit, reason)
	err := e.Store.Edit(func(p *Pool) error {
		for i := range p.Accounts {
			account := &p.Accounts[i]
			if account.ID != id {
				continue
			}
			if !account.Enabled && account.LoginStatus == accountLoginFailed {
				return nil
			}
			account.Enabled = false
			account.LoginStatus = accountLoginFailed
			account.LoginError = boundedMessage(message, "连续心跳测试失败，账号登录已失效，请重新登录")
			account.Revision++
			return nil
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "标记账号登录失效失败：%v\n", err)
	}
}

func (e *Engine) waitHeartbeats() { e.heartbeatWG.Wait() }

// closeHeartbeats stops accepting new on-demand probes so shutdown can wait
// for the ones already running without racing WaitGroup.Add.
func (e *Engine) closeHeartbeats() {
	e.mu.Lock()
	e.heartbeatClosed = true
	e.mu.Unlock()
	e.heartbeatWG.Wait()
}
