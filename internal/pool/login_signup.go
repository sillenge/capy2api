package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
)

const signupInBrowser = "请在 Capy 官网完成注册和初始化，再导入有效会话 cookie"

type signupAttempt struct {
	ID               string   `json:"id"`
	Status           string   `json:"status"`
	CreatedSessionID string   `json:"created_session_id"`
	MissingFields    []string `json:"missing_fields"`
	UnverifiedFields []string `json:"unverified_fields"`
}

func decodeSignup(raw json.RawMessage) (signupAttempt, error) {
	var envelope struct{ Response json.RawMessage }
	var sign signupAttempt
	if json.Unmarshal(raw, &envelope) == nil && envelope.Response != nil {
		raw = envelope.Response
	}
	if json.Unmarshal(raw, &sign) != nil || sign.Status == "" {
		return sign, errors.New("注册服务没有返回有效状态")
	}
	return sign, nil
}

// Never relay the raw upstream error: it is not guaranteed to omit submitted
// passwords, verification codes or profile values.
func signupError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	var ce *capyError
	if errors.As(err, &ce) {
		switch ce.Code {
		case "form_code_incorrect":
			return &capyError{Status: ce.Status, Code: ce.Code, Message: "验证码不正确，请重新发起注册"}
		case "form_password_length_too_short", "form_password_pwned", "form_password_validation_failed", "form_password_not_strong_enough":
			return errors.New("注册密码不符合 Capy 要求，请使用更强且未重复使用的密码")
		case "captcha_invalid", "captcha_missing":
			return errors.New("Capy 要求人机验证。" + signupInBrowser)
		case "sign_up_mode_restricted", "sign_up_restricted_waitlist":
			return errors.New("Capy 限制了此次注册。" + signupInBrowser)
		}
		if ce.Status == 429 {
			return errors.New("注册请求过于频繁，请稍后再试")
		}
		if ce.Status >= 400 && ce.Status <= 599 {
			return fmt.Errorf("Capy 返回 HTTP %d：%s", ce.Status, fallback)
		}
	}
	return errors.New(fallback)
}

func signupProfileLabel(field string) string {
	switch field {
	case "first_name":
		return "名字"
	case "last_name":
		return "姓氏"
	case "username":
		return "用户名"
	default:
		return ""
	}
}

func (f *authFlow) emailSignup(email, password string, mb *mailboxReader) error {
	f.progress("signup_init", "running", "正在建立 Capy 注册会话")
	if _, err := f.clerkCall("/v1/client", "POST", nil, nil); err != nil {
		return signupError(err, "无法初始化注册会话，请稍后再试")
	}
	f.progress("signup_create", "running", "等待 Capy 接受注册申请（不显示密码）")
	raw, err := f.clerkCall("/v1/client/sign_ups", "POST", url.Values{"email_address": {email}, "password": {password}}, nil)
	if err != nil {
		var ce *capyError
		if errors.As(err, &ce) && ce.Code == "form_identifier_exists" {
			return errors.New("此邮箱可能已经注册，请选择登录已有账号或导入有效会话 cookie")
		}
		return signupError(err, "无法创建注册请求，请检查邮箱和 Capy 密码；如需额外验证，"+signupInBrowser)
	}
	sign, err := decodeSignup(raw)
	if err != nil {
		return err
	}
	if sign.ID == "" {
		return errors.New("注册服务没有返回注册尝试 ID")
	}
	base := "/v1/client/sign_ups/" + url.PathEscape(sign.ID)
	if sign.Status == "missing_requirements" && slices.Contains(sign.UnverifiedFields, "email_address") {
		strategy := "email_code"
		raw, err = f.verifyCode(email, loginPrompt{Strategy: strategy, Destination: email}, &mb, func() error {
			_, err := f.clerkCall(base+"/prepare_verification", "POST", url.Values{"strategy": {strategy}}, nil)
			return signupError(err, "无法发送注册验证码。若上游要求链接、二维码或其他验证，"+signupInBrowser)
		}, func(code string) (json.RawMessage, error) {
			raw, err := f.clerkCall(base+"/attempt_verification", "POST", url.Values{"strategy": {strategy}, "code": {code}}, nil)
			return raw, signupError(err, "无法验证注册验证码，可能已失效，请重新发起注册")
		})
		if err != nil {
			return err
		}
		sign, err = decodeSignup(raw)
		if err != nil {
			return err
		}
		if slices.Contains(sign.UnverifiedFields, "email_address") {
			return errors.New("Capy 尚未确认邮箱验证。" + signupInBrowser)
		}
		f.progress("code_verified", "done", "Capy 已确认邮箱验证")
	}
	if mb != nil {
		mb.Close()
	}
	for attempt := 0; sign.Status != "complete"; attempt++ {
		if sign.Status != "missing_requirements" || len(sign.UnverifiedFields) > 0 || len(sign.MissingFields) == 0 || attempt >= 3 {
			return errors.New("注册尚未完成。" + signupInBrowser)
		}
		for _, field := range sign.MissingFields {
			if signupProfileLabel(field) == "" {
				return errors.New("注册需要管理页不支持的额外信息。" + signupInBrowser)
			}
		}
		f.emit(map[string]any{"type": "profile", "prompt": loginPrompt{Fields: sign.MissingFields}})
		var fields map[string]string
		select {
		case <-f.ctx.Done():
			return f.ctx.Err()
		case fields = <-f.profile:
		}
		form := url.Values{}
		for _, field := range sign.MissingFields {
			if fields[field] == "" {
				return errors.New("未提供完整注册资料")
			}
			form.Set(field, fields[field])
		}
		raw, err = f.clerkCall(base, "PATCH", form, nil)
		if err != nil {
			return signupError(err, "Capy 未接受注册资料。请检查姓名、用户名，或在官网继续注册")
		}
		updated, err := decodeSignup(raw)
		if err != nil {
			return err
		}
		f.progress("profile_saved", "done", profileFieldNames(sign.MissingFields))
		sign = updated
	}
	f.progress("signup_done", "done", "Capy 已确认注册；接下来检查会话并登记设备")
	if sign.CreatedSessionID == "" {
		f.progress("session_check", "running", "确认 Capy 会话已经生效")
		return errors.New("注册完成但未返回会话。" + signupInBrowser)
	}
	return f.useSession(sign.CreatedSessionID, "email-signup")
}
