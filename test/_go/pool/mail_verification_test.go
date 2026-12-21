package pool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func qrFixture(t *testing.T, kind string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../test/fixtures/capy-" + kind + "-qr.png")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mimeQRPart(media string, data []byte) string {
	return "--test-qr\r\nContent-Type: " + media + "\r\nContent-Disposition: attachment\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(data) + "\r\n"
}

func mailWithQR(headers string, date time.Time, parts ...string) []byte {
	return []byte(fmt.Sprintf("From: Capy <verify@clerk.capy.ai>\r\n%s\r\nDate: %s\r\nSubject: Confirm Capy account registration\r\nContent-Type: multipart/mixed; boundary=test-qr\r\n\r\n%s--test-qr--\r\n", headers, date.Format(time.RFC1123Z), strings.Join(parts, "")))
}

func TestVerificationQRImages(t *testing.T) {
	otp, link := qrFixture(t, "otp"), qrFixture(t, "link")
	pic, err := png.Decode(bytes.NewReader(link))
	if err != nil {
		t.Fatal(err)
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, pic, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const alias = "friend@icloud.com"
	to := "To: " + alias
	numeric := mimeQRPart("image/png", otp)
	preview := mimeQRPart("application/octet-stream", link)
	tests := []struct {
		name, headers string
		age           time.Duration
		parts         []string
		code          string
		qr            []byte
	}{
		{"numeric PNG attachment", to, 0, []string{numeric}, "123456", otp},
		{"non-numeric attachment", to, 0, []string{preview}, "", link},
		{"forwarded alias and JPEG", "To: hosting@icloud.com\r\nX-Apple-Original-To: <" + alias + ">", 0, []string{mimeQRPart("image/jpeg", jpg.Bytes())}, "", jpg.Bytes()},
		{"ambiguous multiple images", to, 0, []string{numeric, preview}, "", nil},
		{"remote image not fetched", to, 0, []string{"--test-qr\r\nContent-Type: text/html\r\n\r\n<img src=\"https://test.invalid/123456.png\">\r\n"}, "", nil},
		{"reject SVG", to, 0, []string{mimeQRPart("image/svg+xml", []byte("<svg></svg>"))}, "", nil},
		{"wrong recipient", "To: other@icloud.com", 0, []string{numeric}, "", nil},
		{"stale message", to, time.Hour, []string{numeric}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := inspectVerification(mailWithQR(tt.headers, now.Add(-tt.age), tt.parts...), alias, now)
			if got.Code != tt.code || !bytes.Equal(got.QR, tt.qr) {
				t.Fatalf("code = %q, QR bytes = %d; want %q, %d bytes", got.Code, len(got.QR), tt.code, len(tt.qr))
			}
		})
	}
}

type mailTestTransport func(*http.Request) (*http.Response, error)

func (fn mailTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestOutlookAndHotmailReadQRWithOAuth(t *testing.T) {
	for _, domain := range []string{"outlook.com", "hotmail.com"} {
		t.Run(domain, func(t *testing.T) {
			email := "registration@" + domain
			cfg, err := normalizeMailbox(mailboxInputMap(t, `{"auth":"oauth2","clientId":"mail-client","refreshToken":"initial-grant"}`), email)
			if err != nil || cfg.Provider != "outlook" || cfg.Host != "outlook.office365.com" {
				t.Fatalf("bad Outlook preset: %#v, %v", cfg, err)
			}
			client := &http.Client{Transport: mailTestTransport(func(req *http.Request) (*http.Response, error) {
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				if req.URL.Host != "login.microsoftonline.com" || req.URL.Path != "/common/oauth2/v2.0/token" ||
					req.Form.Get("client_id") != "mail-client" || req.Form.Get("refresh_token") != "initial-grant" ||
					req.Form.Get("grant_type") != "refresh_token" || !strings.Contains(req.Form.Get("scope"), "/IMAP.AccessAsUser.All offline_access") {
					return nil, fmt.Errorf("incorrect OAuth endpoint or form")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"access-for-fixture","refresh_token":"rotated-grant"}`))}, nil
			})}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var rotated string
			m := newMailboxReader(ctx, cfg, func(cfg *mailboxConfig) { rotated = cfg.RefreshToken })
			conn, peer := net.Pipe()
			m.conn, m.rd = conn, bufio.NewReader(conn)
			defer m.Close()
			defer peer.Close()
			_ = peer.SetDeadline(time.Now().Add(3 * time.Second))
			png := qrFixture(t, "otp")
			raw := mailWithQR("To: "+email, time.Now(), mimeQRPart("image/png", png))
			wantXOAUTH := base64.StdEncoding.EncodeToString([]byte("user=" + email + "\x01auth=Bearer access-for-fixture\x01\x01"))
			go func() {
				defer peer.Close()
				scanner := bufio.NewScanner(peer)
				for scanner.Scan() {
					tag, command, _ := strings.Cut(scanner.Text(), " ")
					switch command {
					case "AUTHENTICATE XOAUTH2 " + wantXOAUTH:
					case `EXAMINE "INBOX"`:
						fmt.Fprint(peer, "* OK [UIDVALIDITY 1]\r\n* OK [UIDNEXT 1]\r\n")
					case "UID SEARCH UID 1:*":
						fmt.Fprint(peer, "* SEARCH 1\r\n")
					case "UID FETCH 1 (RFC822.SIZE INTERNALDATE)":
						fmt.Fprintf(peer, "* 1 FETCH (RFC822.SIZE %d)\r\n", len(raw))
					case "UID FETCH 1 (BODY.PEEK[])":
						fmt.Fprintf(peer, "* 1 FETCH (BODY[] {%d}\r\n%s)\r\n", len(raw), raw)
					case "LOGOUT":
						return
					default:
						fmt.Fprintf(peer, "%s NO Unexpected command\r\n", tag)
						continue
					}
					fmt.Fprintf(peer, "%s OK Done\r\n", tag)
				}
			}()
			if err := m.authenticateMicrosoft(client); err != nil || rotated != "rotated-grant" {
				t.Fatalf("OAuth authentication or rotation failed: %v", err)
			}
			if err := m.Prime(); err != nil {
				t.Fatal(err)
			}
			got, err := m.WaitVerification(email)
			if err != nil || got.Code != "123456" || !bytes.Equal(got.QR, png) {
				t.Fatalf("unexpected verification from local OAuth mailbox: %v, code %q, QR bytes %d", err, got.Code, len(got.QR))
			}
		})
	}
}

func TestVerificationPollDelaySchedule(t *testing.T) {
	want := []time.Duration{
		time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second,
		60 * time.Second, 60 * time.Second, 60 * time.Second,
	}
	for attempt, expected := range want {
		if got := verificationPollDelay(attempt); got != expected {
			t.Fatalf("attempt %d: delay = %s, want %s", attempt, got, expected)
		}
	}
	if got := verificationPollDelay(-1); got != time.Second {
		t.Fatalf("negative attempt = %s", got)
	}
	if got := verificationPollDelay(500); got != 60*time.Second {
		t.Fatalf("far attempt = %s", got)
	}
}
