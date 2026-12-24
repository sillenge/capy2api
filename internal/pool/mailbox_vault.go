package pool

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const mailboxKeyFile = "mailbox.key"

// The supervisor initializes the key under the SQLite migration write lock.
// Never replace a missing key for an already encrypted database.
func (db *stateDB) initMailboxVault(tx *sql.Tx, create bool) error {
	path := filepath.Join(filepath.Dir(db.path), mailboxKeyFile)
	if create {
		if err := createMailboxKey(path); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("无法读取邮箱密钥 mailbox.key，请检查数据目录和备份")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 32 {
		return errors.New("邮箱密钥 mailbox.key 损坏或权限不是 0600，请检查数据目录和备份")
	}
	key := make([]byte, 32)
	defer clear(key)
	if _, err := io.ReadFull(file, key); err != nil {
		return err
	}
	fingerprint := sha256Hex(string(key))
	if create {
		if err := putState(tx, "", "mailbox-key-id", fingerprint); err != nil {
			return err
		}
	} else {
		var expected string
		if readState(tx, "", "mailbox-key-id", &expected) != nil || expected != fingerprint {
			return errors.New("邮箱密钥 mailbox.key 与数据库不匹配，请恢复配套备份")
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	db.mailboxVault, err = cipher.NewGCMWithRandomNonce(block)
	return err
}

// Make the key durable before the migration commits ciphertext that depends on it.
func createMailboxKey(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil // Retry after a rolled-back migration.
	}
	if err != nil {
		return err
	}
	key := randomBytes(32)
	defer clear(key)
	if _, err = file.Write(key); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type sealedMailbox struct {
	Sealed []byte `json:"sealed"`
}

// Bind the ciphertext to its purpose and account. GCM prepends a random nonce.
func (db *stateDB) putMailbox(q stateQueries, scope, name string, value any) error {
	plain, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(plain)
	sealed := db.mailboxVault.Seal(nil, nil, plain, []byte(name+"\x00"+scope))
	return putState(q, scope, name, sealedMailbox{sealed})
}

func (db *stateDB) readMailbox(q stateQueries, scope, name string, value any) error {
	var record sealedMailbox
	if err := readState(q, scope, name, &record); err != nil {
		return err
	}
	return db.openMailbox(scope, name, record, value)
}

func (db *stateDB) openMailbox(scope, name string, record sealedMailbox, value any) error {
	plain, err := db.mailboxVault.Open(nil, nil, record.Sealed, []byte(name+"\x00"+scope))
	if err != nil {
		return errors.New("邮箱记录解密失败")
	}
	defer clear(plain)
	return json.Unmarshal(plain, value)
}
