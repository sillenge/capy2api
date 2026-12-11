package pool

type loginJobDetail struct {
	jobView
	History          []loginProgressStep `json:"history"`
	BrowserMailReady bool                `json:"browserMailReady,omitempty"`
	BrowserLog       []string            `json:"browserLog,omitempty"`
}

// job is called with q.mu held.
func (q *loginQueue) job(id string) (*loginJob, error) {
	j := q.byID[id]
	if j == nil {
		return nil, reject(404, "登录任务已失效，请重新添加账号")
	}
	return j, nil
}

func (q *loginQueue) detail(id, sid string) (loginJobDetail, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, err := q.job(id)
	if err != nil {
		return loginJobDetail{}, err
	}
	return loginJobDetail{
		BrowserMailReady: j.browserMailbox != nil && j.browserMailbox.sid == sid && j.browserMailbox.code != "" && j.view.State == "code" && !j.cancelled,
		jobView:          j.view, History: append([]loginProgressStep(nil), j.history...),
		BrowserLog: append([]string(nil), j.browserLog...),
	}, nil
}

func (q *loginQueue) qrImage(id string) ([]byte, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, err := q.job(id)
	if err != nil {
		return nil, err
	}
	if j.view.State != "code" || len(j.qr) == 0 || j.cancelled {
		return nil, reject(404, "当前任务没有可预览的二维码")
	}
	// The image buffer is immutable; clearing the job only drops its reference.
	return j.qr, nil
}

func (q *loginQueue) submitCode(id, code string) (jobView, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, err := q.job(id)
	if err != nil {
		return jobView{}, err
	}
	if j.view.BrowserSignup && j.view.State == "code" && j.browserReply != nil && !j.cancelled {
		if !sixDigits.MatchString(code) {
			return jobView{}, reject(400, "请输入六位数字验证码")
		}
		send := j.browserReply
		j.browserReply = nil
		j.stopBrowserMailbox()
		j.view.State, j.view.Prompt, j.view.Message = "working", nil, "已回复浏览器测试"
		if err := send(code); err != nil {
			return jobView{}, reject(409, "浏览器测试已结束")
		}
		return j.view, nil
	}
	if j.view.State != "code" || j.view.Prompt == nil || j.input == nil || j.cancelled {
		return jobView{}, reject(409, "当前无需验证码，请等待页面更新")
	}
	if err := j.input.Encode(map[string]string{"type": "code", "code": code}); err != nil {
		return jobView{}, reject(409, "登录进程已退出，请重试")
	}
	j.recordProgress("code_verify", "running", verificationLabel(*j.view.Prompt)+" · 手动输入")
	j.qr = nil
	j.view.State, j.view.Prompt, j.view.Message = "working", nil, "正在验证"
	return j.view, nil
}

func (q *loginQueue) submitProfile(id string, input map[string]string) (jobView, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, err := q.job(id)
	if err != nil {
		return jobView{}, err
	}
	if j.view.State != "profile" || j.view.Prompt == nil || j.input == nil || j.cancelled {
		return jobView{}, reject(409, "当前无需补填注册资料，请等待页面更新")
	}
	if len(input) != len(j.view.Prompt.Fields) {
		return jobView{}, reject(400, "请完整填写当前要求的注册资料")
	}
	fields := make(map[string]string, len(input))
	for _, field := range j.view.Prompt.Fields {
		value, err := requestText(input[field], signupProfileLabel(field), 128)
		if err != nil {
			return jobView{}, err
		}
		fields[field] = value
	}
	if err := j.input.Encode(map[string]any{"type": "profile", "fields": fields}); err != nil {
		return jobView{}, reject(409, "注册进程已退出，请重试")
	}
	j.recordProgress("profile_submit", "running", profileFieldNames(j.view.Prompt.Fields))
	j.view.State, j.view.Prompt, j.view.Message = "working", nil, "正在提交注册资料"
	return j.view, nil
}

func (q *loginQueue) cancelJob(id string) (<-chan struct{}, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, err := q.job(id)
	if err != nil {
		return nil, err
	}
	if !finished(j) {
		if j.cancel != nil {
			j.cancelled = true
			j.cancel()
		} else {
			q.finish(j, "cancelled", "任务已取消")
		}
	}
	return j.done, nil
}
