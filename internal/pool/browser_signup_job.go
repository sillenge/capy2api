package pool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"capy-proxy/internal/register"
)

// runBrowserSignup reuses the registration-test browser process to create the
// real account. The returned credentials are then obtained by the existing
// password login worker and committed through the normal account path.
func (q *loginQueue) runBrowserSignup(ctx context.Context, j *loginJob) error {
	cfg := *q.runtime.browser
	if err := os.MkdirAll(cfg.Root, 0700); err != nil {
		return errors.New("无法准备浏览器注册临时目录")
	}
	root := filepath.Join(cfg.Root, "signup-"+j.view.ID)
	if err := os.MkdirAll(root, 0700); err != nil {
		return errors.New("无法准备浏览器注册临时目录")
	}
	j.browserRoot = root
	defer os.RemoveAll(root)
	cfg.Root = root
	cfg.Signup = j.browserSignup
	cfg.Mode = j.view.Mode
	cfg.Preview = false
	cfg.WindowSlot, cfg.WindowTotal = j.slot, j.windowTotal
	var mailDone <-chan struct{}
	err := register.Run(ctx, cfg, j.view.ID, func(p register.Progress) {
		if p.Access != "" {
			q.logBrowser(j, p.Access)
			return
		}
		q.mu.Lock()
		if !p.Done {
			if p.Name == "next" && j.browserMailbox != nil {
				j.browserMailbox.since = time.Now().Truncate(time.Second)
			}
			j.recordStep("browser_"+p.Name, p.Label, "running", "")
			if j.view.State != "code" {
				j.view.State, j.view.Prompt = "working", nil
			}
			j.view.Message = p.Label
			line := j.appendBrowserLog(p.Label)
			if p.Name == "code_received" && j.view.State == "code" && !j.cancelled && ctx.Err() == nil {
				mailDone = q.startBrowserMailbox(ctx, j)
			}
			q.mu.Unlock()
			j.printBrowserLog(line)
			return
		}
		switch p.Name {
		case "code_request":
			if !j.cancelled && ctx.Err() == nil {
				j.browserReply = p.ReplyCode
				j.view.State, j.view.Prompt = "code", &loginPrompt{Strategy: "email_code", Destination: j.view.Email}
				j.view.Message = "请输入 Capy 发送到邮箱的六位验证码"
			}
		case "ant":
			j.view.CleanupStatus = "pending"
		case "cleanup":
			j.view.CleanupStatus = "succeeded"
		}
		j.closeBrowserStep("done", "")
		q.mu.Unlock()
	})
	registered := errors.Is(err, register.ErrSignupRegistered)
	completed := errors.Is(err, register.ErrSignupCompleted)
	if registered {
		q.logBrowser(j, "邮箱已被注册 · 该邮箱已完成注册，未重复创建")
	}
	if mailDone != nil {
		q.mu.Lock()
		j.stopBrowserMailbox()
		q.mu.Unlock()
		<-mailDone
	}
	q.mu.Lock()
	j.browserReply = nil
	j.stopBrowserMailbox()
	cancelled := j.cancelled
	abortErr := j.browserAbort
	if err != nil {
		j.view.State, j.view.Prompt = "working", nil
	}
	q.mu.Unlock()
	if abortErr != nil {
		err = abortErr
	}
	if err != nil && !completed {
		if registered {
			err = errors.New("此邮箱可能已经注册，请选择登录已有账号或导入有效会话 cookie")
		}
		q.logBrowser(j, "中断 · "+err.Error())
		q.recoverBrowserTest(j)
		return err
	}
	if !cancelled && q.ctx.Err() == nil {
		if completed {
			q.logBrowser(j, "邮箱注册完成 · 已出现工作区引导页面，浏览器退出后由登录补全初始设置")
		} else {
			q.logBrowser(j, "邮箱注册完成 · 已填入验证码并完成工作区引导")
		}
	}
	return nil
}
