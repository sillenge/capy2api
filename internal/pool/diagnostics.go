package pool

import (
	"log/slog"
	"os"
	"sync"
	"time"
)

var diagnostics = slog.New(slog.NewJSONHandler(os.Stderr, nil))

// Only log known counters, internal IDs and timings. Never dump requests,
// credentials, model input, raw upstream errors or tool payloads.
func logEvent(event string, fields ...any) { diagnostics.Info(event, fields...) }

// A shared retry breaker never blocks an initial request. Those requests
// double as recovery probes; stale completions cannot reset a new outage.
type retryBreaker struct {
	mu       sync.Mutex
	failures map[string]time.Time
	until    time.Time
}

func (b *retryBreaker) open(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return now.Before(b.until)
}

func (b *retryBreaker) timeout(id string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(b.until) {
		return true
	}
	if !b.until.IsZero() {
		b.until = time.Time{}
		logEvent("retry_breaker_closed", "reason", "cooldown")
	}
	if b.failures == nil {
		b.failures = map[string]time.Time{}
	}
	for account, at := range b.failures {
		if now.Sub(at) > 90*time.Second {
			delete(b.failures, account)
		}
	}
	b.failures[id] = now
	if len(b.failures) < 3 {
		return false
	}
	clear(b.failures)
	b.until = now.Add(30 * time.Second)
	logEvent("retry_breaker_open", "until", b.until, "distinctAccounts", 3)
	return true
}
func (b *retryBreaker) success(started time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.until.IsZero() && started.After(b.until.Add(-30*time.Second)) {
		b.until = time.Time{}
		logEvent("retry_breaker_closed", "reason", "recovered")
	}
}
