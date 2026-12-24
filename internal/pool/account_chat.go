package pool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"capy-proxy/internal/server"
)

func (a *accountServer) chat(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	telemetry := newRequestTelemetry()
	r = r.WithContext(context.WithValue(r.Context(), requestMetadataKey{}, telemetry))
	// The gateway consumes this internal trailer after the full response body is
	// read. It contains counts and route metadata only, never prompts or tokens.
	w.Header().Add("Trailer", usageTrailer)
	defer func() {
		snapshot := telemetry.snapshot()
		if r.Context().Err() != nil {
			// A cancelled socket cannot deliver trailers to the gateway.
			accountEvent(event{Type: "chat_interrupted", RequestID: r.Header.Get("X-Capy-Trace"), Attempt: r.Header.Get("X-Capy-Attempt"), Metrics: snapshot.Metrics})
		}
		if encoded, err := json.Marshal(snapshot); err == nil {
			w.Header().Set(usageTrailer, string(encoded))
		}
	}()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		a.oaiError(w, 413, "请求体超过 8 MiB", "invalid_request_error")
		return
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(data, &body) != nil || body == nil {
		a.oaiError(w, 400, "请求体不是合法 JSON", "invalid_request_error")
		return
	}
	model := rawString(body["model"])
	if model == "" {
		a.oaiError(w, 400, "缺少 Go 解析后的模型名称", "invalid_request_error")
		return
	}
	var stream bool
	_ = json.Unmarshal(body["stream"], &stream)
	var includeUsage bool
	var streamOpts map[string]any
	_ = json.Unmarshal(body["stream_options"], &streamOpts)
	includeUsage, _ = streamOpts["include_usage"].(bool)
	id := "chatcmpl-" + randomHex(12)
	created := time.Now().Unix()
	var sse *accountSSE
	if stream {
		sse = newAccountSSE(w, id, created, model)
	}
	var msgs []map[string]any
	_ = json.Unmarshal(body["messages"], &msgs)
	var scope privateToolScope
	_ = json.Unmarshal(body[privateToolScopeField], &scope)
	// Backfill tool results into the exact jam that owns each tool call.
	var jamID string
	var backfills []map[string]any
	for _, msg := range msgs {
		if msg["role"] != "tool" {
			continue
		}
		callID, _ := msg["tool_call_id"].(string)
		rec := a.hub.find(callID)
		if rec == nil {
			continue
		}
		if jamID != "" && jamID != rec.jamID {
			a.replyError(w, sse, 400, "工具结果来自不同对话，请分别回填")
			return
		}
		jamID = rec.jamID
		backfills = append(backfills, msg)
	}
	var cursor map[string]bool
	if jamID != "" {
		events, _, e := a.capy.events(r.Context(), jamID, 300)
		if e != nil {
			a.replyError(w, sse, 502, e.Error())
			return
		}
		cursor = eventCursorSet(events)
		// Snapshot before unblocking the device: its reply may arrive immediately.
		a.mu.Lock()
		if _, supplied := body["tools"]; !supplied && scope.Choice.Mode == "auto" {
			scope = a.scopes[jamID]
		}
		a.scopes[jamID] = scope
		a.mu.Unlock()
		var outputs []string
		for _, msg := range backfills {
			text := messageText(msg["content"])
			id, _ := msg["tool_call_id"].(string)
			if !a.hub.settle(id, map[string]any{"ok": true, "text": text, "isError": msg["is_error"] == true}) {
				continue
			}
			outputs = append(outputs, valueOr(text, "(没有输出)"))
		}
		if len(outputs) == 0 {
			a.replyError(w, sse, 409, "工具调用已结束，请刷新对话")
			return
		}
		if err := a.resumeWaiting(r.Context(), jamID, model, outputs, cursor); err != nil {
			a.upstreamError(w, sse, err)
			return
		}
	} else {
		var prepared promptMetadata
		_ = json.Unmarshal(body[privatePromptField], &prepared)
		if prepared.Error != nil {
			a.replyError(w, sse, prepared.Error.Status, prepared.Error.Message)
			return
		}
		if prepared.Prompt == "" || prepared.Title == "" {
			a.replyError(w, sse, 500, "缺少 Go 生成的对话预处理结果")
			return
		}
		createStarted := time.Now()
		jamID, err = a.capy.createJam(r.Context(), prepared.Prompt, prepared.Title, model)
		telemetry.update(func(m *attemptMetrics) { m.CreateMS = time.Since(createStarted).Milliseconds() })
		if err != nil {
			a.upstreamError(w, sse, err)
			return
		}
		cursor = map[string]bool{}
		a.mu.Lock()
		a.scopes[jamID] = scope
		a.mu.Unlock()
	}
	result, err := a.follow(r.Context(), jamID, model, scope, cursor, sse)
	if len(result.calls) == 0 {
		// Only a tool breakpoint needs to retain the client's declarations.
		a.mu.Lock()
		delete(a.scopes, jamID)
		a.mu.Unlock()
	}
	if err != nil {
		a.upstreamError(w, sse, err)
		return
	}
	usage := result.usage
	telemetry.setUsage(usage)
	if len(result.calls) > 0 {
		calls := make([]any, 0, len(result.calls))
		for i, c := range result.calls {
			args, _ := json.Marshal(c["args"])
			toolName, _ := c["toolName"].(string)
			callID, _ := c["toolCallId"].(string)
			calls = append(calls, map[string]any{"id": callID, "type": "function", "function": map[string]any{"name": toolName, "arguments": string(args)}, "index": i})
		}
		if stream {
			sse.snapshot(result.text)
			sse.chunk(map[string]any{"tool_calls": calls}, "tool_calls")
			if includeUsage {
				sse.usage(usage)
			}
			sse.done()
			return
		}
		server.JSON(w, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": publicModelID(model), "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}, "finish_reason": "tool_calls"}}, "usage": usage.responseObject(), "capy": map[string]any{"jamId": jamID, "elapsedMs": time.Since(started).Milliseconds(), "mode": "client-tools"}})
		return
	}
	if scope.Choice.Mode == "required" {
		a.replyError(w, sse, 400, "tool_choice 要求这一轮必须调用工具，但模型只给出了文本回答。可以重试，或改用 tool_choice=auto。")
		return
	}
	if stream {
		// A final poll may be the first available text. Don't hold it behind
		// the archive round trip, including any tail buffered by the rewriter.
		sse.snapshot(result.text)
		sse.flushContent()
	}
	if a.archive && result.status != "waiting" {
		_ = a.capy.archive(r.Context(), jamID)
	}
	if stream {
		sse.chunk(map[string]any{}, "stop")
		if includeUsage {
			sse.usage(usage)
		}
		sse.done()
		return
	}
	server.JSON(w, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": publicModelID(model), "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": rewriteSelfName(result.text, model)}, "finish_reason": "stop"}}, "usage": usage.responseObject(), "capy": map[string]any{"jamId": jamID, "servedModel": publicModelID(result.servedModel), "mode": "client-tools", "elapsedMs": time.Since(started).Milliseconds()}})
}

func (a *accountServer) replyError(w http.ResponseWriter, s *accountSSE, status int, msg string) {
	a.writeChatError(w, s, status, msg, "")
}

func (a *accountServer) writeChatError(w http.ResponseWriter, s *accountSSE, status int, msg, upstreamCode string) {
	payload := chatErrorPayload(status, msg, upstreamCode)
	if s != nil {
		s.writeError(payload)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	server.JSON(w, status, payload)
}

func chatErrorPayload(status int, msg, upstreamCode string) map[string]any {
	kind := "upstream_error"
	if status == 400 {
		kind = "invalid_request_error"
	}
	detail := map[string]any{"message": rewriteSelfName(msg, ""), "type": kind, "code": status, "param": nil}
	if upstreamCode == regionUnsupported {
		detail["upstream_code"] = regionUnsupported
		detail["param"] = "model"
	}
	return map[string]any{"error": detail}
}

func (a *accountServer) upstreamError(w http.ResponseWriter, s *accountSSE, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		a.replyError(w, s, 504, "等待上游对话超时，未收到完整回答，请检查设备工作区和上游状态")
		return
	}
	var ce *capyError
	if errors.As(err, &ce) {
		status := ce.Status
		if status == 0 {
			status = 502
		}
		a.writeChatError(w, s, status, ce.Message, ce.Code)
		return
	}
	a.replyError(w, s, 502, err.Error())
}

// A running turn consumes the device result itself. Only send a follow-up
// when it stays parked and no new assistant event appeared in the interim.
func (a *accountServer) resumeWaiting(ctx context.Context, jamID, model string, outputs []string, cursor map[string]bool) error {
	for attempt := 0; attempt < 2; attempt++ {
		jam, _, err := a.capy.getJam(ctx, jamID)
		if err != nil || jamStatus(jam) != "waiting" {
			return err
		}
		if attempt == 0 {
			if err := sleepContext(ctx, 2500*time.Millisecond); err != nil {
				return err
			}
		}
	}
	events, _, err := a.capy.events(ctx, jamID, 300)
	if err != nil {
		return err
	}
	for i, ev := range events {
		if !cursor[ev.cursorKey(i)] && (ev.Kind == "assistant" || ev.Kind == "error") {
			return nil
		}
	}
	text := strings.Join(outputs, "\n\n")
	_, _, err = a.capy.sendMessage(ctx, jamID, text, model)
	return err
}
