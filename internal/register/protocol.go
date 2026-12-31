// Package register implements single-use browser diagnostics.
// Only an explicitly requested signup receives a one-off registration password.
package register

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"
)

const (
	browserStepTimeout = 300 * time.Second
	previewReviewWait  = 45 * time.Second
	signupReviewWait   = 8 * time.Second
)

type Config struct {
	Signup  *Signup `json:"signup,omitempty"`
	Preview bool    `json:"preview,omitempty"`
	Mode    string  `json:"mode,omitempty"`
	Server  string  `json:"server"`
	Chrome  string  `json:"chrome"`
	Root    string  `json:"root"`
	// WindowSlot/WindowTotal place concurrent window-mode jobs on the desktop.
	WindowSlot  int `json:"windowSlot,omitempty"`
	WindowTotal int `json:"windowTotal,omitempty"`
}

func (cfg Config) validInput() bool {
	if cfg.Signup != nil {
		return !cfg.Preview && cfg.Signup.Valid()
	}
	return cfg.Preview
}

type step struct{ name, label string }

var startupSteps = [...]step{
	{"accepted", "插件接收测试任务"}, {"ant", "准备 Ant Browser 临时进程"},
	{"created", "创建临时实例"}, {"ready", "等待浏览器就绪"},
}

var previewSteps = []step{
	{"home", "打开模拟首页"}, {"signin", "点击 Sign in，进入模拟登录页"},
	{"signup", "点击 Sign up，进入模拟注册页"}, {"email", "填写测试邮箱"},
	{"password", "填写随机测试密码"}, {"next", "点击第一次 Continue，进入验证码页"},
	{"challenge", "请求本地模拟邮件"}, {"inbox", "模拟收件箱收到验证码"},
	{"filled", "填入模拟验证码，不点击第二次 Continue"},
}

func (cfg Config) steps() []step {
	plan := append([]step{}, startupSteps[:]...)
	if cfg.Signup != nil {
		plan = append(plan, signupPageSteps...)
		plan = append(plan, step{"code_received", "获取邮箱验证码"}, step{"code_filled", "填入邮箱验证码"})
		plan = append(plan, onboardingSteps...)
	} else {
		plan = append(plan, previewSteps...)
	}
	if cfg.Mode == ModeWindow {
		wait := previewReviewWait
		if cfg.Signup != nil {
			wait = signupReviewWait
		}
		plan = append(plan, step{"review", fmt.Sprintf("已停在当前页面，可提前关闭，最多保留 %d 秒", int(wait/time.Second))})
	}
	return append(plan, step{"cleanup", "销毁临时实例"})
}

// Progress identifies the next expected confirmation, not an inferred cause of failure.
type Progress struct {
	Name, Label string
	Access      string
	Done        bool
	ReplyCode   func(string) error
}

type message struct {
	Version int     `json:"version"`
	Access  *access `json:"access,omitempty"`
	Task    string  `json:"taskId"`
	Seq     int     `json:"sequence"`
	Type    string  `json:"type"`
	Config  *Config `json:"config,omitempty"`
	Reply   string  `json:"reply,omitempty"`
}

func frame(id string, seq int, kind string) message {
	return message{Version: 1, Task: id, Seq: seq, Type: kind}
}

// Run validates the exact order and ownership of events. Only local labels are
// presented to the administrator, never arbitrary subprocess text.
func Run(ctx context.Context, cfg Config, id string, report func(Progress)) (runErr error) {
	if !cfg.Valid() || !cfg.validInput() || id == "" {
		return errors.New("浏览器测试参数无效")
	}
	exe, err := os.Executable()
	if err != nil {
		return errors.New("无法定位浏览器插件")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	var registrationComplete bool
	// Run after the step-timer defer below, so a timeout or early browser exit
	// after the onboarding page appears still counts as a completed signup.
	defer func() {
		if runErr != nil && registrationComplete && !errors.Is(runErr, ErrSignupRegistered) {
			runErr = ErrSignupCompleted
		}
	}()
	cmd := command(ctx, exe, "--role=register")
	if cfg.Mode == ModeWindow {
		withDisplay(cmd)
	}
	proc, err := launch(cmd)
	if err != nil {
		cancel(nil)
		return errors.New("无法启动浏览器插件")
	}
	defer proc.finish()
	stage := startupSteps[0].label
	timer := time.AfterFunc(browserStepTimeout, func() { cancel(context.DeadlineExceeded) })
	defer func() {
		if !timer.Stop() || errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			runErr = fmt.Errorf("步骤超时（%s）：%w", stage, context.DeadlineExceeded)
		}
		cancel(nil)
	}()
	enc := json.NewEncoder(proc.stdin)
	start := frame(id, 0, "start")
	start.Config = &cfg
	if enc.Encode(start) != nil {
		return errors.New("无法发送浏览器测试任务")
	}
	accessSeq := 0
	plan := cfg.steps()
	for index, want := range plan {
		progress := Progress{Name: want.name, Label: fmt.Sprintf("%d/%d · %s", index+1, len(plan), want.label)}
		stage = progress.Label
		report(progress)
		var m message
		for {
			if !proc.lines.Scan() {
				return fmt.Errorf("未收到步骤确认：%s", progress.Label)
			}
			m, err = decodeFrame(proc.lines.Bytes())
			if err != nil || m.Task != id {
				return errors.New("浏览器插件消息或任务标识错误")
			}
			if cfg.Signup != nil && m.matches(id, index+1, "signup_complete") {
				registrationComplete = true
				continue
			}
			if m.Type != "access" {
				break
			}
			accessSeq++
			if cfg.Signup != nil || m.Seq != accessSeq || accessSeq > accessLimit || m.Access == nil {
				return errors.New("浏览器访问记录序号或内容无效")
			}
			line := m.Access.line(plan)
			if line == "" {
				return errors.New("浏览器访问记录无效")
			}
			report(Progress{Access: line})
		}
		if cfg.Signup != nil && m.matches(id, index+1, "load_error") {
			return fmt.Errorf("%w：%s", errSignupLoad, progress.Label)
		}
		if cfg.Signup != nil && m.matches(id, index+1, "registered") {
			if !timer.Stop() {
				return context.DeadlineExceeded
			}
			timer.Reset(browserStepTimeout)
			report(Progress{Name: "registered", Label: "邮箱已完成注册", Done: true})
			cleanupWant := plan[len(plan)-1]
			cleanup := Progress{Name: cleanupWant.name, Label: fmt.Sprintf("%d/%d · %s", len(plan), len(plan), cleanupWant.label)}
			stage = cleanup.Label
			report(cleanup)
			var cm message
			for {
				if !proc.lines.Scan() {
					return fmt.Errorf("未收到步骤确认：%s", cleanup.Label)
				}
				cm, err = decodeFrame(proc.lines.Bytes())
				if err != nil || cm.Task != id {
					return errors.New("浏览器插件消息或任务标识错误")
				}
				if cm.Type != "access" {
					break
				}
			}
			if !cm.matches(id, len(plan), "cleanup") {
				return errors.New("浏览器插件消息顺序或任务标识错误")
			}
			cleanup.Done = true
			report(cleanup)
			stage = "等待浏览器插件退出"
			if proc.lines.Scan() || proc.lines.Err() != nil || proc.finish() != nil {
				return errors.New("浏览器插件未正常结束")
			}
			return ErrSignupRegistered
		}
		if !m.matches(id, index+1, want.name) {
			return errors.New("浏览器插件消息顺序或任务标识错误")
		}
		// Only an ordered step confirmation earns another full window. If the
		// timer already fired, leave it stopped and report the current step.
		if !timer.Stop() {
			return context.DeadlineExceeded
		}
		timer.Reset(browserStepTimeout)
		if m.Type == "code_request" {
			// Publish the reply handle only after the worker confirmed the OTP page.
			progress.ReplyCode = func(code string) error {
				reply := frame(id, m.Seq, "code_reply")
				reply.Reply = code
				return enc.Encode(reply)
			}
		}
		if m.Type == "challenge" {
			n, err := rand.Int(rand.Reader, big.NewInt(1000000))
			if err != nil {
				return err
			}
			reply := frame(id, m.Seq, "test_reply")
			reply.Reply = fmt.Sprintf("%06d", n)
			if enc.Encode(reply) != nil {
				return errors.New("模拟验证响应发送失败")
			}
		}
		progress.Done = true
		report(progress)
	}
	stage = "等待浏览器插件退出"
	if proc.lines.Scan() || proc.lines.Err() != nil || proc.finish() != nil {
		return errors.New("浏览器插件未正常结束")
	}
	return ctx.Err()
}

func (m message) matches(id string, seq int, kind string) bool {
	return m.Task == id && m.Seq == seq && m.Type == kind
}

func readFrame(s *bufio.Scanner) (message, error) {
	if !s.Scan() {
		return message{}, errors.New("缺少任务消息")
	}
	return decodeFrame(s.Bytes())
}

func decodeFrame(data []byte) (message, error) {
	var v message
	if json.Unmarshal(data, &v) != nil || v.Version != 1 || strings.TrimSpace(v.Task) == "" {
		return v, errors.New("缺少合法的任务消息")
	}
	return v, nil
}
