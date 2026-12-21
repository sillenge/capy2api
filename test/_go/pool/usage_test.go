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

	summary, recent, _, err := db.usageReport(t.Context(), time.Now().Add(-time.Hour), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Requests != 3 || summary.SuccessRate != 2.0/3.0 {
		t.Fatalf("unexpected request/success summary: %+v", summary)
	}
	if summary.CachedTokenRate == nil || *summary.CachedTokenRate != 0.25 || summary.CacheReportedCount != 2 || summary.CachedInputTokens != 32 {
		t.Fatalf("unexpected cache summary: %+v", summary)
	}
	if summary.TokenRateSamples != 1 || summary.AverageTokenRate != 24 {
		t.Fatalf("unexpected end-to-end token speed: %+v", summary)
	}
	if len(recent) != 1 || recent[0].CachedInputTokens == nil || *recent[0].CachedInputTokens != unknownInputCached {
		t.Fatalf("expected only newest record, got %+v", recent)
	}

	reloaded := testState(t, filepath.Dir(db.path))
	_, rows, _, err := reloaded.usageReport(t.Context(), time.Time{}, 10, 0)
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
	if !hasGeneratedOutput([]byte(`{"choices":[{"delta":{"content":null,"reasoning_content":"step"}}]}`)) {
		t.Fatal("reasoning chunk not detected")
	}
	for _, frame := range []string{
		`{"choices":[{"delta":{"role":"assistant","content":"","reasoning_content":null}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"","tool_calls":[]},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"completion_tokens":7}}`,
	} {
		if hasGeneratedOutput([]byte(frame)) {
			t.Fatalf("empty stream chunk must not count as first output: %s", frame)
		}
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
	summary, rows, _, err := db.usageReport(t.Context(), time.Time{}, 1, 0)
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
	summary, rows, _, err := db.usageReport(t.Context(), since, 1, 0)
	if err != nil || summary.Requests != 2 || len(rows) != 1 || !rows[0].At.Before(since) {
		t.Fatalf("unexpected summary or completion order: %+v, %+v, %v", summary, rows, err)
	}
	if _, err := db.Exec(`UPDATE usage_records SET payload = 'invalid' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := db.usageReport(t.Context(), since, 1, 0); err == nil {
		t.Fatal("corrupt record outside the detail limit silently omitted from totals")
	}
}

func TestUsagePaginationAndEndToEndRate(t *testing.T) {
	a := &admin{db: testState(t, t.TempDir())}
	now := time.Now().UTC()
	first, short, long := int64(300), 90, 150
	for _, row := range []requestRecord{
		{At: now.Add(-48 * time.Hour), KeyID: "old", DurationMS: 1000, requestMetadata: requestMetadata{tokenUsage: tokenUsage{OutputTokens: &long}}},
		{At: now, KeyID: "stream", DurationMS: 1000, FirstTokenMS: &first, requestMetadata: requestMetadata{tokenUsage: tokenUsage{OutputTokens: &short}}},
		{At: now, KeyID: "non-stream", DurationMS: 3000, requestMetadata: requestMetadata{tokenUsage: tokenUsage{OutputTokens: &long}}},
		{At: now, KeyID: "zero", requestMetadata: requestMetadata{tokenUsage: tokenUsage{OutputTokens: &long}}},
		{At: now, KeyID: "missing", DurationMS: 7000},
	} {
		if err := a.db.appendUsage(row); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		offset string
		want   []string
	}{
		{"0", []string{"missing", "zero"}}, {"2", []string{"non-stream", "stream"}},
		{"4", []string{"old"}}, {"6", nil},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/usage?limit=2&offset="+tc.offset, nil)
		if err := a.usage(w, r); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Summary  usageSummary
			Requests []requestRecord
			Total    int
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Total != 5 || got.Summary.Requests != 4 || got.Summary.TokenRateSamples != 2 || got.Summary.AverageTokenRate != 60 || len(got.Requests) != len(tc.want) {
			t.Fatalf("offset %s: %+v", tc.offset, got)
		}
		for i, key := range tc.want {
			if got.Requests[i].KeyID != key {
				t.Fatalf("offset %s row %d: want %q", tc.offset, i, key)
			}
		}
	}
	for _, offset := range []string{"-1", "10000", "bad"} {
		if a.usage(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/usage?offset="+offset, nil)) == nil {
			t.Errorf("accepted invalid offset %s", offset)
		}
	}
}

func TestAccountUsageHistoryAndRetention(t *testing.T) {
	dir := t.TempDir()
	db := testState(t, dir)
	if _, err := db.Exec(`DELETE FROM state_documents WHERE name='account-usage-seeded'; INSERT INTO usage_records(payload) VALUES ('{"accountId":"alice","status":200,"inputTokens":1200000,"outputTokens":35,"cachedInputTokens":900}')`); err != nil {
		t.Fatal(err)
	}
	db = testState(t, dir)
	for n := 1; n <= failureLimit+1; n++ {
		if err := db.appendUsage(requestRecord{AccountID: "alice", At: time.Now().UTC(), Status: 429, DurationMS: int64(n)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM usage_records`); err != nil {
		t.Fatal(err)
	}
	db = testState(t, dir)
	u, err := loadAccountUsage(db, "alice")
	if err != nil || u.Input != 1200000 || u.Output != 35 || u.Cached != 900 || u.Failures != failureLimit+1 || len(u.Recent) != failureLimit || u.Recent[0].DurationMS != failureLimit+1 || u.Recent[0].Reason == "" {
		t.Fatalf("usage after restart: %+v, %v", u, err)
	}
	if other, err := loadAccountUsage(db, "bob"); err != nil || other.Input != 0 || other.Failures != 0 {
		t.Fatalf("account isolation: %+v, %v", other, err)
	}
}
