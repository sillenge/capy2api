package pool

import (
	"database/sql"
	"encoding/json"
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
