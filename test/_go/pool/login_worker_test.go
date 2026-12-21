package pool

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func verificationCode(raw []byte, email string, since time.Time) string {
	result, _ := inspectVerification(raw, email, since)
	return result.Code
}

func TestParseCookieKeepsOnlyCapySessionCookies(t *testing.T) {
	got := parseCookie(`__client="client-token"; __client_uat=uat-token; tracking=private; ignored=`)
	if len(got) != 2 || got["__client"] != "client-token" || got["__client_uat"] != "uat-token" {
		t.Fatalf("unexpected cookie jar: %#v", got)
	}
}

func TestVerificationCodeDecodesMIMEBodiesAndSubject(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	date := time.Now().UTC().Format(time.RFC1123Z)
	plain := func(subject, contentType, transferEncoding, body string) []byte {
		return []byte(fmt.Sprintf("From: Capy <login@capy.ai>\r\nTo: Friend <friend@example.test>\r\nDate: %s\r\nSubject: %s\r\nContent-Type: %s\r\n%s\r\n%s", date, subject, contentType, transferEncoding, body))
	}
	tests := []struct {
		name string
		mail []byte
		want string
	}{
		{
			name: "quoted printable body and encoded subject",
			mail: plain("=?UTF-8?Q?Your_verification_code?=", "text/plain; charset=utf-8", "Content-Transfer-Encoding: quoted-printable\r\n", "Your code is =31=32=33=34=35=36"),
			want: "123456",
		},
		{
			name: "base64 body",
			mail: plain("Capy sign-in", "text/plain; charset=utf-8", "Content-Transfer-Encoding: base64\r\n", base64.StdEncoding.EncodeToString([]byte("Your verification code is 234567"))),
			want: "234567",
		},
		{
			name: "multipart body",
			mail: []byte(fmt.Sprintf("From: Capy <login@capy.ai>\r\nTo: friend@example.test\r\nDate: %s\r\nSubject: Sign in\r\nContent-Type: multipart/alternative; boundary=code-boundary\r\n\r\n--code-boundary\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nYour verification code is =33=34=35=36=37=38\r\n--code-boundary--\r\n", date)),
			want: "345678",
		},
		{
			name: "wrong recipient",
			mail: plain("Capy verification", "text/plain", "", "Your verification code is 456789"),
			want: "456789",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := tt.mail
			if tt.name == "wrong recipient" {
				input = []byte(strings.ReplaceAll(string(input), "friend@example.test", "other@example.test"))
				if code := verificationCode(input, "friend@example.test", since); code != "" {
					t.Fatalf("wrong recipient yielded code %q", code)
				}
				return
			}
			if code := verificationCode(input, "friend@example.test", since); code != tt.want {
				t.Fatalf("verificationCode() = %q, want %q", code, tt.want)
			}
		})
	}
}

func TestVerificationCodeRejectsOversizedAndAmbiguousMail(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	date := time.Now().UTC().Format(time.RFC1123Z)
	message := fmt.Sprintf("From: Capy <login@capy.ai>\r\nTo: friend@example.test\r\nDate: %s\r\nSubject: Verification code\r\nContent-Type: text/plain\r\n\r\n123456 and 654321", date)
	if got := verificationCode([]byte(message), "friend@example.test", since); got != "" {
		t.Fatalf("ambiguous mail yielded code %q", got)
	}
	if got := verificationCode([]byte(message+strings.Repeat("x", 256*1024)), "friend@example.test", since); got != "" {
		t.Fatalf("oversized mail yielded code %q", got)
	}
}

func TestAccountAuthRefreshPreservesUnknownFields(t *testing.T) {
	const original = `{"sessionId":"session","jwt":"old","jar":{"__client":"token"},"orgId":"org","email":"friend@example.test","userId":"user","jwtExp":123,"custom":{"keep":true}}`
	var auth accountAuth
	if err := json.Unmarshal([]byte(original), &auth); err != nil {
		t.Fatal(err)
	}
	if auth.Email != "friend@example.test" {
		t.Fatalf("email not decoded: %q", auth.Email)
	}
	auth.Jwt = "rotated"
	encoded, err := json.Marshal(auth)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if got["jwt"] != "rotated" || got["email"] != "friend@example.test" || got["userId"] != "user" || got["jwtExp"] != float64(123) {
		t.Fatalf("known auth fields lost during refresh: %s", encoded)
	}
	custom, ok := got["custom"].(map[string]any)
	if !ok || custom["keep"] != true {
		t.Fatalf("unknown auth fields lost during refresh: %s", encoded)
	}
}

func TestPasswordLoginAcceptsMailboxForSecondFactor(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	store := &Store{db: db}
	q := newLoginQueue(context.Background(), &runtime{options: Options{Data: dir}, engine: newEngine(store, time.Second)})
	defer q.close()
	password := "capy-account-password"
	mailbox := mailboxInputMap(t, `{"provider":"outlook","auth":"oauth2","clientId":"00000000-abcd-0000-abcd-111111111111","refreshToken":"mail-token"}`)
	job, err := q.prepare(loginInput{
		Email: "friend@outlook.com", Password: &password, Mailbox: mailbox, normalizedMailbox: &mailboxConfig{
			Provider: "outlook", Host: imapHosts["outlook"], Port: 993, User: "friend@outlook.com",
			Folders: []string{"INBOX"}, Auth: "oauth2", ClientID: "00000000-abcd-0000-abcd-111111111111", RefreshToken: "mail-token",
		},
	}, &Pool{Version: 1, Accounts: []Account{}, Keys: []Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer job.lock.Close()
	if job.view.Method != "password" || job.mailbox == nil || job.password == nil || *job.password != password {
		t.Fatalf("password + mailbox job not prepared for second-factor codes: %+v", job.view)
	}
}

func TestReloginReusesDefaultPassword(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	store := &Store{db: db}
	q := newLoginQueue(context.Background(), &runtime{options: Options{Data: dir}, engine: newEngine(store, time.Second)})
	defer q.close()
	const id = "default-password-account"
	if err := store.Edit(func(p *Pool) error {
		p.Accounts = append(p.Accounts, Account{ID: id, Email: "friend@example.com", Groups: []string{"default"}, Enabled: true, MaxConcurrency: 2, Revision: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A registered account may only have the mailbox password saved; it was the
	// default Capy password and must be reused for re-login.
	if err := db.write(func(tx *sql.Tx) error {
		return db.writeAccountMailbox(tx, id, &mailboxConfig{
			Provider: "custom", Host: "127.0.0.1", Port: 993, User: "friend@example.com",
			Auth: "password", Password: "mailbox-default", Folders: []string{"INBOX"},
		}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	p, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	job, err := q.prepare(loginInput{AccountID: id, UseSavedPassword: true}, p)
	if err != nil {
		t.Fatal(err)
	}
	if job.password == nil || *job.password != "mailbox-default" || job.view.Method != "password" {
		t.Fatalf("mailbox default password not reused: %+v", job.password)
	}
	job.lock.Close()

	// A directly entered Capy password always wins over the mailbox fallback.
	capy := "capy-default-password"
	if err := db.write(func(tx *sql.Tx) error {
		return db.writeAccountMailbox(tx, id, nil, &capy)
	}); err != nil {
		t.Fatal(err)
	}
	job, err = q.prepare(loginInput{AccountID: id, UseSavedPassword: true}, p)
	if err != nil {
		t.Fatal(err)
	}
	if job.password == nil || *job.password != capy {
		t.Fatalf("saved Capy password was not preferred: %+v", job.password)
	}
	job.lock.Close()
}
