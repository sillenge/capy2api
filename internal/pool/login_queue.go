package pool

import (
	"context"
	"errors"
	"sync"
	"time"
)

const loginTTL = 10 * time.Minute
const loginParallelism = defaultLoginConcurrency
const loginCapacity = 100

const (
	accountLoginLogging   = "logging"
	accountLoginFailed    = "failed"
	accountLoginCancelled = "cancelled"
)

type loginQueue struct {
	ctx                context.Context
	runtime            *runtime
	admin              *admin
	mu                 sync.Mutex
	wg                 sync.WaitGroup
	closed             bool
	jobs               []*loginJob
	byID               map[string]*loginJob
	loginActive        int
	registrationActive int
	registrationSlots  [maxPoolConcurrency]bool
}

func newLoginQueue(ctx context.Context, r *runtime) *loginQueue {
	return &loginQueue{ctx: ctx, runtime: r, byID: map[string]*loginJob{}}
}

func finished(j *loginJob) bool { return !j.expires.IsZero() }

// q.mu serializes job state, cancellation and final credential commits.
func (q *loginQueue) concurrencyLimits() (login, registration int) {
	login, registration = defaultLoginConcurrency, defaultRegistrationConcurrency
	if q.runtime != nil && q.runtime.engine != nil && q.runtime.engine.Store != nil {
		if p, err := q.runtime.engine.Store.Load(); err == nil {
			if p.LoginConcurrency > 0 {
				login = p.LoginConcurrency
			}
			if p.RegistrationConcurrency > 0 {
				registration = p.RegistrationConcurrency
			}
		}
	}
	return login, registration
}

// reserveRegistrationSlot assigns a desktop region to a concurrent browser
// registration. Slots live for the batch generation and are released when the
// job leaves the registration pool.
func (q *loginQueue) reserveRegistrationSlot(j *loginJob) {
	for i := range q.registrationSlots {
		if q.registrationSlots[i] {
			continue
		}
		q.registrationSlots[i] = true
		j.slot, j.slotHeld = i, true
		return
	}
	j.slot, j.slotHeld = 0, false
}

func (q *loginQueue) releaseRegistrationSlot(j *loginJob) {
	if !j.slotHeld || j.slot < 0 || j.slot >= len(q.registrationSlots) {
		return
	}
	q.registrationSlots[j.slot] = false
	j.slotHeld = false
}

func (q *loginQueue) releasePool(j *loginJob) {
	switch j.pool {
	case "registration":
		if q.registrationActive > 0 {
			q.registrationActive--
		}
		q.releaseRegistrationSlot(j)
	case "login":
		if q.loginActive > 0 {
			q.loginActive--
		}
	}
	j.pool = ""
}

func (q *loginQueue) acquireLoginSlot(ctx context.Context, j *loginJob) error {
	for {
		q.mu.Lock()
		if q.closed || q.ctx.Err() != nil {
			q.mu.Unlock()
			return errors.New("服务正在停止")
		}
		if err := ctx.Err(); err != nil {
			q.mu.Unlock()
			return err
		}
		loginLimit, _ := q.concurrencyLimits()
		if q.loginActive < loginLimit {
			q.loginActive++
			j.pool = "login"
			q.mu.Unlock()
			return nil
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (q *loginQueue) pump() {
	if q.closed || q.ctx.Err() != nil {
		return
	}
	loginLimit, registrationLimit := q.concurrencyLimits()
	for _, j := range q.jobs {
		if j.started || j.view.State != "queued" {
			continue
		}
		pool := "login"
		if j.view.Signup || j.view.Method == browserTestMethod {
			pool = "registration"
		}
		if pool == "registration" {
			if q.registrationActive >= registrationLimit {
				continue
			}
		} else if q.loginActive >= loginLimit {
			continue
		}
		var ctx context.Context
		var cancel context.CancelFunc
		if browserJob(j) {
			ctx, cancel = context.WithCancel(q.ctx)
		} else {
			ctx, cancel = context.WithTimeout(q.ctx, loginTTL)
		}
		j.cancel = cancel
		j.started = true
		j.pool = pool
		j.view.Pool = pool
		if pool == "registration" {
			q.registrationActive++
		} else {
			q.loginActive++
		}
		j.view.State, j.view.Message = "working", "正在准备任务"
		if pool == "registration" {
			q.reserveRegistrationSlot(j)
			j.windowTotal = registrationLimit
			if j.windowTotal <= j.slot {
				j.windowTotal = j.slot + 1
			}
		}
		if j.view.Method == browserTestMethod {
			j.phase = "browser-test"
			j.recordStep("browser_worker", "启动浏览器测试", "running", "")
		} else if browserSignupJob(j) {
			j.phase = "registering"
			j.recordStep("browser_worker", "启动浏览器注册", "running", "")
		} else {
			j.phase = "logging"
			if j.view.Existing {
				j.recordProgress("pause", "running", "等待原连接退出后再使用新凭据")
			} else {
				j.recordProgress("worker", "running", "准备隔离的账号任务")
			}
		}
		q.wg.Add(1)
		go q.run(ctx, j)
	}
}

func (q *loginQueue) finish(j *loginJob, state, message string) {
	if j.cancel != nil {
		j.cancel()
		q.releasePool(j)
	}
	j.view.State, j.view.Message, j.view.Prompt = state, message, nil
	if j.view.Method == browserTestMethod {
		j.stopBrowserMailbox()
		j.browserMailbox = nil
		j.browserSignup, j.browserReply = nil, nil
		j.finishBrowserTest(state, message)
	} else if state == "complete" {
		j.stopBrowserMailbox()
		j.browserMailbox = nil
		j.browserSignup, j.browserReply = nil, nil
		j.recordProgress("complete", "done", message)
	} else if browserSignupJob(j) {
		j.stopBrowserMailbox()
		j.browserMailbox = nil
		j.browserSignup, j.browserReply = nil, nil
		if j.view.Progress.Status == "running" {
			j.closeBrowserStep(state, message)
		} else {
			j.recordStep("browser_end", "注册并登录", state, message)
		}
	} else {
		j.recordProgress(j.view.Progress.Stage, state, message)
	}
	j.expires = time.Now().Add(loginTTL)
	// The batch generation ends when no unfinished job remains: release every
	// concurrency slot (and its desktop region) for the next batch.
	if !q.hasUnfinishedJobsLocked() {
		for i := range q.registrationSlots {
			q.registrationSlots[i] = false
		}
	}
	j.input, j.cookie, j.mailbox, j.signupPassword, j.password, j.qr = nil, nil, nil, nil, nil, nil
	j.accountPassword = ""
	j.browserAbort = nil
	// commit() has already enabled and cleared a successful account. All
	// other terminal states deliberately remain visible on the account row.
	if state != "complete" && j.view.Method != browserTestMethod {
		_ = q.recordLoginFailure(j.account.ID, state, j.view.Progress.Label+"："+message)
	}
	if j.lock != nil {
		j.lock.Close()
	}
	close(j.done)
}

func (q *loginQueue) hasUnfinishedJobsLocked() bool {
	for _, j := range q.jobs {
		if !finished(j) {
			return true
		}
	}
	return false
}

func (q *loginQueue) recordLoginFailure(id, state, message string) error {
	return q.runtime.engine.Store.Edit(func(p *Pool) error {
		account, err := accountRecord(p, id)
		if err != nil {
			return err
		}
		account.Enabled = false
		account.LoginStatus, account.LoginError = accountLoginFailed, boundedMessage(message, "登录失败，请重试")
		if state == "cancelled" {
			account.LoginStatus, account.LoginError = accountLoginCancelled, boundedMessage(message, "登录已取消")
		}
		account.Revision++
		return nil
	})
}

func (q *loginQueue) run(ctx context.Context, j *loginJob) {
	defer q.wg.Done()
	if j.view.Method == browserTestMethod {
		q.runBrowserTest(ctx, j)
		return
	}
	browserSignup := browserSignupJob(j)
	if browserSignup {
		if err := q.runBrowserSignup(ctx, j); err != nil {
			q.mu.Lock()
			state, message := "failed", err.Error()
			if j.cancelled || q.ctx.Err() != nil {
				state, message = "cancelled", "注册已取消"
			}
			q.finish(j, state, message)
			q.pump()
			q.mu.Unlock()
			return
		}
		q.mu.Lock()
		if j.cancelled || q.ctx.Err() != nil {
			q.finish(j, "cancelled", "注册已取消")
			q.pump()
			q.mu.Unlock()
			return
		}
		// Browser registration is complete. Move the account to the login pool
		// for the password login and device-registration phases.
		j.password, j.signupPassword = j.signupPassword, nil
		j.recordStep("signup_done", "官网注册与引导完成", "done", "开始使用独立密码登录并登记设备")
		q.releasePool(j)
		j.phase = "waiting_login"
		j.view.State, j.view.Message, j.view.Pool = "queued", "注册完成，等待登录池空闲", "login"
		j.recordStep("wait_login", "等待登录池空闲", "waiting", "")
		q.mu.Unlock()
		q.pump()
		if err := q.acquireLoginSlot(ctx, j); err != nil {
			q.mu.Lock()
			state, message := "failed", err.Error()
			if j.cancelled || q.ctx.Err() != nil {
				state, message = "cancelled", "注册已取消"
			}
			q.finish(j, state, message)
			q.pump()
			q.mu.Unlock()
			return
		}
		q.mu.Lock()
		if j.cancelled || q.ctx.Err() != nil {
			q.finish(j, "cancelled", "注册已取消")
			q.pump()
			q.mu.Unlock()
			return
		}
		j.phase = "logging"
		j.view.State, j.view.Message, j.view.Pool = "working", "正在登录并登记设备", "login"
		q.mu.Unlock()
	}
	authCtx := ctx
	if browserSignup {
		var cancel context.CancelFunc
		authCtx, cancel = context.WithTimeout(ctx, loginTTL)
		defer cancel()
	}
	credentials, err := q.authenticate(authCtx, j)
	q.mu.Lock()
	defer q.mu.Unlock()
	state, message := "complete", "账号已加入号池，可以生成密钥"
	if j.view.Signup {
		message = "注册成功，账号已加入号池，可以生成密钥"
	}
	switch {
	case j.cancelled || q.ctx.Err() != nil:
		state, message = "cancelled", "登录已取消"
	case authCtx.Err() == context.DeadlineExceeded:
		state, message = "failed", "登录已超时，请重新添加账号"
	default:
		if err == nil {
			j.recordProgress("commit", "running", "保存会话和设备凭据；检查设备是否重复")
			err = q.commit(j, credentials)
		}
		if err != nil {
			state, message = "failed", err.Error()
		}
	}
	q.finish(j, state, message)
	q.pump()
}

func (q *loginQueue) sweep(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.jobs[:0]
	for _, j := range q.jobs {
		if finished(j) && !now.Before(j.expires) {
			delete(q.byID, j.view.ID)
		} else {
			kept = append(kept, j)
		}
	}
	clear(q.jobs[len(kept):])
	q.jobs = kept
}

func (q *loginQueue) views() []jobView {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]jobView, 0, min(len(q.jobs), 100))
	for _, j := range q.jobs[max(0, len(q.jobs)-100):] {
		out = append(out, j.view)
	}
	return out
}

func (q *loginQueue) close() {
	q.mu.Lock()
	q.closed = true
	for _, j := range q.jobs {
		if finished(j) {
			continue
		}
		if j.cancel != nil {
			j.cancelled = true
			j.cancel()
		} else {
			q.finish(j, "cancelled", "服务已停止")
		}
	}
	q.mu.Unlock()
	q.wg.Wait()
}

// A successful re-login replaces the original credentials only after the old
// adapters have exited; a failed attempt leaves the account disabled.
func (q *loginQueue) pauseAccount(ctx context.Context, id string) error {
	if err := q.runtime.engine.Store.Edit(func(p *Pool) error {
		row, err := accountRecord(p, id)
		if err != nil {
			return err
		}
		row.Enabled = false
		return nil
	}); err != nil {
		return errors.New("无法暂停账号，请检查号池配置")
	}
	return q.runtime.waitStopped(ctx, id)
}
