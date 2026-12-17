package pool

import (
	"fmt"
	"strings"
)

const loginHistoryLimit = 80

var loginStageLabels = map[string]string{
	"queued": "排队等待", "pause": "暂停原账号连接", "worker": "启动登录进程",
	"mail_tcp": "连接邮箱服务器", "mail_tls": "验证邮箱 TLS", "mail_greeting": "检查 IMAP 服务",
	"mail_oauth": "刷新 Microsoft OAuth2 授权", "mail_auth": "登录邮箱", "mail_ready": "邮箱登录成功",
	"mail_folder": "检查收信文件夹", "mail_wait": "等待邮箱验证码", "mail_found": "已识别验证码或二维码",
	"signup_init": "初始化 Capy 注册会话", "signup_create": "提交注册邮箱和密码",
	"signin_init": "初始化 Capy 登录会话", "signin_create": "提交已有账号邮箱",
	"signin_password": "验证 Capy 账号密码", "password_verified": "账号密码验证通过",
	"code_request": "请求发送验证码", "code_wait": "等待手动填写验证码", "code_verify": "验证验证码", "code_verified": "验证码通过",
	"profile_wait": "等待填写注册资料", "profile_submit": "提交注册资料", "profile_saved": "注册资料已提交",
	"signup_done": "Capy 注册成功", "session_check": "检查 Capy 会话", "session_token": "获取会话令牌",
	"account_init": "检查 Capy 账号资料", "device": "登记独立设备", "device_done": "设备登记成功",
	"onboarding_workspace_for":  "Who is this workspace for：选择 Just me",
	"onboarding_workspace_name": "What should we call you?：填写邮箱前缀",
	"onboarding_subscription":   "Bring a model subscription：点击 Continue",
	"onboarding_github":         "Connect GitHub：点击 Skip",
	"onboarding_features":       "A few things worth turning on：点击 Continue",
	"commit":                    "保存凭据并启用账号", "complete": "账号已入池",
}

type loginProgressStep struct {
	Stage  string `json:"stage"`
	Label  string `json:"label"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	At     string `json:"at"`
}

func (j *loginJob) recordProgress(stage, status, detail string) {
	j.recordStep(stage, loginStageLabels[stage], status, detail)
}

func (j *loginJob) recordStep(stage, label, status, detail string) {
	step := loginProgressStep{Stage: stage, Label: label, Status: status, Detail: boundedMessage(detail, ""), At: dateStamp()}
	if step.Label == "" {
		return
	}
	last := j.view.Progress
	if step.Stage == last.Stage && step.Status == last.Status && step.Detail == last.Detail {
		return
	}
	j.view.Progress = step
	if len(j.history) == loginHistoryLimit {
		copy(j.history, j.history[1:])
		j.history = j.history[:loginHistoryLimit-1]
	}
	j.history = append(j.history, step)
}

func (f *authFlow) progress(stage, status, detail string) {
	f.emit(loginEvent{Type: "progress", Stage: stage, Status: status, Message: detail})
}

func profileFieldNames(fields []string) string {
	var names []string
	for _, field := range fields {
		if name := signupProfileLabel(field); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, "、")
}

func verificationLabel(p loginPrompt) string {
	label := "验证码"
	switch p.Strategy {
	case "email_code":
		label = "邮箱验证码"
	case "phone_code":
		label = "短信验证码"
	case "totp":
		label = "验证器动态码"
	case "backup_code":
		label = "备用恢复码"
	}
	if p.Second {
		label = "二次验证 · " + label
	}
	if p.Attempt > 0 {
		label += fmt.Sprintf("（第 %d/3 次）", p.Attempt)
	}
	return label
}

func (f *authFlow) reportMailboxStep(stage, folder string) {
	switch stage {
	case "tcp", "tls", "greeting", "oauth", "auth", "folder":
		f.progress("mail_"+stage, "running", folder)
	}
}
