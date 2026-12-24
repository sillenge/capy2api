package pool

import (
	"context"
	"time"
)

// Only cold starts wait. Already exhausted key budgets and saturated pools
// without a replacement remain immediate 429s. Limit retained request bodies.
const (
	warmWaitLimit   = 64
	warmWaitTimeout = 15 * time.Second
)

type warmWaiter struct {
	routes  *routingTable
	key     Key
	changed chan struct{}
}

// Called in the same critical section as the failed reservation: the first
// heartbeat cannot land between checking readiness and registering interest.
func (e *Engine) enqueueLocked(p *Pool, k Key) *warmWaiter {
	if len(e.waiters) >= warmWaitLimit {
		return nil
	}
	remaining := k.MaxConcurrency
	for w := range e.waiters {
		if w.key.Hash == k.Hash {
			remaining--
		}
	}
	if remaining <= 0 {
		return nil
	}
	if e.waiters == nil {
		e.waiters = make(map[*warmWaiter]struct{})
	}
	w := &warmWaiter{p.routing(), k, make(chan struct{}, 1)}
	e.waiters[w] = struct{}{}
	return w
}

// Empty id invalidates all scopes (including revoked keys). Each waiter must
// authenticate again and atomically reserve a real slot after notification.
func (e *Engine) notifyLocked(id string) {
	for w := range e.waiters {
		if id != "" {
			a := w.routes.byID[id]
			if !a.Enabled || !permits(w.key, a) {
				continue
			}
		}
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) waitWarm(ctx context.Context, w *warmWaiter, deadline time.Time) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-w.changed:
	case <-ctx.Done():
	case <-timer.C:
	}
	e.mu.Lock()
	delete(e.waiters, w)
	e.mu.Unlock()
}
