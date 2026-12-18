package pool

import (
	"context"
	"errors"
	"sync"
	"time"
)

const loginTTL = 10 * time.Minute
const loginParallelism = 5
const loginCapacity = 100

const (
	accountLoginLogging   = "logging"
	accountLoginFailed    = "failed"
	accountLoginCancelled = "cancelled"
)

type loginQueue struct {
	ctx     context.Context
	runtime *runtime
	mu      sync.Mutex
	wg      sync.WaitGroup
	closed  bool
	jobs    []*loginJob
	byID    map[string]*loginJob
	active  int
}

func newLoginQueue(ctx context.Context, r *runtime) *loginQueue {
	return &loginQueue{ctx: ctx, runtime: r, byID: map[string]*loginJob{}}
}

func finished(j *loginJob) bool { return !j.expires.IsZero() }

// q.mu serializes job state, cancellation and final credential commits.
func (q *loginQueue) pump() {
	if q.closed || q.ctx.Err() != nil {
		return
	}
	for _, j := range q.jobs {
		if q.active >= loginParallelism {
			return
		}
		if j.view.State != "queued" {
			continue
		}
		var ctx context.Context
		var cancel context.CancelFunc
		if j.view.Method == browserTestMethod {
			ctx, cancel = context.WithCancel(q.ctx)
		} else {
			ctx, cancel = context.WithTimeout(q.ctx, loginTTL)
		}
		j.cancel = cancel
		j.view.State, j.view.Message = "working", "正在准备任务"
		if j.view.Method == browserTestMethod {
			j.recordStep("browser_worker", "启动浏览器测试", "running", "")
		} else if j.view.Existing {
			j.recordProgress("pause", "running", "等待原连接退出后再使用新凭据")
		} else {
			j.recordProgress("worker", "running", "准备隔离的账号任务")
		}
		q.active++
		q.wg.Add(1)
		go q.run(ctx, j)
	}
}

func (q *loginQueue) finish(j *loginJob, state, message string) {
	if j.cancel != nil {
		j.cancel()
		q.active--
	}
	j.view.State, j.view.Message, j.view.Prompt = state, message, nil
	if j.view.Method == browserTestMethod {
		j.stopBrowserMailbox()
		j.browserMailbox = nil
		j.browserSignup, j.browserReply = nil, nil
		j.finishBrowserTest(state, message)
	} else if state == "complete" {
		j.recordProgress("complete", "done", message)
	} else {
		j.recordProgress(j.view.Progress.Stage, state, message)
	}
	j.expires = time.Now().Add(loginTTL)
	j.input, j.cookie, j.mailbox, j.signupPassword, j.password, j.qr = nil, nil, nil, nil, nil, nil
	j.accountPassword = ""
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
	credentials, err := q.authenticate(ctx, j)
	q.mu.Lock()
	defer q.mu.Unlock()
	state, message := "complete", "账号已加入号池，可以生成密钥"
	if j.view.Signup {
		message = "注册成功，账号已加入号池，可以生成密钥"
	}
	switch {
	case j.cancelled || q.ctx.Err() != nil:
		state, message = "cancelled", "登录已取消"
	case ctx.Err() == context.DeadlineExceeded:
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
