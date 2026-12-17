package pool

import (
	"encoding/json"
	"errors"
	"strings"
)

func onboardingWorkspaceName(firstName, email string) string {
	name := strings.TrimSpace(firstName)
	if name == "" {
		name, _, _ = strings.Cut(strings.TrimSpace(email), "@")
	}
	if name == "" {
		return "My workspace"
	}
	return name + "'s workspace"
}

func decodeOrganizations(data []byte) ([]map[string]any, error) {
	var list []map[string]any
	if json.Unmarshal(data, &list) == nil {
		return list, nil
	}
	var envelope struct {
		Organizations []map[string]any `json:"organizations"`
		Items         []map[string]any `json:"items"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		if len(envelope.Organizations) > 0 {
			return envelope.Organizations, nil
		}
		return envelope.Items, nil
	}
	return nil, errors.New("工作区列表格式无效")
}

// completeOnboarding reproduces the five onboarding steps used by the browser
// test: personal workspace, account name, subscription continue, GitHub skip,
// and the final recommended-settings continue.
func (f *authFlow) completeOnboarding() error {
	jwt, _ := f.auth["jwt"].(string)
	if jwt == "" {
		return errors.New("账号会话不可用")
	}
	email, _ := f.auth["email"].(string)
	f.progress("onboarding_workspace_for", "running", "正在创建个人工作区")
	data, _, err := f.appCall(jwt, "GET", "/organizations", nil)
	if err != nil {
		return errors.New("读取 Capy 工作区失败，无法完成初始设置")
	}
	organizations, err := decodeOrganizations(data)
	if err != nil {
		return errors.New("读取 Capy 工作区失败，无法完成初始设置")
	}
	orgID, _ := f.auth["orgId"].(string)
	if orgID == "" && len(organizations) > 0 {
		orgID, _ = organizations[0]["id"].(string)
	}
	if orgID == "" {
		payload := map[string]any{"name": onboardingWorkspaceName(f.firstName, email)}
		data, _, err = f.appCall(jwt, "POST", "/organizations", payload)
		if err != nil {
			return errors.New("创建 Capy 个人工作区失败，无法完成初始设置")
		}
		var organization map[string]any
		if json.Unmarshal(data, &organization) != nil {
			return errors.New("创建 Capy 个人工作区失败，无法完成初始设置")
		}
		orgID, _ = organization["id"].(string)
		if orgID == "" {
			var envelope struct {
				Organization map[string]any `json:"organization"`
			}
			if json.Unmarshal(data, &envelope) == nil && envelope.Organization != nil {
				orgID, _ = envelope.Organization["id"].(string)
			}
		}
		if orgID == "" {
			return errors.New("创建 Capy 个人工作区失败，无法完成初始设置")
		}
	}
	f.auth["orgId"] = orgID
	f.progress("onboarding_workspace_for", "done", "已创建个人工作区")

	f.progress("onboarding_workspace_name", "running", "正在填写账号名称")
	firstName, _, _ := strings.Cut(strings.TrimSpace(email), "@")
	if firstName == "" {
		firstName = strings.TrimSpace(f.firstName)
	}
	if firstName == "" {
		return errors.New("无法从账号邮箱得到名称，未完成初始设置")
	}
	if _, _, err := f.appCall(jwt, "PATCH", "/me/account/name", map[string]any{"firstName": firstName, "lastName": ""}); err != nil {
		return errors.New("更新 Capy 账号名称失败，无法完成初始设置")
	}
	f.progress("onboarding_workspace_name", "done", "账号名称已更新")

	f.progress("onboarding_subscription", "done", "已确认模型订阅步骤")
	f.progress("onboarding_github", "done", "已跳过 GitHub 连接")

	f.progress("onboarding_features", "running", "正在完成初始设置")
	if _, _, err := f.appCall(jwt, "POST", "/promotions/onboarding/complete", map[string]any{"orgId": orgID}); err != nil {
		return errors.New("完成 Capy 初始设置失败，请稍后重试")
	}
	if _, _, err := f.appCall(jwt, "PATCH", "/me/preferences", map[string]any{"preferredOrgId": orgID}); err != nil {
		f.progress("onboarding_features", "warning", "保存默认工作区失败，仍可继续登录")
	}
	f.progress("onboarding_features", "done", "初始设置已完成")
	return nil
}
