package pool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

type mailboxTestEvent struct {
	Detail  *messageView  `json:"detail,omitempty"`
	Index   *mailboxIndex `json:"index,omitempty"`
	Type    string        `json:"type"`
	Stage   string        `json:"stage,omitempty"`
	Message string        `json:"message,omitempty"`
	Folder  string        `json:"folder,omitempty"`
	Scan    *mailboxScan  `json:"scan,omitempty"`
	Code    string        `json:"code,omitempty"`
	QR      []byte        `json:"qr,omitempty"`
	QRType  string        `json:"qrType,omitempty"`
}

// mailboxTest deliberately creates no account or login job. Outlook inbox
// access uses the Refresh Token saved in the mailbox profile; ad-hoc mailbox
// settings are only used for the current request and are never stored.
func (a *admin) mailboxTest(w http.ResponseWriter, r *http.Request) error {
	var input struct {
		Ref     messageRef
		Email   string
		Mode    string
		Mailbox map[string]json.RawMessage
	}
	if err := readInput(w, r, inputLimit, &input); err != nil {
		return err
	}
	if input.Mode != "connect" && input.Mode != "wait" && input.Mode != "index" && input.Mode != "message" {
		return reject(400, "请选择邮箱测试方式")
	}
	// Mail management uses the same transport but is not a diagnostic.
	if input.Mode != "index" && input.Mode != "message" {
		if err := a.requireDeveloperMode(); err != nil {
			return err
		}
	}
	email := strings.TrimSpace(input.Email)
	var cfg *mailboxConfig
	var err error
	if input.Mailbox != nil {
		if (input.Mode == "connect" || input.Mode == "wait") && (jsLen(email) > 254 || !emailAddress.MatchString(email)) {
			return reject(400, "请填写有效的目标收件地址")
		}
		if jsLen(email) > 254 {
			return reject(400, "请填写有效的目标收件地址")
		}
		cfg, err = normalizeMailbox(input.Mailbox, email)
	} else {
		if jsLen(email) > 254 || !emailAddress.MatchString(email) {
			return reject(400, "请填写有效的目标收件地址")
		}
		cfg, err = a.db.savedOutlookMailbox(email)
	}
	if err != nil {
		return err
	}
	if input.Mode == "message" && (input.Ref.UID == 0 || input.Ref.Validity == "" || !slices.Contains(cfg.Folders, input.Ref.Folder)) {
		return reject(400, "邮件标识无效")
	}
	select {
	case a.mailboxTestSlots <- struct{}{}:
		defer func() { <-a.mailboxTestSlots }()
	default:
		return reject(429, "邮箱测试过多，请等待其他测试结束")
	}
	if _, ok := w.(http.Flusher); !ok {
		return reject(503, "当前连接不支持显示实时测试进度")
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	encoder := json.NewEncoder(w)
	send := func(event mailboxTestEvent) {
		if r.Context().Err() != nil {
			return
		}
		_ = controller.SetWriteDeadline(time.Now().Add(8 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if err := encoder.Encode(event); err != nil || controller.Flush() != nil {
			cancel()
		}
	}
	reader := newMailboxReader(ctx, cfg, nil)
	rotationErr := a.trackMailboxRefresh(reader, cfg.tokenDoc)
	reader.proxies = a.proxyStore
	defer reader.Close()
	stage, folder := "", ""
	messages := map[string]string{
		"tcp": "正在连接 IMAP 服务器", "tls": "TCP 已连通，正在检查 TLS 证书",
		"greeting": "TLS 已通过，正在读取 IMAP 问候", "oauth": "IMAP 已响应，正在刷新 Microsoft OAuth2 授权",
		"auth": "正在验证 IMAP 收信凭据", "folder": "认证已通过，正在只读打开文件夹",
	}
	reader.onStep = func(step, name string) {
		stage, folder = step, name
		if message, ok := messages[step]; ok {
			send(mailboxTestEvent{Type: "stage", Stage: step, Folder: name, Message: message})
		}
	}
	fail := func(err error) {
		message := err.Error()
		if ctx.Err() == context.DeadlineExceeded || errors.Is(err, errMailboxWaitTimeout) {
			message = "测试等待超时，请查看上方阶段和邮件统计"
		}
		send(mailboxTestEvent{Type: "error", Stage: stage, Folder: folder, Message: message})
	}
	err = reader.Connect()
	if *rotationErr != nil {
		fail(errors.New("无法保存更新后的 Refresh Token，请检查数据库并重新导入邮箱"))
		return nil
	}
	if err != nil {
		fail(err)
		return nil
	}
	if input.Mode == "message" {
		detail, err := reader.message(input.Ref)
		if err != nil {
			fail(err)
			return nil
		}
		send(mailboxTestEvent{Type: "complete", Detail: detail, Message: "邮件已加载。"})
		return nil
	}
	if input.Mode == "index" {
		index, err := reader.index()
		if err != nil {
			fail(err)
			return nil
		}
		send(mailboxTestEvent{Type: "complete", Message: "邮件列表已更新。", Index: index})
		return nil
	}
	if err := reader.Prime(); err != nil {
		fail(err)
		return nil
	}
	if input.Mode == "connect" {
		send(mailboxTestEvent{Type: "complete", Message: "IMAP 连接、认证和所选文件夹均通过；此模式没有读取邮件。"})
		return nil
	}
	stage, folder = "wait", ""
	send(mailboxTestEvent{Type: "ready", Stage: stage, Message: "已开始等待新邮件。现在可以从另一个邮箱发送测试邮件。"})
	var last mailboxScan
	lastScan := time.Now()
	reader.onScan = func(scan mailboxScan) {
		// Keep the response alive through reverse proxies even if no mail arrives.
		if scan != last || time.Since(lastScan) >= 12*time.Second {
			last, lastScan = scan, time.Now()
			send(mailboxTestEvent{Type: "scan", Scan: &scan})
		}
	}
	result, err := reader.WaitVerification(email)
	if err != nil {
		fail(err)
		return nil
	}
	send(mailboxTestEvent{Type: "complete", Folder: folder, Message: "成功识别测试邮件，未向 Capy 提交验证码。", Code: result.Code, QR: result.QR, QRType: mailQRType(result.QR)})
	return nil
}
