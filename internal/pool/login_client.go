package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	goruntime "runtime"
	"strings"
	"time"
)

const loginClerkVersion = "5.50.0"

func parseCookie(raw string) map[string]string {
	out := map[string]string{}
	for _, p := range strings.Split(raw, ";") {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"`)
		if (k == "__client" || k == "__client_uat") && v != "" {
			out[k] = v
		}
	}
	return out
}

func (f *authFlow) cookieHeader() string {
	var p []string
	for k, v := range f.jar {
		p = append(p, k+"="+v)
	}
	return strings.Join(p, "; ")
}

func (f *authFlow) clerkCall(path, method string, form url.Values, body any) (json.RawMessage, error) {
	u := f.clerk + path + "?_clerk_js_version=" + loginClerkVersion
	var rd io.Reader
	req, e := http.NewRequestWithContext(f.ctx, method, u, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Origin", "https://capy.ai")
	req.Header.Set("Referer", "https://capy.ai/")
	req.Header.Set("Accept", "application/json")
	if c := f.cookieHeader(); c != "" {
		req.Header.Set("Cookie", c)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rd = strings.NewReader(form.Encode())
	} else if body != nil {
		b, _ := json.Marshal(body)
		req.Header.Set("Content-Type", "application/json")
		rd = strings.NewReader(string(b))
	}
	if rd != nil {
		req.Body = io.NopCloser(rd)
	}
	res, e := f.http.Do(req)
	if e != nil {
		return nil, errors.New("无法连接 Capy 认证服务，请检查网络或出口代理")
	}
	defer res.Body.Close()
	for _, c := range res.Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(f.jar, c.Name)
		} else {
			f.jar[c.Name] = c.Value
		}
	}
	data, e := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if e != nil {
		return nil, errors.New("无法读取 Capy 认证服务响应")
	}
	var p struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(data, &p)
	if res.StatusCode < 200 || res.StatusCode >= 300 || len(p.Errors) > 0 {
		msg := fmt.Sprintf("Clerk 请求失败（%d）", res.StatusCode)
		code := fmt.Sprintf("clerk_%d", res.StatusCode)
		if len(p.Errors) > 0 {
			code = p.Errors[0].Code
		}
		return nil, &capyError{Status: res.StatusCode, Code: code, Message: msg}
	}
	return data, nil
}

func unwrapLogin(raw json.RawMessage) map[string]any {
	var v map[string]any
	_ = json.Unmarshal(raw, &v)
	if inner, ok := v["response"].(map[string]any); ok {
		return inner
	}
	return v
}

func (f *authFlow) appCall(jwt, method, path string, body any) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, e := http.NewRequestWithContext(f.ctx, method, f.app+path, rd)
	if e != nil {
		return nil, 0, e
	}
	req.Header.Set("X-Capy-Client-Surface", "desktop")
	req.Header.Set("X-Capy-Client-Features", "message-edit,visual,ads-models")
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, e := f.http.Do(req)
	if e != nil {
		return nil, 0, e
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return b, res.StatusCode, &capyError{Status: res.StatusCode, Message: fmt.Sprintf("上游返回 %d", res.StatusCode)}
	}
	return b, res.StatusCode, nil
}

func (f *authFlow) enroll() (map[string]any, error) {
	jwt, _ := f.auth["jwt"].(string)
	orgID, _ := f.auth["orgId"].(string)
	if jwt == "" {
		return nil, errors.New("账号会话不可用")
	}
	host, _ := os.Hostname()
	arch := "x86_64"
	if goruntime.GOARCH == "arm64" {
		arch = "arm64"
	}
	body := map[string]any{"name": "capy-relay@" + host, "hostname": host, "os": "linux", "arch": arch}
	data, _, e := f.appCall(jwt, "POST", "/devices/enroll", body)
	if e != nil {
		return nil, e
	}
	var rows []map[string]any
	if json.Unmarshal(data, &rows) != nil {
		var row map[string]any
		if json.Unmarshal(data, &row) == nil {
			rows = []map[string]any{row}
		}
	}
	var chosen map[string]any
	for _, r := range rows {
		if r["orgId"] == orgID && orgID != "" {
			chosen = r
			break
		}
	}
	if chosen == nil {
		for _, r := range rows {
			if r["token"] != nil {
				chosen = r
				break
			}
		}
	}
	if chosen == nil && len(rows) > 0 {
		chosen = rows[0]
	}
	device := mapAt(chosen, "device")
	did, _ := mapAtString(device, "id")
	if did == "" {
		did, _ = chosen["deviceId"].(string)
	}
	token, _ := chosen["token"].(string)
	org, _ := chosen["orgId"].(string)
	if did == "" || token == "" {
		return nil, errors.New("注册设备返回不完整")
	}
	name, _ := mapAtString(device, "name")
	if name == "" {
		name, _ = body["name"].(string)
	}
	return map[string]any{"orgId": org, "deviceId": did, "token": token, "name": name, "hostname": host, "os": "linux", "arch": arch, "source": "self-enrolled", "enrolledAt": time.Now().UTC().Format(time.RFC3339Nano)}, nil
}
