package pool

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (db *stateDB) migrateState(tx *sql.Tx, dir string) error {
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 2 {
		return db.initMailboxVault(tx, false)
	}
	if os.Getenv("CAPY_REQUIRE_CURRENT_DB") == "1" {
		return fmt.Errorf("数据库版本为 %d，替换部署不允许自动迁移", version)
	}
	switch version {
	case 0:
		if _, err := tx.Exec(`CREATE TABLE state_documents (
			scope TEXT NOT NULL, name TEXT NOT NULL, payload BLOB NOT NULL,
			version INTEGER NOT NULL DEFAULT 1, PRIMARY KEY(scope, name)
		);
		CREATE TABLE usage_records (id INTEGER PRIMARY KEY, payload BLOB NOT NULL);`); err != nil {
			return err
		}
	case 1:
	default:
		return fmt.Errorf("不支持的 SQLite 数据库版本: %d", version)
	}
	if err := db.initMailboxVault(tx, true); err != nil {
		return err
	}
	if version == 0 {
		if err := db.importLegacyState(tx, dir); err != nil {
			return err
		}
	} else if err := db.encryptExistingMailboxes(tx); err != nil {
		return err
	}
	_, err := tx.Exec("PRAGMA user_version = 2")
	return err
}

func (db *stateDB) encryptExistingMailboxes(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT scope FROM state_documents WHERE name = ?`, mailboxDoc)
	if err != nil {
		return err
	}
	var scopes []string
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			rows.Close()
			return err
		}
		scopes = append(scopes, scope)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, scope := range scopes {
		data, _, err := stateDocument(tx, scope, mailboxDoc)
		if err != nil {
			return err
		}
		if err := db.putMailbox(tx, scope, mailboxDoc, json.RawMessage(data)); err != nil {
			return err
		}
	}
	return nil
}

func (db *stateDB) importLegacyState(tx *sql.Tx, dir string) error {
	load := func(scope, name, file string) ([]byte, error) {
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		data, err = json.Marshal(json.RawMessage(data))
		if err != nil {
			return nil, fmt.Errorf("无法导入旧数据 %s: 无效 JSON", file)
		}
		if name == mailboxDoc {
			return data, db.putMailbox(tx, scope, name, json.RawMessage(data))
		}
		return data, putStateJSON(tx, scope, name, data)
	}
	pool, err := load("", poolDoc, filepath.Join(dir, "pool.json"))
	if err != nil {
		return err
	}
	if pool == nil {
		if err := putState(tx, "", poolDoc, Pool{Version: 1, Accounts: []Account{}, Keys: []Key{}}); err != nil {
			return err
		}
	} else {
		p, err := decodePool(pool)
		if err != nil {
			return fmt.Errorf("导入旧号池失败: %w", err)
		}
		for _, account := range p.Accounts {
			for _, name := range []string{authDoc, deviceDoc, mailboxDoc} {
				if _, err := load(account.ID, name, filepath.Join(accountDir(dir, account.ID), name+".json")); err != nil {
					return err
				}
			}
		}
	}
	proxies, err := load("", proxiesDoc, filepath.Join(dir, "proxies.json"))
	if err != nil {
		return err
	}
	if proxies == nil {
		if err := putState(tx, "", proxiesDoc, proxyConfig{Version: 1, Proxies: []proxyRecord{}}); err != nil {
			return err
		}
	} else if _, err := decodeProxies(proxies); err != nil {
		return fmt.Errorf("导入旧代理池失败: %w", err)
	}
	for _, name := range []string{adminDoc, vaultDoc, healthDoc} {
		if _, err := load("", name, filepath.Join(dir, name+".json")); err != nil {
			return err
		}
	}
	return importLegacyUsage(tx, filepath.Join(dir, "usage.jsonl"))
}

func importLegacyUsage(tx *sql.Tx, path string) error {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var record requestRecord
		// As in the legacy reader, tolerate incomplete lines after a crash.
		if json.Unmarshal(scanner.Bytes(), &record) != nil || record.At.IsZero() {
			continue
		}
		if err := insertUsage(tx, record); err != nil {
			return err
		}
	}
	return scanner.Err()
}
