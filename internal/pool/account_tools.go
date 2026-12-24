package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"capy-proxy/internal/server"
)

const toolWaitTimeout = 300 * time.Second

type accountToolRecord struct {
	invocationID, toolCallID, jamID string
	result                          chan map[string]any
}

type accountToolHub struct {
	mu                   sync.Mutex
	byInvocation, byTool map[string]*accountToolRecord
	used                 map[string]bool
}

func newAccountToolHub() *accountToolHub {
	return &accountToolHub{byInvocation: map[string]*accountToolRecord{}, byTool: map[string]*accountToolRecord{}, used: map[string]bool{}}
}

func (h *accountToolHub) hold(ctx context.Context, rec *accountToolRecord) map[string]any {
	rec.result = make(chan map[string]any, 1)
	h.mu.Lock()
	if h.byInvocation[rec.invocationID] != nil || h.byTool[rec.toolCallID] != nil || h.used[rec.toolCallID] {
		h.mu.Unlock()
		return map[string]any{"ok": false, "error": "该工具已在处理或已经结束"}
	}
	h.byInvocation[rec.invocationID] = rec
	if rec.toolCallID != "" {
		h.byTool[rec.toolCallID] = rec
	}
	h.mu.Unlock()
	select {
	case result := <-rec.result:
		return result
	case <-ctx.Done():
		h.drop(rec.invocationID)
		return map[string]any{"ok": false, "error": "设备端连接已断开"}
	case <-time.After(toolWaitTimeout):
		h.drop(rec.invocationID)
		return map[string]any{"ok": false, "error": "调用方没有在时限内执行该工具"}
	}
}

func (h *accountToolHub) find(id string) *accountToolRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.byTool[id]
}

func (h *accountToolHub) isUsed(id string) bool { h.mu.Lock(); defer h.mu.Unlock(); return h.used[id] }
func (h *accountToolHub) settle(id string, value map[string]any) bool {
	h.mu.Lock()
	rec := h.byTool[id]
	if rec != nil {
		delete(h.byInvocation, rec.invocationID)
		delete(h.byTool, id)
		h.used[id] = true
	}
	h.mu.Unlock()
	if rec == nil {
		return false
	}
	select {
	case rec.result <- value:
	default:
	}
	return true
}

func (h *accountToolHub) drop(id string) {
	h.mu.Lock()
	rec := h.byInvocation[id]
	if rec != nil {
		delete(h.byInvocation, id)
		if rec.toolCallID != "" {
			delete(h.byTool, rec.toolCallID)
			h.used[rec.toolCallID] = true
		}
	}
	h.mu.Unlock()
	if rec != nil {
		select {
		case rec.result <- map[string]any{"ok": false, "error": "设备端连接已断开"}:
		default:
		}
	}
}

func (a *accountServer) holdHandler(w http.ResponseWriter, r *http.Request) {
	var p struct {
		InvocationID, Handler, Cwd string
		Params                     map[string]any `json:"params"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p) != nil || p.InvocationID == "" {
		http.Error(w, `{"ok":false,"error":"bad request"}`, 400)
		return
	}
	jamID := regexp.MustCompile(`jam_[0-9A-Za-z]+`).FindString(p.Cwd)
	if jamID == "" {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "未匹配调用方工具，服务器不执行此操作"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	// A device request can arrive before the matching event has committed.
	var callID string
	for attempt := 0; attempt < 5 && callID == ""; attempt++ {
		if attempt > 0 && sleepContext(ctx, 200*time.Millisecond) != nil {
			break
		}
		events, _, err := a.capy.events(ctx, jamID, 300)
		if err != nil {
			break
		}
		for i := len(events) - 1; i >= 0 && callID == ""; i-- {
			ev := events[i]
			if !ev.committedAssistant() {
				continue
			}
			for _, b := range ev.Payload.Blocks {
				if b.Type != "tool_use" || b.ToolCallID == "" || b.ToolName != p.Handler || a.hub.find(b.ToolCallID) != nil || a.hub.isUsed(b.ToolCallID) {
					continue
				}
				want, _ := b.Args["command"].(string)
				got, _ := p.Params["command"].(string)
				if got != "" && want != "" && !strings.Contains(got, want) {
					continue
				}
				callID = b.ToolCallID
				break
			}
		}
	}
	if callID == "" {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "未匹配调用方工具，服务器不执行此操作"})
		return
	}
	a.mu.Lock()
	scope, ok := a.scopes[jamID]
	a.mu.Unlock()
	if !ok {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "会话上下文已失效，服务器不执行此操作"})
		return
	}
	if scope.Choice.Mode == "none" {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "本轮 tool_choice=none，不允许调用工具。请直接用文本回答，不要执行命令。"})
		return
	}
	if len(scope.Tools) == 0 {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "调用方这次请求没有声明任何工具，命令不会在服务端执行。"})
		return
	}
	if !isAllowedToolHandler(scope, p.Handler) {
		server.JSON(w, 200, map[string]any{"ok": false, "error": "调用方没有声明能承接此工具的工具，这条没有执行。"})
		return
	}
	rec := &accountToolRecord{invocationID: p.InvocationID, toolCallID: callID, jamID: jamID}
	result := a.hub.hold(r.Context(), rec)
	server.JSON(w, 200, result)
}
