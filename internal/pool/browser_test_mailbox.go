package pool

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"capy-proxy/internal/server"
)

// The cursor is an immutable snapshot of the inbox at task creation. A later
// inbox refresh must not move the cutoff past this task's verification mail.
type browserTestMailbox struct {
	admin        *admin
	sid, inboxID string
	cursor       map[string]folderCursor
	since        time.Time
	ctx          context.Context
	cancel       context.CancelFunc
	code         string // guarded by the queue lock; never part of the log
}

func (j *loginJob) stopBrowserMailbox() {
	if mail := j.browserMailbox; mail != nil && mail.cancel != nil {
		mail.cancel()
		mail.code = ""
	}
}

// Called with q.mu held after the plugin confirms the OTP page. The browser
// worker joins this lookup before finishing, so its last log line is retained.
func (q *loginQueue) startBrowserMailbox(task context.Context, j *loginJob) <-chan struct{} {
	mail := j.browserMailbox
	if mail == nil {
		j.appendBrowserLog("邮箱取码 · 未绑定已授权邮箱，跳过登录")
		return nil
	}
	mail.ctx, mail.cancel = context.WithCancel(task)
	done := make(chan struct{})
	go func() {
		defer close(done)
		log := func(text string) { q.logBrowser(j, "邮箱取码 · "+text) }
		code, outcome := mail.lookup(log)
		q.mu.Lock()
		switch {
		case task.Err() == context.DeadlineExceeded:
			outcome = "浏览器测试总超时，停止邮箱检查"
		case j.view.State != "code":
			outcome = "已回复测试码，停止邮箱检查"
		case mail.ctx.Err() != nil:
			outcome = "邮箱检查已取消"
		default:
			mail.code = code
		}
		line := j.appendBrowserLog("邮箱取码 · " + outcome)
		q.mu.Unlock()
		j.printBrowserLog(line)
	}()
	return done
}

func (m *browserTestMailbox) lookup(log func(string)) (string, string) {
	a := m.admin
	grant, err := a.inboxSnapshot(m.sid, m.inboxID)
	if err != nil {
		return "", "邮箱授权已失效，未尝试登录；请重新授权后再测试"
	}
	if m.since.IsZero() {
		return "", "缺少本次注册的提交时间，未尝试登录"
	}
	for _, folder := range grant.cfg.Folders {
		if cursor := m.cursor[folder]; cursor.next == 0 || cursor.validity == "" {
			return "", "缺少收信基线，未尝试登录；请刷新收件箱后重新测试"
		}
	}
	select {
	case a.mailboxTestSlots <- struct{}{}:
		defer func() { <-a.mailboxTestSlots }()
	default:
		return "", "邮箱连接数已达上限，未尝试登录"
	}
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	stop := context.AfterFunc(grant.ctx, cancel)
	defer stop()
	if grant.ctx.Err() != nil {
		return "", "邮箱授权已失效，未尝试登录"
	}
	if ctx.Err() != nil {
		return "", "邮箱检查已取消"
	}
	reader := newMailboxReader(ctx, &grant.cfg, nil)
	reader.proxies = a.proxyStore
	defer reader.Close()
	rotationErr := a.trackMailboxRefresh(reader, m.sid, m.inboxID)
	stage := ""
	opened := make(map[string]bool)
	read := false
	reader.onStep = func(step, folder string) {
		stage = step
		switch step {
		case "tcp":
			log("正在连接 IMAP 服务器，准备登录已授权邮箱")
		case "oauth":
			log("正在刷新 Microsoft OAuth2 授权")
		case "auth":
			log("正在验证 IMAP 收信凭据")
		case "folder_opened":
			if !opened[folder] {
				opened[folder] = true
				log(fmt.Sprintf("已只读打开收信文件夹（%d/%d）", len(opened), len(grant.cfg.Folders)))
			}
		case "message_read":
			if !read {
				read = true
				log("已读取新邮件正文，正在检查是否为本次注册的验证邮件")
			}
		}
	}
	if err := reader.Connect(); err != nil {
		if grant.ctx.Err() != nil {
			return "", "邮箱授权已失效，停止邮箱检查"
		}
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
		return "", "未能保存更新后的邮箱授权，请检查数据库并重新授权"
	}
	for _, folder := range grant.cfg.Folders {
		cursor := m.cursor[folder]
		reader.baselines[folder], reader.validity[folder] = cursor.next, cursor.validity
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
	result, err := reader.waitVerification(grant.cfg.User, true)
	if grant.ctx.Err() != nil {
		return "", "邮箱授权已失效，停止邮箱检查"
	}
	if errors.Is(err, errMailboxWaitTimeout) {
		return "", "邮箱等待超时，未找到符合本次注册的六位验证码"
	}
	if err != nil {
		// waitVerification only returns fixed diagnostics or context errors.
		return "", err.Error()
	}
	return result.Code, "已识别最新六位验证码（未提交；数字不写入日志）"
}

// This endpoint only reads a result. It cannot start another mailbox lookup.
func (a *admin) browserMailCode(w http.ResponseWriter, r *http.Request) error {
	sid := adminSessionID(r)
	q := a.jobs
	q.mu.Lock()
	j := q.byID[r.PathValue("id")]
	var code, inboxID string
	if j != nil && j.view.State == "code" && !j.cancelled {
		if m := j.browserMailbox; m != nil && m.sid == sid && m.ctx != nil && m.ctx.Err() == nil {
			code, inboxID = m.code, m.inboxID
		}
	}
	q.mu.Unlock()
	if code == "" {
		return reject(409, "当前任务没有可显示的邮箱验证码")
	}
	if _, err := a.inboxSnapshot(sid, inboxID); err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, map[string]string{"code": code})
	return nil
}
