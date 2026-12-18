package pool

import (
	"encoding/json"
	"strings"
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
	if in.Password != nil {
		if in.Cookie != nil || in.SignupPassword != nil || in.UseSavedMailbox || in.Mailbox != nil {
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
		account = Account{ID: id, Name: name, Groups: []string{"default"}, MaxConcurrency: 2, CreatedAt: dateStamp()}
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
	prepared = true
	j := &loginJob{view: jobView{ID: jobID, AccountID: account.ID, Existing: in.AccountID != "", Name: valueOr(account.Name, account.ID), Email: email, Method: method, Signup: in.SignupPassword != nil, State: "queued", Message: "正在排队"}, account: account, cookie: in.Cookie, signupPassword: in.SignupPassword, password: in.Password, accountPassword: accountPassword, mailbox: mail, usesSavedMailbox: in.UseSavedMailbox, lock: lock, done: make(chan struct{})}
	j.recordProgress("queued", "waiting", "等待空闲的处理进程")
	return j, nil
}
