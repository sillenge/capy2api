package pool

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type capyEvent struct {
	ID      string `json:"id"`
	Seq     *int64 `json:"seq"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Payload struct {
		Code       string `json:"code"`
		StopReason string `json:"stopReason"`
		Blocks     []struct {
			Type, ToolName, ToolCallID, Text string
			Args                             map[string]any `json:"args"`
		} `json:"blocks"`
		Usage map[string]any `json:"usage"`
	} `json:"payload"`
}

type chatResult struct {
	text                string
	calls               []map[string]any
	usage               tokenUsage
	servedModel, status string
}

func (a *accountServer) follow(ctx context.Context, jamID, model string, scope privateToolScope, cursor map[string]bool, sse *accountSSE) (chatResult, error) {
	if sse == nil {
		return a.pollJam(ctx, jamID, model, scope, cursor, nil, nil)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var live <-chan realtimeDelta
	if a.realtime {
		live = a.capy.streamJam(ctx, jamID)
	}
	// Polling owns model checks, tool breakpoints, final text and billing. Only
	// this goroutine writes SSE, even while a poll or WS read is blocked.
	type outcome struct {
		result chatResult
		err    error
	}
	started := time.Now()
	activity := &pollActivity{wake: make(chan struct{}, 1)}
	done := make(chan outcome, 1)
	progress := make(chan string)
	go func() {
		result, err := a.pollJam(ctx, jamID, model, scope, cursor, progress, activity)
		done <- outcome{result, err}
	}()
	// Wait for the first status check before forwarding speculative deltas.
	var deltas <-chan realtimeDelta
	for {
		select {
		case <-ctx.Done():
			return chatResult{}, ctx.Err()
		case out := <-done:
			return out.result, out.err
		case text := <-progress:
			deltas = live
			if live == nil {
				sse.snapshot(text)
			}
			sse.ping()
		case d, ok := <-deltas:
			if !ok {
				live, deltas = nil, nil
				activity.immediate()
				continue
			}
			if d.kind == "tool_ready" {
				activity.immediate()
				continue
			}
			if activity.last.Swap(time.Since(started).Milliseconds()+1) == 0 {
				telemetryFromContext(ctx).update(func(m *attemptMetrics) {
					if m.FirstDeltaMS == 0 {
						m.FirstDeltaMS = time.Since(started).Milliseconds()
					}
				})
			}
			switch d.kind {
			case "reasoning-delta":
				sse.chunk(map[string]any{"reasoning_content": d.text}, "")
			case "text-delta":
				sse.content(d.text)
			case "message_user", "message_final":
				sse.snapshot(d.text)
				if d.kind == "message_final" {
					activity.immediate()
				}
			}
		}
	}
}

type pollActivity struct {
	last atomic.Int64
	wake chan struct{}
}

func (p *pollActivity) immediate() {
	p.last.Store(0)
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func pollDelay(elapsed time.Duration, live, pendingTool bool) time.Duration {
	switch {
	case pendingTool:
		return 400 * time.Millisecond
	case live:
		return 3 * time.Second
	case elapsed < 2*time.Second:
		return 400 * time.Millisecond
	case elapsed < 5*time.Second:
		return 800 * time.Millisecond
	case elapsed < 15*time.Second:
		return 1500 * time.Millisecond
	default:
		return 2500 * time.Millisecond
	}
}

func (a *accountServer) pollJam(ctx context.Context, jamID, model string, scope privateToolScope, cursor map[string]bool, progress chan<- string, activity *pollActivity) (chatResult, error) {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	var emptySince time.Time
	started := time.Now()
	telemetry := telemetryFromContext(ctx)
	var wake <-chan struct{}
	if activity != nil {
		wake = activity.wake
	}
	for {
		if ctx.Err() != nil {
			return chatResult{}, ctx.Err()
		}
		// Read the state first. A failure can land between the two requests;
		// its committed error event is more specific than runStatus=failed.
		pollStart := time.Now()
		telemetry.update(func(m *attemptMetrics) { m.PollCount++ })
		jam, _, err := a.capy.getJam(ctx, jamID)
		if err != nil {
			telemetry.update(func(m *attemptMetrics) { m.PollMS += time.Since(pollStart).Milliseconds() })
			return chatResult{}, err
		}
		events, _, err := a.capy.events(ctx, jamID, 300)
		telemetry.update(func(m *attemptMetrics) { m.PollMS += time.Since(pollStart).Milliseconds() })
		if err != nil {
			return chatResult{}, err
		}
		status := jamStatus(jam)
		fresh := make([]capyEvent, 0, len(events))
		seen := map[string]bool{}
		pendingMessage := false
		for i, e := range events {
			key := e.cursorKey(i)
			if cursor[key] || seen[key] {
				continue
			}
			if e.Kind == "message" && e.State == "pending" {
				pendingMessage = true
			}
			if e.Kind == "error" {
				if e.Payload.Code == regionUnsupported {
					return chatResult{}, regionUnsupportedError()
				}
				return chatResult{}, fmt.Errorf("上游返回对话错误事件，请检查模型权限和账号状态")
			}
			if !e.committedAssistant() {
				continue
			}
			seen[key] = true
			fresh = append(fresh, e)
		}
		switch status {
		case "error", "failed", "cancelled", "canceled":
			return chatResult{}, fmt.Errorf("上游对话已终止（%s）", status)
		}
		if len(fresh) > 0 {
			telemetry.update(func(m *attemptMetrics) {
				if m.FirstEventMS == nil {
					elapsed := time.Since(started).Milliseconds()
					m.FirstEventMS = &elapsed
				}
			})
		}
		collected := collectCapy(fresh)
		served := stringAt(jam, "servedModel", "modelId")
		if served == "" {
			served = stringAt(jam, "served_model", "model_id")
		}
		if a.strictModel && served != "" && served != model {
			return chatResult{}, fmt.Errorf("你选的 %s 实际跑成了 %s：这个模型在当前账号下没权限", model, served)
		}
		if collected.final != "" {
			return chatResult{text: collected.final, usage: collected.usage, servedModel: served, status: "idle"}, nil
		}
		pendingTool := false
		for _, ev := range fresh {
			var calls []map[string]any
			for _, b := range ev.Payload.Blocks {
				if b.Type != "tool_use" {
					continue
				}
				if b.ToolName == "message_user" || b.ToolCallID == "" || !isAllowedToolHandler(scope, b.ToolName) || a.hub.isUsed(b.ToolCallID) {
					continue
				}
				// The device may register a pending invocation after the HTTP event.
				// Never issue a call that cannot be routed back to this jam.
				if rec := a.hub.find(b.ToolCallID); rec == nil || rec.jamID != jamID {
					pendingTool = true
					continue
				}
				calls = append(calls, map[string]any{"toolCallId": b.ToolCallID, "toolName": b.ToolName, "args": b.Args})
			}
			if len(calls) > 0 {
				limit := 16
				if !scope.Parallel {
					limit = 1
				}
				for _, omitted := range calls[min(len(calls), limit):] {
					a.hub.settle(omitted["toolCallId"].(string), map[string]any{"ok": false, "error": "超出本轮工具调用上限"})
				}
				calls = calls[:min(len(calls), limit)]
				return chatResult{text: collected.text, calls: calls, usage: collected.usage, servedModel: served, status: "working"}, nil
			}
		}
		// A newly queued message can remain pending while its jam is idle.
		terminal := (status == "idle" && !pendingMessage) || status == "waiting" || status == "done" || status == "complete" || status == "finished"
		if !pendingTool && collected.text != "" && (terminal || collected.stop) {
			return chatResult{text: collected.text, usage: collected.usage, servedModel: served, status: status}, nil
		}
		// REST status may become idle before the final event is visible.
		if terminal {
			if emptySince.IsZero() {
				emptySince = time.Now()
			}
			if time.Since(emptySince) >= 12*time.Second {
				if pendingTool {
					return chatResult{}, fmt.Errorf("上游工具调用未与设备任务匹配")
				}
				return chatResult{}, fmt.Errorf("上游对话已停止但未返回有效回答（%s）", status)
			}
		} else {
			emptySince = time.Time{}
		}
		if progress != nil {
			select {
			case progress <- collected.text:
			case <-ctx.Done():
				return chatResult{}, ctx.Err()
			}
		}
		elapsed := time.Since(started)
		live := false
		if activity != nil {
			last := activity.last.Load()
			live = last > 0 && elapsed.Milliseconds()-last < 3000
		}
		delay := pollDelay(elapsed, live, pendingTool || terminal)
		select {
		case <-ctx.Done():
			return chatResult{}, ctx.Err()
		case <-wake:
		case <-time.After(delay):
		}
	}
}

func jamStatus(jam map[string]any) string {
	return strings.ToLower(firstString(jam, "runStatus", "run_status", "status"))
}

func (e capyEvent) committedAssistant() bool {
	// Older device sessions omit state entirely.
	return e.Kind == "assistant" && (e.State == "" || e.State == "committed")
}

type assistantSummary struct {
	text, final string
	stop        bool
	usage       tokenUsage
}

func collectCapy(events []capyEvent) assistantSummary {
	var out assistantSummary
	for _, e := range events {
		if e.Payload.Usage != nil {
			step := parseTokenUsage(e.Payload.Usage)
			// Prompts are snapshots, generated tokens are per-step counts.
			if step.InputTokens != nil {
				out.usage.InputTokens = step.InputTokens
				out.usage.CachedInputTokens = step.CachedInputTokens
			}
			if step.OutputTokens != nil {
				if out.usage.OutputTokens == nil {
					out.usage.OutputTokens = new(int)
				}
				*out.usage.OutputTokens += *step.OutputTokens
			}
		}
		var text strings.Builder
		for _, b := range e.Payload.Blocks {
			if b.Type == "text" {
				text.WriteString(b.Text)
			}
			if b.Type == "tool_use" && b.ToolName == "message_user" {
				if state := firstString(b.Args, "state"); state == "" || state == "final" {
					if answer := strings.TrimSpace(firstString(b.Args, "text")); answer != "" {
						out.final = answer
					}
				}
			}
		}
		if strings.TrimSpace(text.String()) != "" {
			out.text = text.String()
		}
		out.stop = e.Payload.StopReason == "stop" || e.Payload.StopReason == "end_turn"
	}
	return out
}

// Prefer stable event identities. Older streams only provide a sequence
// number or an append-only list, so keep each namespace distinct.
func (e capyEvent) cursorKey(index int) string {
	if e.ID != "" {
		return "id:" + e.ID
	}
	if e.Seq != nil {
		return "seq:" + strconv.FormatInt(*e.Seq, 10)
	}
	return "index:" + strconv.Itoa(index)
}

func eventCursorSet(events []capyEvent) map[string]bool {
	m := map[string]bool{}
	for i, e := range events {
		if e.Kind != "assistant" || e.committedAssistant() {
			m[e.cursorKey(i)] = true
		}
	}
	return m
}

func messageText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var parts []string
		for _, c := range x {
			if m, ok := c.(map[string]any); ok {
				if s, ok := m["text"].(string); ok {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, "\n")
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func stringAt(m map[string]any, keys ...string) string {
	v := mapAt(m, keys...)
	s, _ := v.(string)
	return s
}
