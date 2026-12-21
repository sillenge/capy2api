package register

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sync"
	"time"
)

var sixDigitCode = regexp.MustCompile(`^[0-9]{6}$`)

// Worker processes exactly one job. EOF on the private input pipe means the
// supervisor exited, even while Chrome is still starting.
func Worker(parent context.Context, in io.Reader, out io.Writer) error {
	input := bufio.NewScanner(in)
	start, err := readFrame(input)
	if err != nil || start.Type != "start" || start.Seq != 0 || start.Config == nil || !start.Config.Valid() || !start.Config.validInput() {
		return errors.New("无效的浏览器测试任务")
	}
	cfg := start.Config
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	reply := make(chan message, 1)
	go func() {
		defer cancel()
		m, err := readFrame(input)
		if err != nil {
			return
		}
		reply <- m
		input.Scan() // no other commands allowed; EOF cancels an unfinished job
	}()
	enc := json.NewEncoder(out)
	// HTTP responses can arrive before Ant acknowledges browser readiness.
	// Serialize frames, with access records independent of the step sequence.
	var mu sync.Mutex
	accessSeq := 0
	onAccess := func(a access) {
		mu.Lock()
		defer mu.Unlock()
		if accessSeq >= accessLimit {
			return
		}
		accessSeq++
		m := frame(start.Task, accessSeq, "access")
		m.Access = &a
		if enc.Encode(m) != nil {
			cancel()
		}
	}
	plan := cfg.steps()
	seq := 0
	emit := func(name string) error {
		if seq >= len(plan) || plan[seq].name != name {
			return errors.New("浏览器阶段异常")
		}
		seq++
		mu.Lock()
		defer mu.Unlock()
		return enc.Encode(frame(start.Task, seq, name))
	}
	if err = emit("accepted"); err != nil {
		return err
	}
	page, err := newFixture(ctx, *cfg, onAccess)
	if err != nil {
		return err
	}
	defer page.close()
	if err = emit("ant"); err != nil {
		return err
	}
	cmd, err := antCommand(ctx, *cfg)
	if err != nil {
		return err
	}
	var portFile string
	if cfg.Signup != nil {
		f, err := os.CreateTemp("", "capy-ant-port-*")
		if err != nil {
			return err
		}
		portFile = f.Name()
		f.Close()
		defer os.Remove(portFile)
		cmd.Env = append(cmd.Env, signupPortFile+"="+portFile)
	}
	ant, err := launch(cmd)
	if err != nil {
		return err
	}
	defer ant.finish()
	if _, err = fmt.Fprintln(ant.stdin, page.url); err != nil {
		return err
	}
	for _, name := range []string{"created", "ready"} {
		if !ant.lines.Scan() || ant.lines.Text() != name {
			return errors.New("浏览器实例未就绪")
		}
		if err = emit(name); err != nil {
			return err
		}
	}
	stopped := make(chan struct{})
	var cleaned bool
	go func() {
		defer close(stopped)
		clean := ant.lines.Scan() && ant.lines.Text() == "cleaned"
		cleaned = clean && !ant.lines.Scan() && ant.lines.Err() == nil
	}()
	// Join the stdout reader before finish calls Wait, even on a failed page event.
	var browser signupBrowser
	defer func() {
		cancel()
		<-stopped
		if browser.conn != nil {
			browser.conn.Close()
		}
	}()
	if cfg.Signup != nil {
		port, readErr := os.ReadFile(portFile)
		if readErr != nil {
			return readErr
		}
		browser.conn, err = signupTab(ctx, string(port), page.url)
		if err != nil {
			return err
		}
		browser.conn.SetReadLimit(1 << 20)
		interrupt := context.AfterFunc(ctx, func() { browser.conn.Close() })
		defer interrupt()
		sendRegistered := func() error {
			mu.Lock()
			defer mu.Unlock()
			if err := enc.Encode(frame(start.Task, seq+1, "registered")); err != nil {
				return errors.New("无法通知主进程邮箱已完成注册")
			}
			seq = len(plan) - 1
			return nil
		}
		notifyCompleted := func() error {
			mu.Lock()
			defer mu.Unlock()
			if err := enc.Encode(frame(start.Task, seq+1, "signup_complete")); err != nil {
				return errors.New("无法通知主进程邮箱注册完成")
			}
			return nil
		}
		registered := false
		if err := browser.runSignupPage(ctx, page.url, cfg.Signup, stopped, emit, notifyCompleted); err != nil {
			if errors.Is(err, ErrSignupRegistered) {
				if err := sendRegistered(); err != nil {
					return err
				}
				registered = true
			} else {
				if errors.Is(err, errSignupLoad) {
					mu.Lock()
					_ = enc.Encode(frame(start.Task, seq+1, "load_error"))
					mu.Unlock()
				}
				return err
			}
		}
		if !registered {
			code, err := waitReply(ctx, stopped, reply, start.Task, seq, "code_reply")
			if err != nil {
				return err
			}
			if err := emit("code_received"); err != nil {
				return err
			}
			if err := browser.fillCode(code); err != nil {
				return err
			}
			if err := emit("code_filled"); err != nil {
				return err
			}
			if err := browser.runOnboarding(ctx, page.url, cfg.Signup, stopped, emit, notifyCompleted); err != nil {
				if errors.Is(err, ErrSignupRegistered) {
					if err := sendRegistered(); err != nil {
						return err
					}
					registered = true
				} else {
					return err
				}
			}
			if !registered {
				interrupt()
				if cfg.Mode == ModeWindow {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-stopped:
						return errors.New("浏览器提前退出")
					case <-time.After(45 * time.Second):
					}
					if err := emit("review"); err != nil {
						return err
					}
				}
			}
		}
	} else {
		err = runPage(ctx, start, page, plan, seq, reply, stopped, emit)
	}
	if err != nil {
		return err
	}
	_ = ant.stdin.Close()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-stopped:
		if !cleaned || ant.finish() != nil {
			return errors.New("未确认临时目录清理完成")
		}
	}
	return emit("cleanup")
}

// The page owns the stages between browser readiness and cleanup. It cannot
// advance to a subsequent step until its current event has been acknowledged.
func runPage(ctx context.Context, start message, page *fixture, plan []step, first int, reply <-chan message, stopped <-chan struct{}, emit func(string) error) error {
	for index := first; index < len(plan)-1; index++ {
		expected := plan[index].name
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stopped:
			return errors.New("浏览器提前退出")
		case ev := <-page.events:
			if ev.Name != expected || ev.Value != "" {
				close(ev.reply)
				<-ev.sent
				return errors.New("本地页面自检失败")
			}
			var response string
			if expected == "challenge" {
				// Only this step requires the parent to reply before the HTTP response.
				if err := emit(expected); err != nil {
					return err
				}
				code, err := waitReply(ctx, stopped, reply, start.Task, index+1, "test_reply")
				if err != nil {
					return err
				}
				response = code
			}
			ev.reply <- response
			<-ev.sent // record this response before moving on or closing the browser
			if expected != "challenge" {
				if err := emit(expected); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func waitReply(ctx context.Context, stopped <-chan struct{}, reply <-chan message, task string, seq int, kind string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-stopped:
		return "", errors.New("浏览器提前退出")
	case m := <-reply:
		if !m.matches(task, seq, kind) || !sixDigitCode.MatchString(m.Reply) {
			return "", errors.New("验证响应不匹配")
		}
		return m.Reply, nil
	}
}
