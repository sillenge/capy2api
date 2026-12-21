package pool

import (
	"bytes"
	"encoding/json"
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

func (r *runtime) snapshotStatus() runtimeStatus {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	accounts := make([]accountStatus, 0, len(r.pool.Accounts))
	for _, a := range r.pool.Accounts {
		row := accountStatus{ID: a.ID, Enabled: a.Enabled, Groups: strings.Join(a.Groups, ","), Concurrency: a.MaxConcurrency}
		if s := r.engine.states[a.ID]; s != nil {
			row.Running = len(s.children) > 0
			row.Ready = s.Ready && s.heartbeat.probed()
			row.Active, row.Error = s.Active, s.Error
			s.decayScore(time.Now())
			row.FailScore = s.failScore
			if s.Ready {
				switch {
				case s.heartbeat.checkedAt.IsZero():
					row.Heartbeat = "checking"
				case s.heartbeat.err != "":
					row.Heartbeat, row.Error = "unhealthy", s.heartbeat.err
				default:
					row.Heartbeat = "healthy"
				}
				if !s.heartbeat.checkedAt.IsZero() {
					row.HeartbeatCheckedAt = s.heartbeat.checkedAt.UTC().Format(time.RFC3339Nano)
				}
			}
			if !s.CooldownUntil.IsZero() {
				until := s.CooldownUntil.UTC()
				row.CooldownUntil = &until
			}
		}
		accounts = append(accounts, row)
	}
	return runtimeStatus{PID: os.Getpid(), ConfigurationError: r.configurationError, Host: r.host, Port: r.port, Accounts: accounts}
}

func (r *runtime) status() error {
	status := r.snapshotStatus()
	// A new wall-clock timestamp alone is not a change worth writing.
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	file := filepath.Join(r.options.Data, runtimeStatusName)
	if bytes.Equal(r.lastStatus, data) {
		info, err := os.Lstat(file)
		if err == nil && info.Mode().IsRegular() {
			return nil
		}
	}
	status.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := writePrivateJSON(file, status); err != nil {
		return err
	}
	r.lastStatus = data
	return nil
}
