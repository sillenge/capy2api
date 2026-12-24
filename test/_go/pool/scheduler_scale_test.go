package pool

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Exercise the real decoded, versioned snapshot without starting device workers
// or talking to upstreams. Keep live capacity constant as the catalog grows.
func scaleRuntime(t testing.TB, size, live int) *runtime {
	t.Helper()
	dir := t.TempDir()
	db, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store := &Store{db: db}
	e := newEngine(store, time.Second)
	p := Pool{Version: 1, Keys: []Key{}, MaxWarmAccounts: live, MinWarmAccounts: live}
	now := time.Now()
	for i := range size {
		id := fmt.Sprintf("a%06d", i)
		p.Accounts = append(p.Accounts, Account{ID: id, Groups: []string{"g"}, Enabled: true, MaxConcurrency: 16, Priority: i % 5})
		if i < live {
			e.states[id] = &State{ID: id, StartedAt: now, Ready: true, ServerReady: true, heartbeat: heartbeatState{checkedAt: now}}
		}
	}
	if err := putState(db, "", poolDoc, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return &runtime{engine: e, pool: loaded, options: Options{Data: dir}, proxyStore: &ProxyStore{db: db}}
}

func BenchmarkPoolScale(b *testing.B) {
	for _, size := range []int{200, 1000, 5000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			r := scaleRuntime(b, size, 30)
			for _, bound := range []bool{false, true} {
				k := Key{Hash: "test", Group: "g", MaxConcurrency: 60, RPM: 1 << 30}
				if bound {
					k.AccountID = r.pool.Accounts[29].ID
				}
				b.Run(fmt.Sprintf("Acquire/bound=%t", bound), func(b *testing.B) {
					b.ReportAllocs()
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							l, code, _, _ := r.engine.acquire(r.pool, k, chatBody{})
							if code != 0 {
								b.Errorf("acquire: %d", code)
								return
							}
							l.release()
						}
					})
				})
			}
			b.Run("Reconcile", func(b *testing.B) {
				if err := r.reconcile(); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if err := r.reconcile(); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("Overview", func(b *testing.B) {
				a, err := newAdmin(b.Context(), r)
				if err != nil {
					b.Fatal(err)
				}
				defer a.jobs.close()
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if err := a.overview(httptest.NewRecorder()); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func TestRoutingSnapshotReloadAndScope(t *testing.T) {
	r := scaleRuntime(t, 1000, 30)
	e, old := r.engine, r.pool
	id := old.Accounts[0].ID
	k := Key{Group: "g", Hash: "k", MaxConcurrency: 2, RPM: 10}
	if !e.hasReadyAccount(old, k) {
		t.Fatal("missing live index")
	}
	if err := e.Store.Edit(func(p *Pool) error {
		p.Accounts[0].Groups = []string{"private"}
		p.Accounts[1].Revision++
		p.Accounts[2].Enabled = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if old.routing().count(k) != 1000 || p.routing().count(k) != 998 {
		t.Fatal("catalog changed in place or stale scope")
	}
	for _, a := range p.Accounts[:3] {
		k.AccountID = a.ID
		if e.hasReadyAccount(p, k) {
			t.Fatalf("stale binding: %s", a.ID)
		}
	}
	k.AccountID = id
	if l, code, _, _ := e.acquire(p, k, chatBody{}); l != nil || code != 503 || len(e.wake) != 0 {
		t.Fatal("bound key escaped group")
	}
	k.AccountID, k.Group = "", "private"
	l, code, _, _ := e.acquire(p, k, chatBody{})
	if code != 0 || l.state.ID != id {
		t.Fatal("new group missed live worker")
	}
	l.release()
}

func TestLargeCatalogConcurrentReservations(t *testing.T) {
	r := scaleRuntime(t, 5000, 30)
	e, p := r.engine, r.pool
	const clients, requests = 32, 500
	k := Key{Group: "g", Hash: "shared", MaxConcurrency: clients, RPM: clients * requests}
	var wg sync.WaitGroup
	for range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range requests {
				l, code, _, _ := e.acquire(p, k, chatBody{})
				if code != 0 {
					t.Errorf("acquire: %d", code)
					return
				}
				l.release()
			}
		}()
	}
	for range 5 {
		if err := r.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if u := e.usage[k.Hash]; u.Active != 0 || u.Requests != clients*requests || len(e.states) != 30 || len(e.wake) != 0 {
		t.Fatalf("usage=%+v states=%d pending=%d", u, len(e.states), len(e.wake))
	}
	for id, s := range e.states {
		if s.Active != 0 {
			t.Fatalf("leaked slot: %s", id)
		}
	}
}

func TestStreamLatencyBreaksTiesWithoutOverridingAffinity(t *testing.T) {
	r := scaleRuntime(t, 2, 2)
	e, p := r.engine, r.pool
	if err := e.Store.Edit(func(p *Pool) error { p.Accounts[1].Priority = 0; return nil }); err != nil {
		t.Fatal(err)
	}
	p, err := e.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	a, b := e.states[p.Accounts[0].ID], e.states[p.Accounts[1].ID]
	now := time.Now()
	k := Key{Group: "g"}
	check := func(at time.Time, body chatBody, want *State) {
		t.Helper()
		got, _, _, _, _ := e.selectAccountLocked(p, k, body, nil, at)
		if got != want {
			t.Fatalf("got %v, want %s", got, want.ID)
		}
	}
	a.latency.record(25*time.Second, now)
	check(now, chatBody{}, a)
	for range 2 {
		a.latency.record(25*time.Second, now)
	}
	check(now, chatBody{}, b)
	check(now.Add(latencyWindow), chatBody{}, a)
	var body chatBody
	if err := json.Unmarshal([]byte(`{"messages":[{"role":"tool","tool_call_id":"call"}]}`), &body); err != nil {
		t.Fatal(err)
	}
	e.owners["call"] = owner{AccountID: a.ID, Epoch: a.Epoch, Expires: now.Add(time.Minute)}
	check(now, body, a)
	a.Epoch = "replacement"
	check(now, body, b)
	k.AccountID = a.ID
	check(now, chatBody{}, a)
}

func TestSaturatedGroupDoesNotChurnResidents(t *testing.T) {
	r := scaleRuntime(t, 200, 3)
	e, p := r.engine, r.pool
	for _, s := range e.states {
		s.Active = 16
	}
	k := Key{Group: "g", Hash: "test", MaxConcurrency: 10, RPM: 10}
	if l, code, _, _ := e.acquire(p, k, chatBody{}); l != nil || code != 429 || len(e.wake) != 0 {
		t.Fatal("busy workers caused pointless replacements")
	}
	e.states[p.Accounts[1].ID].Active = 0
	l, code, _, _ := e.acquire(p, k, chatBody{})
	if code != 0 || l.state.ID != p.Accounts[1].ID || len(e.wake) != 0 {
		t.Fatal("available worker was not reused")
	}
	l.release()
}

func TestStandbyTopKAndBoundedStartBatch(t *testing.T) {
	r := scaleRuntime(t, 1000, 30)
	e, p := r.engine, r.pool
	clear(e.states)
	now := time.Now()
	_, starts := e.warmPlanLocked(p, now)
	if len(starts) != startBatch {
		t.Fatalf("unbounded startup plan %d", len(starts))
	}
	for _, a := range p.Accounts {
		e.addColdLocked(a, now)
	}
	if !e.requestWarmLocked(p, Key{Group: "g"}, now) || len(e.wake) != 3 {
		t.Fatal("wrong standby window")
	}
	for _, i := range []int{0, 5, 10} {
		if !e.wake[p.Accounts[i].ID].After(now) {
			t.Fatal("standby priority or order lost")
		}
	}
}

func TestBurstOnlyEvictsWorkersItCanReplace(t *testing.T) {
	r := scaleRuntime(t, 200, 30)
	e, p := r.engine, r.pool
	now := time.Now()
	for _, a := range p.Accounts[30:90] {
		e.wakeLocked(a.ID, now)
	}
	keep, starts := e.warmPlanLocked(p, now)
	kept := 0
	for id := range e.states {
		if keep[id] {
			kept++
		}
	}
	if kept != 30-startBatch || len(starts) != startBatch {
		t.Fatalf("kept=%d starts=%d", kept, len(starts))
	}
}
