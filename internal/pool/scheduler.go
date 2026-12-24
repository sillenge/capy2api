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

// A failed heartbeat or a chat attempt without a response adds one point to
// an account's failure score and one point decays every failScoreDecay. A
// higher score ranks the account lower for new requests; zero is the best
// rank. The score never affects the consecutive-failure login check. A timed
// out chat attempt also keeps the account out of selection for timeoutCooldown.
const (
	failScoreDecay         = 10 * time.Minute
	defaultResponseTimeout = 38 * time.Second
	timeoutCooldown        = 3 * time.Minute
)

type State struct {
	toolUntil, idleSince                        time.Time
	ID, Socket, Secret, Epoch                   string
	Revision                                    int64
	Ready, ServerReady, Failed, Stopping        bool
	Active                                      int
	LastUsed, CooldownUntil, StartedAt, RetryAt time.Time
	Error                                       string
	children                                    []*child
	heartbeat                                   heartbeatState
	latency                                     streamLatency
	failScore                                   int
	scoreAt                                     time.Time
}

// decayScore drops one point per full failScoreDecay since the score last
// changed. Callers hold Engine.mu.
func (s *State) decayScore(now time.Time) {
	if s.failScore <= 0 {
		s.failScore, s.scoreAt = 0, time.Time{}
		return
	}
	if s.scoreAt.IsZero() {
		s.scoreAt = now
		return
	}
	steps := int(now.Sub(s.scoreAt) / failScoreDecay)
	if steps <= 0 {
		return
	}
	if steps >= s.failScore {
		s.failScore, s.scoreAt = 0, time.Time{}
		return
	}
	s.failScore -= steps
	s.scoreAt = s.scoreAt.Add(time.Duration(steps) * failScoreDecay)
}

// addFailScore records one failure. Callers hold Engine.mu.
func (s *State) addFailScore(now time.Time) {
	s.decayScore(now)
	if s.failScore == 0 {
		s.scoreAt = now
	}
	s.failScore++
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
	live       liveIndex
	waiters    map[*warmWaiter]struct{}
	demand     chan struct{}
	cold       map[string]coldSlot
	coldScores map[string]coldScore
	wake       map[string]time.Time
	breaker    retryBreaker
	mu         sync.Mutex
	Store      *Store
	states     map[string]*State
	usage      map[string]*usage
	owners     map[string]owner
	timeout    time.Duration
	transport  *http.Transport
	// On-demand timeout heartbeats start from HTTP handlers rather than the
	// supervisor loop. Track them separately so shutdown can wait safely.
	heartbeatWG     sync.WaitGroup
	heartbeatClosed bool
	heartbeatActive bool // One periodic or manual probe at a time, guarded by mu.
	initialProbes   int
	// responseTimeout bounds how long one account attempt may go without
	// producing a response before the gateway closes it and tries another one.
	responseTimeout time.Duration
}

func (e *Engine) answerTimeout() time.Duration {
	if e.responseTimeout > 0 {
		return e.responseTimeout
	}
	return defaultResponseTimeout
}

func newEngine(store *Store, timeout time.Duration) *Engine {
	return &Engine{Store: store, demand: make(chan struct{}, 1), states: map[string]*State{}, usage: map[string]*usage{}, owners: map[string]owner{}, timeout: timeout, responseTimeout: defaultResponseTimeout,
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
	queuedAt    time.Time
	engine      *Engine
	state       *State
	key         Key
	accountName string
	usage       *usage
	once        sync.Once
}

// Engine.mu protects both the device state and its latest heartbeat.
func (s *State) readyFor(a Account) bool {
	return s != nil && s.Revision == a.Revision && s.Ready && !s.Stopping && !s.Failed && s.heartbeat.probed()
}

// Readiness is not a capacity reservation. Never expose other groups' state.
func (e *Engine) hasReadyAccount(p *Pool, k Key) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if k.AccountID != "" {
		row := e.boundLocked(p, k)
		return row.s != nil && row.s.readyFor(*row.a)
	}
	for _, row := range e.liveLocked(p).groups[k.Group] {
		if row.s.readyFor(*row.a) {
			return true
		}
	}
	return false
}

func (e *Engine) acquire(p *Pool, k Key, body chatBody) (*lease, int, string, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.acquireLocked(p, k, body)
}

func (e *Engine) acquireLocked(p *Pool, k Key, body chatBody) (*lease, int, string, int) {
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
	selected, chosen, status, message, retry := e.selectAccountLocked(p, k, body, nil, now)
	if selected == nil && retry == 0 {
		return nil, status, message, retry
	}
	if selected == nil && len(e.waiters) >= warmWaitLimit {
		return nil, 429, "账号唤醒等待队列已满，请稍后重试", 1
	}
	warming := (selected == nil || k.AccountID == "") && e.requestWarmLocked(p, k, now)
	if selected == nil && warming {
		return nil, 503, warmingMessage, 1
	}
	if selected == nil {
		return nil, status, message, retry
	}
	delete(e.wake, selected.ID)
	selected.Active++
	selected.LastUsed = now
	u.Active++
	u.Requests++
	return &lease{engine: e, state: selected, key: k, accountName: chosen.Name, usage: u}, 0, "", 0
}

// selectAccountLocked chooses a ready account that is not in excluded. The
// gateway uses excluded to guarantee that timeout retries never reuse an
// account already tried for the same client request.
func (e *Engine) selectAccountLocked(p *Pool, k Key, body chatBody, excluded map[string]bool, now time.Time) (*State, Account, int, string, int) {
	// Tool results still prefer the account that produced the call, but they no
	// longer require the same key. Unknown, expired or mixed owners simply fall
	// back to normal routing: the forwarded history lets any account resume.
	var pinned owner
	for _, m := range body.Messages {
		if m.Role != "tool" {
			continue
		}
		o, ok := e.owners[m.ToolCallID]
		if !ok || !o.Expires.After(now) {
			continue
		}
		if pinned.AccountID != "" && (pinned.AccountID != o.AccountID || pinned.Epoch != o.Epoch) {
			pinned = owner{}
			break
		}
		pinned = o
	}
	var selected liveAccount
	budget := e.answerTimeout()
	busy := false
	consider := func(row liveAccount) bool {
		a, s := row.a, row.s
		if s == nil || excluded[a.ID] || !s.readyFor(*a) {
			return false
		}
		if s.Active >= a.MaxConcurrency || s.CooldownUntil.After(now) {
			busy = true
			return false
		}
		s.decayScore(now)
		if a.ID == pinned.AccountID && s.Epoch == pinned.Epoch {
			selected = row
			return true
		}
		if row.betterThan(selected, now, budget) {
			selected = row
		}
		return false
	}
	if k.AccountID != "" {
		consider(e.boundLocked(p, k))
	} else {
		for _, row := range e.liveLocked(p).groups[k.Group] {
			if consider(row) {
				break
			}
		}
	}
	if selected.s != nil {
		return selected.s, *selected.a, 0, "", 0
	}
	if busy {
		return nil, Account{}, 429, "此密钥范围内的就绪账号并发已满或正在冷却，请稍后重试", 5
	}
	t := p.routing()
	eligible := t.count(k)
	if eligible == 0 {
		return nil, Account{}, 503, "此密钥范围内没有已启用的账号", 0
	}
	for id, skip := range excluded {
		if a := t.byID[id]; skip && a.Enabled && permits(k, a) {
			eligible--
		}
	}
	if eligible == 0 {
		return nil, Account{}, 503, "此密钥范围内没有其他可用账号", 0
	}
	return nil, Account{}, 503, "账号尚未就绪，请检查管理页的设备通道和心跳状态", 5
}

// switchAccount releases the lease's current account slot and reserves a
// different eligible account without charging the API key's RPM again.
func (e *Engine) switchAccount(l *lease, p *Pool, body chatBody, excluded map[string]bool) (int, string, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if l.state != nil {
		l.releaseAccountLocked()
	}
	now := time.Now()
	selected, chosen, status, message, retry := e.selectAccountLocked(p, l.key, body, excluded, now)
	if selected == nil {
		return status, message, retry
	}
	selected.Active++
	selected.LastUsed = now
	delete(e.wake, selected.ID)
	l.state = selected
	l.accountName = chosen.Name
	return 0, "", 0
}

func (l *lease) releaseAccountLocked() {
	s := l.state
	l.state = nil
	s.Active--
	s.idleSince = time.Now()
	e := l.engine
	e.notifyLocked(s.ID)
	if s.Active == 0 && len(e.waiters) != 0 && len(e.wake) != 0 {
		// Another group may have been waiting for a resident worker to drain.
		e.signalDemandLocked()
	}
}

func (l *lease) release() {
	l.once.Do(func() {
		l.engine.mu.Lock()
		defer l.engine.mu.Unlock()
		if l.state != nil {
			l.releaseAccountLocked()
		}
		l.usage.Active--
	})
}
func (l *lease) timeout() {
	l.engine.mu.Lock()
	state := l.state
	if state != nil {
		now := time.Now()
		state.addFailScore(now)
		until := now.Add(timeoutCooldown)
		if until.After(state.CooldownUntil) {
			state.CooldownUntil = until
		}
	}
	l.engine.mu.Unlock()
	// The probe updates heartbeat status and the consecutive-failure counter
	// without adding a second point for the same timed-out request.
	if state != nil {
		l.engine.triggerTimeoutHeartbeatWithoutScore(state)
	}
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
