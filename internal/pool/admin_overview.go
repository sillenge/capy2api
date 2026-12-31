package pool

import (
	"database/sql"
	"encoding/json"

	gwpool "capy-proxy/internal/gateway/pool"
)

// Deliberately project account data: no credentials or recent failure payloads
// belong in the periodically refreshed overview.
type accountOverview struct {
	ID                 string       `json:"id"`
	Name               string       `json:"name"`
	Email              string       `json:"email"`
	Enabled            bool         `json:"enabled"`
	Groups             []string     `json:"groups"`
	Group              string       `json:"group"`
	MaxConcurrency     int          `json:"maxConcurrency"`
	MailboxSaved       bool         `json:"mailboxSaved"`
	PasswordSaved      bool         `json:"passwordSaved"`
	Ready              bool         `json:"ready"`
	Active             int          `json:"active"`
	CooldownUntil      int64        `json:"cooldownUntil"`
	FailScore          int          `json:"failScore"`
	Error              string       `json:"error"`
	LoginStatus        string       `json:"loginStatus"`
	LoginError         string       `json:"loginError"`
	Heartbeat          string       `json:"heartbeat"`
	HeartbeatCheckedAt any          `json:"heartbeatCheckedAt"`
	Usage              accountUsage `json:"usage"`
	SignupPlaceholder  bool         `json:"signupPlaceholder"`
	Cold               *bool        `json:"cold,omitempty"`
	Dormant            *bool        `json:"dormant,omitempty"`
	JobID              any          `json:"jobId,omitempty"`
	LastLog            any          `json:"lastLog,omitempty"`
	JobState           any          `json:"jobState,omitempty"`
}

// Only report classified causes. LastErr may contain private upstream data.
func gatewayAccountHint(s gwpool.Snapshot) string {
	offline := s.LastKind == gwpool.FailureOffline.String()
	if s.Healthy {
		if offline && !s.DeviceKnown {
			return "上次对话时设备离线，冷却已结束。请确认绑定设备在线后重试"
		}
		return ""
	}
	var hint string
	switch {
	case s.AuthInvalid:
		return "凭据失效，请重新登录"
	case s.DeviceKnown && !s.DeviceOnline:
		hint = "设备隧道未连接，请检查绑定设备的连接状态"
	case offline:
		hint = "上游报告设备离线，请让该账号绑定的设备上线"
	case s.LastKind == gwpool.FailureRateLimit.String():
		hint = "上游限流，请稍后重试"
	default:
		hint = "网关暂不可用，请检查运行日志"
	}
	if s.BreakFor != "" {
		hint += " · 剩余冷却 " + s.BreakFor
	}
	return hint
}

func (a *admin) overviewAccounts(p *Pool) ([]accountOverview, error) {
	accounts := make([]accountOverview, len(p.Accounts))
	logs := a.jobs.accountLogs()
	activity := a.engine.activitySnapshot()
	for i, account := range p.Accounts {
		row := &accounts[i]
		*row = accountOverview{ID: account.ID, Name: valueOr(account.Name, account.ID), Email: account.Email,
			Enabled: account.Enabled, Groups: account.Groups, Group: account.Groups[0], MaxConcurrency: account.MaxConcurrency,
			Error: account.LoginError, LoginError: account.LoginError, LoginStatus: account.LoginStatus,
			Heartbeat: "pending", SignupPlaceholder: mayBePlaceholder(account)}
		if log := logs[account.ID]; log != nil {
			row.JobID, row.LastLog, row.JobState = log["jobId"], log["lastLog"], log["jobState"]
		}
		s, exists := activity[account.ID]
		if !exists || s.cold {
			if account.Enabled {
				cold := s.cold && s.revision == account.Revision
				dormant := !cold
				row.Cold, row.Dormant = &cold, &dormant
			}
			continue
		}
		if s.revision != account.Revision {
			continue
		}
		row.Active, row.Error, row.FailScore = s.active, s.err, s.score
		if !s.cooldown.IsZero() {
			row.CooldownUntil = s.cooldown.UnixMilli()
		}
		if s.ready {
			row.Heartbeat = "checking"
			if !s.checked.IsZero() {
				row.Ready = account.Enabled
				row.HeartbeatCheckedAt = timestamp(s.checked)
				row.Heartbeat = "healthy"
				if s.heartbeatErr != "" {
					row.Heartbeat, row.Error = "unhealthy", s.heartbeatErr
				}
			}
		}
	}
	if gw := a.jobs.runtime.gateway; gw != nil {
		for i := range accounts {
			row := &accounts[i]
			row.Dormant, row.Cold = nil, nil
			if row.Enabled {
				row.Heartbeat = "unhealthy"
				row.Error = "未加入网关：请检查登录凭据或重复账号"
			}
		}
		for _, snap := range gw.ManagedStatus() {
			i, ok := p.routing().position[snap.ManagedID]
			if !ok {
				continue
			}
			row := &accounts[i]
			row.Ready = row.Enabled && snap.Healthy
			row.Active, row.FailScore, row.Error = snap.InFlight, snap.Fails, gatewayAccountHint(snap)
			if row.Ready {
				row.Heartbeat = "healthy"
			} else {
				row.Heartbeat = "unhealthy"
			}
		}
	}
	if len(accounts) == 0 {
		return accounts, nil
	}
	// One consistent SQLite read, not four or five round trips per account.
	rows, err := a.db.Query(`SELECT scope, name, payload FROM state_documents
		WHERE scope <> '' AND name IN (?, ?, ?)`, authDoc, mailboxDoc, accountUsageDoc)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	index := p.routing().position
	var id, name string
	var raw sql.RawBytes
	for rows.Next() {
		if err := rows.Scan(&id, &name, &raw); err != nil {
			return nil, err
		}
		i, ok := index[id]
		if !ok {
			continue
		}
		row := &accounts[i]
		switch name {
		case authDoc:
			row.SignupPlaceholder = false
			var auth struct{ Email string }
			if json.Unmarshal(raw, &auth) == nil && auth.Email != "" {
				row.Email = auth.Email
			}
		case mailboxDoc:
			row.MailboxSaved = true
			var record sealedMailbox
			var fields accountPasswordFields
			if json.Unmarshal(raw, &record) == nil && a.db.openMailbox(id, name, record, &fields) == nil {
				row.PasswordSaved = fields.AccountPassword != "" || fields.MailboxPassword != ""
			}
		case accountUsageDoc:
			if err := json.Unmarshal(raw, &row.Usage); err != nil {
				return nil, err
			}
			row.Usage.Recent = nil
		}
	}
	return accounts, rows.Err()
}
