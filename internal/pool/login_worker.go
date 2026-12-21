package pool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
)

type loginMessage struct {
	Type           string            `json:"type"`
	Email          string            `json:"email"`
	Cookie         string            `json:"cookie"`
	SignupPassword string            `json:"signupPassword"`
	Password       string            `json:"password"`
	Mailbox        json.RawMessage   `json:"mailbox"`
	Code           string            `json:"code"`
	Fields         map[string]string `json:"fields"`
}

type authFlow struct {
	ctx          context.Context
	http         *http.Client
	clerk, app   string
	auth         map[string]any
	jar          map[string]string
	firstName    string
	needsOnboard bool
	code         <-chan string
	profile      <-chan map[string]string
	emit         func(any)
	mailboxError string
}

func RunLogin(ctx context.Context) error {
	if os.Getenv("CAPY_LOGIN_FD") != "3" || os.Getenv(stateDBEnv) == "" {
		return errors.New("登录进程必须由 Go 主服务启动")
	}
	events := os.NewFile(3, "login-events")
	if events == nil {
		return errors.New("登录事件通道不可用")
	}
	defer events.Close()
	db, err := connectState(os.Getenv(stateDBEnv))
	if err != nil {
		return err
	}
	defer db.Close()
	proxies := &ProxyStore{db: db}
	send := func(v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = events.Write(append(data, '\n'))
		return err
	}
	emit := func(v any) { _ = send(v) }
	type incoming struct {
		m   loginMessage
		err error
	}
	messages := make(chan incoming, 8)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 4096), 1<<20)
		for sc.Scan() {
			var m loginMessage
			err := json.Unmarshal(sc.Bytes(), &m)
			select {
			case messages <- incoming{m, err}:
			case <-ctx.Done():
				return
			}
		}
		close(messages)
	}()
	first, ok := <-messages
	if !ok || first.err != nil || first.m.Type != "start" {
		return errors.New("登录任务输入无效")
	}
	codes := make(chan string, 1)
	profiles := make(chan map[string]string, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case row, ok := <-messages:
				if !ok {
					return
				}
				if row.err != nil {
					continue
				}
				switch row.m.Type {
				case "code":
					select {
					case codes <- row.m.Code:
					default:
					}
				case "profile":
					select {
					case profiles <- row.m.Fields:
					default:
					}
				}
			}
		}
	}()
	f := &authFlow{ctx: ctx, http: &http.Client{Timeout: 30 * time.Second, Transport: newProxyPoolTransport(proxies)}, clerk: envOr("CAPY_CLERK_BASE", "https://clerk.capy.ai"), app: envOr("CAPY_APP_BASE", "https://api.capy.ai/app"), jar: map[string]string{}, code: codes, profile: profiles, emit: emit}
	var mailbox *mailboxReader
	var mailboxCfg *mailboxConfig
	if len(first.m.Mailbox) > 0 && string(first.m.Mailbox) != "null" {
		var raw map[string]json.RawMessage
		if json.Unmarshal(first.m.Mailbox, &raw) == nil {
			mailboxCfg, _ = normalizeMailbox(raw, first.m.Email)
		}
	}
	defer func() {
		if mailbox != nil {
			mailbox.Close()
		}
	}()
	fail := func(err error) error {
		emit(map[string]any{"type": "failure", "message": boundedMessage(err.Error(), "登录失败，请重试")})
		return err
	}
	if first.m.Cookie != "" {
		f.progress("session_check", "running", "校验导入的 Capy 会话")
		f.jar = parseCookie(first.m.Cookie)
		if f.jar["__client"] == "" {
			return fail(errors.New("导入的 Capy 会话 cookie 缺少 __client"))
		}
		if err := f.cookieLogin(); err != nil {
			return fail(err)
		}
	} else {
		if mailboxCfg != nil {
			mailbox = newMailboxReader(f.ctx, mailboxCfg, func(c *mailboxConfig) { emit(map[string]any{"type": "mailbox", "mailbox": c}) })
			mailbox.proxies = proxies
			lastMailboxStage := "tcp"
			mailbox.onStep = func(stage, folder string) {
				lastMailboxStage = stage
				f.reportMailboxStep(stage, folder)
			}
			mailbox.onScan = func(stat mailboxScan) { f.emit(loginEvent{Type: "scan", Scan: &stat}) }
			if err := mailbox.Connect(); err != nil {
				f.mailboxError = "邮箱连接或认证失败，请检查 IMAP 是否开启，以及邮箱密码、授权码和服务器配置"
				switch mailboxCfg.Provider {
				case "icloud":
					f.mailboxError = "iCloud 邮箱连接或认证失败，请检查收信邮箱和 Apple App 专用密码，也可手动输入验证码"
				case "outlook":
					f.mailboxError = "Outlook / Hotmail 收信失败，请检查是否开启 IMAP，以及 Client ID、Refresh Token 和 OAuth2 权限"
				}
				f.progress("mail_"+lastMailboxStage, "warning", err.Error()+"；如需验证码将切换为手动输入")
				mailbox = nil
			} else {
				f.progress("mail_ready", "done", "已通过邮箱认证")
			}
		}
		email := strings.TrimSpace(first.m.Email)
		var err error
		if first.m.SignupPassword != "" {
			err = f.emailSignup(email, first.m.SignupPassword, mailbox)
		} else if first.m.Password != "" {
			err = f.passwordLogin(email, first.m.Password, mailbox)
		} else {
			err = f.emailLogin(email, mailbox)
		}
		if err != nil {
			return fail(err)
		}
	}
	if f.needsOnboard {
		if err := f.completeOnboarding(); err != nil {
			return fail(err)
		}
	}
	if mailbox != nil {
		mailbox.Close()
		mailbox = nil
	}
	f.progress("device", "running", "为该账号登记独立设备")
	device, err := f.enroll()
	if err != nil {
		return fail(err)
	}
	authJSON, err := json.Marshal(f.auth)
	if err != nil {
		return fail(errors.New("无法编码账号会话"))
	}
	deviceJSON, err := json.Marshal(device)
	if err != nil {
		return fail(errors.New("无法编码设备凭据"))
	}
	f.progress("device_done", "done", "已获取设备凭据")
	return send(loginEvent{Type: "complete", Credentials: &loginCredentials{Auth: authJSON, Device: deviceJSON}})
}
