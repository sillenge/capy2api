package pool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const ownerTTL = 24 * time.Hour

type State struct {
	ID, Socket, Secret, Epoch                   string
	Revision                                    int64
	Ready, ServerReady, Failed, Stopping        bool
	Active                                      int
	LastUsed, CooldownUntil, StartedAt, RetryAt time.Time
	Error                                       string
	children                                    []*child
	heartbeat                                   heartbeatState
}
type usage struct {
	Active, Requests int
	Window           time.Time
}
type owner struct {
	Hash, AccountID, Epoch string
	Expires                time.Time
}
type Engine struct {
	mu        sync.Mutex
	Store     *Store
	states    map[string]*State
	usage     map[string]*usage
	owners    map[string]owner
	timeout   time.Duration
	transport *http.Transport
}

func newEngine(store *Store, timeout time.Duration) *Engine {
	return &Engine{Store: store, states: map[string]*State{}, usage: map[string]*usage{}, owners: map[string]owner{}, timeout: timeout,
		transport: &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: timeout + 10*time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				socket, ok := ctx.Value(socketContextKey{}).(string)
				if !ok {
					return nil, errors.New("缺少账号通道")
				}
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			}}}
}

type socketContextKey struct{}

type chatBody struct {
	Messages []struct {
		Role       string `json:"role"`
		ToolCallID string `json:"tool_call_id"`
	} `json:"messages"`
}

type lease struct {
	engine      *Engine
	state       *State
	key         Key
	accountName string
	usage       *usage
	once        sync.Once
}

func (e *Engine) acquire(p *Pool, k Key, body chatBody) (*lease, int, string, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	u := e.usage[k.Hash]
	if u == nil {
		u = &usage{Window: now}
		e.usage[k.Hash] = u
	}
	if now.Sub(u.Window) >= time.Minute {
		u.Window = now
		u.Requests = 0
	}
	if u.Active >= k.MaxConcurrency || u.Requests >= k.RPM {
		return nil, 429, "此密钥已达到并发或每分钟请求上限", max(1, int(time.Until(u.Window.Add(time.Minute)).Seconds())+1)
	}
	pinned := ""
	for _, m := range body.Messages {
		if m.Role != "tool" {
			continue
		}
		o, ok := e.owners[m.ToolCallID]
		if !ok || !o.Expires.After(now) || o.Hash != k.Hash {
			return nil, 400, "工具调用不存在、已过期或属于其他密钥，请使用原密钥继续会话", 0
		}
		if pinned != "" && pinned != o.AccountID {
			return nil, 400, "工具结果来自多个账号，请分别继续原会话", 0
		}
		state := e.states[o.AccountID]
		if state == nil || state.Epoch != o.Epoch {
			return nil, 409, "原工具会话已随账号重启结束，请开始新会话", 0
		}
		pinned = o.AccountID
	}
	var selected *State
	var chosen Account
	eligible := false
	selectedLoad := 0.0
	for _, a := range p.Accounts {
		if !a.Enabled || !permits(k, a) || (pinned != "" && pinned != a.ID) {
			continue
		}
		eligible = true
		s := e.states[a.ID]
		if s == nil || !s.Ready || !s.heartbeat.healthy() || s.Revision != a.Revision || s.Active >= a.MaxConcurrency || s.CooldownUntil.After(now) {
			continue
		}
		load := float64(s.Active) / float64(a.MaxConcurrency)
		if selected == nil || a.Priority < chosen.Priority ||
			(a.Priority == chosen.Priority && (load < selectedLoad ||
				(load == selectedLoad && s.LastUsed.Before(selected.LastUsed)))) {
			selected = s
			chosen = a
			selectedLoad = load
		}
	}
	if selected == nil {
		status := 503
		if eligible {
			status = 429
		}
		return nil, status, "此密钥范围内暂无可用账号，请稍后重试", 5
	}
	selected.Active++
	selected.LastUsed = now
	u.Active++
	u.Requests++
	return &lease{engine: e, state: selected, key: k, accountName: chosen.Name, usage: u}, 0, "", 0
}
func (l *lease) release() {
	l.once.Do(func() { l.engine.mu.Lock(); defer l.engine.mu.Unlock(); l.state.Active--; l.usage.Active-- })
}
func (l *lease) cooldown(status int, retry string) {
	var duration time.Duration
	switch {
	case status == 401 || status == 403:
		duration = 5 * time.Minute
	case status == 429:
		duration = time.Minute
	case status >= 500:
		duration = 10 * time.Second
	default:
		return
	}
	until := time.Now().Add(duration)
	if seconds, err := strconv.ParseFloat(retry, 64); err == nil {
		t := time.Now().Add(time.Duration(seconds * float64(time.Second)))
		if t.After(until) {
			until = t
		}
	} else if t, err := http.ParseTime(retry); err == nil && t.After(until) {
		until = t
	}
	l.engine.mu.Lock()
	defer l.engine.mu.Unlock()
	if until.After(l.state.CooldownUntil) {
		l.state.CooldownUntil = until
	}
	l.state.Error = fmt.Sprintf("上游返回 %d", status)
}
func (e *Engine) Sweep() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	for id, o := range e.owners {
		if !o.Expires.After(now) {
			delete(e.owners, id)
		}
	}
	for id, u := range e.usage {
		if u.Active == 0 && now.Sub(u.Window) > time.Minute {
			delete(e.usage, id)
		}
	}
}
