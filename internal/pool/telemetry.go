package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

const usageTrailer = "X-Capy-Request-Metadata"

type proxyRouteUse struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Address        string `json:"address,omitempty"`
	EgressIP       string `json:"egressIP,omitempty"`
	Attempts       int    `json:"attempts"`
	Failures       int    `json:"failures"`
	LatencyTotalMS int64  `json:"latencyTotalMs"`
}

type tokenUsage struct {
	InputTokens       *int `json:"inputTokens,omitempty"`
	OutputTokens      *int `json:"outputTokens,omitempty"`
	CachedInputTokens *int `json:"cachedInputTokens,omitempty"`
}

type attemptMetrics struct {
	WSConnectedMS *int64 `json:"wsConnectedMs,omitempty"`
	FirstEventMS  *int64 `json:"firstAssistantEventMs,omitempty"`
	CreateMS      int64  `json:"createJamMs"`
	PollCount     int    `json:"pollCount"`
	PollMS        int64  `json:"pollMs"`
	HTTPRequests  int    `json:"httpRequests"`
	HTTP429       int    `json:"http429"`
	HTTP5xx       int    `json:"http5xx"`
	FirstDeltaMS  int64  `json:"firstDeltaMs,omitempty"`
}

type requestMetadata struct {
	Metrics attemptMetrics `json:"metrics"`
	tokenUsage
	Routes []proxyRouteUse `json:"routes,omitempty"`
}

type requestMetadataKey struct{}

type requestTelemetry struct {
	mu       sync.Mutex
	metadata requestMetadata
	indexes  map[string]int
}

func newRequestTelemetry() *requestTelemetry {
	return &requestTelemetry{indexes: map[string]int{}}
}

func telemetryFromContext(ctx context.Context) *requestTelemetry {
	telemetry, _ := ctx.Value(requestMetadataKey{}).(*requestTelemetry)
	return telemetry
}

func (t *requestTelemetry) addRoute(route proxyRouteUse, failed bool, elapsed time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.metadata.Metrics.HTTPRequests++
	index, ok := t.indexes[route.ID]
	if !ok {
		if len(t.metadata.Routes) >= 32 {
			return
		}
		index = len(t.metadata.Routes)
		t.indexes[route.ID] = index
		t.metadata.Routes = append(t.metadata.Routes, route)
	}
	entry := &t.metadata.Routes[index]
	entry.Attempts++
	if failed {
		entry.Failures++
	}
	entry.LatencyTotalMS += elapsed.Milliseconds()
	if entry.EgressIP == "" {
		entry.EgressIP = route.EgressIP
	}
}

func (t *requestTelemetry) update(fn func(*attemptMetrics)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	fn(&t.metadata.Metrics)
}

func (t *requestTelemetry) setUsage(usage tokenUsage) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.metadata.tokenUsage = usage
	t.mu.Unlock()
}

func (t *requestTelemetry) snapshot() requestMetadata {
	if t == nil {
		return requestMetadata{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	copy := t.metadata
	copy.Routes = append([]proxyRouteUse(nil), t.metadata.Routes...)
	return copy
}

// Parse upstream aliases once for both the public response and private trailer.
func parseTokenUsage(raw map[string]any) tokenUsage {
	usage := tokenUsage{
		InputTokens:       usageNumber(raw, "inputTokens", "input_tokens", "prompt_tokens"),
		OutputTokens:      usageNumber(raw, "outputTokens", "output_tokens", "completion_tokens"),
		CachedInputTokens: usageNumber(raw, "cachedInputTokens", "cached_input_tokens", "cacheReadInputTokens", "cache_read_input_tokens", "cachedTokens", "cached_tokens", "cacheReadTokens", "cache_read_tokens"),
	}
	if usage.CachedInputTokens != nil {
		return usage
	}
	for _, key := range []string{"inputTokensDetails", "input_tokens_details", "promptTokensDetails", "prompt_tokens_details", "promptTokenDetails", "prompt_token_details"} {
		nested, ok := raw[key].(map[string]any)
		if !ok {
			continue
		}
		usage.CachedInputTokens = usageNumber(nested, "cachedTokens", "cached_tokens", "cacheReadTokens", "cache_read_tokens")
		if usage.CachedInputTokens != nil {
			break
		}
	}
	return usage
}

func usageNumber(raw map[string]any, names ...string) *int {
	var value int
	for _, name := range names {
		switch n := raw[name].(type) {
		case int:
			value = n
		case int64:
			value = int(n)
		case float64:
			value = int(n)
		case json.Number:
			v, err := n.Int64()
			if err != nil {
				continue
			}
			value = int(v)
		default:
			continue
		}
		return &value
	}
	return nil
}

func (u tokenUsage) responseObject() map[string]any {
	var input, output int
	if u.InputTokens != nil {
		input = *u.InputTokens
	}
	if u.OutputTokens != nil {
		output = *u.OutputTokens
	}
	result := map[string]any{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output}
	if u.CachedInputTokens != nil {
		result["prompt_tokens_details"] = map[string]int{"cached_tokens": *u.CachedInputTokens}
	}
	return result
}

// hasGeneratedOutput reports whether an OpenAI-compatible stream frame contains
// its first user-visible output chunk. This measures first-chunk latency, not
// tokenizer-level timing for an individual token.
func hasGeneratedOutput(payload []byte) bool {
	var frame struct {
		Choices []struct {
			Delta   map[string]json.RawMessage `json:"delta"`
			Message map[string]json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(payload, &frame) != nil {
		return false
	}
	for _, choice := range frame.Choices {
		for _, part := range []map[string]json.RawMessage{choice.Delta, choice.Message} {
			// The account streams reasoning before the answer on some models.
			for _, field := range []string{"content", "reasoning_content", "tool_calls"} {
				switch string(part[field]) {
				case "", "null", `""`, "[]":
					continue
				default:
					return true
				}
			}
		}
	}
	return false
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusCaptureWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func applyRequestMetadata(record *requestRecord, raw string) {
	if raw == "" {
		return
	}
	var metadata requestMetadata
	if json.Unmarshal([]byte(raw), &metadata) != nil {
		return
	}
	record.requestMetadata = metadata
}
