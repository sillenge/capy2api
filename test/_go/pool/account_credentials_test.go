package pool

import (
	"os"
	"strings"
	"testing"
)

func TestAccountPasswordStoredWithEncryptedMailbox(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	cfg := &mailboxConfig{Provider: "outlook", Host: "outlook.office365.com", Port: 993, User: "friend@example.com", Folders: []string{"INBOX"}, Auth: "oauth2", ClientID: "client", RefreshToken: "mail-token"}
	password := "capy-account-password"
	if err := db.writeAccountMailbox(db, "alice", cfg, &password); err != nil {
		t.Fatal(err)
	}
	if got, err := db.defaultAccountPassword(db, "alice"); err != nil || got != password {
		t.Fatalf("account password = %q, %v", got, err)
	}
	data, err := os.ReadFile(db.path)
	if err != nil || strings.Contains(string(data), password) || strings.Contains(string(data), "mail-token") {
		t.Fatal("account password was not encrypted on disk", err)
	}
	// Updating the mailbox settings must keep the saved account password.
	updated := *cfg
	updated.Password = "new-mail-password"
	if err := db.writeAccountMailbox(db, "alice", &updated, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := db.defaultAccountPassword(db, "alice"); err != nil || got != password {
		t.Fatalf("mailbox update lost account password: %q, %v", got, err)
	}
	// Updating only the account password must keep the mailbox settings.
	newPassword := "new-capy-password"
	if err := db.writeAccountMailbox(db, "alice", nil, &newPassword); err != nil {
		t.Fatal(err)
	}
	var stored mailboxConfig
	if err := db.readMailbox(db, "alice", mailboxDoc, &stored); err != nil || stored.Password != "new-mail-password" || stored.RefreshToken != "mail-token" {
		t.Fatalf("password update lost mailbox settings: %+v, %v", stored, err)
	}
	if got, err := db.defaultAccountPassword(db, "alice"); err != nil || got != newPassword {
		t.Fatalf("updated account password = %q, %v", got, err)
	}
}
