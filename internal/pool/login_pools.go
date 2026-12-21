package pool

type poolThreadView struct {
	ID        string            `json:"id"`
	AccountID string            `json:"accountId,omitempty"`
	Email     string            `json:"email,omitempty"`
	Name      string            `json:"name,omitempty"`
	State     string            `json:"state"`
	Message   string            `json:"message,omitempty"`
	Progress  loginProgressStep `json:"progress"`
}

func jobRunning(j *loginJob) bool {
	if finished(j) {
		return false
	}
	switch j.view.State {
	case "queued", "complete", "failed", "cancelled":
		return false
	default:
		return true
	}
}

func (q *loginQueue) poolOverview() map[string]any {
	loginLimit, registrationLimit := q.concurrencyLimits()
	q.mu.Lock()
	defer q.mu.Unlock()
	registration := map[string]any{"limit": registrationLimit, "running": 0, "queued": 0, "threads": []poolThreadView{}}
	login := map[string]any{"limit": loginLimit, "running": 0, "queued": 0, "threads": []poolThreadView{}}
	regThreads := []poolThreadView{}
	loginThreads := []poolThreadView{}
	for _, j := range q.jobs {
		if finished(j) || j.view.Method == browserTestMethod {
			continue
		}
		pool := jobPool(j)
		target, queuedKey, runningKey := login, "queued", "running"
		threads := &loginThreads
		if pool == "registration" {
			target, threads = registration, &regThreads
		}
		if j.view.State == "queued" {
			target[queuedKey] = target[queuedKey].(int) + 1
			continue
		}
		if !jobRunning(j) {
			continue
		}
		target[runningKey] = target[runningKey].(int) + 1
		*threads = append(*threads, poolThreadView{
			ID: j.view.ID, AccountID: j.view.AccountID, Email: j.view.Email, Name: j.view.Name,
			State: j.view.State, Message: j.view.Message, Progress: j.view.Progress,
		})
	}
	registration["threads"] = regThreads
	login["threads"] = loginThreads
	return map[string]any{"registration": registration, "login": login}
}

func (j *loginJob) lastLogText() string {
	historyLog := ""
	if n := len(j.history); n > 0 {
		step := j.history[n-1]
		historyLog = step.Label
		if step.Detail != "" {
			historyLog += " · " + step.Detail
		}
	}
	browserLog := ""
	if n := len(j.browserLog); n > 0 {
		browserLog = j.browserLog[n-1]
	}
	if historyLog != "" && browserLog != "" {
		at := j.history[len(j.history)-1].At
		if len(browserLog) >= len(at) && browserLog[:len(at)] > at {
			return browserLog
		}
		return historyLog
	}
	if historyLog != "" {
		return historyLog
	}
	if browserLog != "" {
		return browserLog
	}
	if j.view.Message != "" {
		return j.view.Message
	}
	return j.view.Progress.Label
}

func (q *loginQueue) accountLogs() map[string]map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[string]map[string]any{}
	for _, j := range q.jobs {
		if j.view.AccountID == "" {
			continue
		}
		out[j.view.AccountID] = map[string]any{
			"jobId": j.view.ID, "lastLog": boundedMessage(j.lastLogText(), ""), "jobState": j.view.State,
		}
	}
	return out
}
