package pool

import (
	"context"
	"net/http"
	"sort"
	"time"
)

const (
	heartbeatParallelism = 8
	heartbeatTimeout     = 10 * time.Second
)

type heartbeatState struct {
	checkedAt  time.Time
	err        string
	inFlight   bool
	generation uint64
}

func (h heartbeatState) healthy() bool { return !h.checkedAt.IsZero() && h.err == "" }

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
			message := r.probeHeartbeat(ctx, s)
			r.engine.mu.Lock()
			defer r.engine.mu.Unlock()
			r.heartbeatActive--
			s.heartbeat.inFlight = false
			if ctx.Err() == nil && r.engine.states[s.ID] == s && s.Ready && !s.Stopping && !s.Failed && s.heartbeat.generation == generation {
				s.heartbeat.checkedAt = time.Now()
				s.heartbeat.err = message
			}
		}()
	}
}

func (r *runtime) probeHeartbeat(ctx context.Context, s *State) string {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, socketContextKey{}, s.Socket)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Epoch+"/internal/heartbeat", nil)
	if err != nil {
		return "无法建立心跳请求"
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	res, err := r.engine.transport.RoundTrip(req)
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
