package pool

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const maxUsageRecords = 10000

type requestRecord struct {
	RequestID       string    `json:"requestId,omitempty"`
	ScheduleMS      int64     `json:"scheduleMs,omitempty"`
	AccountAttempts int       `json:"accountAttempts,omitempty"`
	RetryBlocked    bool      `json:"retryBlocked,omitempty"`
	At              time.Time `json:"at"`
	KeyID           string    `json:"keyId"`
	KeyName         string    `json:"keyName"`
	AccountID       string    `json:"accountId"`
	AccountName     string    `json:"accountName"`
	Model           string    `json:"model,omitempty"`
	Status          int       `json:"status"`
	DurationMS      int64     `json:"durationMs"`
	FirstTokenMS    *int64    `json:"firstTokenMs,omitempty"`
	FailureReason   string    `json:"failureReason,omitempty"`
	requestMetadata
}

func (db *stateDB) appendUsage(record requestRecord, attempts ...requestRecord) error {
	return db.write(func(tx *sql.Tx) error {
		if err := insertUsage(tx, record); err != nil {
			return err
		}
		if len(attempts) == 0 {
			attempts = []requestRecord{record}
		}
		for _, r := range attempts {
			if r.AccountID == "" {
				continue
			}
			u, err := loadAccountUsage(tx, r.AccountID)
			if err != nil {
				return err
			}
			u.add(r)
			if err := putState(tx, r.AccountID, accountUsageDoc, u); err != nil {
				return err
			}
		}
		return nil
	})
}

func insertUsage(tx *sql.Tx, record requestRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO usage_records(payload) VALUES (?)`, data); err != nil {
		return err
	}
	// The transaction pins both statements to the same connection. Only
	// retention removes rows, so the remaining IDs are consecutive.
	_, err = tx.Exec(`DELETE FROM usage_records WHERE id <= last_insert_rowid() - ?`, maxUsageRecords)
	return err
}

type usageSummary struct {
	Requests           int      `json:"requests"`
	SuccessRate        float64  `json:"successRate"`
	AverageDurationMS  int64    `json:"averageDurationMs"`
	AverageTokenRate   float64  `json:"averageTokenRate"`
	TokenRateSamples   int      `json:"tokenRateSamples"`
	InputTokens        int64    `json:"inputTokens"`
	OutputTokens       int64    `json:"outputTokens"`
	CachedInputTokens  int64    `json:"cachedInputTokens"`
	CachedTokenRate    *float64 `json:"cachedTokenRate,omitempty"`
	CacheReportedCount int      `json:"cacheReportedCount"`
}

// Read details and totals from the same SQLite snapshot. Requests can finish
// out of order, so the time window applies to totals, not to the detail limit.
func (db *stateDB) usageReport(ctx context.Context, since time.Time, limit, offset int) (usageSummary, []requestRecord, int, error) {
	rows, err := db.QueryContext(ctx, `SELECT payload FROM usage_records ORDER BY id DESC LIMIT ?`, maxUsageRecords)
	if err != nil {
		return usageSummary{}, nil, 0, err
	}
	defer rows.Close()
	recent := make([]requestRecord, 0, limit)
	var result usageSummary
	var success, duration int64
	var total int
	var rateTokens, rateDurationMS int64
	var cacheInputs, comparableCachedTokens int64
	var data sql.RawBytes
	var row requestRecord
	for rows.Next() {
		row = requestRecord{}
		if err := rows.Scan(&data); err != nil {
			return usageSummary{}, nil, 0, err
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return usageSummary{}, nil, 0, err
		}
		if total >= offset && len(recent) < limit {
			recent = append(recent, row)
		}
		total++
		if row.At.Before(since) {
			continue
		}
		result.Requests++
		if row.Status >= 200 && row.Status < 300 {
			success++
		}
		duration += row.DurationMS
		if row.InputTokens != nil {
			result.InputTokens += int64(*row.InputTokens)
		}
		if row.OutputTokens != nil {
			result.OutputTokens += int64(*row.OutputTokens)
			// End-to-end TPS includes time to first output and non-streaming requests.
			if row.DurationMS > 0 {
				rateTokens += int64(*row.OutputTokens)
				rateDurationMS += row.DurationMS
				result.TokenRateSamples++
			}
		}
		if row.CachedInputTokens != nil {
			result.CachedInputTokens += int64(*row.CachedInputTokens)
			result.CacheReportedCount++
		}
		if row.InputTokens != nil && row.CachedInputTokens != nil {
			cacheInputs += int64(*row.InputTokens)
			comparableCachedTokens += int64(*row.CachedInputTokens)
		}
	}
	if err := rows.Err(); err != nil {
		return usageSummary{}, nil, 0, err
	}
	if result.Requests > 0 {
		result.SuccessRate = float64(success) / float64(result.Requests)
		result.AverageDurationMS = duration / int64(result.Requests)
	}
	if result.TokenRateSamples > 0 {
		result.AverageTokenRate = float64(rateTokens) * 1000 / float64(rateDurationMS)
	}
	if cacheInputs > 0 {
		rate := float64(comparableCachedTokens) / float64(cacheInputs)
		result.CachedTokenRate = &rate
	}
	return result, recent, total, nil
}
