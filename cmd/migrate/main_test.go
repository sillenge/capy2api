package main

import (
	"capy-proxy/internal/gateway/store"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOfflineImport(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "capy-proxy.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE state_documents(scope TEXT,name TEXT,payload BLOB);
 INSERT INTO state_documents VALUES ('','pool','{"version":1,"accounts":[{"id":"a","enabled":false},{"id":"b","enabled":true}]}'),
 ('a','auth','{"userId":"user_test","sessionId":"sess_a","orgId":"org_a","jar":{"__client":"test-cookie"}}'),
 ('a','device','{"deviceId":"device_a","token":"test-token"}');`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "gateway", "auths"))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(dir); err != nil {
		t.Fatal(err)
	}
	acc, err := st.Get("user_test")
	if err != nil {
		t.Fatal(err)
	}
	if acc.Enabled || acc.ClientJWT != "test-cookie" || acc.DeviceID != "device_a" || acc.DefaultOrg() != "org_a" {
		t.Fatal("incorrect account mapping")
	}
	if migrate(dir) == nil {
		t.Fatal("overwrote existing store")
	}
}
