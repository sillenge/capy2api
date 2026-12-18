package pool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	clerkJSVersion   = "5.50.0"
	defaultClerkBase = "https://clerk.capy.ai"
	defaultAppBase   = "https://api.capy.ai/app"
)

type capyClient struct {
	accountID, clerkBase, appBase string
	db                            *stateDB
	http                          *http.Client
	mu                            sync.Mutex
	authOrg                       string
	device                        accountDevice
	jwt                           string
	jwtExpiry                     time.Time
	clientID                      string
}

const regionUnsupported = "region_unsupported"

// A model-specific restriction is not an outage or an account-wide limit.
// Do not echo upstream free-form error messages or change the requested model.
func regionUnsupportedError() *capyError {
	return &capyError{Status: http.StatusBadRequest, Code: regionUnsupported, Message: "Capy 在当前地区不提供所选模型，请选择其他可用模型，例如 particle/particle-1。"}
}

type capyError struct {
	Status        int
	Code, Message string
}

func (e *capyError) Error() string { return e.Message }

func newCapyClient(db *stateDB, accountID string) (*capyClient, error) {
	auth, device, _, err := loadCredentials(db, accountID)
	if err != nil {
		return nil, errors.New("账号凭据不可用")
	}
	return &capyClient{db: db, accountID: accountID, authOrg: auth.OrgID, device: device,
		clerkBase: envOr("CAPY_CLERK_BASE", defaultClerkBase), appBase: envOr("CAPY_APP_BASE", defaultAppBase),
		http: &http.Client{Timeout: 90 * time.Second, Transport: newProxyPoolTransport(&ProxyStore{db: db})}, clientID: "relay" + randomHex(12)}, nil
}
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return strings.TrimRight(v, "/")
	}
	return fallback
}
func (c *capyClient) jwtToken(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && c.jwt != "" && time.Until(c.jwtExpiry) > 10*time.Second {
		return c.jwt, nil
	}
	auth, device, version, err := loadCredentials(c.db, c.accountID)
	if err != nil || device != c.device {
		return "", errors.New("账号凭据已变更或不可用")
	}
	// Reuse a saved token only while its signed expiration is safely in the future.
	if !force && auth.Jwt != "" {
		if exp := jwtExpiry(auth.Jwt); exp.After(time.Now().Add(10 * time.Second)) {
			c.jwt = auth.Jwt
			c.jwtExpiry = exp
			return c.jwt, nil
		}
	}
	var jar map[string]any
	_ = json.Unmarshal(jsonBytes(auth.Jar), &jar)
	if jar == nil {
		jar = map[string]any{}
	}
	path := "/v1/client/sessions/" + url.PathEscape(auth.SessionID) + "/tokens"
	data, err := c.clerk(ctx, jar, path, "POST", nil, nil)
	if err != nil {
		return "", err
	}
	var result struct {
		JWT string `json:"jwt"`
	}
	_ = json.Unmarshal(data, &result)
	if result.JWT == "" {
		return "", &capyError{Status: 401, Code: "session_expired", Message: "登录会话已失效，请在管理页重新登录"}
	}
	auth.Jar = map[string]any{}
	for k, v := range jar {
		auth.Jar[k] = v
	}
	auth.Jwt = result.JWT
	updated, err := json.Marshal(auth)
	if err != nil {
		return "", errors.New("编码轮换后的会话失败")
	}
	// A refresh from an older worker must not overwrite newer login data.
	write, err := c.db.ExecContext(ctx, `UPDATE state_documents SET payload = ?, version = version + 1
		WHERE scope = ? AND name = ? AND version = ?`, updated, c.accountID, authDoc, version)
	if err != nil {
		return "", errors.New("保存轮换后的会话失败")
	}
	count, err := write.RowsAffected()
	if err != nil || count != 1 {
		return "", errors.New("账号会话已由其他进程更新，请重试")
	}
	c.jwt = result.JWT
	c.jwtExpiry = jwtExpiry(result.JWT)
	return c.jwt, nil
}
func jsonBytes(v any) []byte { b, _ := json.Marshal(v); return b }
func jwtExpiry(raw string) time.Time {
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return time.Time{}
	}
	b, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(b, &claims) != nil {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}
func (c *capyClient) clerk(ctx context.Context, jar map[string]any, pathname, method string, form url.Values, body any) ([]byte, error) {
	u := c.clerkBase + pathname + "?_clerk_js_version=" + clerkJSVersion
	var r io.Reader
	req, e := http.NewRequestWithContext(ctx, method, u, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Origin", "https://capy.ai")
	req.Header.Set("Referer", "https://capy.ai/")
	req.Header.Set("Accept", "application/json")
	if len(jar) > 0 {
		pairs := make([]string, 0, len(jar))
		for k, v := range jar {
			pairs = append(pairs, k+"="+fmt.Sprint(v))
		}
		req.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r = strings.NewReader(form.Encode())
	} else if body != nil {
		b, _ := json.Marshal(body)
		req.Header.Set("Content-Type", "application/json")
		r = bytes.NewReader(b)
	}
	if r != nil {
		req.Body = io.NopCloser(r)
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	for _, cookie := range resp.Cookies() {
		if cookie.MaxAge < 0 || cookie.Value == "" {
			delete(jar, cookie.Name)
		} else {
			jar[cookie.Name] = cookie.Value
		}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var payload struct {
		Errors []struct{ Message, Code string } `json:"errors"`
	}
	_ = json.Unmarshal(data, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || len(payload.Errors) > 0 {
		code, msg := fmt.Sprintf("clerk_%d", resp.StatusCode), fmt.Sprintf("Clerk 请求失败（%d）", resp.StatusCode)
		if len(payload.Errors) > 0 {
			code = payload.Errors[0].Code
			msg = payload.Errors[0].Message
		}
		return nil, &capyError{Status: resp.StatusCode, Code: code, Message: msg}
	}
	return data, nil
}
func (c *capyClient) app(ctx context.Context, method, pathname string, body any, retry bool) ([]byte, int, error) {
	jwt, e := c.jwtToken(ctx, false)
	if e != nil {
		return nil, 0, e
	}
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, c.appBase+pathname, r)
	if e != nil {
		return nil, 0, e
	}
	req.Header.Set("X-Capy-Client-Surface", "desktop")
	req.Header.Set("X-Capy-Client-Features", "message-edit,visual,ads-models")
	req.Header.Set("X-Capy-Client-Id", c.clientID)
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, 0, e
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == 401 && retry {
		c.mu.Lock()
		c.jwt = ""
		c.jwtExpiry = time.Time{}
		c.mu.Unlock()
		return c.app(ctx, method, pathname, body, false)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("上游返回 %d", resp.StatusCode)
		var p struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		if json.Unmarshal(data, &p) == nil {
			if p.Code == regionUnsupported {
				return data, resp.StatusCode, regionUnsupportedError()
			}
			if p.Message != "" {
				msg = p.Message
			}
		}
		return data, resp.StatusCode, &capyError{Status: resp.StatusCode, Message: msg}
	}
	return data, resp.StatusCode, nil
}
func (c *capyClient) status(ctx context.Context) (int, string, error) {
	_, status, e := c.app(ctx, "GET", "/me", nil, false)
	if e != nil {
		var ce *capyError
		if errors.As(e, &ce) {
			return ce.Status, "", nil
		}
		return 0, "", e
	}
	return status, "", nil
}
func (c *capyClient) organization(ctx context.Context) (string, error) {
	if c.device.OrgID != "" {
		return c.device.OrgID, nil
	}
	if c.authOrg != "" {
		return c.authOrg, nil
	}
	data, _, e := c.app(ctx, "GET", "/me", nil, true)
	if e != nil {
		return "", e
	}
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	for _, v := range []any{m["orgId"], mapAt(m, "organization", "id"), mapAt(m, "preferences", "preferredOrgId")} {
		if s, ok := v.(string); ok && s != "" {
			return s, nil
		}
	}
	return "", errors.New("账号缺少组织 ID")
}
func mapAt(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		x, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = x[k]
	}
	return v
}
