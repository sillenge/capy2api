package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testState(t *testing.T, dir string) *stateDB {
	t.Helper()
	db, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestRequireCurrentDBPreventsCreationAndMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateDBName)
	t.Setenv("CAPY_REQUIRE_CURRENT_DB", "1")
	if db, err := openState(dir); err == nil {
		db.Close()
		t.Fatal("replacement created a new pool")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing database must stay absent")
	}

	t.Setenv("CAPY_REQUIRE_CURRENT_DB", "")
	if err := testState(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAPY_REQUIRE_CURRENT_DB", "1")
	db := testState(t, dir) // A current database must still open.
	if _, err := db.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if db, err := openState(dir); err == nil {
		db.Close()
		t.Fatal("replacement migrated an older database")
	} else if !strings.Contains(err.Error(), "不允许自动迁移") {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("replacement modified the old database")
	}
}

func TestStateMigrationImportsLegacyDataOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	pool := validPoolJSON(t)
	pool["custom"] = true
	fixtures := []struct {
		scope, name string
		value       any
	}{
		{"", poolDoc, pool},
		{"", adminDoc, map[string]any{"salt": "fixture", "hash": "fixture"}},
		{"", proxiesDoc, proxyConfig{Version: 1, Proxies: []proxyRecord{{ID: "test-proxy", Name: "test", URL: "http://localhost:8080", Enabled: true}}}},
		{"", vaultDoc, map[string]any{"version": 1, "key": randomHex(32)}},
		{"", healthDoc, proxyHealthSnapshot{Direct: proxyHealthResult{Status: "healthy"}}},
		{"alice", authDoc, accountAuth{SessionID: "sess_fixture", Jar: map[string]any{"__client": "fixture"}}},
		{"alice", deviceDoc, accountDevice{ID: "device_fixture", Token: "fixture"}},
		{"alice", mailboxDoc, map[string]any{"email": "fixture@example.test"}},
	}
	legacyFile := func(scope, name string) string {
		base := dir
		if scope != "" {
			base = accountDir(dir, scope)
		}
		return filepath.Join(base, name+".json")
	}
	for _, f := range fixtures {
		if err := writePrivateJSON(legacyFile(f.scope, f.name), f.value); err != nil {
			t.Fatal(err)
		}
	}
	usagePath := filepath.Join(dir, "usage.jsonl")
	usage := requestRecord{At: time.Now().UTC(), Status: 200}
	line, _ := json.Marshal(usage)
	if err := os.WriteFile(usagePath, append(line, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	poolPath := legacyFile("", poolDoc)
	before, _ := os.ReadFile(poolPath)
	db := testState(t, dir)
	for _, f := range fixtures {
		var got, want any
		data, _ := json.Marshal(f.value)
		_ = json.Unmarshal(data, &want)
		read := readState
		if f.name == mailboxDoc {
			read = db.readMailbox
		}
		if err := read(db, f.scope, f.name, &got); err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("failed to import %s/%s: %v", f.scope, f.name, err)
		}
	}
	after, _ := os.ReadFile(poolPath)
	if string(after) != string(before) {
		t.Fatal("migration changed the legacy data")
	}
	// Restore an obsolete pool and add a second copy of the legacy usage log.
	if err := os.WriteFile(poolPath, []byte("not valid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usagePath, []byte(strings.Repeat(string(line)+"\n", 2)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = testState(t, dir)
	_, records, _, err := db.usageReport(t.Context(), time.Time{}, 10, 0)
	if err != nil || len(records) != 1 || !records[0].At.Equal(usage.At) {
		t.Fatalf("usage import is not idempotent: %v", err)
	}
	if p, err := (&Store{db: db}).Load(); err != nil || len(p.Accounts) != 1 {
		t.Fatalf("database restarted from obsolete legacy data: %v", err)
	}
}

func TestStateMigrationRollsBackOnBadLegacyData(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "admin.json")
	if err := os.WriteFile(file, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if db, err := openState(dir); err == nil {
		db.Close()
		t.Fatal("invalid legacy database imported")
	}
	if err := writePrivateJSON(file, adminCredentials{Salt: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if exists, err := stateExists(testState(t, dir), "", adminDoc); err != nil || !exists {
		t.Fatalf("migration did not retry after rollback: %v", err)
	}
}

func TestStaleAuthRefreshCannotOverwriteRelogin(t *testing.T) {
	db := testState(t, t.TempDir())
	account := "alice"
	old := accountAuth{SessionID: "old", Jar: map[string]any{"__client": "fixture"}}
	if err := putState(db, account, authDoc, old); err != nil {
		t.Fatal(err)
	}
	if err := putState(db, account, deviceDoc, accountDevice{ID: "device", Token: "fixture"}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	resume := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-resume
		_, _ = w.Write([]byte(`{"jwt":"old-refresh-result"}`))
	}))
	defer upstream.Close()
	t.Setenv("CAPY_CLERK_BASE", upstream.URL)
	client, err := newCapyClient(db, account)
	if err != nil {
		t.Fatal(err)
	}
	defer client.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := client.jwtToken(ctx, true); result <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		close(resume)
		t.Fatal("refresh never reached the upstream")
	}
	old.SessionID = "new"
	err = putState(db, account, authDoc, old)
	close(resume)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || !strings.Contains(err.Error(), "会话已由其他进程更新") {
		t.Fatalf("expected a stale refresh error, got %v", err)
	}
	var got accountAuth
	if err := readState(db, account, authDoc, &got); err != nil || got.SessionID != "new" || got.Jwt != "" {
		t.Fatalf("older refresh overwrote current account auth: %v", err)
	}
}

func TestDocumentCacheSkipsUnchangedBlobAndRejectsStaleData(t *testing.T) {
	db := testState(t, t.TempDir())
	store := &ProxyStore{db: db}
	if _, err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if data, _, err := queryDocument(db, "", proxiesDoc, store.cache.version); err != nil || data != nil {
		t.Fatalf("unchanged document returned %d bytes: %v", len(data), err)
	}
	if _, err := db.Exec(`DELETE FROM state_documents WHERE scope = '' AND name = ?`, proxiesDoc); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); !os.IsNotExist(err) {
		t.Fatalf("missing document returned cached configuration: %v", err)
	}
	// Recreating a document restarts its version at 1. Don't mistake an
	// empty BLOB for the NULL that represents a cache hit.
	if _, err := db.Exec(`INSERT INTO state_documents(scope,name,payload) VALUES ('',?,X'')`, proxiesDoc); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := store.Load(); err == nil {
			t.Fatal("invalid configuration was cached")
		}
	}
	if err := putState(db, "", proxiesDoc, proxyConfig{Version: 1, Proxies: []proxyRecord{}}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := store.Load(); err != nil || cfg.Proxies == nil {
		t.Fatalf("corrected configuration failed to load: %v", err)
	}
}

func TestSignupPlaceholder(t *testing.T) {
	db := testState(t, t.TempDir())
	account := Account{ID: "placeholder"}
	for _, status := range []string{accountLoginFailed, accountLoginCancelled, accountLoginLogging, ""} {
		account.LoginStatus = status
		want := status == accountLoginFailed || status == accountLoginCancelled
		if got, err := signupPlaceholder(db, account); err != nil || got != want {
			t.Fatalf("status %q: got %v, %v", status, got, err)
		}
	}
	account.LoginStatus = accountLoginFailed
	if err := putState(db, account.ID, authDoc, map[string]string{"email": "existing@example.test"}); err != nil {
		t.Fatal(err)
	}
	if got, err := signupPlaceholder(db, account); err != nil || got {
		t.Fatalf("failed re-login: got %v, %v", got, err)
	}
}
