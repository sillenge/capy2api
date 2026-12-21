package pool

import (
	"context"
	"fmt"
	"time"
)

type browserTestMailbox struct {
	admin  *admin
	email  string
	since  time.Time
	ctx    context.Context
	cancel context.CancelFunc
}

func (j *loginJob) stopBrowserMailbox() {
	if mail := j.browserMailbox; mail != nil && mail.cancel != nil {
		mail.cancel()
	}
}

// Called with q.mu held after the plugin confirms the OTP page. The browser
// worker joins this lookup before finishing, so its last log line is retained.
func (q *loginQueue) startBrowserMailbox(task context.Context, j *loginJob) <-chan struct{} {
	mail := j.browserMailbox
	if mail == nil {
		j.appendBrowserLog("邮箱取码 · 未绑定已保存令牌的 Outlook 邮箱，跳过登录")
		return nil
	}
	mail.ctx, mail.cancel = context.WithCancel(task)
	done := make(chan struct{})
	go func() {
		defer close(done)
		log := func(text string) { q.logBrowser(j, "邮箱取码 · "+text) }
		code, outcome := mail.lookup(log)
		q.mu.Lock()
		if code != "" {
			outcome = q.autoFillBrowserCode(j, mail, code)
		} else {
			switch {
			case j.view.State != "code":
				outcome = "已回复测试码，停止邮箱检查"
			case mail.ctx.Err() != nil:
				outcome = "邮箱检查已取消"
			}
		}
		line := j.appendBrowserLog("邮箱取码 · " + outcome)
		q.mu.Unlock()
		j.printBrowserLog(line)
	}()
	return done
}

// autoFillBrowserCode sends a successfully fetched mailbox code back to the
// browser worker so it can fill the OTP field without a manual reply. q.mu must be held.
func (q *loginQueue) autoFillBrowserCode(j *loginJob, mail *browserTestMailbox, code string) string {
	if j.view.State != "code" {
		return "已回复测试码，停止邮箱检查"
	}
	if mail.ctx.Err() != nil {
		return "邮箱检查已取消"
	}
	reply := j.browserReply
	if reply == nil {
		return "页面不在等待验证码，未自动填入"
	}
	j.view.State, j.view.Prompt = "working", nil
	j.view.Message = "正在填入邮箱验证码"
	if err := reply(code); err != nil {
		j.view.State, j.view.Prompt, j.view.Message = "code", &loginPrompt{Strategy: "email_code"}, "自动填入邮箱验证码失败，请手动回复"
		return "已识别最新六位验证码：" + code + "，自动填入失败，请手动回复六位测试数字"
	}
	j.browserReply = nil
	j.stopBrowserMailbox()
	return "已识别最新六位验证码：" + code + "，已自动填入"
}

func (m *browserTestMailbox) lookup(log func(string)) (string, string) {
	a := m.admin
	cfg, err := a.db.savedOutlookMailbox(m.email)
	if err != nil {
		return "", "没有已保存的 Outlook Refresh Token，未尝试登录"
	}
	if m.since.IsZero() {
		return "", "缺少本次注册的提交时间，未尝试登录"
	}
	// Wait for a mailbox slot instead of failing: a registration may poll for
	// minutes, and the job context ends the wait on cancel.
	if a.mailboxTestSlots != nil {
		select {
		case a.mailboxTestSlots <- struct{}{}:
			defer func() { <-a.mailboxTestSlots }()
		case <-m.ctx.Done():
			return "", "邮箱检查已取消"
		}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	if ctx.Err() != nil {
		return "", "邮箱检查已取消"
	}
	reader := newMailboxReader(ctx, cfg, nil)
	reader.proxies = a.proxyStore
	defer reader.Close()
	rotationErr := a.trackMailboxRefresh(reader, cfg.tokenDoc)
	stage := ""
	opened := make(map[string]bool)
	read := false
	reader.onStep = func(step, folder string) {
		stage = step
		switch step {
		case "tcp":
			log("正在连接 IMAP 服务器，准备登录已保存令牌的 Outlook 邮箱")
		case "oauth":
			log("正在刷新 Microsoft OAuth2 授权")
		case "auth":
			log("正在验证 IMAP 收信凭据")
		case "folder_opened":
			if !opened[folder] {
				opened[folder] = true
				log(fmt.Sprintf("已只读打开收信文件夹（%d/%d）", len(opened), len(cfg.Folders)))
			}
		case "message_read":
			if !read {
				read = true
				log("已读取新邮件正文，正在检查是否为本次注册的验证邮件")
			}
		}
	}
	if err := reader.Connect(); err != nil {
		reason := map[string]string{
			"tcp":      "连接 IMAP 服务器失败，请检查主机、端口和网络",
			"tls":      "IMAP TLS 握手失败，请检查证书和端口",
			"greeting": "未收到有效的 IMAP 问候，请检查服务器和端口",
			"oauth":    "Microsoft OAuth2 授权刷新失败，请检查应用权限和 Refresh Token",
			"auth":     "邮箱登录失败，请检查收信凭据及 IMAP 权限",
		}
		return "", reason[stage]
	}
	log("邮箱登录成功，开始只读检查收信文件夹")
	if *rotationErr != nil {
		return "", "未能保存更新后的 Outlook Refresh Token，请检查数据库并重新导入邮箱"
	}
	reader.since = m.since
	var last mailboxScan
	reports := 0
	reader.onScan = func(scan mailboxScan) {
		if reports == 0 || (reports < 10 && scan != last) {
			last, reports = scan, reports+1
			if scan.Seen == 0 && scan.ReadErrors == 0 {
				log("尚未发现新邮件，继续等待")
				return
			}
			log(fmt.Sprintf("扫描新邮件 %d 封：收件人不符 %d，日期不符 %d，过大 %d，非验证邮件 %d，无可用验证码 %d，读取或解析错误 %d",
				scan.Seen, scan.WrongRecipient, scan.Stale, scan.TooLarge, scan.NotVerification, scan.NoCode, scan.ReadErrors))
		}
	}
	result, err := reader.WaitVerificationPolling(cfg.User, func(attempt int, delay time.Duration, scan mailboxScan) {
		log(fmt.Sprintf("第 %d 次查收未发现验证码，%s 后重新访问邮箱（已检查 %d 封新邮件）", attempt, delay, scan.Seen))
	})
	if err != nil {
		// Polling returns only fixed diagnostics or context errors.
		return "", err.Error()
	}
	return result.Code, "已识别最新六位验证码"
}
