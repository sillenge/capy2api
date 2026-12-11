package register

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/gorilla/websocket"
)

const signupURL = "https://capy.ai/"

// SignupTimeout leaves time for cleanup before Ant's five-minute instance limit.
const SignupTimeout = 4*time.Minute + 45*time.Second

var errSignupLoad = errors.New("官网页面加载失败")

// Signup is supplied for one task over the supervisor pipe, never in the
// browser command line, fixture, progress frames or stored service settings.
type Signup struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s Signup) Valid() bool {
	addr, err := mail.ParseAddress(s.Email)
	return err == nil && addr.Address == s.Email && len(s.Email) <= 254 &&
		strings.TrimSpace(s.Password) != "" && len(utf16.Encode([]rune(s.Password))) <= 256 &&
		!strings.ContainsAny(s.Password, "\r\n\x00")
}

var signupPageSteps = []step{
	{"signup", "浏览器直接打开官网 Sign up 页面"},
	{"form", "等待注册对话框并填写测试邮箱和独立注册密码"},
	{"next", "点击一次 Continue"},
	{"code_request", "等待官网验证码输入框，向主进程请求验证码"},
}

//go:embed signup.js
var signupScript string

// Only connect to the tab with this task's random bootstrap URL. Ignore other
// pages and never follow a debugging URL or redirect supplied by the browser.
func signupTab(ctx context.Context, port, bootstrap string) (*websocket.Conn, error) {
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return nil, errors.New("临时浏览器端口无效")
	}
	host := "127.0.0.1:" + strconv.Itoa(int(n))
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/json/list", nil)
	for {
		res, err := client.Do(req)
		if err == nil {
			var tabs []struct{ ID, Type, URL string }
			err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&tabs)
			res.Body.Close()
			if err == nil && res.StatusCode == http.StatusOK {
				for _, tab := range tabs {
					if tab.Type == "page" && tab.URL == bootstrap && tab.ID != "" {
						dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
						conn, _, err := dialer.DialContext(ctx, "ws://"+host+"/devtools/page/"+url.PathEscape(tab.ID), nil)
						return conn, err
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// Keep the same tab connection until Ant stops: disconnecting early could
// restore network access to the offline review page.
type signupBrowser struct {
	conn *websocket.Conn
	seq  int
}

func (b *signupBrowser) call(method string, params map[string]any) (string, error) {
	b.seq++
	if err := b.conn.WriteJSON(map[string]any{"id": b.seq, "method": method, "params": params}); err != nil {
		return "", err
	}
	for {
		var response struct {
			ID     int
			Error  json.RawMessage
			Result *struct{ Result struct{ Value string } }
		}
		if err := b.conn.ReadJSON(&response); err != nil {
			return "", err
		}
		if response.ID == 0 {
			continue
		}
		if response.ID != b.seq || response.Error != nil || response.Result == nil {
			return "", errors.New("浏览器未确认操作")
		}
		return response.Result.Result.Value, nil
	}
}

// Only an explicit wait means no action was taken. Never retry an ambiguous
// evaluation: it may already have clicked the submit button.
func (b *signupBrowser) evaluate(expression string) (bool, error) {
	value, err := b.call("Runtime.evaluate", map[string]any{
		"expression": expression, "returnByValue": true, "userGesture": true,
	})
	if err != nil {
		return false, err
	}
	switch value {
	case "done":
		return true, nil
	case "wait":
		return false, nil
	case "load_error":
		return false, errSignupLoad
	default:
		return false, errors.New("注册页面状态异常")
	}
}

func (b *signupBrowser) runSignupPage(ctx context.Context, bootstrap string, signup *Signup, stopped <-chan struct{}, emit func(string) error) error {
	// Chrome owns the navigation request and all subsequent form traffic.
	if _, err := b.evaluate(`location.replace("` + signupURL + `sign-up"); "done"`); err != nil {
		return err
	}
	for _, step := range signupPageSteps {
		var account *Signup
		if step.name == "form" || step.name == "next" {
			account = signup
		}
		args, err := json.Marshal(map[string]any{"step": step.name, "site": signupURL, "bootstrap": bootstrap, "account": account})
		if err != nil {
			return err
		}
		expr := "(" + signupScript + ")(" + string(args) + ")"
		for {
			done, err := b.evaluate(expr)
			if err != nil {
				return err
			}
			if done {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-stopped:
				return errors.New("浏览器提前退出")
			case <-time.After(150 * time.Millisecond):
			}
		}
		if err := emit(step.name); err != nil {
			return err
		}
	}
	return nil
}

func (b *signupBrowser) fillOffline(code string) error {
	if _, err := b.call("Network.emulateNetworkConditions", map[string]any{
		"offline": true, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1,
	}); err != nil {
		return err
	}
	args, err := json.Marshal(map[string]string{"step": "code_filled", "site": signupURL, "code": code})
	if err != nil {
		return err
	}
	done, err := b.evaluate("(" + signupScript + ")(" + string(args) + ")")
	if err != nil {
		return err
	}
	if !done {
		return errors.New("验证码输入框已失效")
	}
	return nil
}
