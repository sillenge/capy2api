package pool

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"capy-proxy/internal/server"
)

func TestMailboxProfilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	request := func(route, body string, status int) string {
		t.Helper()
		a := &admin{db: db, sessions: map[string]session{
			hashSecret("test-session"): {CSRF: "test-csrf", Expires: time.Now().Add(time.Hour)},
		}}
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		r := httptest.NewRequest(method, server.AdminAPIPrefix+route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Capy-Admin", "1")
		r.Header.Set("X-Csrf-Token", "test-csrf")
		r.AddCookie(&http.Cookie{Name: "capy_admin", Value: "test-session"})
		w := httptest.NewRecorder()
		newAdminHandler(a).ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "fixture-secret") || strings.Contains(w.Body.String(), "tokenDoc") {
			t.Fatalf("%s: status %d or sensitive response", route, w.Code)
		}
		return w.Body.String()
	}
	const user = "inbox@example.test"
	const client = "00000000-abcd-0000-abcd-111111111111"
	const batch = `{"profiles":[{"user":"inbox@example.test","provider":"outlook","clientId":"` + client + `","refreshToken":"fixture-secret-one"},{"user":"INBOX@example.test","provider":"auto"}]}`
	const save = "mailbox-profiles/import"
	request(save, strings.Replace(batch, client, "bad", 1), 400)
	if strings.TrimSpace(request(mailboxProfilesDoc, "", 200)) != "[]" {
		t.Fatal("invalid batch was committed")
	}
	request(save, batch, 200)
	request(save, `{"profiles":[{"user":"INBOX@example.test","provider":"auto"}]}`, 200)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(db.path)
	if err != nil || bytes.Contains(data, []byte("fixture-secret")) || bytes.Contains(data, []byte(user)) || bytes.Contains(data, []byte(client)) {
		t.Fatal("import was not encrypted on disk", err)
	}
	db = testState(t, dir)
	var list []mailboxProfileView
	if json.Unmarshal([]byte(request(mailboxProfilesDoc, "", 200)), &list) != nil || len(list) != 1 || list[0].User != user || !list[0].HasRefreshToken {
		t.Fatal("missing or duplicate imported profile after restart")
	}
	request("mailbox-test", `{"mode":"index","email":"missing@example.test"}`, 409)
	check := func(token string) string {
		t.Helper()
		cfg, err := db.savedOutlookMailbox(user)
		if err != nil || cfg.ClientID != client || cfg.RefreshToken != token || cfg.Host != imapHosts["outlook"] || cfg.Port != 993 {
			t.Fatal("saved Outlook configuration mismatch", err)
		}
		return cfg.tokenDoc
	}
	doc := check("fixture-secret-one")
	if err := db.rotateMailboxToken(doc, "fixture-secret-one", "fixture-secret-two"); err != nil {
		t.Fatal(err)
	}
	if err := db.rotateMailboxToken(doc, "fixture-secret-one", "stale"); err != nil {
		t.Fatal(err)
	}
	check("fixture-secret-two")
	request(save, strings.Replace(batch, "secret-one", "secret-three", 1), 200)
	newDoc := check("fixture-secret-three")
	request("mailbox-profiles/remove", `{"users":["INBOX@example.test"]}`, 200)
	if err := db.rotateMailboxToken(newDoc, "fixture-secret-three", "late"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{doc, newDoc} {
		if exists, err := stateExists(db, "", name); err != nil || exists {
			t.Fatal("obsolete token retained", err)
		}
	}
	if strings.TrimSpace(request(mailboxProfilesDoc, "", 200)) != "[]" {
		t.Fatal("deleted profile returned")
	}
}

func TestMailboxVaultUpgradeAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	const old = `{"password":"test-password","refreshToken":"test-token","unknown":42}`
	if err := putStateJSON(db, "alice", mailboxDoc, []byte(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	keyPath := filepath.Join(dir, mailboxKeyFile)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	db = testState(t, dir)
	var plain json.RawMessage
	if err := db.readMailbox(db, "alice", mailboxDoc, &plain); err != nil || string(plain) != old {
		t.Fatal("migration lost mailbox fields", err)
	}
	var record sealedMailbox
	if err := readState(db, "alice", mailboxDoc, &record); err != nil || len(record.Sealed) == 0 {
		t.Fatal("missing encrypted mailbox", err)
	}
	if err := putState(db, "bob", mailboxDoc, record); err != nil {
		t.Fatal(err)
	}
	if db.readMailbox(db, "bob", mailboxDoc, &plain) == nil {
		t.Fatal("another account's ciphertext was accepted")
	}
	record.Sealed[0] ^= 1
	if err := putState(db, "alice", mailboxDoc, record); err != nil {
		t.Fatal(err)
	}
	if db.readMailbox(db, "alice", mailboxDoc, &plain) == nil {
		t.Fatal("tampered ciphertext was accepted")
	}
	db.Close()
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0600 || info.Size() != 32 {
		t.Fatal("invalid key file", err)
	}
	if err := os.WriteFile(keyPath, randomBytes(32), 0600); err != nil {
		t.Fatal(err)
	}
	if db, err := openState(dir); err == nil {
		db.Close()
		t.Fatal("accepted mismatched key")
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if db, err := openState(dir); err == nil {
		db.Close()
		t.Fatal("silently regenerated missing key")
	}
}

func TestAccountImportsReuseMailboxProfiles(t *testing.T) {
	db := testState(t, t.TempDir())
	a := &admin{db: db}
	client := "00000000-abcd-0000-abcd-111111111111"
	inputs, _, err := parseMailboxImport(
		"outlook-friend@outlook.com----ignored----"+client+"----fixture-token\nicloud-friend@icloud.com----app-password", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.reuseAccountMailboxes(inputs); err != nil {
		t.Fatal(err)
	}
	profiles, err := db.mailboxProfiles(db)
	if err != nil || len(profiles) != 2 {
		t.Fatalf("unexpected reused profiles: %d, %v", len(profiles), err)
	}
	byUser := map[string]savedMailbox{}
	for _, p := range profiles {
		byUser[p.User] = p
	}
	if outlook := byUser["outlook-friend@outlook.com"]; outlook.Provider != "outlook" || outlook.TokenDoc == "" {
		t.Fatalf("Outlook token was not reused: %+v", outlook)
	}
	if icloud := byUser["icloud-friend@icloud.com"]; icloud.Provider != "icloud" || icloud.TokenDoc != "" {
		t.Fatalf("password mailbox should be address-only: %+v", icloud)
	}
	cfg, err := db.savedOutlookMailbox("outlook-friend@outlook.com")
	if err != nil || cfg.RefreshToken != "fixture-token" || cfg.ClientID != client {
		t.Fatalf("reused token is not readable: %+v, %v", cfg, err)
	}
	// Re-importing only the address must keep the saved token.
	inputs, _, err = parseMailboxImport("outlook-friend@outlook.com----ignored----"+client+"----new-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.reuseAccountMailboxes(inputs); err != nil {
		t.Fatal(err)
	}
	cfg, err = db.savedOutlookMailbox("outlook-friend@outlook.com")
	if err != nil || cfg.RefreshToken != "new-token" {
		t.Fatalf("reused token was not replaced: %+v, %v", cfg, err)
	}
}
