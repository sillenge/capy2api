package pool

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type capyEvent struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Payload struct {
		Blocks []struct {
			Type, ToolName, ToolCallID, Text string
			Args                             map[string]any `json:"args"`
		} `json:"blocks"`
		Usage map[string]any `json:"usage"`
	} `json:"payload"`
}

type chatResult struct {
	text                string
	calls               []map[string]any
	usage               map[string]any
	servedModel, status string
}

func (a *accountServer) follow(ctx context.Context, jamID, model string, scope privateToolScope, cursor map[string]bool, sse *accountSSE) (chatResult, error) {
	start := time.Now()
	deadline := start.Add(a.timeout)
	emitted := ""
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return chatResult{}, ctx.Err()
		}
		events, _, err := a.capy.events(ctx, jamID, 300)
		if err != nil {
			return chatResult{}, err
		}
		jam, _, err := a.capy.getJam(ctx, jamID)
		if err != nil {
			return chatResult{}, err
		}
		fresh := make([]capyEvent, 0, len(events))
		for _, e := range events {
			if !cursor[e.ID] && e.ID != "" {
				fresh = append(fresh, e)
			}
		}
		collected := collectCapy(fresh)
		served := stringAt(jam, "servedModel", "modelId")
		if served == "" {
			served = stringAt(jam, "served_model", "model_id")
		}
		if a.strictModel && served != "" && served != model {
			return chatResult{}, fmt.Errorf("你选的 %s 实际跑成了 %s：这个模型在当前账号下没权限", model, served)
		}
		if sse != nil && collected.text != "" && strings.HasPrefix(collected.text, emitted) && len(collected.text) > len(emitted) {
			sse.chunk(map[string]any{"content": collected.text[len(emitted):]}, "")
			emitted = collected.text
		}
		for _, ev := range fresh {
			if ev.Kind != "assistant" {
				continue
			}
			var calls []map[string]any
			for _, b := range ev.Payload.Blocks {
				if b.Type != "tool_use" || b.ToolCallID == "" {
					continue
				}
				if b.ToolName == "message_user" {
					if text, _ := b.Args["text"].(string); strings.TrimSpace(text) != "" {
						return chatResult{text: strings.TrimSpace(text), usage: collected.usage, servedModel: served, status: "idle"}, nil
					}
					continue
				}
				if !isAllowedToolHandler(scope, b.ToolName) || a.hub.isUsed(b.ToolCallID) {
					continue
				}
				calls = append(calls, map[string]any{"toolCallId": b.ToolCallID, "toolName": b.ToolName, "args": b.Args})
			}
			if len(calls) > 0 {
				if scope.Parallel == false && len(calls) > 1 {
					calls = calls[:1]
				}
				if len(calls) > 16 {
					calls = calls[:16]
				}
				return chatResult{text: collected.text, calls: calls, usage: collected.usage, servedModel: served, status: "working"}, nil
			}
		}
		status, _ := jam["status"].(string)
		if (status == "idle" || status == "failed" || status == "waiting") && collected.text != "" {
			return chatResult{text: collected.text, usage: collected.usage, servedModel: served, status: status}, nil
		}
		delay := 400 * time.Millisecond
		if time.Until(deadline) < delay {
			delay = time.Until(deadline)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return chatResult{}, ctx.Err()
		case <-timer.C:
		}
		if sse != nil {
			sse.ping()
		}
	}
	return chatResult{text: emitted, status: "waiting"}, nil
}

func collectCapy(events []capyEvent) struct {
	text  string
	usage map[string]any
} {
	var texts []string
	var usage map[string]any
	for _, e := range events {
		if e.Kind != "assistant" {
			continue
		}
		if e.Payload.Usage != nil {
			usage = e.Payload.Usage
		}
		for _, b := range e.Payload.Blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				texts = append(texts, strings.TrimSpace(b.Text))
			}
		}
	}
	return struct {
		text  string
		usage map[string]any
	}{strings.Join(texts, "\n"), usage}
}

func eventCursorSet(events []capyEvent) map[string]bool {
	m := map[string]bool{}
	for _, e := range events {
		if e.ID != "" {
			m[e.ID] = true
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
