package pool

import (
	"context"
	"testing"
	"time"

	"capy-proxy/internal/register"
)

func TestQueuedBrowserTestIsolation(t *testing.T) {
	// No store or account lock: a queued test must be cancellable without either.
	q := newLoginQueue(context.Background(), &runtime{browser: &register.Config{}})
	q.registrationActive, q.loginActive = maxPoolConcurrency, maxPoolConcurrency
	defer q.close()
	job, err := q.enqueueBrowserTest(browserTestInput{Target: "preview"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "queued" || job.Mode != register.ModeCLI {
		t.Fatal(job.State)
	}
	if _, err = q.enqueueBrowserTest(browserTestInput{Target: "preview", Mode: "cli"}, nil); err == nil {
		t.Fatal("duplicate accepted")
	}
	done, err := q.cancelJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("cancel did not finish queued job")
	}
	d, err := q.detail(job.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != "cancelled" || d.SimulationStatus != "cancelled" || d.CleanupStatus != "not_created" ||
		q.registrationActive != maxPoolConcurrency || q.loginActive != maxPoolConcurrency {
		t.Fatalf("unexpected result: %+v", d)
	}
	q.sweep(time.Now().Add(2 * loginTTL))
	if len(q.views()) != 0 {
		t.Fatal("expired job retained")
	}
}

func TestBrowserResultSurvivesCleanupFailure(t *testing.T) {
	j := loginJob{view: jobView{SimulationStatus: "code_filled", CleanupStatus: "failed"}}
	j.finishBrowserTest("failed", "未确认资源回收")
	if j.view.SimulationStatus != "code_filled" || j.view.CleanupStatus != "failed" || j.view.Progress.Status != "failed" {
		t.Fatal(j.view)
	}
}

func TestBrowserModeValidation(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	q := newLoginQueue(context.Background(), &runtime{browser: &register.Config{}})
	q.registrationActive, q.loginActive = maxPoolConcurrency, maxPoolConcurrency
	defer q.close()
	for _, mode := range []string{"window", "unsupported"} {
		if _, err := q.enqueueBrowserTest(browserTestInput{Target: "preview", Mode: mode}, nil); err == nil {
			t.Fatalf("unexpectedly allowed mode %s", mode)
		}
	}
	t.Setenv("DISPLAY", ":1")
	job, err := q.enqueueBrowserTest(browserTestInput{Target: "preview", Mode: "window"}, nil)
	if err != nil || job.Mode != "window" || q.runtime.browser.Mode != "" {
		t.Fatalf("window must apply to one job only: %+v, %v", job, err)
	}
}

func TestRemovedBrowserTargetRejected(t *testing.T) {
	q := newLoginQueue(context.Background(), &runtime{browser: &register.Config{}})
	q.registrationActive, q.loginActive = maxPoolConcurrency, maxPoolConcurrency
	defer q.close()
	for _, input := range []browserTestInput{
		{}, {Target: "capy"}, {Email: "demo@example.test"}, {Email: "demo@example.test", Target: "preview"},
	} {
		if _, err := q.enqueueBrowserTest(input, nil); err == nil || len(q.views()) != 0 {
			t.Fatalf("unexpected browser task for %+v", input)
		}
	}
}

func TestBrowserMailboxCodeAutoFillsWithoutManualReply(t *testing.T) {
	q := newLoginQueue(context.Background(), &runtime{browser: &register.Config{}})
	q.registrationActive, q.loginActive = maxPoolConcurrency, maxPoolConcurrency
	defer q.close()
	mailCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j := &loginJob{
		view:           jobView{State: "code", Prompt: &loginPrompt{Strategy: "email_code"}},
		browserMailbox: &browserTestMailbox{ctx: mailCtx, cancel: cancel},
	}
	var sent string
	j.browserReply = func(code string) error { sent = code; return nil }
	q.mu.Lock()
	outcome := q.autoFillBrowserCode(j, j.browserMailbox, "012345")
	q.mu.Unlock()
	if sent != "012345" || outcome != "已识别最新六位验证码：012345，已自动填入" {
		t.Fatalf("code was not auto-filled: sent %q, outcome %q", sent, outcome)
	}
	if j.view.State != "working" || j.view.Prompt != nil || j.browserReply != nil {
		t.Fatalf("job did not leave manual wait state: %+v", j.view)
	}
	if mailCtx.Err() == nil {
		t.Fatal("mailbox lookup was not stopped after filling")
	}
}
