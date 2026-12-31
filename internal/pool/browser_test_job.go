package pool

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"capy-proxy/internal/register"
	"capy-proxy/internal/server"
)

const browserTestMethod = "browser-test"

func mayBePlaceholder(account Account) bool {
	return !account.Enabled && (account.LoginStatus == accountLoginFailed || account.LoginStatus == accountLoginCancelled)
}

// A failed first login leaves a placeholder. A failed re-login, however,
// does not erase the account's previously committed authorization.
func signupPlaceholder(db *stateDB, account Account) (bool, error) {
	if !mayBePlaceholder(account) {
		return false, nil
	}
	exists, err := stateExists(db, account.ID, authDoc)
	return !exists && err == nil, err
}

func resolvePluginPath(root, path string) string {
	path = strings.TrimSpace(path)
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

type browserTestInput struct {
	Email, Mode, Target string
	SignupPassword      *string `json:"signupPassword"`
}

func (a *admin) browserTest(w http.ResponseWriter, r *http.Request) error {
	var in browserTestInput
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if err := a.requireDeveloperMode(); err != nil {
		return err
	}
	var mail *browserTestMailbox
	if in.Target == "signup" && in.SignupPassword != nil {
		email := strings.TrimSpace(in.Email)
		if emailAddress.MatchString(email) {
			mail = &browserTestMailbox{admin: a, email: email}
		}
	}
	view, err := a.jobs.enqueueBrowserTest(in, mail)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, view)
	return nil
}

// Use the existing queue for history, cancellation and shutdown, but never
// stage an account, acquire its lock or enter the credential commit path.
func (q *loginQueue) enqueueBrowserTest(in browserTestInput, mail *browserTestMailbox) (jobView, error) {
	mode, target := in.Mode, in.Target
	var signup *register.Signup
	switch {
	case target == "signup" && in.SignupPassword != nil:
		signup = &register.Signup{Email: strings.TrimSpace(in.Email), Password: *in.SignupPassword}
		if !emailAddress.MatchString(signup.Email) || !signup.Valid() {
			return jobView{}, reject(400, "请提供一个有效的测试邮箱和独立注册密码")
		}
	case in.SignupPassword != nil:
		return jobView{}, reject(400, "仅官网注册测试接收注册密码")
	case in.Email != "" || target != "preview":
		return jobView{}, reject(400, "浏览器测试类型或账号参数无效")
	}
	if mode == "" {
		mode = register.ModeCLI
	}
	if mode != register.ModeCLI && mode != register.ModeWindow {
		return jobView{}, reject(400, "请选择命令行或窗口模式")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.ctx.Err() != nil {
		return jobView{}, reject(503, "服务正在停止")
	}
	if q.runtime.browser == nil {
		return jobView{}, reject(409, "未启用 Ant Browser 测试")
	}
	if mode == register.ModeWindow && !register.HasDisplay() {
		return jobView{}, reject(409, "服务未连接图形桌面，请使用命令行模式，或从桌面终端启动服务")
	}
	if signup != nil {
		if q.directEmails()[normalizedEmail(signup.Email)] {
			return jobView{}, reject(409, "邮箱已在直连池中，请换一个新地址")
		}
		store := q.runtime.engine.Store
		pool, err := store.Load()
		if err != nil {
			return jobView{}, err
		}
		for _, account := range pool.Accounts {
			if storedAccountEmail(store.db, account) == normalizedEmail(signup.Email) {
				placeholder, err := signupPlaceholder(store.db, account)
				if err != nil {
					return jobView{}, err
				}
				if !placeholder {
					return jobView{}, reject(409, "邮箱已在号池中，请换一个新地址")
				}
			}
		}
	}
	pending := 0
	for _, j := range q.jobs {
		if finished(j) {
			continue
		}
		pending++
		if signup != nil && strings.EqualFold(j.view.Email, signup.Email) {
			return jobView{}, reject(409, "此邮箱已有任务")
		}
		if j.view.Method == browserTestMethod {
			return jobView{}, reject(409, "已有浏览器测试正在执行")
		}
	}
	if pending >= loginCapacity {
		return jobView{}, reject(429, "任务队列已满")
	}
	j := &loginJob{browserSignup: signup, browserMailbox: mail, done: make(chan struct{}), view: jobView{
		ID: "test-" + randomHex(12), Method: browserTestMethod, Mode: mode,
		BrowserSignup: signup != nil, Preview: target == "preview",
		State: "queued", Message: "正在排队", CleanupStatus: "not_created",
	}}
	if signup != nil {
		j.view.Name = "官网注册测试"
		j.recordProgress("queued", "running", "官网注册仅点击一次 Continue，不验证、不入池")
	} else {
		j.view.SimulationStatus = "pending"
		j.view.Name = "本地分步演示"
		j.recordProgress("queued", "running", "仅模拟到验证码填入，不连接官网或邮箱")
	}
	q.jobs = append(q.jobs, j)
	q.byID[j.view.ID] = j
	q.pump()
	return j.view, nil
}

func (q *loginQueue) runBrowserTest(ctx context.Context, j *loginJob) {
	cfg := *q.runtime.browser
	cfg.Signup = j.browserSignup
	cfg.Mode, cfg.Preview = j.view.Mode, j.view.Preview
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
				j.view.State, j.view.Prompt = "code", &loginPrompt{Strategy: "email_code"}
			}
		case "ant":
			j.view.CleanupStatus = "pending"
		case "filled":
			j.view.SimulationStatus = "code_filled"
		case "cleanup":
			j.view.CleanupStatus = "succeeded"
		}
		j.closeBrowserStep("done", "")
		q.mu.Unlock()
	})
	registered := errors.Is(err, register.ErrSignupRegistered)
	completed := errors.Is(err, register.ErrSignupCompleted)
	if registered {
		q.logBrowser(j, "邮箱已被注册 · 该邮箱已注册，官网提示邮箱地址已被占用，停止注册测试")
	} else if completed {
		q.logBrowser(j, "邮箱注册完成 · 已出现工作区引导页面，浏览器退出后由账号登录补全初始设置")
	} else if cfg.Signup != nil && err == nil && !j.cancelled && q.ctx.Err() == nil {
		q.logBrowser(j, "邮箱注册完成 · 已填入验证码并完成工作区引导")
	}
	if mailDone != nil {
		q.mu.Lock()
		j.stopBrowserMailbox()
		q.mu.Unlock()
		<-mailDone
	}
	q.mu.Lock()
	abortErr := j.browserAbort
	q.mu.Unlock()
	if err != nil && !registered && !completed {
		q.mu.Lock()
		j.browserReply = nil
		j.stopBrowserMailbox()
		j.view.State, j.view.Prompt = "working", nil
		status, reason := "failed", err.Error()
		if abortErr != nil {
			status, reason = "failed", abortErr.Error()
		} else if ctx.Err() != nil {
			status, reason = "cancelled", "任务已取消"
		}
		j.closeBrowserStep(status, reason)
		q.mu.Unlock()
		q.logBrowser(j, "中断 · "+reason)
		q.recoverBrowserTest(j)
	}
	q.mu.Lock()
	state, detail := "complete", "模拟验证码已填入，未点击第二次 Continue，未创建账号"
	if cfg.Signup != nil {
		detail = "已填入验证码并完成工作区引导，未导入账号"
		if registered {
			detail = "该邮箱已完成注册，未重复创建账号"
		} else if completed {
			detail = "邮箱注册完成，浏览器退出后由账号登录补全初始设置"
		}
	}
	switch {
	case abortErr != nil:
		state, detail = "failed", abortErr.Error()
	case j.cancelled || q.ctx.Err() != nil:
		state, detail = "cancelled", "浏览器测试已取消"
	case err != nil && !registered && !completed:
		state, detail = "failed", err.Error()
	}
	if completed && j.view.Progress.Status == "running" {
		j.closeBrowserStep("done", "邮箱注册完成")
	}
	if j.view.CleanupStatus == "failed" {
		detail += "；未确认资源回收"
	}
	q.finish(j, state, detail)
	line := j.appendBrowserLog(j.view.Progress.Label + " · " + detail)
	q.pump()
	q.mu.Unlock()
	j.printBrowserLog(line)
}

// The protocol bounds both access frames and stage count. Keep this log in
// the job detail only; never block the shared queue on terminal output.
func (j *loginJob) appendBrowserLog(text string) string {
	line := dateStamp() + "  " + text
	j.browserLog = append(j.browserLog, line)
	return line
}

func (j *loginJob) printBrowserLog(line string) {
	if j.view.Mode == register.ModeCLI {
		fmt.Fprintln(os.Stderr, "[ant-browser]", j.view.ID, line)
	}
}

func (q *loginQueue) logBrowser(j *loginJob, text string) {
	q.mu.Lock()
	line := j.appendBrowserLog(text)
	q.mu.Unlock()
	j.printBrowserLog(line)
}

// Keep one row per plugin step. The parent records a pending step before
// reading its acknowledgement so an interrupted pipe leaves a visible location.
func (j *loginJob) closeBrowserStep(status, detail string) {
	step := j.view.Progress
	if step.Status != "running" || len(j.history) == 0 {
		return
	}
	step.Status = status
	step.Detail = boundedMessage(detail, "")
	step.At = dateStamp()
	j.view.Progress = step
	j.history[len(j.history)-1] = step
}

// Recovery outlives the cancelled task. Never hold the shared queue lock while waiting for Ant.
func (q *loginQueue) recoverBrowserTest(j *loginJob) {
	q.mu.Lock()
	if j.view.CleanupStatus != "pending" {
		q.mu.Unlock()
		return
	}
	j.recordStep("browser_reap", "回收临时实例", "running", "")
	q.mu.Unlock()
	q.logBrowser(j, "回收临时实例")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := *q.runtime.browser
	if j.browserRoot != "" {
		cfg.Root = j.browserRoot
	}
	err := cfg.Recover(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	if err != nil {
		j.view.CleanupStatus = "failed"
		j.recordStep("browser_reap", "回收临时实例", "warning", "未确认清理，下次启动时重试")
		return
	}
	j.view.CleanupStatus = "succeeded"
	j.recordStep("browser_reap", "回收临时实例", "done", "已确认无残留任务")
}

func (j *loginJob) finishBrowserTest(state, message string) {
	if state == "complete" {
		label := "本地演示结束"
		if j.view.BrowserSignup {
			label = "官网注册测试结束"
		}
		j.recordStep("browser_complete", label, "done", message)
		return
	}
	if j.view.SimulationStatus == "pending" {
		j.view.SimulationStatus = state
	}
	j.recordStep("browser_end", "浏览器测试结束", state, message)
}
