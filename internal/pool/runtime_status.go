package pool

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const runtimeStatusName = "pool-status.json"

type runtimeStatus struct {
	PID                int             `json:"pid"`
	UpdatedAt          string          `json:"updatedAt,omitempty"`
	ConfigurationError bool            `json:"configurationError"`
	Host               string          `json:"host"`
	Port               int             `json:"port"`
	Accounts           []accountStatus `json:"accounts"`
}

type accountStatus struct {
	ID                 string     `json:"id"`
	Enabled            bool       `json:"enabled"`
	Groups             string     `json:"groups"`
	Dormant            bool       `json:"dormant,omitempty"`
	Cold               bool       `json:"cold,omitempty"`
	Running            bool       `json:"running"`
	Ready              bool       `json:"ready"`
	Active             int        `json:"active"`
	Concurrency        int        `json:"concurrency"`
	CooldownUntil      *time.Time `json:"cooldownUntil"`
	FailScore          int        `json:"failScore,omitempty"`
	Error              string     `json:"error"`
	Heartbeat          string     `json:"heartbeat,omitempty"`
	HeartbeatCheckedAt string     `json:"heartbeatCheckedAt,omitempty"`
}

// Copy only live and standby activity while holding the scheduler lock. The
// full catalog, timestamp formatting and JSON encoding stay outside it.
type accountActivity struct {
	revision             int64
	cold, running, ready bool
	active, score        int
	cooldown, checked    time.Time
	err, heartbeatErr    string
}

type statusView struct {
	pool               *Pool
	configurationError bool
	activity           map[string]accountActivity
}

func (e *Engine) activitySnapshot() map[string]accountActivity {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	out := make(map[string]accountActivity, len(e.states)+len(e.cold))
	for id, slot := range e.cold {
		out[id] = accountActivity{revision: slot.revision, cold: true}
	}
	for id, s := range e.states {
		s.decayScore(now)
		out[id] = accountActivity{revision: s.Revision, running: len(s.children) > 0, ready: s.Ready && !s.Failed && !s.Stopping,
			active: s.Active, score: s.failScore, cooldown: s.CooldownUntil, checked: s.heartbeat.checkedAt,
			err: s.Error, heartbeatErr: s.heartbeat.err}
	}
	return out
}

func (r *runtime) snapshotStatus(activity map[string]accountActivity) runtimeStatus {
	accounts := make([]accountStatus, 0, len(r.pool.Accounts))
	for _, a := range r.pool.Accounts {
		s, exists := activity[a.ID]
		row := accountStatus{Cold: s.cold, Dormant: a.Enabled && !exists, ID: a.ID, Enabled: a.Enabled, Groups: strings.Join(a.Groups, ","), Concurrency: a.MaxConcurrency}
		if exists && !s.cold {
			row.Running = s.running
			row.Ready = s.ready && !s.checked.IsZero()
			row.Active, row.Error, row.FailScore = s.active, s.err, s.score
			if s.ready {
				switch {
				case s.checked.IsZero():
					row.Heartbeat = "checking"
				case s.heartbeatErr != "":
					row.Heartbeat, row.Error = "unhealthy", s.heartbeatErr
				default:
					row.Heartbeat = "healthy"
				}
				if !s.checked.IsZero() {
					row.HeartbeatCheckedAt = s.checked.UTC().Format(time.RFC3339Nano)
				}
			}
			if !s.cooldown.IsZero() {
				until := s.cooldown.UTC()
				row.CooldownUntil = &until
			}
		}
		accounts = append(accounts, row)
	}
	return runtimeStatus{PID: os.Getpid(), ConfigurationError: r.configurationError, Host: r.host, Port: r.port, Accounts: accounts}
}

func (r *runtime) status() error {
	file := filepath.Join(r.options.Data, runtimeStatusName)
	info, err := os.Lstat(file)
	exists := err == nil && info.Mode().IsRegular()
	view := statusView{r.pool, r.configurationError, r.engine.activitySnapshot()}
	if exists && len(r.lastStatus) != 0 && view.pool == r.lastView.pool && view.configurationError == r.lastView.configurationError && maps.Equal(view.activity, r.lastView.activity) {
		return nil
	}
	status := r.snapshotStatus(view.activity)
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	// Key-only edits replace the pool but don't change the public status file.
	if !exists || !bytes.Equal(r.lastStatus, data) {
		status.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writePrivateJSON(file, status); err != nil {
			return err
		}
		r.lastStatus = data
	}
	r.lastView = view
	return nil
}
