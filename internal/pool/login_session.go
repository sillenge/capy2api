package pool

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

func (f *authFlow) useSession(sid, via string) error {
	f.progress("session_check", "running", "确认 Capy 会话已经生效")
	raw, e := f.clerkCall("/v1/client", "GET", nil, nil)
	if e != nil {
		return e
	}
	client := unwrapLogin(raw)
	sessions, _ := client["sessions"].([]any)
	var active map[string]any
	for _, v := range sessions {
		if x, ok := v.(map[string]any); ok && x["id"] == sid && x["status"] == "active" {
			active = x
			break
		}
	}
	if active == nil {
		return errors.New("新会话尚未生效。若 Capy 要求额外步骤，请在官网完成后导入有效会话。")
	}
	return f.prepareSession(active, via)
}

func (f *authFlow) cookieLogin() error {
	raw, e := f.clerkCall("/v1/client", "GET", nil, nil)
	if e != nil {
		return e
	}
	client := unwrapLogin(raw)
	sessions, _ := client["sessions"].([]any)
	var active map[string]any
	for _, v := range sessions {
		if x, ok := v.(map[string]any); ok {
			active = x
			if x["status"] == "active" {
				break
			}
		}
	}
	if active == nil {
		return errors.New("导入的 Capy 会话已失效，请重新登录")
	}
	return f.prepareSession(active, "admin-cookie")
}

func (f *authFlow) prepareSession(active map[string]any, via string) error {
	f.progress("session_token", "running", "获取用于访问 Capy 的会话令牌")
	sid, _ := active["id"].(string)
	if sid == "" || f.jar["__client"] == "" {
		return errors.New("登录服务未返回有效会话 cookie")
	}
	raw, e := f.clerkCall("/v1/client/sessions/"+url.PathEscape(sid)+"/tokens", "POST", nil, nil)
	if e != nil {
		return e
	}
	var tok struct {
		JWT string `json:"jwt"`
	}
	_ = json.Unmarshal(raw, &tok)
	if tok.JWT == "" {
		return errors.New("登录服务未返回会话令牌")
	}
	claims := jwtClaimsMap(tok.JWT)
	user := mapAt(active, "user")
	email, _ := mapAtString(user, "primary_email_address", "email_address")
	if email == "" {
		email, _ = mapAtString(user, "email_addresses", "0", "email_address")
	}
	auth := map[string]any{"email": email, "jar": f.jar, "sessionId": sid, "userId": claims["sub"], "jwt": tok.JWT, "jwtExp": claims["exp"], "via": via, "orgId": nil, "updatedAt": time.Now().UTC().Format(time.RFC3339Nano)}
	f.progress("account_init", "running", "查询 Capy 账号和组织信息")
	org := ""
	if data, _, e := f.appCall(tok.JWT, "GET", "/me", nil); e == nil {
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		f.firstName, _ = m["firstName"].(string)
		org, _ = m["orgId"].(string)
		if org == "" {
			org, _ = mapAtString(m, "organization", "id")
		}
		if org == "" {
			org, _ = mapAtString(m, "preferences", "preferredOrgId")
		}
		onboarded, _ := m["onboardedAt"].(string)
		f.needsOnboard = org == "" || onboarded == ""
	} else {
		f.progress("account_init", "warning", "读取账号资料失败；仍将尝试登记设备")
	}
	if org != "" {
		auth["orgId"] = org
	}
	f.auth = auth
	return nil
}

func jwtClaimsMap(raw string) map[string]any {
	p := strings.Split(raw, ".")
	if len(p) < 2 {
		return map[string]any{}
	}
	b, e := base64.RawURLEncoding.DecodeString(p[1])
	if e != nil {
		return map[string]any{}
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func mapAtString(v any, keys ...string) (string, bool) {
	for _, k := range keys {
		if k == "0" {
			a, ok := v.([]any)
			if !ok || len(a) == 0 {
				return "", false
			}
			v = a[0]
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			return "", false
		}
		v = m[k]
	}
	s, _ := v.(string)
	return s, s != ""
}
