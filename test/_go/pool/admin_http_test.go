package pool

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capy-proxy/internal/server"
)

func TestAdminRestoreSessions(t *testing.T) {
	db := testState(t, t.TempDir())
	stored := adminCredentials{Hash: "fixture"}
	now := time.Now()
	valid := session{CSRF: "csrf", Owner: hashSecret(stored.Hash), Expires: now.Add(time.Hour)}
	expired, oldPassword := valid, valid
	expired.Expires = now.Add(-time.Minute)
	oldPassword.Owner = hashSecret("old-fixture")
	if err := putState(db, "", sessionsDoc, map[string]session{
		hashSecret("valid"): valid, hashSecret("expired"): expired, hashSecret("old"): oldPassword,
	}); err != nil {
		t.Fatal(err)
	}
	a := &admin{db: db, sessions: map[string]session{}}
	if err := a.restoreSessions(stored); err != nil {
		t.Fatal(err)
	}
	if len(a.sessions) != 1 || !a.sessions[hashSecret("valid")].Expires.Equal(valid.Expires) {
		t.Fatal("only the current administrator's unexpired session should be restored without extending its expiry")
	}
}

func TestInboxGrantLifetime(t *testing.T) {
	db := testState(t, t.TempDir())
	owner := session{CSRF: "one", Expires: time.Now().Add(time.Hour), Owner: "admin"}
	a := &admin{db: db, sessions: map[string]session{"one": owner}}
	cfg := mailboxConfig{User: "inbox@example.test", Host: "imap.example.test", Password: "test-password", RefreshToken: "test-token"}
	id, err := a.rememberInbox("one", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.replaceSession("", "two", session{CSRF: "two", Expires: owner.Expires, Owner: owner.Owner}); err != nil {
		t.Fatal(err)
	}
	data, _, err := stateDocument(db, "", sessionsDoc)
	if err != nil || !strings.Contains(string(data), `"one"`) {
		t.Fatal("remembered admin session not persisted", err)
	}
	for _, secret := range []string{id, cfg.User, cfg.Password, cfg.RefreshToken} {
		if strings.Contains(string(data), secret) {
			t.Fatal("mailbox data must not enter persistent sessions")
		}
	}
	if _, err := a.inboxSnapshot("two", id); err == nil {
		t.Fatal("another session used an inbox grant")
	}
	grant, err := a.inboxSnapshot("one", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.replaceSession("one", "", session{}); err != nil {
		t.Fatal(err)
	}
	if grant.ctx.Err() == nil {
		t.Fatal("logout must cancel outstanding reads")
	}
	if _, err := a.rememberInbox("one", cfg, nil); err == nil {
		t.Fatal("a late login response must not recreate a logged-out session")
	}
}

func TestAdminRoutesRequireSessionAndCSRF(t *testing.T) {
	a := &admin{
		db: testState(t, t.TempDir()),
		sessions: map[string]session{
			hashSecret("session-fixture"): {CSRF: "csrf-fixture", Expires: time.Now().Add(time.Hour)},
		},
	}
	h := newAdminHandler(a)
	for _, tt := range []struct {
		method string
		route  string
	}{
		{http.MethodGet, "overview"}, {http.MethodGet, "usage"},
		{http.MethodGet, "jobs/test-job"}, {http.MethodGet, "jobs/test-job/qr"},
		{http.MethodPost, "logout"}, {http.MethodPost, "settings"}, {http.MethodPost, "mailbox-test"},
		{http.MethodGet, "mailbox-profiles"}, {http.MethodPost, "mailbox-profiles/import"}, {http.MethodPost, "mailbox-profiles/remove"},
		{http.MethodGet, "inboxes"}, {http.MethodPost, "inboxes/test/forget"},
		{http.MethodPost, "accounts/batch"}, {http.MethodPost, "accounts/test/toggle"},
		{http.MethodPost, "browser-test"}, {http.MethodPost, "account-login"}, {http.MethodPost, "account-import"},
		{http.MethodPost, "jobs/test-job/code"}, {http.MethodPost, "jobs/test-job/profile"}, {http.MethodPost, "jobs/test-job/cancel"},
		{http.MethodPost, "keys"}, {http.MethodPost, "keys/batch"}, {http.MethodPost, "keys/test/secret"},
		{http.MethodPost, "keys/test/toggle"}, {http.MethodPost, "keys/test/limits"}, {http.MethodPost, "keys/test/delete"},
		{http.MethodPost, "proxy-health/probe"}, {http.MethodPost, "proxies"},
		{http.MethodPost, "proxies/test/toggle"}, {http.MethodPost, "proxies/test/delete"},
		{http.MethodGet, "unknown"}, {http.MethodPost, "unknown"},
	} {
		t.Run(tt.method+"/"+tt.route, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, server.AdminAPIPrefix+tt.route, strings.NewReader(`{}`))
			r.Header.Set("X-Capy-Admin", "1")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("without session: got %d, want 401 (%s)", w.Code, w.Body)
			}
			if tt.method == http.MethodPost {
				r.AddCookie(&http.Cookie{Name: "capy_admin", Value: "session-fixture"})
				w = httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("without CSRF: got %d, want 403 (%s)", w.Code, w.Body)
				}
			}
		})
	}
}

func TestAdminRouteMatching(t *testing.T) {
	a := &admin{
		db: testState(t, t.TempDir()),
		sessions: map[string]session{
			hashSecret("session-fixture"): {CSRF: "csrf-fixture", Expires: time.Now().Add(time.Hour)},
		},
	}
	h := newAdminHandler(a)
	for _, tt := range []struct {
		method string
		route  string
		status int
	}{
		{http.MethodGet, "session", http.StatusOK},
		{http.MethodGet, "%73ession", http.StatusOK},
		{http.MethodPost, "session", http.StatusNotFound},
		{http.MethodHead, "session", http.StatusMethodNotAllowed},
		{http.MethodGet, "session/", http.StatusNotFound},
		{http.MethodGet, "./session", http.StatusNotFound},
		{http.MethodGet, "other/../session", http.StatusNotFound},
		{http.MethodGet, "%2fsession", http.StatusNotFound},
		{http.MethodGet, "keys", http.StatusNotFound},
		{http.MethodPost, "keys/bad.id/toggle", http.StatusNotFound},
		{http.MethodPost, "keys/x%2Fy/toggle", http.StatusNotFound},
		{http.MethodPost, "keys/test/rotate", http.StatusNotFound},
	} {
		t.Run(tt.method+"/"+tt.route, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, server.AdminAPIPrefix+tt.route, nil)
			r.Header.Set("X-Capy-Admin", "1")
			r.Header.Set("X-Csrf-Token", "csrf-fixture")
			r.AddCookie(&http.Cookie{Name: "capy_admin", Value: "session-fixture"})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.status || w.Header().Get("Location") != "" {
				t.Fatalf("got status %d, location %q, body %s; want status %d and no redirect", w.Code, w.Header().Get("Location"), w.Body, tt.status)
			}
		})
	}
}
