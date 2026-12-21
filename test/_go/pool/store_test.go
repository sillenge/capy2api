package pool

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func validPoolJSON(t *testing.T) map[string]any {
	t.Helper()
	var value map[string]any
	data := `{"version":1,"accounts":[{"id":"alice","groups":["friends"],"enabled":true,"maxConcurrency":2,"priority":0}],"keys":[{"id":"friend","enabled":true,"group":"friends","maxConcurrency":2,"rpm":60}]}`
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		t.Fatal(err)
	}
	value["keys"].([]any)[0].(map[string]any)["hash"] = testHash("secret")
	return value
}

func TestPoolVersionOneValidation(t *testing.T) {
	for _, field := range []string{"enabled", "priority", "maxConcurrency", "revision", "id"} {
		t.Run("account-null-"+field, func(t *testing.T) {
			value := validPoolJSON(t)
			value["accounts"].([]any)[0].(map[string]any)[field] = nil
			data, _ := json.Marshal(value)
			if _, err := decodePool(data); err == nil {
				t.Fatal("invalid account accepted")
			}
		})
	}
	for _, field := range []string{"enabled", "hash", "maxConcurrency", "rpm"} {
		t.Run("key-null-"+field, func(t *testing.T) {
			value := validPoolJSON(t)
			value["keys"].([]any)[0].(map[string]any)[field] = nil
			data, _ := json.Marshal(value)
			if _, err := decodePool(data); err == nil {
				t.Fatal("invalid key accepted")
			}
		})
	}
	value := validPoolJSON(t)
	data, _ := json.Marshal(value)
	p, err := decodePool(data)
	if err != nil || p.Accounts[0].Revision != 0 {
		t.Fatal("legacy missing revision rejected", err)
	}
	if k, ok := p.authenticate("secret"); !ok || k.ID != "friend" {
		t.Fatal("legacy key cannot authenticate")
	}
	// Missing account/key groups fall back to the default group.
	legacy := validPoolJSON(t)
	delete(legacy["accounts"].([]any)[0].(map[string]any), "groups")
	delete(legacy["keys"].([]any)[0].(map[string]any), "group")
	data, _ = json.Marshal(legacy)
	fallback, err := decodePool(data)
	if err != nil || fallback.DefaultGroup != "default" || fallback.Accounts[0].Groups[0] != "default" ||
		fallback.Keys[0].Group != "default" || !slices.Contains(fallback.AccountGroups, "default") {
		t.Fatalf("ungrouped legacy rows were not moved to the default group: %+v, %v", fallback, err)
	}
	if _, ok := p.authenticate(""); ok {
		t.Fatal("empty key accepted")
	}
	value["keys"].([]any)[0].(map[string]any)["accountId"] = "missing"
	data, _ = json.Marshal(value)
	if _, err := decodePool(data); err == nil {
		t.Fatal("unknown bound account accepted")
	}
}

func TestHeartbeatIntervalValidation(t *testing.T) {
	value := validPoolJSON(t)
	data, _ := json.Marshal(value)
	p, err := decodePool(data)
	if err != nil || p.HeartbeatIntervalSeconds != defaultHeartbeatInterval {
		t.Fatalf("legacy settings default: %v", err)
	}
	for _, invalid := range []any{nil, true, "60", 0, -1, 1.5, 86401} {
		value["heartbeatIntervalSeconds"] = invalid
		data, _ = json.Marshal(value)
		if _, err := decodePool(data); err == nil {
			t.Errorf("accepted invalid heartbeat interval %#v", invalid)
		}
	}
	value["heartbeatIntervalSeconds"] = 123
	data, _ = json.Marshal(value)
	p, err = decodePool(data)
	if err != nil || p.HeartbeatIntervalSeconds != 123 {
		t.Fatalf("valid settings not loaded: %v", err)
	}
}

func TestStoreAtomicReloadAndConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pool.json")
	value := validPoolJSON(t)
	if err := writePrivateJSON(file, value); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: testState(t, dir)}
	original, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	cached, _ := store.Load()
	if cached != original {
		t.Fatal("unchanged snapshot not cached")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				p, err := store.Load()
				if err != nil || len(p.Accounts) != 1 {
					t.Error("concurrent reader observed invalid snapshot", err)
					return
				}
			}
		}()
	}
	writerDB, err := connectState(store.db.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writerDB.Close() })
	writer := &Store{db: writerDB}
	for i := range 20 {
		if err := writer.Edit(func(p *Pool) error { p.Keys[0].Enabled = i%2 == 0; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	current, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := current.authenticate("secret"); ok {
		t.Fatal("revoked key remains valid")
	}
	if _, ok := original.authenticate("secret"); !ok {
		t.Fatal("previous snapshot mutated")
	}
}

func TestPrivateJSONPermissionsAndFailedWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private", "value.json")
	if err := writePrivateJSON(file, map[string]int{"value": 1}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{{file, 0600}, {filepath.Dir(file), 0700}} {
		info, err := os.Stat(item.path)
		if err != nil || info.Mode().Perm() != item.mode {
			t.Fatalf("permissions for %s, info %v, error %v", item.path, info, err)
		}
	}
	if err := writePrivateJSON(file, make(chan int)); err == nil {
		t.Fatal("unsupported JSON value accepted")
	}
	data, _ := os.ReadFile(file)
	if !json.Valid(data) {
		t.Fatal("failed replacement damaged existing data")
	}
	files, _ := os.ReadDir(filepath.Dir(file))
	if len(files) != 1 {
		t.Fatal("temporary files leaked")
	}
}

func TestNativeLockInteroperatesWithFlock(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Fatal("lock interoperability test requires util-linux flock", err)
	}
	file := filepath.Join(t.TempDir(), "runtime.lock")
	lock, err := lockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if second, err := lockFile(file); err == nil {
		second.Close()
		t.Fatal("duplicate native lock acquired")
	}
	if err := exec.Command("flock", "-n", file, "true").Run(); err == nil {
		t.Fatal("flock bypassed native lock")
	}
	before, _ := os.Stat(file)
	lock.Close()
	if err := exec.Command("flock", "-n", file, "true").Run(); err != nil {
		t.Fatal("native lock was not released", err)
	}
	after, _ := os.Stat(file)
	if !os.SameFile(before, after) {
		t.Fatal("lock inode replaced")
	}
}

func TestStoreConcurrentEdits(t *testing.T) {
	dir := t.TempDir()
	if err := writePrivateJSON(filepath.Join(dir, "pool.json"), validPoolJSON(t)); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: testState(t, dir)}
	var wg sync.WaitGroup
	for range 15 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := store.Edit(func(p *Pool) error { p.Keys[0].RPM++; return nil }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	p, err := store.Load()
	if err != nil || p.Keys[0].RPM != 75 {
		t.Fatalf("lost concurrent edits: %v", err)
	}
}

func TestCredentialRollbackOnInvalidPoolCommit(t *testing.T) {
	dir := t.TempDir()
	if err := writePrivateJSON(filepath.Join(dir, "pool.json"), validPoolJSON(t)); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: testState(t, dir)}
	before, version, err := stateDocument(store.db, "", poolDoc)
	if err != nil {
		t.Fatal(err)
	}
	old := json.RawMessage(`{"original":true}`)
	for _, name := range []string{authDoc, deviceDoc} {
		if err := putState(store.db, "alice", name, old); err != nil {
			t.Fatal(err)
		}
	}
	applied := false
	err = store.editTx(func(p *Pool, tx *sql.Tx) error {
		for _, name := range []string{authDoc, deviceDoc, mailboxDoc} {
			if err := putState(tx, "alice", name, map[string]string{"new": name}); err != nil {
				return err
			}
		}
		applied = true
		p.Accounts[0].MaxConcurrency = 0 // The final configuration must be rejected.
		return nil
	})
	if err == nil || !applied {
		t.Fatalf("did not exercise transaction rollback: %v", err)
	}
	for _, name := range []string{authDoc, deviceDoc} {
		if data, rev, err := stateDocument(store.db, "alice", name); err != nil || rev != 1 || string(data) != string(old) {
			t.Fatalf("credential %s was not rolled back: %v", name, err)
		}
	}
	if _, _, err := stateDocument(store.db, "alice", mailboxDoc); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new credentials were not rolled back: %v", err)
	}
	if after, rev, err := stateDocument(store.db, "", poolDoc); err != nil || rev != version || string(after) != string(before) {
		t.Fatalf("invalid edit changed pool: %v", err)
	}
}

func TestAccountGroupsNormalizeToOneGroup(t *testing.T) {
	value := validPoolJSON(t)
	value["accounts"].([]any)[0].(map[string]any)["groups"] = []string{"friends", "vip"}
	data, _ := json.Marshal(value)
	p, err := decodePool(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Accounts[0].Groups) != 1 || p.Accounts[0].Groups[0] != "friends" {
		t.Fatalf("multi-group account was not collapsed: %v", p.Accounts[0].Groups)
	}
	if !slices.Contains(p.AccountGroups, "friends") || !slices.Contains(p.AccountGroups, "vip") {
		t.Fatalf("configured groups lost: %v", p.AccountGroups)
	}
	// A bound key follows its account's group.
	value["keys"].([]any)[0].(map[string]any)["accountId"] = "alice"
	value["keys"].([]any)[0].(map[string]any)["group"] = "vip"
	data, _ = json.Marshal(value)
	p, err = decodePool(data)
	if err != nil {
		t.Fatal(err)
	}
	if p.Keys[0].Group != "friends" {
		t.Fatalf("bound key group = %q, want friends", p.Keys[0].Group)
	}
	if permits(p.Keys[0], p.Accounts[0]) != true {
		t.Fatal("bound key could not use its account")
	}
}
