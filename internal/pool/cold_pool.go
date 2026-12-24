package pool

import (
	"sort"
	"time"
)

// Only cold candidates live here. A dormant account has neither a worker nor
// a slot. Routing penalties are independent of the lifetime of a slot.
type coldSlot struct {
	group    string
	revision int64
	since    time.Time
}

func (slot coldSlot) valid(p *Pool, a Account, now time.Time) bool {
	return a.Enabled && len(a.Groups) == 1 && slot.revision == a.Revision && slot.group == a.Groups[0] && now.Sub(slot.since) < time.Duration(p.ColdIdleMinutes)*time.Minute
}

// Engine.mu guards all cold pool changes. Expiration never triggers a refill.
func (e *Engine) trimColdLocked(p *Pool, accounts map[string]Account, now time.Time) {
	counts := make(map[string]int)
	for id, slot := range e.cold {
		if !slot.valid(p, accounts[id], now) || e.states[id] != nil {
			delete(e.cold, id)
			logEvent("pool_dormant", "account", id, "idleSeconds", int(now.Sub(slot.since).Seconds()))
			continue
		}
		counts[slot.group]++
	}
	for group, n := range counts {
		if n <= p.MaxColdAccounts {
			continue
		}
		var ids []string
		for id, slot := range e.cold {
			if slot.group == group {
				ids = append(ids, id)
			}
		}
		sort.Slice(ids, func(i, j int) bool { return e.cold[ids[i]].since.Before(e.cold[ids[j]].since) })
		for _, id := range ids[:n-p.MaxColdAccounts] {
			delete(e.cold, id)
			logEvent("pool_dormant", "account", id, "reason", "limit")
		}
	}
}

func (e *Engine) addColdLocked(a Account, now time.Time) {
	if e.cold == nil {
		e.cold = make(map[string]coldSlot)
	}
	e.cold[a.ID] = coldSlot{group: a.Groups[0], revision: a.Revision, since: now}
}

// An idle worker can join the standby list without displacing existing slots.
func (e *Engine) standbyLocked(p *Pool, a Account, now time.Time) {
	n := 0
	for _, slot := range e.cold {
		if slot.group == a.Groups[0] {
			n++
		}
	}
	if e.coldScores[a.ID].cooldown.After(now) {
		logEvent("pool_dormant", "account", a.ID, "reason", "cooldown")
		return
	}
	if n >= p.MaxColdAccounts {
		logEvent("pool_dormant", "account", a.ID, "reason", "full")
		return
	}
	e.addColdLocked(a, now)
	logEvent("pool_cold", "account", a.ID)
}

// Wake reservations are shared by all waiters. The common path stops as soon
// as enough live accounts are available, without looking at the cold catalog.
func (e *Engine) requestWarmLocked(p *Pool, k Key, now time.Time) bool {
	if p.MaxWarmAccounts == 0 {
		return false
	}
	t := p.routing()
	need := min(1+timeoutRetries, p.MaxWarmAccounts, t.count(k))
	if need == 0 {
		return false
	}
	if k.AccountID != "" {
		a := t.byID[k.AccountID]
		if s := e.states[a.ID]; s != nil {
			return !s.Failed && !s.Stopping && !s.readyFor(a) && now.Sub(s.StartedAt) < 30*time.Second
		}
		if e.parkedCooling(a, now) {
			return false
		}
		if !e.wake[a.ID].After(now) {
			e.wakeLocked(a.ID, now)
		}
		return true
	}
	warming, available := false, false
	saturated := 0
	for _, row := range e.liveLocked(p).groups[k.Group] {
		a, s := row.a, row.s
		if s.Failed || s.Stopping || s.CooldownUntil.After(now) {
			continue
		}
		if s.Active >= a.MaxConcurrency {
			if s.readyFor(*a) {
				saturated++
			}
			continue
		}
		if s.Ready {
			need--
			if s.heartbeat.probed() {
				available = true
			} else if !s.StartedAt.IsZero() {
				warming = true
			}
		} else if now.Sub(s.StartedAt) < 30*time.Second {
			warming = true
			need--
		}
		if need == 0 {
			return warming
		}
	}
	// A replacement cannot increase capacity if every resident slot is
	// already serving this group. Do not churn workers on overload.
	if saturated >= p.MaxWarmAccounts {
		return false
	}
	// Never evict another group's worker merely to prepare speculative retries.
	if available {
		need = min(need, p.MaxWarmAccounts-len(e.states))
	}
	if need <= 0 {
		return warming
	}
	for id, until := range e.wake {
		if !until.After(now) || e.states[id] != nil {
			continue
		}
		if a := t.byID[id]; a.Enabled && permits(k, a) {
			warming = true
			need--
		} else if available {
			// Other groups' pending starts also consume the spare budget.
			need--
		}
		if need == 0 {
			return warming
		}
	}
	// Only the best K standby candidates are consumed, even if the admin
	// configured a very large cold pool. Keep the count for the refill rule.
	var best standbyCandidates
	count := 0
	for id, slot := range e.cold {
		if slot.group != k.Group || e.states[id] != nil || e.wake[id].After(now) {
			continue
		}
		if a := t.byID[id]; slot.valid(p, a, now) && !e.parkedCooling(a, now) {
			count++
			best.offer(t, &p.Accounts[t.position[id]])
		}
	}
	for need > 0 {
		if count <= p.MinColdAccounts && count < p.MaxColdAccounts {
			count = e.refillColdLocked(p, t.groups[k.Group], count, &best, now)
		}
		n := min(need, count)
		if n == 0 {
			break
		}
		for _, a := range best[:n] {
			e.wakeLocked(a.ID, now)
		}
		copy(best[:], best[n:])
		clear(best[len(best)-n:])
		count -= n
		need -= n
		warming = true
	}
	return warming
}

// Bounded insertion avoids sorting or copying a group's entire standby list.
type standbyCandidates [1 + timeoutRetries]*Account

func (best *standbyCandidates) offer(t *routingTable, a *Account) {
	for i, b := range best {
		if b == nil || a.Priority < b.Priority || (a.Priority == b.Priority && t.position[a.ID] < t.position[b.ID]) {
			copy(best[i+1:], best[i:])
			best[i] = a
			return
		}
	}
}

func (e *Engine) parkedCooling(a Account, now time.Time) bool {
	old := e.coldScores[a.ID]
	return old.revision == a.Revision && old.cooldown.After(now)
}

func (e *Engine) wakeLocked(id string, now time.Time) {
	if e.wake == nil {
		e.wake = make(map[string]time.Time)
	}
	delete(e.cold, id)
	e.wake[id] = now.Add(20 * time.Second)
	e.signalDemandLocked()
}

func (e *Engine) signalDemandLocked() {
	select {
	case e.demand <- struct{}{}:
	default:
	}
}

// Walk the preordered group only at its low water mark. Stop at the configured
// standby limit instead of allocating and sorting all dormant accounts.
func (e *Engine) refillColdLocked(p *Pool, group []*Account, count int, best *standbyCandidates, now time.Time) int {
	for _, a := range group {
		if count >= p.MaxColdAccounts {
			break
		}
		if e.states[a.ID] != nil || e.wake[a.ID].After(now) || e.parkedCooling(*a, now) {
			continue
		}
		if slot, ok := e.cold[a.ID]; ok && slot.valid(p, *a, now) {
			continue
		}
		e.addColdLocked(*a, now)
		// Existing standby accounts are consumed first. New entries are
		// already in priority order and must not jump the queue on refill.
		if count < len(best) {
			best[count] = a
		}
		count++
	}
	return count
}
