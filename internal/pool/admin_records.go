package pool

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"capy-proxy/internal/register"
	"capy-proxy/internal/server"
)

const maxSafeInteger = 1<<53 - 1

func accountRecord(p *Pool, id string) (*Account, error) {
	for i := range p.Accounts {
		if p.Accounts[i].ID == id {
			return &p.Accounts[i], nil
		}
	}
	return nil, reject(404, "账号不存在")
}
func keyRecord(p *Pool, id string) (*Key, error) {
	for i := range p.Keys {
		if p.Keys[i].ID == id {
			return &p.Keys[i], nil
		}
	}
	return nil, reject(404, "密钥不存在")
}
func accountDir(dir, id string) string { return filepath.Join(dir, "accounts", id) }
func accountLock(dir, id string) (*os.File, error) {
	lock, err := lockFile(filepath.Join(dir, "account-"+id+".lock"))
	if err != nil {
		return nil, reject(409, "账号正在被其他进程或登录任务使用，请稍后重试")
	}
	return lock, nil
}

func (a *admin) overview(w http.ResponseWriter) error {
	p, err := a.engine.Store.Load()
	if err != nil {
		return err
	}
	accounts := make([]map[string]any, 0, len(p.Accounts))
	accountLogs := a.jobs.accountLogs()
	for _, account := range p.Accounts {
		var auth struct{ Email string }
		_ = readState(a.db, account.ID, authDoc, &auth)
		email := auth.Email
		if email == "" {
			email = account.Email
		}
		mailboxSaved, _ := stateExists(a.db, account.ID, mailboxDoc)
		savedPassword, _ := a.db.defaultAccountPassword(a.db, account.ID)
		row := map[string]any{"id": account.ID, "name": valueOr(account.Name, account.ID), "email": email, "enabled": account.Enabled, "groups": account.Groups, "group": account.Groups[0], "maxConcurrency": account.MaxConcurrency, "mailboxSaved": mailboxSaved, "passwordSaved": savedPassword != "", "ready": false, "active": 0, "cooldownUntil": 0, "failScore": 0, "error": account.LoginError, "loginStatus": account.LoginStatus, "loginError": account.LoginError, "heartbeat": "pending", "heartbeatCheckedAt": nil}
		usage, err := loadAccountUsage(a.db, account.ID)
		if err != nil {
			return err
		}
		usage.Recent = nil
		row["usage"] = usage
		if log, ok := accountLogs[account.ID]; ok {
			row["jobId"], row["lastLog"], row["jobState"] = log["jobId"], log["lastLog"], log["jobState"]
		}
		placeholder, err := signupPlaceholder(a.db, account)
		if err != nil {
			return err
		}
		row["signupPlaceholder"] = placeholder
		a.engine.mu.Lock()
		if s := a.engine.states[account.ID]; s != nil && s.Revision == account.Revision {
			row["ready"] = account.Enabled && s.Ready && s.heartbeat.probed()
			row["active"], row["error"] = s.Active, s.Error
			s.decayScore(time.Now())
			row["failScore"] = s.failScore
			if !s.CooldownUntil.IsZero() {
				row["cooldownUntil"] = s.CooldownUntil.UnixMilli()
			}
			if s.Ready {
				row["heartbeat"] = "checking"
				if !s.heartbeat.checkedAt.IsZero() {
					row["heartbeatCheckedAt"] = timestamp(s.heartbeat.checkedAt)
					row["heartbeat"] = "healthy"
					if s.heartbeat.err != "" {
						row["heartbeat"], row["error"] = "unhealthy", s.heartbeat.err
					}
				}
			}
		}
		a.engine.mu.Unlock()
		accounts = append(accounts, row)
	}
	keys := make([]map[string]any, 0, len(p.Keys))
	for _, k := range p.Keys {
		var accountID any
		if k.AccountID != "" {
			accountID = k.AccountID
		}
		keys = append(keys, map[string]any{"id": k.ID, "name": valueOr(k.Name, k.ID), "prefix": k.Prefix, "enabled": k.Enabled, "accountId": accountID, "group": k.Group, "maxConcurrency": k.MaxConcurrency, "rpm": k.RPM, "canCopy": k.SealedSecret != ""})
	}
	proxies, err := a.proxyViews()
	if err != nil {
		return err
	}
	accountHealth := map[string]int{"configured": len(p.Accounts), "enabled": 0, "ready": 0, "active": 0}
	for _, row := range accounts {
		if row["enabled"] == true {
			accountHealth["enabled"]++
		}
		if row["ready"] == true {
			accountHealth["ready"]++
		}
		if active, ok := row["active"].(int); ok {
			accountHealth["active"] += active
		}
	}
	proxyHealth := a.proxyHealth.snapshot()
	proxyHealth.UpdatedAt = proxyHealth.UpdatedAt.UTC()
	browserEnabled := a.jobs.runtime.browser != nil
	server.JSON(w, 200, map[string]any{
		"accounts": accounts, "keys": keys, "proxies": proxies,
		"health": map[string]any{"accounts": accountHealth, "proxies": proxyHealth},
		"groups": p.AccountGroups, "defaultGroup": p.DefaultGroup,
		"jobs": a.jobs.views(), "pools": a.jobs.poolOverview(), "browserTest": browserEnabled, "browserWindow": browserEnabled && register.HasDisplay(),
		"settings": p.adminSettings(),
	})
	return nil
}

type keyLimits struct{ MaxConcurrency, RPM *int }

func (l keyLimits) validate(defaults bool) (int, int, error) {
	concurrency, rpm := 0, 0
	if defaults {
		concurrency, rpm = 2, 60
	}
	if l.MaxConcurrency != nil {
		concurrency = *l.MaxConcurrency
	}
	if l.RPM != nil {
		rpm = *l.RPM
	}
	if concurrency < 1 || rpm < 1 || int64(concurrency) > maxSafeInteger || int64(rpm) > maxSafeInteger {
		return 0, 0, reject(400, "并发数和每分钟请求数须为正整数")
	}
	return concurrency, rpm, nil
}
func (a *admin) createKey(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name, AccountID, Group string
		keyLimits
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	name, err := requestText(in.Name, "密钥备注", 80)
	if err != nil {
		return err
	}
	concurrency, rpm, err := in.validate(true)
	if err != nil {
		return err
	}
	k := Key{ID: "k-" + randomHex(8), Name: name, AccountID: in.AccountID, Group: in.Group, Enabled: true, MaxConcurrency: concurrency, RPM: rpm, CreatedAt: dateStamp()}
	var secret string
	err = a.engine.Store.editTx(func(p *Pool, tx *sql.Tx) error {
		if k.AccountID != "" {
			account, err := accountRecord(p, k.AccountID)
			if err != nil {
				return err
			}
			// A bound key always stays inside its account's group.
			k.Group = account.Groups[0]
		} else {
			if len(p.Accounts) == 0 {
				return reject(400, "请先添加账号")
			}
			if k.Group == "" {
				k.Group = p.DefaultGroup
			}
			if !p.hasGroup(k.Group) {
				return reject(400, "请选择有效的账号分组")
			}
		}
		var err error
		secret, err = createKeySecret(tx, p, &k)
		if err != nil {
			return err
		}
		p.Keys = append(p.Keys, k)
		return nil
	})
	if err != nil {
		return err
	}
	server.JSON(w, 201, map[string]string{"id": k.ID, "secret": secret})
	return nil
}
func (a *admin) toggleAccount(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct{ Enabled *bool }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if in.Enabled == nil {
		return reject(400, "请指定启用状态")
	}
	lock, err := accountLock(a.options.Data, id)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.engine.Store.Edit(func(p *Pool) error {
		row, err := accountRecord(p, id)
		if err != nil {
			return err
		}
		row.Enabled = *in.Enabled
		row.Revision++
		return nil
	}); err != nil {
		return err
	}
	writeOK(w)
	return nil
}
func (a *admin) keyAction(w http.ResponseWriter, r *http.Request, id, action string) error {
	var in struct {
		Enabled *bool
		keyLimits
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if action == "secret" {
		p, err := a.engine.Store.Load()
		if err != nil {
			return err
		}
		k, err := keyRecord(p, id)
		if err != nil {
			return err
		}
		if k.SealedSecret == "" {
			return reject(409, "旧密钥只保存了哈希，无法再次复制；请删除后重新生成")
		}
		secret, err := a.engine.Store.readKeySecret(*k)
		if err != nil {
			return reject(500, "密钥无法解密，请检查数据目录和备份")
		}
		server.JSON(w, 200, map[string]string{"secret": secret})
		return nil
	}
	var concurrency, rpm int
	if err := a.engine.Store.Edit(func(p *Pool) error {
		if action == "delete" {
			for i := range p.Keys {
				if p.Keys[i].ID == id {
					p.Keys = append(p.Keys[:i], p.Keys[i+1:]...)
					return nil
				}
			}
			return reject(404, "密钥不存在")
		}
		k, err := keyRecord(p, id)
		if err != nil {
			return err
		}
		switch action {
		case "toggle":
			if in.Enabled == nil {
				return reject(400, "请指定启用状态")
			}
			k.Enabled = *in.Enabled
		case "limits":
			concurrency, rpm, err = in.validate(false)
			if err != nil {
				return err
			}
			k.MaxConcurrency, k.RPM = concurrency, rpm
		}
		return nil
	}); err != nil {
		return err
	}
	switch action {
	case "limits":
		server.JSON(w, 200, map[string]int{"maxConcurrency": concurrency, "rpm": rpm})
	default:
		writeOK(w)
	}
	return nil
}
