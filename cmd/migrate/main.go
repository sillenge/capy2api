// Command migrate imports authorized legacy accounts into an empty gateway store.
package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"

	"capy-proxy/internal/gateway/store"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

func main() {
	data := flag.String("data", "data", "旧版数据目录")
	flag.Parse()
	if err := migrate(*data); err != nil {
		log.Fatal(err)
	}
}

var uidPattern = regexp.MustCompile(`^user_[a-zA-Z0-9_-]+$`)

func migrate(data string) error {
	path, err := filepath.Abs(filepath.Join(data, "capy-proxy.sqlite3"))
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	home := filepath.Join(data, "gateway")
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	for _, name := range []string{filepath.Join(data, "pool-runtime.lock"), filepath.Join(home, "gateway.lock")} {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return fmt.Errorf("请先停止新旧服务: %w", err)
		}
	}
	dest := filepath.Join(home, "auths")
	files, err := os.ReadDir(dest)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(files) > 0 {
		return errors.New("目标 auths 非空，拒绝覆盖")
	}
	tmp, err := os.MkdirTemp(home, ".import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	st, err := store.Open(tmp)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	read := func(id, name string, v any) error {
		var raw []byte
		if err := tx.QueryRow(`SELECT payload FROM state_documents WHERE scope=? AND name=?`, id, name).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, v)
	}
	var pool struct {
		Version  int
		Accounts []struct {
			ID, Name, Email string
			Enabled         bool
		}
	}
	if err := read("", "pool", &pool); err != nil {
		return err
	}
	if pool.Version != 1 || pool.Accounts == nil {
		return errors.New("不支持的号池格式")
	}
	seen := map[string]bool{}
	for _, a := range pool.Accounts {
		var auth struct {
			UserID, SessionID, OrgID, Email string
			Jar                             struct {
				Client string `json:"__client"`
			}
		}
		var device struct{ DeviceID, OrgID, Token string }
		if a.ID == "" {
			continue
		}
		if err := read(a.ID, "auth", &auth); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		if err := read(a.ID, "device", &device); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		if auth.OrgID == "" {
			auth.OrgID = device.OrgID
		}
		if !uidPattern.MatchString(auth.UserID) || auth.SessionID == "" || auth.Jar.Client == "" || auth.OrgID == "" || device.DeviceID == "" || device.Token == "" || (device.OrgID != "" && auth.OrgID != device.OrgID) {
			continue
		}
		if seen[auth.UserID] {
			return errors.New("存在重复的 Capy 用户，拒绝覆盖")
		}
		seen[auth.UserID] = true
		if auth.Email == "" {
			auth.Email = a.Email
		}
		if err := st.Save(&store.Account{UID: auth.UserID, SessionID: auth.SessionID, ClientJWT: auth.Jar.Client, OrgIDs: []string{auth.OrgID}, DeviceID: device.DeviceID, DeviceToken: device.Token, Email: auth.Email, Name: a.Name, Enabled: a.Enabled}); err != nil {
			return err
		}
	}
	if len(seen) == 0 {
		return errors.New("没有可迁移的完整账号，请在 /admin 重新登录")
	}
	// Under both service locks, publish all files together. Never replace a nonempty directory.
	if err := unix.Rename(tmp, dest); err != nil {
		return err
	}
	log.Printf("已迁移 %d 个账号，跳过 %d 个缺少有效会话或设备的账号", len(seen), len(pool.Accounts)-len(seen))
	return nil
}
