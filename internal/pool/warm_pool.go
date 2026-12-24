package pool

import (
	"sort"
	"time"
)

const (
	warmIdle   = 10 * time.Minute
	startBatch = 3
)

// Parking a process must not reset the heartbeat failure streak, score or
// Retry-After deadline. Do not retain sockets, credentials or probe readiness.
type coldScore struct {
	revision          int64
	failures, score   int
	scoreAt, cooldown time.Time
}

func (e *Engine) parkLocked(s *State) {
	s.decayScore(time.Now())
	s.Ready = false
	if s.failScore == 0 && s.heartbeat.failures == 0 && !s.CooldownUntil.After(time.Now()) {
		return
	}
	if e.coldScores == nil {
		e.coldScores = map[string]coldScore{}
	}
	e.coldScores[s.ID] = coldScore{s.Revision, s.heartbeat.failures, s.failScore, s.scoreAt, s.CooldownUntil}
}
func (e *Engine) restoreLocked(s *State) {
	if old, ok := e.coldScores[s.ID]; ok && old.revision == s.Revision {
		s.heartbeat.failures = old.failures
		s.failScore, s.scoreAt, s.CooldownUntil = old.score, old.scoreAt, old.cooldown
	}
	delete(e.coldScores, s.ID)
}

// Plan only resident workers and explicit demand. Dormant accounts participate
// only when the minimum is not met. The supervisor marks evictions before
// dropping Engine.mu so an account cannot gain a lease while being parked.
func (e *Engine) warmPlanLocked(p *Pool, now time.Time) (map[string]bool, []Account) {
	t := p.routing()
	const (
		cooling = iota
		idle
		recent
		requested
		protected
	)
	type candidate struct {
		a    *Account
		rank int
		used time.Time
	}
	rows := make([]candidate, 0, len(e.states)+len(e.wake))
	for id, until := range e.wake {
		a := t.byID[id]
		if !until.After(now) || !a.Enabled || e.parkedCooling(a, now) {
			delete(e.wake, id)
			continue
		}
		if s := e.states[id]; s == nil {
			rows = append(rows, candidate{&p.Accounts[t.position[id]], requested, until})
		} else if s.readyFor(a) {
			// A completed speculative start must not hold a place ahead of
			// another group's real demand for the entire reservation TTL.
			delete(e.wake, id)
		}
	}
	for _, row := range e.liveLocked(p).all {
		a, s := row.a, row.s
		if s.Failed && now.Before(s.RetryAt) {
			continue
		}
		c := candidate{a, idle, s.idleSince}
		if c.used.IsZero() {
			c.used = s.StartedAt
		}
		switch {
		case s.Active > 0 || s.toolUntil.After(now) || s.heartbeat.inFlight:
			c.rank = protected
		case s.CooldownUntil.After(now):
			c.rank = cooling
		case e.wake[a.ID].After(now):
			c.rank, c.used = requested, e.wake[a.ID]
		case now.Sub(c.used) < warmIdle:
			c.rank = recent
		}
		rows = append(rows, c)
	}
	sort.Slice(rows, func(i, j int) bool {
		x, y := rows[i], rows[j]
		if x.rank != y.rank {
			return x.rank > y.rank
		}
		if x.rank == requested && !x.used.Equal(y.used) {
			return x.used.Before(y.used)
		}
		if x.a.Priority != y.a.Priority {
			return x.a.Priority < y.a.Priority
		}
		if !x.used.Equal(y.used) {
			return x.used.After(y.used)
		}
		return t.position[x.a.ID] < t.position[y.a.ID]
	})
	keep := make(map[string]bool, len(rows))
	var start []Account
	add := func(a *Account) {
		if s := e.states[a.ID]; s == nil || s.Failed || s.Revision != a.Revision {
			// Don't evict a working resident for a start we can't do this round.
			if len(start) >= startBatch {
				return
			}
			start = append(start, *a)
		}
		keep[a.ID] = true
	}
	for _, c := range rows {
		if c.rank != protected && len(keep) >= p.MaxWarmAccounts {
			break
		}
		if c.rank < recent && len(keep) >= p.MinWarmAccounts {
			break
		}
		add(c.a)
	}
	if len(keep) < p.MinWarmAccounts {
		for _, a := range t.ordered {
			if len(keep) >= p.MinWarmAccounts || len(start) >= startBatch {
				break
			}
			if keep[a.ID] || e.parkedCooling(*a, now) {
				continue
			}
			if s := e.states[a.ID]; s != nil && s.Revision == a.Revision && s.Failed && now.Before(s.RetryAt) {
				continue
			}
			add(a)
		}
	}
	return keep, start
}
