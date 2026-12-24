package pool

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"
)

const (
	heartbeatTimeout = 10 * time.Second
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

// A slow startup probe must not hold every other cold start behind it.
// Periodic probes still use the original serial spacing and per-state guard.
const maxInitialProbes = 3

func (r *runtime) scheduleHeartbeats(ctx context.Context) {
	if r.configurationError || ctx.Err() != nil {
		return
	}
	e := r.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	for e.initialProbes < maxInitialProbes {
		now := time.Now()
		s := r.nextHeartbeat(now)
		if s == nil {
			return
		}
		initial := !s.heartbeat.probed()
		if initial {
			e.initialProbes++
		} else {
			if e.heartbeatActive || e.initialProbes > 0 {
				return
			}
			e.heartbeatActive = true
		}
		r.lastHeartbeatStart = now
		s.heartbeat.inFlight = true
		r.heartbeatWG.Add(1)
		go r.runHeartbeat(ctx, s, s.heartbeat.generation, initial)
		if !initial {
			return
		}
	}
}

func (r *runtime) runHeartbeat(ctx context.Context, s *State, generation uint64, initial bool) {
	defer r.heartbeatWG.Done()
	e := r.engine
	message := e.probeHeartbeat(ctx, s)
	if ctx.Err() == nil {
		e.finishHeartbeat(s, generation, message)
	} else {
		e.mu.Lock()
		s.heartbeat.inFlight = false
		e.mu.Unlock()
	}
	e.mu.Lock()
	if initial {
		e.initialProbes--
	} else {
		e.heartbeatActive = false
	}
	e.mu.Unlock()
	if initial {
		select {
		case r.probeDone <- struct{}{}:
		default:
		}
	}
}

// Caller holds Engine.mu. Explicit wake requests take the next free probe slot.
func (r *runtime) nextHeartbeat(now time.Time) *State {
	interval := time.Duration(r.pool.HeartbeatIntervalSeconds) * time.Second
	ready := 0
	var oldest, initial *State
	for _, row := range r.engine.liveLocked(r.pool).all {
		s := row.s
		if !s.Ready || s.Failed || s.Stopping {
			continue
		}
		ready++
		if s.heartbeat.inFlight {
			continue
		}
		if !s.heartbeat.probed() {
			if r.engine.wake[row.a.ID].After(now) {
				return s
			}
			if initial == nil {
				initial = s
			}
			continue
		}
		if oldest == nil || s.heartbeat.checkedAt.Before(oldest.heartbeat.checkedAt) {
			oldest = s
		}
	}
	if initial != nil {
		return initial
	}
	if oldest == nil || now.Sub(oldest.heartbeat.checkedAt) < interval {
		return nil
	}
	// Recompute spacing on each tick so pool and interval changes take effect live.
	if now.Sub(r.lastHeartbeatStart) < interval/time.Duration(ready) {
		return nil
	}
	return oldest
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
	if !s.heartbeat.probed() {
		e.notifyLocked(s.ID)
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
		e.failLoginForHeartbeat(s.ID, s.Revision, message)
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

func (e *Engine) failLoginForHeartbeat(id string, revision int64, reason string) {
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
			if account.Revision != revision || !account.Enabled {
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
