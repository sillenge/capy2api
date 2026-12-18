package pool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	goruntime "runtime"
	"syscall"
)

type loginEvent struct {
	Type        string                     `json:"type"`
	Message     string                     `json:"message,omitempty"`
	Stage       string                     `json:"stage,omitempty"`
	Status      string                     `json:"status,omitempty"`
	Scan        *mailboxScan               `json:"scan,omitempty"`
	Prompt      *loginPrompt               `json:"prompt,omitempty"`
	Mailbox     map[string]json.RawMessage `json:"mailbox,omitempty"`
	QR          []byte                     `json:"qr,omitempty"`
	Credentials *loginCredentials          `json:"credentials,omitempty"`
}

// Only sent over the private worker pipe, never included in an admin job view.
type loginCredentials struct {
	Auth   json.RawMessage `json:"auth"`
	Device json.RawMessage `json:"device"`
}

func (q *loginQueue) authenticate(ctx context.Context, j *loginJob) (*loginCredentials, error) {
	if j.view.Existing {
		if err := q.pauseAccount(ctx, j.account.ID); err != nil {
			return nil, err
		}
		q.mu.Lock()
		j.recordProgress("worker", "running", "准备隔离的账号任务")
		q.mu.Unlock()
	}
	// Pdeathsig follows the spawning Linux thread, so keep this thread alive
	// until the worker exits, including on cancellation and service shutdown.
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()
	options := q.runtime.options
	executable, err := os.Executable()
	if err != nil {
		return nil, errors.New("无法定位登录进程")
	}
	cmd := exec.CommandContext(ctx, executable, "--role=login")
	cmd.Dir = options.Root
	cmd.Env = overrides(os.Environ(), map[string]string{"CAPY_LOGIN_FD": "3", stateDBEnv: q.runtime.engine.Store.db.path})
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	defer writer.Close()
	cmd.ExtraFiles = []*os.File{writer}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("无法启动登录进程，请重试")
	}
	_ = writer.Close()
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	input := json.NewEncoder(stdin)
	if err := input.Encode(map[string]any{"type": "start", "email": j.view.Email, "cookie": j.cookie, "mailbox": j.mailbox, "signupPassword": j.signupPassword, "password": j.password}); err != nil {
		return nil, errors.New("无法向登录进程发送请求")
	}
	q.mu.Lock()
	j.input, j.cookie, j.signupPassword, j.password = input, nil, nil, nil
	q.mu.Unlock()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var credentials *loginCredentials
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ev loginEvent
		if json.Unmarshal(scanner.Bytes(), &ev) != nil {
			return nil, errors.New("登录进程返回了无效的消息")
		}
		if ev.Type == "complete" {
			credentials = ev.Credentials
			break
		}
		if ev.Type == "failure" {
			return nil, errors.New(boundedMessage(ev.Message, "登录失败，请重试"))
		}
		q.mu.Lock()
		err := q.applyLoginEvent(j, ev)
		q.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if credentials == nil || scanner.Err() != nil {
		return nil, errors.New("登录进程已退出，请重试")
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		return nil, errors.New("登录进程异常退出，请重试")
	}
	return credentials, ctx.Err()
}
func boundedMessage(s, fallback string) string {
	if s == "" {
		return fallback
	}
	r := []rune(s)
	return string(r[:min(len(r), 1000)])
}
func (q *loginQueue) applyLoginEvent(j *loginJob, ev loginEvent) error {
	switch ev.Type {
	case "prompt":
		if ev.Prompt == nil {
			return errors.New("登录进程没有返回验证码提示")
		}
		j.qr = nil
		if ev.Prompt.Strategy == "email_code" && mailQRType(ev.QR) != "" {
			j.qr, ev.Prompt.HasQR = ev.QR, true
		}
		message := "请输入收到的验证码"
		if ev.Prompt.Error != nil {
			message = valueOr(*ev.Prompt.Error, message)
		}
		j.view.State, j.view.Prompt, j.view.Message = "code", ev.Prompt, message
		j.recordProgress("code_wait", "waiting", verificationLabel(*ev.Prompt)+"："+message)
	case "profile":
		if !j.view.Signup || ev.Prompt == nil || len(ev.Prompt.Fields) == 0 {
			return errors.New("注册进程没有返回有效的资料提示")
		}
		j.view.State, j.view.Prompt, j.view.Message = "profile", ev.Prompt, "请补填注册资料"
		j.recordProgress("profile_wait", "waiting", profileFieldNames(ev.Prompt.Fields))
	case "progress":
		if loginStageLabels[ev.Stage] == "" || (ev.Status != "running" && ev.Status != "done" && ev.Status != "warning") {
			return errors.New("登录进程返回了无效的进度")
		}
		j.qr = nil
		j.view.State, j.view.Prompt, j.view.Message = "working", nil, valueOr(ev.Message, loginStageLabels[ev.Stage])
		if ev.Stage == "mail_wait" && ev.Status == "running" {
			j.view.MailScan = &mailboxScan{}
		}
		j.recordProgress(ev.Stage, ev.Status, ev.Message)
	case "scan":
		j.view.MailScan = ev.Scan
	case "mailbox":
		mail, err := normalizeMailbox(ev.Mailbox, j.view.Email)
		if err != nil {
			return errors.New("邮箱凭据刷新结果无效")
		}
		// Persist rotation immediately only when the job used the saved grant:
		// the old refresh token may already be revoked by the mail provider.
		if j.usesSavedMailbox {
			db := q.runtime.engine.Store.db
			if err = db.writeAccountMailbox(db, j.account.ID, mail, nil); err != nil {
				return errors.New("保存邮箱凭据失败，请检查状态数据库")
			}
		}
		j.mailbox = mail
	default:
		return errors.New("登录进程返回了未知消息")
	}
	return nil
}
