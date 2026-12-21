package pool

import (
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite"
)

const (
	stateDBName = "capy-proxy.sqlite3"
	stateDBEnv  = "CAPY_STATE_DB"
	accountEnv  = "CAPY_ACCOUNT_ID"
	poolDoc     = "pool"
	proxiesDoc  = "proxies"
	adminDoc    = "admin"
	sessionsDoc = "admin-sessions"
	vaultDoc    = "key-vault"
	healthDoc   = "proxy-health"
	authDoc     = "auth"
	deviceDoc   = "device"
	mailboxDoc  = "mailbox"
)

type stateDB struct {
	*sql.DB
	path         string
	mailboxVault cipher.AEAD // Supervisor only.
}

type stateQueries interface {
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

// Workers open the existing database; only the supervisor can create or migrate it.
func connectState(path string) (*stateDB, error) {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=busy_timeout(5000)&_pragma=secure_delete(ON)&_txlock=immediate"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return &stateDB{DB: db, path: path}, nil
}

func openState(dataDir string) (*stateDB, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dataDir, stateDBName))
	if err != nil {
		return nil, err
	}
	// On a container replacement, a missing mount must not create a new pool.
	if os.Getenv("CAPY_REQUIRE_CURRENT_DB") != "1" {
		// Do not open/close an existing database file outside SQLite's VFS.
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err := file.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SQLite 数据库路径不是普通文件")
	}
	if err := os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	db, err := connectState(path)
	if err != nil {
		return nil, err
	}
	if err := db.write(func(tx *sql.Tx) error {
		if err := db.migrateState(tx, dataDir); err != nil {
			return err
		}
		return seedAccountUsage(tx)
	}); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (db *stateDB) write(fn func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func stateDocument(q stateQueries, scope, name string) ([]byte, int64, error) {
	return queryDocument(q, scope, name, nil)
}

// Read revision and payload in one snapshot. Don't transfer an unchanged blob.
func queryDocument(q stateQueries, scope, name string, known *int64) (data []byte, version int64, err error) {
	err = q.QueryRow(`SELECT CASE WHEN version = ? THEN NULL ELSE payload END, version
		FROM state_documents WHERE scope = ? AND name = ?`, known, scope, name).Scan(&data, &version)
	if errors.Is(err, sql.ErrNoRows) {
		err = os.ErrNotExist
	}
	return
}

// A cache holds one validated, immutable global configuration document.
type documentCache[T any] struct {
	mu      sync.Mutex
	version *int64
	value   T
}

func (c *documentCache[T]) load(db *stateDB, name string, decode func([]byte) (T, error)) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, version, err := queryDocument(db, "", name, c.version)
	if err == nil && c.version != nil && version == *c.version {
		return c.value, nil
	}
	var zero T
	c.version, c.value = nil, zero
	if err != nil {
		return zero, err
	}
	value, err := decode(data)
	if err != nil {
		return zero, err
	}
	c.version, c.value = &version, value
	return value, nil
}

func readState(q stateQueries, scope, name string, value any) error {
	data, _, err := stateDocument(q, scope, name)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func stateExists(q stateQueries, scope, name string) (bool, error) {
	var exists bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM state_documents WHERE scope = ? AND name = ?)`, scope, name).Scan(&exists)
	return exists, err
}

func putState(q stateQueries, scope, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return putStateJSON(q, scope, name, data)
}

func putStateJSON(q stateQueries, scope, name string, data []byte) error {
	_, err := q.Exec(`INSERT INTO state_documents(scope, name, payload) VALUES (?, ?, ?)
		ON CONFLICT(scope, name) DO UPDATE SET payload = excluded.payload, version = state_documents.version + 1`, scope, name, data)
	return err
}
