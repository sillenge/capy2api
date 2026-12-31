package pool

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"capy-proxy/internal/server"

	"golang.org/x/crypto/scrypt"
)

const sessionTTL = 12 * time.Hour
const rememberedSessionTTL = 7 * 24 * time.Hour
const attemptTTL = 15 * time.Minute

type apiError struct {
	status  int
	message string
}

func (e apiError) Error() string              { return e.message }
func reject(status int, message string) error { return apiError{status, message} }

type session struct {
	CSRF    string    `json:"csrf"`
	Expires time.Time `json:"expires"`
	Owner   string    `json:"owner"` // Credential fingerprint; empty for in-memory sessions.
}
type attempt struct {
	count int
	until time.Time
}
type adminCredentials struct {
	Salt      string `json:"salt"`
	Hash      string `json:"hash"`
	CreatedAt string `json:"createdAt"`
}
type admin struct {
	engine           *Engine
	options          Options
	setup            string
	db               *stateDB
	mu               sync.Mutex
	sessions         map[string]session
	attempts         map[string]attempt
	passwordSlots    chan struct{}
	mailboxTestSlots chan struct{}
	jobs             *loginQueue
	proxyStore       *ProxyStore
	proxyHealth      *proxyHealthManager
}

func newAdmin(ctx context.Context, r *runtime) (*admin, error) {
	a := &admin{engine: r.engine, options: r.options, proxyStore: r.proxyStore, proxyHealth: r.proxyHealth, db: r.engine.Store.db, sessions: map[string]session{}, attempts: map[string]attempt{}, passwordSlots: make(chan struct{}, 4), mailboxTestSlots: make(chan struct{}, 3)}
	var stored adminCredentials
	err := readState(a.db, "", adminDoc, &stored)
	if errors.Is(err, os.ErrNotExist) {
		a.setup = randomString(24)
	} else if err != nil {
		return nil, err
	} else if err := a.restoreSessions(stored); err != nil {
		return nil, err
	}
	a.jobs = newLoginQueue(ctx, r)
	a.jobs.admin = a
	return a, nil
}
func dateStamp() string        { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func matches(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func requestText(s, label string, limit int) (string, error) {
	if strings.TrimSpace(s) == "" || jsLen(s) > limit {
		return "", reject(400, "请填写有效的"+label)
	}
	return strings.TrimSpace(s), nil
}
func jsLen(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}
func timestamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}
func valueOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func adminSessionID(r *http.Request) string {
	c, err := r.Cookie("capy_admin")
	if err != nil {
		return ""
	}
	return hashSecret(c.Value)
}

func (a *admin) session(r *http.Request) (session, bool) {
	id := adminSessionID(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	current := a.sessions[id]
	return current, time.Now().Before(current.Expires)
}

func (a *admin) restoreSessions(stored adminCredentials) error {
	var saved map[string]session
	if err := readState(a.db, "", sessionsDoc, &saved); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	now, owner := time.Now(), hashSecret(stored.Hash)
	for id, s := range saved {
		if id != "" && s.CSRF != "" && s.Owner == owner && now.Before(s.Expires) {
			a.sessions[id] = s
		}
	}
	return nil
}

// Rotate the browser's previous session on login. An empty new ID means logout.
// Publish the change only after any required SQLite write succeeds.
func (a *admin) replaceSession(previous, id string, current session) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := maps.Clone(a.sessions)
	persist := next[previous].Owner != "" || current.Owner != ""
	delete(next, previous)
	if id != "" {
		if len(next) >= 100 {
			var oldest string
			for key, s := range next {
				if oldest == "" || s.Expires.Before(next[oldest].Expires) {
					oldest = key
				}
			}
			persist = persist || next[oldest].Owner != ""
			delete(next, oldest)
		}
		next[id] = current
	}
	if persist {
		saved := make(map[string]session)
		for key, s := range next {
			if s.Owner != "" {
				saved[key] = s
			}
		}
		if err := putState(a.db, "", sessionsDoc, saved); err != nil {
			return err
		}
	}
	a.sessions = next
	return nil
}

func (a *admin) sweep() {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for id, s := range a.sessions {
		if !now.Before(s.Expires) {
			delete(a.sessions, id)
		}
	}
	for ip, v := range a.attempts {
		if !now.Before(v.until) {
			delete(a.attempts, ip)
		}
	}
	a.jobs.sweep(now)
}
func adminCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "capy_admin", Value: value, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/admin", MaxAge: maxAge, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
}
func (a *admin) authenticate(w http.ResponseWriter, r *http.Request, setup bool) error {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	a.mu.Lock()
	now := time.Now()
	v := a.attempts[peer]
	if !now.Before(v.until) {
		v = attempt{until: now.Add(attemptTTL)}
	}
	if v.count >= 10 {
		a.mu.Unlock()
		return reject(429, "尝试次数过多，请在 15 分钟后重试")
	}
	v.count++
	a.attempts[peer] = v
	a.mu.Unlock()
	var in struct {
		Password, Token string
		Remember        bool
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if in.Password == "" || jsLen(in.Password) > 256 {
		return reject(400, "请填写有效的管理员密码")
	}
	var stored adminCredentials
	err = readState(a.db, "", adminDoc, &stored)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return reject(500, "无法读取管理员配置")
	}
	if setup {
		if !missing {
			return reject(409, "管理员已设置，请直接登录")
		}
		if a.setup == "" || !matches(in.Token, a.setup) {
			return reject(403, "初始化凭证无效，请使用启动终端中的管理链接")
		}
		if jsLen(in.Password) < 10 {
			return reject(400, "管理员密码至少需要 10 个字符")
		}
		stored = adminCredentials{Salt: randomHex(16), CreatedAt: dateStamp()}
	} else if missing {
		return reject(409, "请先设置管理员密码")
	}
	select {
	case a.passwordSlots <- struct{}{}:
		defer func() { <-a.passwordSlots }()
	default:
		return reject(429, "登录请求繁忙，请稍后重试")
	}
	hash, err := adminPasswordHash(in.Password, stored.Salt)
	if err != nil {
		return err
	}
	if setup {
		stored.Hash = hash
		if err := a.db.write(func(tx *sql.Tx) error {
			exists, err := stateExists(tx, "", adminDoc)
			if err != nil {
				return err
			}
			if exists {
				return reject(409, "管理员已设置")
			}
			return putState(tx, "", adminDoc, stored)
		}); err != nil {
			return err
		}
	} else if !matches(hash, stored.Hash) {
		return reject(401, "管理员密码错误")
	}
	secret := randomString(32)
	ttl := sessionTTL
	current := session{CSRF: randomString(24)}
	if in.Remember {
		ttl = rememberedSessionTTL
		current.Owner = hashSecret(stored.Hash)
	}
	current.Expires = time.Now().Add(ttl)
	if err := a.replaceSession(adminSessionID(r), hashSecret(secret), current); err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.attempts, peer)
	a.mu.Unlock()
	adminCookie(w, r, secret, int(ttl.Seconds()))
	server.JSON(w, 200, map[string]any{"authenticated": true, "csrf": current.CSRF})
	return nil
}

func adminPasswordHash(password, salt string) (string, error) {
	// Node's scrypt receives the hex salt as a UTF-8 string, not decoded bytes.
	digest, err := scrypt.Key([]byte(password), []byte(salt), 16384, 8, 1, 64)
	return hex.EncodeToString(digest), err
}

// ResetAdminPassword only operates on an existing, offline database. Never
// create or migrate a database when the operator supplied the wrong path.
func ResetAdminPassword(data, password string) error {
	if !utf8.ValidString(password) || strings.ContainsAny(password, "\r\n\x00") || jsLen(password) < 10 || jsLen(password) > 256 {
		return errors.New("管理员密码需要 10–256 个字符")
	}
	path, err := filepath.Abs(filepath.Join(data, stateDBName))
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return errors.New("找不到已有管理员数据库，请确认数据目录")
	}
	lock, err := lockFile(filepath.Join(filepath.Dir(path), "pool-runtime.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	db, err := connectState(path)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.write(func(tx *sql.Tx) error {
		var stored adminCredentials
		if err := readState(tx, "", adminDoc, &stored); err != nil {
			return err
		}
		stored.Salt = randomHex(16)
		hash, err := adminPasswordHash(password, stored.Salt)
		if err != nil {
			return err
		}
		stored.Hash = hash
		if err := putState(tx, "", adminDoc, stored); err != nil {
			return err
		}
		return putState(tx, "", sessionsDoc, map[string]session{})
	})
}
