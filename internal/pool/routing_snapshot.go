package pool

import (
	"cmp"
	"slices"
	"time"
)

// A catalog is built once per validated database version, never per request or
// supervisor tick. Pointers in the priority lists refer to this immutable Pool.
type routingTable struct {
	byID     map[string]Account
	position map[string]int
	ordered  []*Account
	groups   map[string][]*Account
}

func (p *Pool) routing() *routingTable {
	if p.routes != nil {
		return p.routes
	}
	t := &routingTable{
		byID:     make(map[string]Account, len(p.Accounts)),
		position: make(map[string]int, len(p.Accounts)),
		ordered:  make([]*Account, 0, len(p.Accounts)),
		groups:   make(map[string][]*Account),
	}
	for i := range p.Accounts {
		a := &p.Accounts[i]
		t.byID[a.ID], t.position[a.ID] = *a, i
		if a.Enabled {
			t.ordered = append(t.ordered, a)
		}
	}
	slices.SortStableFunc(t.ordered, func(a, b *Account) int { return cmp.Compare(a.Priority, b.Priority) })
	for _, a := range t.ordered {
		for _, g := range a.Groups {
			t.groups[g] = append(t.groups[g], a)
		}
	}
	return t
}

func (t *routingTable) count(k Key) int {
	if k.AccountID == "" {
		return len(t.groups[k.Group])
	}
	if a := t.byID[k.AccountID]; a.Enabled && permits(k, a) {
		return 1
	}
	return 0
}

type liveAccount struct {
	a *Account
	s *State
}

// Only membership is cached. Readiness, active slots, cooldown and score are
// read live under Engine.mu, in the same critical section as reservation.
type liveIndex struct {
	pool   *Pool
	all    []liveAccount
	groups map[string][]liveAccount
}

func (e *Engine) liveLocked(p *Pool) *liveIndex {
	if e.live.pool == p && p.routes != nil {
		return &e.live
	}
	t := p.routing()
	idx := liveIndex{pool: p, all: make([]liveAccount, 0, len(e.states)), groups: make(map[string][]liveAccount)}
	for id, s := range e.states {
		i, ok := t.position[id]
		if !ok {
			continue
		}
		a := &p.Accounts[i]
		if a.Enabled && s.Revision == a.Revision {
			idx.all = append(idx.all, liveAccount{a, s})
		}
	}
	// Keep configuration order as the final tie-breaker, not Go map order.
	slices.SortFunc(idx.all, func(x, y liveAccount) int { return cmp.Compare(t.position[x.a.ID], t.position[y.a.ID]) })
	for _, row := range idx.all {
		for _, g := range row.a.Groups {
			idx.groups[g] = append(idx.groups[g], row)
		}
	}
	e.live = idx
	return &e.live
}

func (e *Engine) boundLocked(p *Pool, k Key) liveAccount {
	i, ok := p.routing().position[k.AccountID]
	if ok {
		a, s := &p.Accounts[i], e.states[k.AccountID]
		if a.Enabled && permits(k, *a) && s != nil && s.Revision == a.Revision {
			return liveAccount{a, s}
		}
	}
	return liveAccount{}
}

// A streaming latency penalty is only a tie breaker. A single long prompt
// must not demote an account, and stale samples must not starve it forever.
type streamLatency struct {
	mean    time.Duration
	samples int
	last    time.Time
}

const latencyWindow = 5 * time.Minute

func (l *streamLatency) record(elapsed time.Duration, now time.Time) {
	if l.samples == 0 || now.Sub(l.last) >= latencyWindow {
		*l = streamLatency{elapsed, 1, now}
		return
	}
	l.mean += (elapsed - l.mean) / 4
	l.samples++
	l.last = now
}

func (l *streamLatency) slow(now time.Time, budget time.Duration) bool {
	return l.samples >= 3 && now.Sub(l.last) < latencyWindow && l.mean >= budget/2
}

func (x liveAccount) betterThan(y liveAccount, now time.Time, budget time.Duration) bool {
	if y.s == nil {
		return true
	}
	if x.s.failScore != y.s.failScore {
		return x.s.failScore < y.s.failScore
	}
	if x.a.Priority != y.a.Priority {
		return x.a.Priority < y.a.Priority
	}
	xLoad, yLoad := float64(x.s.Active)/float64(x.a.MaxConcurrency), float64(y.s.Active)/float64(y.a.MaxConcurrency)
	if xLoad != yLoad {
		return xLoad < yLoad
	}
	if a, b := x.s.latency.slow(now, budget), y.s.latency.slow(now, budget); a != b {
		return !a
	}
	return x.s.LastUsed.Before(y.s.LastUsed)
}
