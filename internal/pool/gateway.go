package pool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"capy-proxy/internal/server"
)

const bodyLimit = 8 << 20
const responseLimit = 32 << 20

type gatewayHandler struct {
	engine *Engine
	models modelCatalog
}

func secret(r *http.Request) string {
	value := r.Header.Get("Authorization")
	if len(value) > 7 && strings.EqualFold(value[:7], "Bearer ") {
		value = strings.TrimSpace(value[7:])
	}
	if value == "" {
		value = r.Header.Get("x-api-key")
	}
	return value
}

func (h *gatewayHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "authorization,content-type,x-api-key")
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(204)
		return
	}
	p, k, ok := h.authenticate(w, r)
	if !ok {
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /", "GET /v1", "GET /v1/":
		server.JSON(w, 200, map[string]any{"ok": true, "endpoints": []string{"/v1/models", "/v1/chat/completions", "/health"}})
	case "GET /health":
		w.Header().Set("Cache-Control", "no-store")
		server.JSON(w, 200, map[string]any{"ok": true, "mode": "pool", "ready": h.engine.hasReadyAccount(p, k), "defaultModel": h.models.defaultID})
	case "GET /v1/models", "GET /models":
		h.listModels(w, p, k)
	case "POST /v1/chat/completions", "POST /chat/completions":
		h.chat(w, r)
	default:
		server.OpenAIError(w, http.StatusNotFound, "此入口仅提供模型列表和对话接口", "invalid_request_error")
	}
}

func (h *gatewayHandler) authenticate(w http.ResponseWriter, r *http.Request) (*Pool, Key, bool) {
	p, err := h.engine.Store.Load()
	if err != nil {
		server.OpenAIError(w, 503, "号池配置暂时不可用", "server_error")
		return nil, Key{}, false
	}
	k, ok := p.authenticate(secret(r))
	if !ok {
		server.OpenAIError(w, 401, "访问密钥无效或已停用", "authentication_error")
		return nil, Key{}, false
	}
	return p, k, true
}

const warmingMessage = "正在唤醒冷池账号，请稍后重试"

func (h *gatewayHandler) reserve(w http.ResponseWriter, r *http.Request, p *Pool, k Key, body chatBody) *lease {
	deadline := time.Now().Add(warmWaitTimeout)
	e := h.engine
	for {
		var waiter *warmWaiter
		e.mu.Lock()
		lease, status, message, retry := e.acquireLocked(p, k, body)
		if message == warmingMessage && time.Now().Before(deadline) {
			waiter = e.enqueueLocked(p, k)
			if waiter == nil {
				status, message, retry = 429, "账号唤醒等待队列已满，请稍后重试", 1
			}
		}
		e.mu.Unlock()
		if waiter != nil {
			e.waitWarm(r.Context(), waiter, deadline)
			if r.Context().Err() != nil {
				return nil
			}
			var ok bool
			p, k, ok = h.authenticate(w, r)
			if !ok {
				return nil
			}
			continue
		}
		if status != 0 {
			logEvent("chat_rejected", "status", status, "warmWait", message == warmingMessage)
			if retry > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(retry))
			}
			kind := "invalid_request_error"
			if status == http.StatusTooManyRequests {
				kind = "rate_limit_error"
			} else if status >= 500 {
				kind = "server_error"
			}
			server.OpenAIError(w, status, message, kind)
			return nil
		}
		return lease
	}
}

func (h *gatewayHandler) listModels(w http.ResponseWriter, p *Pool, k Key) {
	// The catalog is local. Check scope without reserving chat capacity.
	if p.routing().count(k) != 0 {
		h.models.serve(w)
		return
	}
	server.OpenAIError(w, http.StatusServiceUnavailable, "此密钥范围内没有已启用的账号", "server_error")
}

func (h *gatewayHandler) chat(w http.ResponseWriter, r *http.Request) {
	var body chatBody
	var fields map[string]json.RawMessage
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			server.OpenAIError(w, 413, "请求体超过 8 MiB", "invalid_request_error")
		} else if r.Context().Err() == nil {
			server.OpenAIError(w, 400, "无法读取请求体", "invalid_request_error")
		}
		return
	}
	if err = json.Unmarshal(data, &fields); err != nil || fields == nil ||
		json.Unmarshal(fields["messages"], &body.Messages) != nil || body.Messages == nil {
		server.OpenAIError(w, 400, "请求须为包含 messages 数组的 JSON 对象", "invalid_request_error")
		return
	}
	// Recheck revocation after reading a potentially slow request body.
	p, k, ok := h.authenticate(w, r)
	if !ok {
		return
	}
	model := h.models.resolve(fields["model"])
	if !hasModelPrefix(model) {
		server.OpenAIError(w, 400, "请使用包含提供商前缀的完整模型 ID（provider/model）", "invalid_request_error")
		return
	}
	queued := time.Now()
	lease := h.reserve(w, r, p, k, body)
	if lease == nil {
		return
	}
	lease.queuedAt = queued
	h.forwardChat(w, r, lease, body, fields, model)
}

const timeoutRetries = 2

var errAccountTimeout = errors.New("账号会话超时")

type attemptWatchdog struct {
	timer   *time.Timer
	fired   atomic.Bool
	stopped atomic.Bool
}

func newAttemptWatchdog(timeout time.Duration, onTimeout func()) *attemptWatchdog {
	if timeout <= 0 {
		timeout = defaultResponseTimeout
	}
	watchdog := &attemptWatchdog{}
	watchdog.timer = time.AfterFunc(timeout, func() {
		if watchdog.stopped.Load() {
			return
		}
		watchdog.fired.Store(true)
		onTimeout()
	})
	return watchdog
}

func (w *attemptWatchdog) stop() {
	if w == nil {
		return
	}
	w.stopped.Store(true)
	w.timer.Stop()
}

func (w *attemptWatchdog) timedOut() bool { return w != nil && w.fired.Load() }

type attemptOutcome int

const (
	attemptComplete attemptOutcome = iota
	attemptTimeout
)

func (h *gatewayHandler) forwardChat(w http.ResponseWriter, r *http.Request, lease *lease, body chatBody, fields map[string]json.RawMessage, resolvedModel string) {
	requestStarted := lease.queuedAt
	if requestStarted.IsZero() {
		requestStarted = time.Now()
	}
	record := requestRecord{
		RequestID: randomHex(12), ScheduleMS: time.Since(requestStarted).Milliseconds(),
		At: requestStarted.UTC(), KeyID: lease.key.ID, KeyName: valueOr(lease.key.Name, lease.key.ID),
		AccountID: lease.state.ID, AccountName: valueOr(lease.accountName, lease.state.ID), Model: resolvedModel,
	}
	w.Header().Set("X-Capy-Request-ID", record.RequestID)
	var attempts []requestRecord
	attemptStarted := requestStarted
	capture := &statusCaptureWriter{ResponseWriter: w}
	w = capture
	defer func() {
		// SSE can report an upstream failure after sending HTTP 200.
		if record.Status == 0 {
			record.Status = capture.status
		}
		if record.Status == 0 {
			record.Status = http.StatusOK
		}
		record.DurationMS = time.Since(requestStarted).Milliseconds()
		// Usage is best effort; the response has already been sent.
		if len(attempts) > 0 {
			final := record
			final.At = attemptStarted.UTC()
			final.DurationMS = time.Since(attemptStarted).Milliseconds()
			attempts = append(attempts, final)
		}
		logEvent("chat", "requestId", record.RequestID, "scheduleMs", record.ScheduleMS,
			"durationMs", record.DurationMS, "firstTokenMs", record.FirstTokenMS, "status", record.Status,
			"accountAttempts", record.AccountAttempts, "retryBlocked", record.RetryBlocked)
		if err := h.engine.Store.db.appendUsage(record, attempts...); err != nil {
			logEvent("usage_write_failed", "requestId", record.RequestID)
		}
	}()
	// Release capacity before serial SQLite usage writes and diagnostics.
	defer lease.release()
	scope, scopeErr := prepareToolScope(fields["tools"], fields["tool_choice"], fields["parallel_tool_calls"])
	if scopeErr != nil {
		record.FailureReason = "客户端工具声明无效"
		kind := "invalid_request_error"
		if strings.HasPrefix(scopeErr.Error(), "tools 最多 ") {
			kind = "too_many_tools"
		}
		var failure apiError
		if errors.As(scopeErr, &failure) {
			server.OpenAIError(w, failure.status, failure.message, kind)
		} else {
			server.OpenAIError(w, 400, "客户端工具声明无效", kind)
		}
		return
	}
	// Always replace client-supplied private metadata before forwarding.
	metadata, _ := json.Marshal(preparePrompt(fields["messages"]))
	fields[privatePromptField] = metadata
	toolMetadata, _ := json.Marshal(scope)
	fields[privateToolScopeField] = toolMetadata
	model, _ := json.Marshal(resolvedModel)
	fields["model"] = model
	data, err := json.Marshal(fields)
	if err != nil {
		server.OpenAIError(w, 500, "无法编码账号请求", "server_error")
		return
	}
	excluded := map[string]bool{}
	failTimeout := func() {
		if capture.status != 0 && strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
			stream := accountSSE{w: w}
			stream.writeError(chatErrorPayload(http.StatusGatewayTimeout, "账号请求失败或超时", ""))
			return
		}
		server.OpenAIError(w, 504, "账号请求失败或超时", "server_error")
	}
	for attempt := 0; ; attempt++ {
		attemptStarted = time.Now()
		record.AccountAttempts = attempt + 1
		probe := h.engine.breaker.open(attemptStarted)
		outcome := h.forwardAttempt(w, r, lease, data, scope, &record, requestStarted)
		if outcome != attemptTimeout {
			if capture.status == 200 && record.Status < 400 && record.FailureReason == "" && r.Context().Err() == nil {
				h.engine.breaker.success(requestStarted)
			}
			return
		}
		excluded[lease.state.ID] = true
		record.FailureReason = "账号请求超时"
		record.Status = 504
		if r.Context().Err() != nil {
			return
		}
		blocked := h.engine.breaker.timeout(lease.state.ID, time.Now()) || probe
		record.RetryBlocked = blocked && attempt < timeoutRetries
		if attempt >= timeoutRetries || blocked {
			failTimeout()
			return
		}
		// A long first attempt may outlive an account move or key revocation.
		current, err := h.engine.Store.Load()
		if err != nil {
			failTimeout()
			return
		}
		key, ok := current.keysByHash[lease.key.Hash]
		if !ok || key.AccountID != lease.key.AccountID || key.Group != lease.key.Group {
			failTimeout()
			return
		}
		if status, _, _ := h.engine.switchAccount(lease, current, body, excluded); status != 0 {
			failTimeout()
			return
		}
		attempts = append(attempts, requestRecord{
			At: attemptStarted.UTC(), AccountID: record.AccountID, Model: resolvedModel,
			Status: 504, DurationMS: time.Since(attemptStarted).Milliseconds(), FailureReason: "账号请求超时，已切换账号",
		})
		record.FailureReason = ""
		record.Status = 0
		record.requestMetadata = requestMetadata{}
		record.AccountID = lease.state.ID
		record.AccountName = valueOr(lease.accountName, lease.state.ID)
	}
}

func isTimeoutError(ctx context.Context, err error) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (h *gatewayHandler) forwardAttempt(w http.ResponseWriter, r *http.Request, lease *lease, data []byte, scope privateToolScope, record *requestRecord, requestStarted time.Time) (outcome attemptOutcome) {
	started := time.Now()
	defer func() {
		logEvent("chat_attempt", "requestId", record.RequestID, "attempt", record.AccountAttempts,
			"account", record.AccountID, "timeout", outcome == attemptTimeout, "cancelled", r.Context().Err() != nil,
			"durationMs", time.Since(started).Milliseconds(), "metrics", record.Metrics)
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	watchdog := newAttemptWatchdog(h.engine.answerTimeout(), cancel)
	defer watchdog.stop()
	ctx = context.WithValue(ctx, socketContextKey{}, lease.state.Socket)
	// A separate authority per account prevents sharing pooled connections across sockets.
	upstream, err := http.NewRequestWithContext(ctx, r.Method, "http://"+lease.state.Epoch+r.URL.RequestURI(), bytes.NewReader(data))
	if err != nil {
		record.FailureReason = "无法构造账号请求"
		server.OpenAIError(w, 502, "无法构造账号请求", "server_error")
		return attemptComplete
	}
	upstream.Header.Set("X-Capy-Trace", record.RequestID)
	upstream.Header.Set("X-Capy-Attempt", strconv.Itoa(record.AccountAttempts))
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("Authorization", "Bearer "+lease.state.Secret)
	response, err := h.engine.transport.RoundTrip(upstream)
	if err != nil {
		// A timeout lowers the account's failure score instead of pausing it.
		if r.Context().Err() == nil && (isTimeoutError(ctx, err) || watchdog.timedOut()) {
			lease.timeout()
			return attemptTimeout
		}
		if r.Context().Err() == nil {
			lease.cooldown(502, "")
		}
		record.FailureReason = "账号服务连接失败"
		status := 502
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = 504
		}
		server.OpenAIError(w, status, "账号请求失败或超时", "server_error")
		return attemptComplete
	}
	defer response.Body.Close()
	defer func() { applyRequestMetadata(record, response.Trailer.Get(usageTrailer)) }()
	if response.StatusCode == http.StatusGatewayTimeout {
		// Read the small private error response so its diagnostic trailer survives.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		lease.timeout()
		return attemptTimeout
	}
	lease.cooldown(response.StatusCode, response.Header.Get("Retry-After"))
	for _, name := range []string{"Content-Type", "Retry-After"} {
		if v := response.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	observe := lease.responseInspector(record)
	if strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		w.WriteHeader(response.StatusCode)
		outputSeen := false
		inspect := func(frame []byte) error {
			if frame != nil && hasGeneratedOutput(frame) {
				outputSeen = true
				watchdog.stop()
				if record.FirstTokenMS == nil {
					now := time.Now()
					elapsed := now.Sub(requestStarted).Milliseconds()
					record.FirstTokenMS = &elapsed
					// Keep the user-visible total, but score only this attempt.
					if response.StatusCode == http.StatusOK {
						h.engine.mu.Lock()
						lease.state.latency.record(now.Sub(started), now)
						h.engine.mu.Unlock()
					}
				}
			}
			err := observe(frame)
			if errors.Is(err, errAccountTimeout) && outputSeen {
				// Once output has reached the client, expose the upstream timeout
				// instead of replaying content from another account.
				return nil
			}
			return err
		}
		if err := forwardSSE(w, response.Body, inspect, func(frame []byte) ([]byte, error) {
			return rewriteToolCallPayload(frame, scope)
		}); err != nil {
			if r.Context().Err() == nil {
				if errors.Is(err, errAccountTimeout) {
					return attemptTimeout
				}
				if !outputSeen && (watchdog.timedOut() || isTimeoutError(ctx, err)) {
					lease.timeout()
					return attemptTimeout
				}
			}
			var invalid *toolArgumentError
			if errors.As(err, &invalid) {
				record.FailureReason = "工具参数无效"
				record.Status = http.StatusBadGateway
				stream := accountSSE{w: w}
				stream.writeError(chatErrorPayload(record.Status, invalid.Error(), ""))
				return attemptComplete
			}
			if record.Status == 0 {
				record.Status = 502
				record.FailureReason = "流式响应中断或格式异常"
			}
			panic(http.ErrAbortHandler)
		}
		return attemptComplete
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	if err != nil {
		if r.Context().Err() == nil && (watchdog.timedOut() || isTimeoutError(ctx, err)) {
			lease.timeout()
			return attemptTimeout
		}
		record.FailureReason = "账号响应读取失败或过大"
		server.OpenAIError(w, 502, "账号响应读取失败或过大", "server_error")
		return attemptComplete
	}
	watchdog.stop()
	if len(payload) > responseLimit {
		record.FailureReason = "账号响应读取失败或过大"
		server.OpenAIError(w, 502, "账号响应读取失败或过大", "server_error")
		return attemptComplete
	}
	// For non-streaming errors the HTTP status already determined cooldown.
	// A missing or string error.code must not turn a 400 into a second 502.
	if response.StatusCode >= 400 {
		var failure struct {
			Error responseError `json:"error"`
		}
		if json.Unmarshal(payload, &failure) == nil {
			record.FailureReason = failure.Error.reason()
		}
		w.WriteHeader(response.StatusCode)
		w.Write(payload)
		return attemptComplete
	}
	if len(scope.HandlerTools) > 0 && json.Valid(payload) {
		payload, err = rewriteToolCallPayload(payload, scope)
		if err != nil {
			msg := "账号工具响应无法映射"
			record.FailureReason = msg
			var invalid *toolArgumentError
			if errors.As(err, &invalid) {
				msg = invalid.Error()
			}
			server.OpenAIError(w, 502, msg, "server_error")
			return attemptComplete
		}
	}
	if len(payload) > 0 && (strings.Contains(response.Header.Get("Content-Type"), "json") || json.Valid(payload)) {
		if err := observe(payload); err != nil {
			if errors.Is(err, errAccountTimeout) {
				return attemptTimeout
			}
			record.FailureReason = "账号响应格式或工具归属异常"
			server.OpenAIError(w, 502, "账号响应格式或工具归属异常", "server_error")
			return attemptComplete
		}
	}
	w.WriteHeader(response.StatusCode)
	w.Write(payload)
	return attemptComplete
}
