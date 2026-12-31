package pool

import (
	"strings"
)

type duplicateLogin struct {
	Email  string `json:"email,omitempty"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

func normalizedEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func storedAccountEmail(db *stateDB, account Account) string {
	if account.Email != "" {
		return normalizedEmail(account.Email)
	}
	var auth struct{ Email string }
	if err := readState(db, account.ID, authDoc, &auth); err != nil {
		return ""
	}
	return normalizedEmail(auth.Email)
}

func duplicateReason(email string, pending bool) string {
	if pending {
		return "此邮箱已有登录任务"
	}
	return "此邮箱已导入"
}

// Native and grouped accounts share an inventory, including disabled accounts.
func (q *loginQueue) directEmails() map[string]bool {
	known := map[string]bool{}
	if gw := q.runtime.gateway; gw != nil {
		for _, row := range gw.ManagedStatus() {
			if email := normalizedEmail(row.Email); row.ManagedID == "" && email != "" {
				known[email] = true
			}
		}
	}
	return known
}

// enqueue creates the account record before any network login starts. The
// account stays disabled while its credentials are being obtained, so a
// failed login can remain visible and be retried from the account list.
// Batch imports skip already-known email addresses and return them to the UI;
// a single-account login keeps the stricter 409 behavior.
func (q *loginQueue) enqueue(inputs []loginInput, skipDuplicates bool) ([]jobView, []duplicateLogin, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.ctx.Err() != nil {
		return nil, nil, reject(503, "服务正在停止")
	}
	p, err := q.runtime.engine.Store.Load()
	if err != nil {
		return nil, nil, err
	}

	knownEmails := q.directEmails()
	for _, account := range p.Accounts {
		if email := storedAccountEmail(q.runtime.engine.Store.db, account); email != "" {
			knownEmails[email] = true
		}
	}
	pendingEmails := map[string]bool{}
	pending := 0
	for _, j := range q.jobs {
		if finished(j) {
			continue
		}
		pending++
		if j.browserSignup != nil {
			pendingEmails[normalizedEmail(j.browserSignup.Email)] = true
		} else if email := normalizedEmail(j.view.Email); email != "" && j.view.Method != browserTestMethod {
			pendingEmails[email] = true
		}
	}
	accepted := make([]loginInput, 0, len(inputs))
	skipped := make([]duplicateLogin, 0)
	batchEmails := map[string]bool{}
	for _, in := range inputs {
		// Re-login is intentionally allowed for the account it names. The
		// account lock and queue state still prevent two re-logins at once.
		if in.AccountID != "" || in.Cookie != nil {
			accepted = append(accepted, in)
			continue
		}
		email := normalizedEmail(in.Email)
		if email == "" {
			accepted = append(accepted, in)
			continue
		}
		duplicate := knownEmails[email] || pendingEmails[email] || batchEmails[email]
		if duplicate {
			if !skipDuplicates {
				if pendingEmails[email] {
					return nil, nil, reject(409, "此邮箱已有登录任务，请先完成或取消")
				}
				return nil, nil, reject(409, "此邮箱已导入，请勿重复添加")
			}
			skipped = append(skipped, duplicateLogin{Email: strings.TrimSpace(in.Email), Name: strings.TrimSpace(in.Name), Reason: duplicateReason(email, pendingEmails[email])})
			continue
		}
		batchEmails[email] = true
		accepted = append(accepted, in)
	}
	if pending+len(accepted) > loginCapacity {
		return nil, nil, reject(429, "队列最多容纳 100 个登录任务，请稍后导入")
	}

	staged := make([]*loginJob, 0, len(accepted))
	for _, in := range accepted {
		j, err := q.prepare(in, p)
		if err != nil {
			for _, job := range staged {
				job.lock.Close()
			}
			return nil, nil, err
		}
		staged = append(staged, j)
	}
	if err := q.stageAccounts(staged); err != nil {
		for _, job := range staged {
			job.lock.Close()
		}
		return nil, nil, err
	}
	for _, j := range staged {
		q.jobs = append(q.jobs, j)
		q.byID[j.view.ID] = j
	}
	q.pump()
	views := make([]jobView, 0, len(staged))
	for _, j := range staged {
		views = append(views, j.view)
	}
	return views, skipped, nil
}

func (q *loginQueue) stageAccounts(jobs []*loginJob) error {
	if len(jobs) == 0 {
		return nil
	}
	return q.runtime.engine.Store.Edit(func(p *Pool) error {
		for _, j := range jobs {
			if j.view.Existing {
				row, err := accountRecord(p, j.account.ID)
				if err != nil {
					return err
				}
				row.Enabled = false
				row.LoginStatus = accountLoginLogging
				row.LoginError = ""
				row.Revision++
				continue
			}
			j.account.Enabled = false
			j.account.Email = strings.TrimSpace(j.view.Email)
			j.account.LoginStatus = accountLoginLogging
			j.account.LoginError = ""
			p.Accounts = append(p.Accounts, j.account)
		}
		return nil
	})
}
