package pool

import (
	"testing"
	"time"
)

func TestColdStandbyExpiresWithoutRefilling(t *testing.T) {
	now := time.Now()
	e := &Engine{states: map[string]*State{}}
	p := &Pool{MinWarmAccounts: 1, MaxWarmAccounts: 1, MinColdAccounts: 1, MaxColdAccounts: 4, ColdIdleMinutes: 30}
	accounts := map[string]Account{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		a := Account{ID: id, Enabled: true, Groups: []string{"g"}, MaxConcurrency: 1}
		accounts[id] = a
		p.Accounts = append(p.Accounts, a)
	}
	k := Key{Group: "g"}
	if !e.requestWarmLocked(p, k, now) || len(e.cold) != 3 || len(e.wake) != 1 {
		t.Fatalf("initial demand cold=%v wake=%v", e.cold, e.wake)
	}
	e.requestWarmLocked(p, k, now)
	if len(e.cold) != 3 || len(e.wake) != 1 {
		t.Fatal("pending wake duplicated")
	}
	clear(e.wake)
	e.requestWarmLocked(p, k, now)
	if len(e.cold) != 2 {
		t.Fatal("refilled above threshold")
	}
	clear(e.wake)
	e.requestWarmLocked(p, k, now)
	if len(e.cold) != 1 {
		t.Fatal("refilled before low water mark")
	}
	clear(e.wake)
	e.requestWarmLocked(p, k, now)
	if len(e.cold) != 3 {
		t.Fatal("did not refill at threshold")
	}
	clear(e.wake)
	e.states["d"] = &State{ID: "d", Ready: true, StartedAt: now}
	e.trimColdLocked(p, accounts, now.Add(29*time.Minute))
	if len(e.cold) != 3 {
		t.Fatal("expired early")
	}
	p.ColdIdleMinutes = 29
	later := now.Add(29 * time.Minute)
	e.trimColdLocked(p, accounts, later)
	for range 3 {
		e.warmPlanLocked(p, later)
		e.requestWarmLocked(p, k, later)
	}
	if len(e.cold) != 0 || len(e.wake) != 0 {
		t.Fatal("idle pool refilled after expiry")
	}
	e.states["d"].Active = 1
	if !e.requestWarmLocked(p, k, later) || len(e.cold) != 3 {
		t.Fatal("new demand did not refill")
	}
}

func TestColdScopeLimitsAndCooldown(t *testing.T) {
	now := time.Now()
	e := &Engine{coldScores: map[string]coldScore{"a": {cooldown: now.Add(time.Hour)}}}
	p := &Pool{MaxWarmAccounts: 1, MinColdAccounts: 0, MaxColdAccounts: 3, ColdIdleMinutes: 1}
	accounts := map[string]Account{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		a := Account{ID: id, Enabled: true, Groups: []string{"g"}}
		if id == "b" {
			a.Groups = []string{"other"}
		}
		accounts[id] = a
		p.Accounts = append(p.Accounts, a)
	}
	e.requestWarmLocked(p, Key{Group: "g"}, now)
	if len(e.cold) != 2 || len(e.wake) != 1 || e.wake["c"].IsZero() {
		t.Fatal(e.cold, e.wake)
	}
	e.requestWarmLocked(p, Key{Group: "other", AccountID: "b"}, now)
	if len(e.cold) != 2 || e.wake["b"].IsZero() {
		t.Fatal("bound wake populated cold pool")
	}
	e.standbyLocked(p, accounts["f"], now.Add(time.Second))
	p.MaxColdAccounts = 1
	e.trimColdLocked(p, accounts, now.Add(2*time.Second))
	if len(e.cold) != 1 || e.cold["f"].since.IsZero() {
		t.Fatal("trim should retain newest slot")
	}
	delete(accounts, "f")
	e.trimColdLocked(p, accounts, now.Add(3*time.Second))
	if len(e.cold) != 0 || !e.coldScores["a"].cooldown.After(now) {
		t.Fatal("invalid slot or cooldown reset")
	}
}
