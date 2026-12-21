package pool

import (
	"encoding/json"
	"errors"
	"os"
	"strings"

	"capy-proxy/internal/register"
)

// Login jobs are intentionally kept in memory. If the process is restarted
// while a job is running, a staged account must not remain in the misleading
// "logging" state forever; there is no worker left that could complete it.
func recoverInterruptedLogins(store *Store) error {
	return store.Edit(func(p *Pool) error {
		for i := range p.Accounts {
			account := &p.Accounts[i]
			if account.LoginStatus != accountLoginLogging {
				continue
			}
			account.Enabled = false
			account.LoginStatus = accountLoginFailed
			account.LoginError = "登录任务已中断，请重新登录"
			account.Revision++
		}
		return nil
	})
}

func (q *loginQueue) prepare(in loginInput, p *Pool) (*loginJob, error) {
	dir := q.runtime.options.Data
	var account Account
	if in.AccountID != "" {
		if !validID.MatchString(in.AccountID) {
			return nil, reject(400, "账号 ID 格式错误")
		}
		row, err := accountRecord(p, in.AccountID)
		if err != nil {
			return nil, err
		}
		account = *row
	}
	if in.UseSavedPassword {
		if account.ID == "" {
			return nil, reject(400, "请先选择已有账号")
		}
		if in.Cookie != nil || in.Password != nil || in.SignupPassword != nil || in.UseSavedMailbox || in.Mailbox != nil {
			return nil, reject(400, "使用默认密码登录时不能同时使用其他登录方式")
		}
		saved, err := q.runtime.engine.Store.db.defaultAccountPassword(q.runtime.engine.Store.db, account.ID)
		if errors.Is(err, os.ErrNotExist) || (err == nil && saved == "") {
			return nil, reject(400, "此账号没有可复用的默认密码，请手动输入密码或使用其他登录方式")
		}
		if err != nil {
			return nil, err
		}
		email := storedAccountEmail(q.runtime.engine.Store.db, account)
		if email == "" {
			return nil, reject(400, "此账号缺少邮箱信息，请手动输入邮箱和密码")
		}
		in.Email = email
		in.Password = &saved
	}
	email := ""
	if in.Cookie != nil {
		if _, err := requestText(*in.Cookie, "登录 cookie", 32768); err != nil {
			return nil, err
		}
	} else {
		var err error
		email, err = requestText(in.Email, "邮箱", 254)
		if err != nil {
			return nil, err
		}
	}
	if in.SignupPassword != nil {
		if in.Cookie != nil || in.UseSavedMailbox {
			return nil, reject(400, "注册不能使用会话 cookie 或已保存的邮箱凭据")
		}
		if !emailAddress.MatchString(email) {
			return nil, reject(400, "请填写有效的账号邮箱")
		}
		// Check the length without trimming the password sent upstream.
		if strings.TrimSpace(*in.SignupPassword) == "" || jsLen(*in.SignupPassword) > 256 {
			return nil, reject(400, "请填写有效的 Capy 注册密码")
		}
		if account.ID != "" && !strings.EqualFold(email, account.Email) {
			return nil, reject(400, "重试注册时请保持原账号邮箱")
		}
	}
	if in.Mode == "api" {
		in.Mode = ""
	}
	if in.Mode == register.ModeCLI || in.Mode == register.ModeWindow {
		if in.SignupPassword == nil {
			return nil, reject(400, "仅注册新账号可选择注册模式")
		}
		if q.runtime.browser == nil {
			return nil, reject(409, "未启用浏览器注册，请关闭浏览器注册模式，或在配置中启用 browserTest")
		}
		if in.Mode == register.ModeWindow && !register.HasDisplay() {
			return nil, reject(409, "服务未连接图形桌面，请使用命令行模式，或从桌面终端启动服务")
		}
	} else if in.Mode != "" {
		return nil, reject(400, "请选择命令行或窗口注册模式")
	}
	if in.Password != nil {
		// A mailbox may accompany a password login: it is only used to read a
		// second-factor code, never as the primary login method.
		if in.Cookie != nil || in.SignupPassword != nil || in.UseSavedMailbox {
			return nil, reject(400, "账号密码登录不能同时使用其他登录方式")
		}
		if !emailAddress.MatchString(email) {
			return nil, reject(400, "请填写有效的账号邮箱")
		}
		if strings.TrimSpace(*in.Password) == "" || jsLen(*in.Password) > 256 {
			return nil, reject(400, "请填写有效的 Capy 账号密码")
		}
	}
	id := account.ID
	if id == "" {
		id = "a-" + randomHex(8)
	}
	lock, err := accountLock(dir, id)
	if err != nil {
		return nil, err
	}
	prepared := false
	defer func() {
		if !prepared {
			lock.Close()
		}
	}()
	if in.SignupPassword != nil && account.ID != "" {
		exists, err := stateExists(q.runtime.engine.Store.db, id, authDoc)
		if err != nil {
			return nil, err
		}
		if exists {
			return nil, reject(400, "此账号已有会话记录，请选择登录已有账号或导入有效会话 cookie")
		}
	}
	mail := in.normalizedMailbox
	if in.UseSavedMailbox {
		if account.ID == "" {
			return nil, reject(400, "请先选择已有账号")
		}
		var raw map[string]json.RawMessage
		db := q.runtime.engine.Store.db
		if err := db.readMailbox(db, account.ID, mailboxDoc, &raw); err != nil {
			return nil, reject(400, "此账号没有可用的邮箱凭据，请重新填写")
		}
		var auth struct{ Email string }
		if err := readState(q.runtime.engine.Store.db, account.ID, authDoc, &auth); err != nil || !strings.EqualFold(auth.Email, email) {
			return nil, reject(400, "使用已保存凭据时需要保持原账号邮箱")
		}
		mail, err = normalizeMailbox(raw, email)
		if err != nil {
			return nil, err
		}
	} else if in.Mailbox != nil {
		mail, err = normalizeMailbox(in.Mailbox, email)
		if err != nil {
			return nil, err
		}
	}
	if in.Cookie != nil && mail != nil {
		return nil, reject(400, "请选择一种登录方式")
	}
	if account.ID == "" {
		name, err := requestText(valueOr(in.Name, valueOr(emailName(email), "新账号")), "账号备注", 80)
		if err != nil {
			return nil, err
		}
		group := p.DefaultGroup
		if in.Group != "" {
			if !p.hasGroup(in.Group) {
				return nil, reject(400, "请选择有效的账号分组")
			}
			group = in.Group
		}
		if group == "" {
			group = "default"
		}
		account = Account{ID: id, Name: name, Groups: []string{group}, MaxConcurrency: 2, CreatedAt: dateStamp()}
	}
	method := "email"
	if in.Cookie != nil {
		method = "cookie"
	} else if in.Password != nil {
		method = "password"
	} else if mail != nil {
		method = "mailbox"
	}
	jobID := randomString(18)
	accountPassword := ""
	if in.SignupPassword != nil {
		accountPassword = *in.SignupPassword
	} else if in.Password != nil {
		accountPassword = *in.Password
	}
	var browserSignup *register.Signup
	if browserSignupInput(in) {
		browserSignup = &register.Signup{Email: email, Password: *in.SignupPassword}
		if !browserSignup.Valid() {
			return nil, reject(400, "请提供有效的注册邮箱和独立注册密码")
		}
	}
	prepared = true
	poolName := "login"
	if in.SignupPassword != nil {
		poolName = "registration"
	}
	j := &loginJob{browserSignup: browserSignup, view: jobView{ID: jobID, AccountID: account.ID, Existing: in.AccountID != "", Name: valueOr(account.Name, account.ID), Email: email, Method: method, Mode: in.Mode, Signup: in.SignupPassword != nil, State: "queued", Message: "正在排队", Pool: poolName}, account: account, cookie: in.Cookie, signupPassword: in.SignupPassword, password: in.Password, accountPassword: accountPassword, mailbox: mail, usesSavedMailbox: in.UseSavedMailbox, lock: lock, done: make(chan struct{})}
	if browserSignup != nil && q.admin != nil {
		j.browserMailbox = &browserTestMailbox{admin: q.admin, email: email}
	}
	j.recordProgress("queued", "waiting", "等待空闲的处理进程")
	return j, nil
}
