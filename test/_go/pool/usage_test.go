package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUsageSummaryAndPersistence(t *testing.T) {
	db := testState(t, t.TempDir())
	firstLatency, input, output, cached := int64(500), 100, 60, 25
	if err := db.appendUsage(requestRecord{
		At: time.Now().UTC(), KeyID: "key1", KeyName: "Friend", AccountID: "acct1", AccountName: "Account",
		Model: "test-model", Status: http.StatusOK, DurationMS: 2500, FirstTokenMS: &firstLatency,
		requestMetadata: requestMetadata{
			tokenUsage: tokenUsage{InputTokens: &input, OutputTokens: &output, CachedInputTokens: &cached},
			Routes:     []proxyRouteUse{{ID: "px-a", Name: "Proxy A", EgressIP: "203.0.113.10", Attempts: 2, Failures: 1}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.appendUsage(requestRecord{At: time.Now().UTC(), Status: http.StatusBadGateway, DurationMS: 500}); err != nil {
		t.Fatal(err)
	}
	// Cache counts without a comparable input-token total are shown, but must
	// not inflate the cache-hit-rate denominator or numerator.
	unknownInputCached := 7
	if err := db.appendUsage(requestRecord{
		At: time.Now().UTC(), Status: http.StatusOK,
		requestMetadata: requestMetadata{tokenUsage: tokenUsage{CachedInputTokens: &unknownInputCached}},
	}); err != nil {
		t.Fatal(err)
	}

	summary, recent, err := db.usageReport(t.Context(), time.Now().Add(-time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Requests != 3 || summary.SuccessRate != 2.0/3.0 {
		t.Fatalf("unexpected request/success summary: %+v", summary)
	}
	if summary.CachedTokenRate == nil || *summary.CachedTokenRate != 0.25 || summary.CacheReportedCount != 2 || summary.CachedInputTokens != 32 {
		t.Fatalf("unexpected cache summary: %+v", summary)
	}
	if summary.TokenRateSamples != 1 || summary.AverageTokenRate < 29.9 || summary.AverageTokenRate > 30.1 {
		t.Fatalf("unexpected stream token speed: %+v", summary)
	}
	if len(recent) != 1 || recent[0].CachedInputTokens == nil || *recent[0].CachedInputTokens != unknownInputCached {
		t.Fatalf("expected only newest record, got %+v", recent)
	}

	reloaded := testState(t, filepath.Dir(db.path))
	_, rows, err := reloaded.usageReport(t.Context(), time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[2].KeyName != "Friend" || rows[2].Routes[0].EgressIP != "203.0.113.10" {
		t.Fatalf("records did not persist: %+v", rows)
	}
	info, err := os.Stat(db.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("usage log permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestTokenUsagePreservesReportedZeroAndAliases(t *testing.T) {
	usage := parseTokenUsage(map[string]any{
		"prompt_tokens": json.Number("12"), "output_tokens": int64(3),
		"prompt_tokens_details": map[string]any{"cached_tokens": float64(0)},
	})
	if usage.CachedInputTokens == nil || *usage.CachedInputTokens != 0 {
		t.Fatal("reported zero cache count was lost")
	}
	response := usage.responseObject()
	if response["total_tokens"] != 15 || response["prompt_tokens_details"] == nil {
		t.Fatalf("unexpected public usage: %+v", response)
	}
}

func TestUsageMetadataDoesNotInventCacheAndDetectsFirstOutput(t *testing.T) {
	telemetry := newRequestTelemetry()
	telemetry.setUsage(parseTokenUsage(map[string]any{"inputTokens": float64(12), "outputTokens": float64(3)}))
	metadata := telemetry.snapshot()
	if metadata.CachedInputTokens != nil {
		t.Fatal("missing cache usage must remain unknown")
	}
	if !hasGeneratedOutput([]byte(`{"choices":[{"delta":{"content":"hello"}}]}`)) {
		t.Fatal("content chunk not detected")
	}
	if !hasGeneratedOutput([]byte(`{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`)) {
		t.Fatal("tool call chunk not detected")
	}
	if hasGeneratedOutput([]byte(`{"choices":[{"delta":{"content":""}}]}`)) {
		t.Fatal("empty stream chunk must not count as first output")
	}
}

func TestProxyTransportRecordsMaskedRouteAndRecentExit(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer proxy.Close()
	store := &ProxyStore{db: testState(t, t.TempDir())}
	id := "px-test"
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = append(cfg.Proxies, proxyRecord{ID: id, Name: "Proxy Test", URL: "http://user:password@" + proxy.Listener.Addr().String(), Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := putState(store.db, "", healthDoc, proxyHealthSnapshot{
		Direct:  proxyHealthResult{Status: "healthy", EgressIP: "198.51.100.3"},
		Proxies: []proxyHealthResult{{ID: id, Status: "healthy", EgressIP: "203.0.113.7"}},
	}); err != nil {
		t.Fatal(err)
	}
	telemetry := newRequestTelemetry()
	req := httptest.NewRequest(http.MethodGet, "http://example.invalid/path", nil)
	req = req.WithContext(context.WithValue(req.Context(), requestMetadataKey{}, telemetry))
	transport := newProxyPoolTransport(store).(*proxyPoolTransport)
	defer transport.CloseIdleConnections()
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	rows := telemetry.snapshot().Routes
	if len(rows) != 1 || rows[0].ID != id || rows[0].EgressIP != "203.0.113.7" || rows[0].Failures != 0 {
		t.Fatalf("proxy route telemetry missing: %+v", rows)
	}
	if rows[0].Address != "http://***@"+proxy.Listener.Addr().String() {
		t.Fatalf("proxy address is empty or contains authentication data: %q", rows[0].Address)
	}
}

func TestApplyRequestMetadata(t *testing.T) {
	var record requestRecord
	applyRequestMetadata(&record, `{"inputTokens":25,"outputTokens":10,"cachedInputTokens":7,"routes":[{"id":"direct","name":"direct"}]}`)
	if record.InputTokens == nil || *record.InputTokens != 25 || record.OutputTokens == nil || *record.OutputTokens != 10 || record.CachedInputTokens == nil || *record.CachedInputTokens != 7 || len(record.Routes) != 1 {
		t.Fatalf("metadata not applied: %+v", record)
	}
}

func TestUsageRetentionDeletesOnlyOldestRow(t *testing.T) {
	db := testState(t, t.TempDir())
	payload, err := json.Marshal(requestRecord{At: time.Now().UTC(), Status: 200})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE series(id) AS (VALUES(1) UNION ALL SELECT id+1 FROM series WHERE id < ?)
		INSERT INTO usage_records (id, payload) SELECT id, ? FROM series`, maxUsageRecords, payload); err != nil {
		t.Fatal(err)
	}
	if err := db.appendUsage(requestRecord{At: time.Now().UTC(), Status: 201}); err != nil {
		t.Fatal(err)
	}
	var count, oldest int
	if err := db.QueryRow(`SELECT COUNT(*), MIN(id) FROM usage_records`).Scan(&count, &oldest); err != nil || count != maxUsageRecords || oldest != 2 {
		t.Fatalf("unexpected usage retention: count=%d oldest=%d err=%v", count, oldest, err)
	}
	summary, rows, err := db.usageReport(t.Context(), time.Time{}, 1)
	if err != nil || len(rows) != 1 || rows[0].Status != 201 || summary.Requests != maxUsageRecords {
		t.Fatalf("unexpected retained usage: %+v, %v", summary, err)
	}
}

func TestUsageReportWindowIsIndependentOfCompletionOrder(t *testing.T) {
	db := testState(t, t.TempDir())
	since := time.Now().UTC()
	for _, at := range []time.Time{since, since.Add(time.Second), since.Add(-time.Second)} {
		if err := db.appendUsage(requestRecord{At: at, Status: http.StatusOK}); err != nil {
			t.Fatal(err)
		}
	}
	summary, rows, err := db.usageReport(t.Context(), since, 1)
	if err != nil || summary.Requests != 2 || len(rows) != 1 || !rows[0].At.Before(since) {
		t.Fatalf("unexpected summary or completion order: %+v, %+v, %v", summary, rows, err)
	}
	if _, err := db.Exec(`UPDATE usage_records SET payload = 'invalid' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.usageReport(t.Context(), since, 1); err == nil {
		t.Fatal("corrupt record outside the detail limit silently omitted from totals")
	}
}
