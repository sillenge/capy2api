package pool

import (
	"context"

	"capy-proxy/internal/gateway/store"
)

// ManagedAccount is the live projection of an admin account. It is never
// serialized to the native panel's auth directory.
type ManagedAccount struct {
	Account        *store.Account
	ID, Group      string
	MaxConcurrency int
	Revision       int64
}

type Access struct{ AccountID, Group string }
type accessKey struct{}

func WithAccess(ctx context.Context, access Access) context.Context {
	return context.WithValue(ctx, accessKey{}, access)
}

// Check even on pinned retries and queue wakeups: a group may have changed
// while a caller waited. Native keys and admin-issued keys are disjoint.
func (e *Entry) permits(ctx context.Context) bool {
	access, managed := ctx.Value(accessKey{}).(Access)
	if e.managed == nil {
		return !managed
	}
	return managed && access.Group == e.managed.Group && (access.AccountID == "" || access.AccountID == e.managed.ID)
}

// SyncManaged replaces only the SQLite-backed subset, keeping live counters
// and leases intact when just the group's membership or limits changed.
func (p *Pool) SyncManaged(accounts []ManagedAccount) (removed, added []*store.Account) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := make(map[string]*ManagedAccount, len(accounts))
	for i := range accounts {
		a := accounts[i]
		next[a.Account.UID] = &a
	}
	for uid, e := range p.entries {
		if e.managed == nil {
			delete(next, uid)
			continue
		}
		a := next[uid]
		if a != nil && e.managed.ID == a.ID && e.managed.Revision == a.Revision {
			e.mu.Lock()
			e.managed = a
			e.mu.Unlock()
			delete(next, uid)
			continue
		}
		removed = append(removed, e.Acc)
		delete(p.entries, uid)
		delete(p.device, uid)
	}
	for uid, a := range next {
		e := p.newEntryLocked(a.Account)
		e.managed = a
		if e.requireDevice {
			e.deviceKnown = true
			e.deviceOnline = false
		}
		p.entries[uid] = e
		added = append(added, a.Account)
	}
	p.notifyLocked()
	p.signalHeadLocked()
	return removed, added
}

func (e *Entry) ManagedID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.managed != nil {
		return e.managed.ID
	}
	return ""
}
