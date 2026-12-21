package pool

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"capy-proxy/internal/server"
)

const accountUsageDoc = "account-usage"
const failureLimit = 20

type accountUsage struct {
	Input    int64            `json:"inputTokens"`
	Output   int64            `json:"outputTokens"`
	Cached   int64            `json:"cachedInputTokens"`
	Failures int64            `json:"failures"`
	Recent   []accountFailure `json:"recent,omitempty"`
}

type accountFailure struct {
	At         time.Time `json:"at"`
	Model      string    `json:"model"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"durationMs"`
	Reason     string    `json:"reason"`
}

func loadAccountUsage(q stateQueries, id string) (accountUsage, error) {
	var u accountUsage
	err := readState(q, id, accountUsageDoc, &u)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return u, err
}

var failureReasons = map[int]string{
	400: "请求参数无效", 401: "账号认证失败", 403: "访问被拒绝", 409: "请求冲突",
	429: "请求受限或额度不足", 500: "服务内部错误", 502: "上游响应异常",
	503: "服务不可用", 504: "账号请求超时",
}

func (u *accountUsage) add(r requestRecord) {
	if r.InputTokens != nil {
		u.Input += int64(*r.InputTokens)
	}
	if r.OutputTokens != nil {
		u.Output += int64(*r.OutputTokens)
	}
	if r.CachedInputTokens != nil {
		u.Cached += int64(*r.CachedInputTokens)
	}
	if r.Status >= 200 && r.Status < 300 {
		return
	}
	u.Failures++
	reason := r.FailureReason
	if reason == "" {
		reason = failureReasons[r.Status]
		if reason == "" {
			reason = valueOr(http.StatusText(r.Status), "请求失败")
		}
	}
	u.Recent = append([]accountFailure{{r.At, r.Model, r.Status, r.DurationMS, reason}}, u.Recent...)
	if len(u.Recent) > failureLimit {
		u.Recent = u.Recent[:failureLimit]
	}
}

// Seed once from retained history. The marker and all counters commit together.
func seedAccountUsage(tx *sql.Tx) error {
	const marker = "account-usage-seeded"
	if ok, err := stateExists(tx, "", marker); err != nil || ok {
		return err
	}
	rows, err := tx.Query(`SELECT payload FROM usage_records ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	totals := map[string]*accountUsage{}
	for rows.Next() {
		var raw sql.RawBytes
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var r requestRecord
		if json.Unmarshal(raw, &r) != nil || r.AccountID == "" {
			continue
		}
		if totals[r.AccountID] == nil {
			totals[r.AccountID] = new(accountUsage)
		}
		totals[r.AccountID].add(r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, u := range totals {
		if err := putState(tx, id, accountUsageDoc, u); err != nil {
			return err
		}
	}
	return putState(tx, "", marker, true)
}

func (a *admin) accountFailures(w http.ResponseWriter, _ *http.Request, id string) error {
	u, err := loadAccountUsage(a.db, id)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, u)
	return nil
}
