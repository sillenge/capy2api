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
		if encoded, err := json.Marshal(telemetry.snapshot()); err == nil {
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
	var outputs []string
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
			continue
		}
		jamID = rec.jamID
		text := messageText(msg["content"])
		a.hub.settle(callID, map[string]any{"ok": true, "text": text, "isError": msg["is_error"] == true})
		if strings.TrimSpace(text) == "" {
			text = "(没有输出)"
		}
		outputs = append(outputs, text)
	}
	var cursor map[string]bool
	var nudge string
	if jamID != "" {
		events, _, e := a.capy.events(r.Context(), jamID, 300)
		if e != nil {
			a.replyError(w, sse, 502, e.Error())
			return
		}
		cursor = eventCursorSet(events)
		nudge = "【工具结果】命令已经在调用方自己的电脑上执行完毕，输出如下：\n```\n" + strings.Join(outputs, "\n\n") + "\n```\n请基于这个输出继续。如果任务已经完成，直接用 message_user 给出最终回答。"
		if _, _, e = a.capy.sendMessage(r.Context(), jamID, nudge, model); e != nil {
			a.replyError(w, sse, 502, e.Error())
			return
		}
		a.mu.Lock()
		if scope.Choice.Mode == "" {
			scope = a.scopes[jamID]
		}
		a.scopes[jamID] = scope
		a.mu.Unlock()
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
		jamID, err = a.capy.createJam(r.Context(), prepared.Prompt, prepared.Title, model)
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
	if err != nil {
		a.upstreamError(w, sse, err)
		return
	}
	usage := parseTokenUsage(result.usage)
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
			sse.chunk(map[string]any{"tool_calls": calls}, "tool_calls")
			if includeUsage {
				sse.usage(usage)
			}
			sse.done()
			return
		}
		server.JSON(w, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}, "finish_reason": "tool_calls"}}, "usage": usage.responseObject(), "capy": map[string]any{"jamId": jamID, "elapsedMs": time.Since(started).Milliseconds(), "mode": "client-tools"}})
		return
	}
	if scope.Choice.Mode == "required" {
		a.replyError(w, sse, 400, "tool_choice 要求这一轮必须调用工具，但模型只给出了文本回答。可以重试，或改用 tool_choice=auto。")
		return
	}
	if result.text == "" {
		if nudge != "" {
			result.text = "（模型没有继续推理，下面是调用方执行命令的输出）\n" + nudge
		} else if result.status == "waiting" {
			result.text = "（命令仍在调用方电脑上执行，稍后重试可继续）"
		} else {
			result.text = "（模型没有返回文本）"
		}
	}
	if a.archive && result.status != "waiting" {
		_ = a.capy.archive(r.Context(), jamID)
	}
	if stream {
		sse.chunk(map[string]any{"content": result.text}, "")
		if includeUsage {
			sse.usage(usage)
		}
		sse.chunk(map[string]any{}, "stop")
		sse.done()
		return
	}
	server.JSON(w, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": result.text}, "finish_reason": "stop"}}, "usage": usage.responseObject(), "capy": map[string]any{"jamId": jamID, "servedModel": result.servedModel, "mode": "client-tools", "elapsedMs": time.Since(started).Milliseconds()}})
}

func (a *accountServer) replyError(w http.ResponseWriter, s *accountSSE, status int, msg string) {
	if s != nil {
		s.error(status, msg)
		return
	}
	kind := "upstream_error"
	if status == 400 {
		kind = "invalid_request_error"
	}
	a.oaiError(w, status, msg, kind)
}

func (a *accountServer) upstreamError(w http.ResponseWriter, s *accountSSE, err error) {
	var ce *capyError
	if errors.As(err, &ce) {
		status := ce.Status
		if status == 0 {
			status = 502
		}
		a.replyError(w, s, status, ce.Message)
		return
	}
	a.replyError(w, s, 502, err.Error())
}
