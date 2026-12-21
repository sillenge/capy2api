package pool

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Prime before requesting a code so old emails cannot be used for the new attempt.
func (f *authFlow) verifyCode(email string, prompt loginPrompt, mb **mailboxReader, prepare func() error, submit func(string) (json.RawMessage, error)) (json.RawMessage, error) {
	if mb != nil && *mb != nil {
		if err := (*mb).Prime(); err != nil {
			f.mailboxError = "无法读取邮箱目录，请检查收信文件夹配置"
			f.progress("mail_folder", "warning", err.Error()+"；将改为手动输入")
			(*mb).Close()
			*mb = nil
		}
	}
	if prompt.Strategy == "email_code" || prompt.Strategy == "phone_code" {
		f.progress("code_request", "running", verificationLabel(prompt))
	}
	if err := prepare(); err != nil {
		return nil, err
	}
	if prompt.Strategy == "email_code" || prompt.Strategy == "phone_code" {
		f.progress("code_request", "done", "Capy 已接受发码请求，等待实际送达")
	}
	var qr []byte
	for attempt := 1; attempt <= 3; attempt++ {
		var code string
		prompt.Attempt = attempt
		if attempt == 1 && mb != nil && *mb != nil {
			f.progress("mail_wait", "running", "正在监听 "+strings.Join((*mb).cfg.Folders, "、")+" 的新邮件（约两分钟）")
			result, err := (*mb).WaitVerification(email)
			code, qr = result.Code, result.QR
			if err != nil {
				f.mailboxError = "自动取码未完成，请检查邮箱配置和收信文件夹，或手动输入验证码"
				f.progress("mail_wait", "warning", err.Error()+"；将改为手动输入")
				(*mb).Close()
				*mb = nil
			} else if code != "" {
				f.progress("mail_found", "done", "已提取数字验证码")
				f.progress("code_verify", "running", verificationLabel(prompt)+" · 自动取码")
			} else if len(qr) > 0 {
				f.progress("mail_found", "done", "已收到二维码，但无法作为数字验证码提交")
			}
		}
		if code == "" {
			message := ""
			if prompt.Strategy == "email_code" {
				message = f.mailboxError
			}
			if attempt > 1 {
				if message != "" {
					message += "。"
				}
				message += "验证码不正确，请重新输入"
			}
			if message != "" {
				prompt.Error = &message
			}
			if len(qr) > 0 && message == "" {
				message = "邮箱收到二维码。仅在确认发件人和 Capy 官网地址后扫描；若邮件提供数字验证码，可直接填写。"
				prompt.Error = &message
			}
			f.emit(map[string]any{"type": "prompt", "prompt": prompt, "qr": qr})
			select {
			case <-f.ctx.Done():
				return nil, f.ctx.Err()
			case code = <-f.code:
			}
		}
		code = strings.TrimSpace(code)
		if code == "" {
			return nil, errors.New("验证码输入已取消")
		}
		out, err := submit(code)
		if err == nil {
			return out, nil
		}
		var ce *capyError
		if errors.As(err, &ce) && ce.Code == "form_code_incorrect" {
			if attempt < 3 {
				f.progress("code_verify", "warning", verificationLabel(prompt)+"不正确，可重新输入")
				continue
			}
			return nil, errors.New("验证码不正确，尝试次数已用完")
		}
		return out, err
	}
	return nil, errors.New("验证码尝试次数已用完")
}

func passwordSignInError(err error) error {
	var ce *capyError
	if !errors.As(err, &ce) {
		return err
	}
	switch ce.Code {
	case "form_password_incorrect", "form_password_length_too_short", "form_password_validation_failed":
		return errors.New("Capy 账号密码不正确，请检查后重试")
	case "form_identifier_not_found":
		return errors.New("未找到该邮箱对应的 Capy 账号")
	case "strategy_for_user_not_found":
		return errors.New("此账号未启用账号密码登录，请使用邮箱验证码或导入有效会话")
	case "form_param_type_invalid", "form_param_length_too_short", "form_param_length_too_long":
		return errors.New("Capy 账号邮箱或密码格式无效")
	}
	if ce.Status == 429 {
		return errors.New("登录请求过于频繁，请稍后再试")
	}
	if ce.Status >= 400 && ce.Status <= 599 {
		return errors.New("无法使用账号密码登录，请检查邮箱和密码")
	}
	return err
}

func (f *authFlow) emailLogin(email string, mb *mailboxReader) error {
	return f.signIn(email, mb, "")
}

func (f *authFlow) passwordLogin(email, password string, mb *mailboxReader) error {
	return f.signIn(email, mb, password)
}

func (f *authFlow) signIn(email string, mb *mailboxReader, password string) error {
	if email == "" {
		return errors.New("请提供账号邮箱")
	}
	f.progress("signin_init", "running", "正在建立 Capy 登录会话")
	if _, e := f.clerkCall("/v1/client", "POST", nil, nil); e != nil {
		return e
	}
	f.progress("signin_create", "running", "查询该账号可用的验证方式")
	raw, e := f.clerkCall("/v1/client/sign_ins", "POST", url.Values{"identifier": {email}}, nil)
	if e != nil {
		if password != "" {
			return passwordSignInError(e)
		}
		return e
	}
	sign := unwrapLogin(raw)
	id, _ := sign["id"].(string)
	if id == "" {
		return errors.New("登录服务没有返回登录尝试 ID")
	}
	base := "/v1/client/sign_ins/" + url.PathEscape(id)
	verify := func(factor map[string]any, second bool) (map[string]any, error) {
		strategy, _ := factor["strategy"].(string)
		stage := "first"
		if second {
			stage = "second"
		}
		form := url.Values{"strategy": {strategy}}
		for _, k := range []string{"email_address_id", "phone_number_id"} {
			if x, ok := factor[k].(string); ok && x != "" {
				form.Set(k, x)
			}
		}
		dest, _ := factor["safe_identifier"].(string)
		if dest == "" {
			dest = email
		}
		prompt := loginPrompt{Strategy: strategy, Second: second, Destination: dest}
		mailbox := &mb
		if strategy != "email_code" {
			mailbox = nil
		}
		out, err := f.verifyCode(email, prompt, mailbox, func() error {
			if strategy != "email_code" && strategy != "phone_code" {
				return nil
			}
			_, err := f.clerkCall(base+"/prepare_"+stage+"_factor", "POST", form, nil)
			return err
		}, func(code string) (json.RawMessage, error) {
			return f.clerkCall(base+"/attempt_"+stage+"_factor", "POST", url.Values{"strategy": {strategy}, "code": {code}}, nil)
		})
		if err != nil {
			return nil, err
		}
		result := unwrapLogin(out)
		status, _ := result["status"].(string)
		if status == "complete" || (!second && (status == "needs_second_factor" || status == "needs_client_trust")) {
			f.progress("code_verified", "done", verificationLabel(prompt)+"已通过")
		}
		return result, nil
	}
	status, _ := sign["status"].(string)
	if status == "needs_first_factor" {
		factors, _ := sign["supported_first_factors"].([]any)
		var factor map[string]any
		if password != "" {
			for _, v := range factors {
				if x, ok := v.(map[string]any); ok && x["strategy"] == "password" {
					factor = x
					break
				}
			}
			if factor == nil {
				return errors.New("此账号未启用账号密码登录，请确认邮箱和密码")
			}
			f.progress("signin_password", "running", "正在验证 Capy 账号密码")
			out, e := f.clerkCall(base+"/attempt_first_factor", "POST", url.Values{"strategy": {"password"}, "password": {password}}, nil)
			if e != nil {
				return passwordSignInError(e)
			}
			sign = unwrapLogin(out)
			status, _ = sign["status"].(string)
			if status == "complete" || status == "needs_second_factor" || status == "needs_client_trust" {
				f.progress("password_verified", "done", "Capy 账号密码已通过验证")
			}
			if status == "needs_first_factor" {
				return errors.New("Capy 账号密码不正确，请检查后重试")
			}
		} else {
			for _, v := range factors {
				if x, ok := v.(map[string]any); ok && x["strategy"] == "email_code" {
					factor = x
					break
				}
			}
			if factor == nil {
				return errors.New("此账号未提供邮箱验证码登录。新账号请选择注册；已有账号请导入有效会话。")
			}
			sign, e = verify(factor, false)
			if e != nil {
				return e
			}
			status, _ = sign["status"].(string)
		}
	}
	if status == "needs_second_factor" || status == "needs_client_trust" {
		factors, _ := sign["supported_second_factors"].([]any)
		var factor map[string]any
		for _, strategy := range []string{"totp", "email_code", "phone_code", "backup_code"} {
			for _, v := range factors {
				if x, ok := v.(map[string]any); ok && x["strategy"] == strategy {
					factor = x
					break
				}
			}
			if factor != nil {
				break
			}
		}
		if factor == nil {
			return errors.New("账号要求的二次验证暂时无法在管理页完成，请导入已有会话")
		}
		sign, e = verify(factor, true)
		if e != nil {
			return e
		}
		status, _ = sign["status"].(string)
	}
	if status != "complete" {
		if password != "" {
			return errors.New("Capy 账号密码登录尚未完成，请检查账号状态或导入已有会话")
		}
		return errors.New("登录尚未完成，请检查账号状态或导入已有会话")
	}
	sid, _ := sign["created_session_id"].(string)
	if sid == "" {
		return errors.New("登录尚未完成，请检查账号状态")
	}
	via := "email-code"
	if password != "" {
		via = "password"
	}
	return f.useSession(sid, via)
}
