package pool

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func mailboxInputMap(t *testing.T, value string) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMailboxConfigPresetsAndValidation(t *testing.T) {
	for domain, host := range map[string]string{"gmail.com": "imap.gmail.com", "outlook.com": "outlook.office365.com", "qq.com": "imap.qq.com", "163.com": "imap.163.com", "126.com": "imap.126.com"} {
		cfg, err := normalizeMailbox(mailboxInputMap(t, `{"password":" secret "}`), "example@"+domain)
		if err != nil || cfg.Host != host || cfg.Port != 993 || cfg.Password != " secret " {
			t.Fatalf("incorrect settings for %s: %v", domain, err)
		}
	}
	cfg, err := normalizeMailbox(mailboxInputMap(t, `{"password":"s","host":" localhost ","port":"1993","folders":"INBOX,Junk,INBOX"}`), "test@example.com")
	if err != nil || cfg.Host != "localhost" || cfg.Port != 1993 || !reflect.DeepEqual(cfg.Folders, []string{"INBOX", "Junk"}) {
		t.Fatalf("invalid normalized settings: %v", err)
	}
	for _, invalid := range []string{`null`, `{}`, `{"password":"s","host":"https://invalid"}`, `{"password":"a\nb"}`, `{"password":"s","port":-1}`, `{"password":"s","folders":[]}`, `{"password":"s","folders":[""]}`, `{"password":"s","auth":"unknown"}`, `{"auth":"oauth2","clientId":"id","refreshToken":"token"}`} {
		if _, err := normalizeMailbox(mailboxInputMap(t, invalid), "test@163.com"); err == nil {
			t.Errorf("accepted invalid settings %s", invalid)
		}
	}
}

func TestICloudMailboxPreset(t *testing.T) {
	for _, domain := range []string{"icloud.com", "ME.COM", "mac.com"} {
		email := "friend@" + domain
		cfg, err := normalizeMailbox(mailboxInputMap(t, `{"password":"abcd-efgh-ijkl-mnop"}`), email)
		if err != nil || cfg.Provider != "icloud" || cfg.Host != "imap.mail.me.com" || cfg.Port != 993 || cfg.Auth != "password" {
			t.Fatalf("incorrect iCloud settings for %s: %v", domain, err)
		}
		if cfg.User != email || !reflect.DeepEqual(cfg.passwordUsers(), []string{"friend", email}) {
			t.Fatalf("incorrect iCloud login names for %s", domain)
		}
	}
	cfg, err := normalizeMailbox(mailboxInputMap(t, `{"provider":"icloud","user":"mailbox@custom.example","password":"app-password"}`), "capy@example.com")
	if err != nil || cfg.Host != "imap.mail.me.com" || !reflect.DeepEqual(cfg.passwordUsers(), []string{"mailbox@custom.example"}) {
		t.Fatalf("incorrect explicit iCloud setup: %v", err)
	}
	if _, err := normalizeMailbox(mailboxInputMap(t, `{"auth":"oauth2","clientId":"test","refreshToken":"test"}`), "friend@icloud.com"); err == nil {
		t.Fatal("iCloud accepted Microsoft OAuth2 settings")
	}
	inputs, _, err := parseMailboxImport("friend@icloud.com----abcd-efgh-ijkl-mnop", nil)
	if err != nil || len(inputs) != 1 || inputs[0].normalizedMailbox.Provider != "icloud" || inputs[0].normalizedMailbox.Password != "abcd-efgh-ijkl-mnop" {
		t.Fatalf("iCloud batch import lost settings: %v", err)
	}
}

func TestMailboxBatchFormats(t *testing.T) {
	inputs, _, err := parseMailboxImport("a@qq.com---- secret \r\nb@163.com\tsecret\r\nc@outlook.com----ignored----id----refresh", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 3 || inputs[0].normalizedMailbox.Password != " secret " || inputs[1].normalizedMailbox.Provider != "163" {
		t.Fatal("password batch lost settings")
	}
	if cfg := inputs[2].normalizedMailbox; cfg.Auth != "oauth2" || cfg.Password != "" || cfg.RefreshToken != "refresh" || cfg.Tenant != "common" {
		t.Fatal("OAuth batch lost settings")
	}
	// Four-column rows log in with the second column as the Capy password while
	// keeping the OAuth token for verification-code lookups.
	if inputs[2].Password == nil || *inputs[2].Password != "ignored" {
		t.Fatal("four-column row did not use the second column as the Capy password")
	}
	blank, _, err := parseMailboxImport("nopass@outlook.com--------id----refresh", nil)
	if err != nil || len(blank) != 1 || blank[0].Password != nil || blank[0].normalizedMailbox == nil {
		t.Fatalf("blank password should stay an email-code login: %+v, %v", blank, err)
	}
	wrapped, _, err := parseMailboxImport("wrapped@outlook.com----ignored----id----M.Ctoken$$\r\nD*continued", nil)
	if err != nil || len(wrapped) != 1 || wrapped[0].normalizedMailbox.RefreshToken != "M.Ctoken$$D*continued" {
		t.Fatalf("wrapped Refresh Token was not joined: %v", err)
	}
	longEmail := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 30) + ".com"
	inputs, _, err = parseMailboxImport(fmt.Sprintf(`[{"email":%q,"mailbox":{"password":"s","folders":["INBOX","Junk"]}}]`, longEmail), mailboxInputMap(t, `{"host":"mail.example.com", "port":1993, "folders":"INBOX"}`))
	if err != nil || len(inputs[0].Name) != 80 || inputs[0].normalizedMailbox.Host != "mail.example.com" || inputs[0].normalizedMailbox.Port != 1993 || !reflect.DeepEqual(inputs[0].normalizedMailbox.Folders, []string{"INBOX", "Junk"}) {
		t.Fatalf("JSON defaults and overrides not merged: %v", err)
	}
	var batch strings.Builder
	for i := range 101 {
		fmt.Fprintf(&batch, "test%d@qq.com----x\n", i)
	}
	for _, bad := range []string{"[", "[]", "bad", "a@qq.com----s\ninvalid----s", batch.String(), strings.Repeat("x", (1<<20)+1)} {
		if got, _, err := parseMailboxImport(bad, nil); err == nil || got != nil {
			t.Fatal("invalid batch was partially accepted")
		}
	}
}

func TestMailboxImportReportsCaseInsensitiveDuplicates(t *testing.T) {
	inputs, duplicates, err := parseMailboxImport("a@qq.com----s\nA@qq.com----other", nil)
	if err != nil || len(inputs) != 1 || len(duplicates) != 1 || duplicates[0].Email != "A@qq.com" {
		t.Fatalf("expected one valid row and one duplicate: inputs=%d duplicates=%v err=%v", len(inputs), duplicates, err)
	}
}
