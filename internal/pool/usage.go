package pool

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const maxUsageRecords = 10000

type requestRecord struct {
	At           time.Time `json:"at"`
	KeyID        string    `json:"keyId"`
	KeyName      string    `json:"keyName"`
	AccountID    string    `json:"accountId"`
	AccountName  string    `json:"accountName"`
	Model        string    `json:"model,omitempty"`
	Status       int       `json:"status"`
	DurationMS   int64     `json:"durationMs"`
	FirstTokenMS *int64    `json:"firstTokenMs,omitempty"`
	requestMetadata
}

func (db *stateDB) appendUsage(record requestRecord) error {
	return db.write(func(tx *sql.Tx) error { return insertUsage(tx, record) })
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
func (db *stateDB) usageReport(ctx context.Context, since time.Time, limit int) (usageSummary, []requestRecord, error) {
	rows, err := db.QueryContext(ctx, `SELECT payload FROM usage_records ORDER BY id DESC LIMIT ?`, maxUsageRecords)
	if err != nil {
		return usageSummary{}, nil, err
	}
	defer rows.Close()
	recent := make([]requestRecord, 0, limit)
	var result usageSummary
	var success, duration int64
	var speedTotal float64
	var cacheInputs, comparableCachedTokens int64
	var data sql.RawBytes
	var row requestRecord
	for rows.Next() {
		row = requestRecord{}
		if err := rows.Scan(&data); err != nil {
			return usageSummary{}, nil, err
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return usageSummary{}, nil, err
		}
		if len(recent) < limit {
			recent = append(recent, row)
		}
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
			// Only streamed requests have a measurable first-output latency. A
			// non-stream response duration is not a valid token-generation rate.
			if row.FirstTokenMS != nil && row.DurationMS > *row.FirstTokenMS {
				seconds := float64(row.DurationMS-*row.FirstTokenMS) / 1000
				speedTotal += float64(*row.OutputTokens) / seconds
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
		return usageSummary{}, nil, err
	}
	if result.Requests > 0 {
		result.SuccessRate = float64(success) / float64(result.Requests)
		result.AverageDurationMS = duration / int64(result.Requests)
	}
	if result.TokenRateSamples > 0 {
		result.AverageTokenRate = speedTotal / float64(result.TokenRateSamples)
	}
	if cacheInputs > 0 {
		rate := float64(comparableCachedTokens) / float64(cacheInputs)
		result.CachedTokenRate = &rate
	}
	return result, recent, nil
}
