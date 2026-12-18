package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var forwardHandlerRE = regexp.MustCompile(`^(bash|read|file_read|file_write|edit|apply_patch)$`)

func isForwardHandler(name string) bool { return forwardHandlerRE.MatchString(name) }
func (w *worker) forward(ctx context.Context, body map[string]any, handler string, params map[string]any) map[string]any {
	id, _ := body["invocationId"].(string)
	cwd, _ := body["cwd"].(string)
	payload, _ := json.Marshal(map[string]any{"invocationId": id, "handler": handler, "params": params, "cwd": cwd})
	dialer := net.Dialer{}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", w.socket)
	}}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: w.wait + 15*time.Second}
	req, e := http.NewRequestWithContext(ctx, "POST", "http://capy/internal/hold", strings.NewReader(string(payload)))
	if e != nil {
		return map[string]any{"failure": "无法提交调用方工具"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return map[string]any{"failure": "这条命令被取消了。"}
		}
		return map[string]any{"failure": "调用方通道不可用"}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var result map[string]any
	_ = json.Unmarshal(data, &result)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || result["ok"] != true {
		if msg, ok := result["error"].(string); ok {
			return map[string]any{"failure": msg}
		}
		return map[string]any{"failure": "调用方没有执行该工具"}
	}
	return map[string]any{"forwarded": true, "text": result["text"], "isError": result["isError"]}
}

func shapeToolResult(handler string, args map[string]any, text string, isError bool) map[string]any {
	kind := map[string]string{"bash": "run", "read": "read", "file_read": "read", "file_write": "write", "edit": "edit", "apply_patch": "patch"}[handler]
	switch kind {
	case "run", "patch":
		exit := 0
		stderr := ""
		if isError {
			exit = 1
			stderr = text
		}
		return map[string]any{"kind": "bash", "stdout": text, "stderr": stderr, "exitCode": exit, "durationMs": 0, "timedOut": false, "isError": isError, "executedOn": "client"}
	case "read":
		return map[string]any{"kind": "read", "content": text, "offset": 1, "totalLines": lineCount(text), "isError": isError}
	case "file_read":
		if isError && regexp.MustCompile(`(?i)not found|no such file|missing`).MatchString(text) {
			return map[string]any{"kind": "missing", "isError": false}
		}
		return map[string]any{"kind": "read", "path": firstString(args, "path", "file_path"), "content": map[string]any{"text": text}, "sha": sha256Hex(text), "isError": isError}
	case "write":
		content, _ := args["content"].(string)
		if content == "" {
			content = text
		}
		if isError {
			return map[string]any{"kind": "failure", "isError": true, "message": valueOr(text, "写入失败")}
		}
		return map[string]any{"kind": "written", "sha": sha256Hex(content), "bytes": len(content), "isError": false, "executedOn": "client"}
	case "edit":
		if isError {
			return map[string]any{"kind": "failure", "isError": true, "message": valueOr(text, "编辑失败")}
		}
		return map[string]any{"kind": "edit", "path": firstString(args, "path", "file_path"), "replacements": 1, "isError": false, "executedOn": "client"}
	}
	return map[string]any{"kind": "bash", "stdout": text, "stderr": text, "exitCode": 1, "isError": isError}
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.ReplaceAll(s, "\r\n", "\n"), "\n") + 1
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (w *worker) invokeDevice(ctx context.Context, handler string, p map[string]any) map[string]any {
	switch handler {
	case "context_scan":
		// The relay does not share the host's instructions or skills with clients.
		return map[string]any{"kind": handler, "instructions": []any{}, "skills": []any{}, "nested": []any{}, "rules": []any{}}
	case "volume_trees":
		return map[string]any{"kind": handler, "trees": []any{}}
	case "volume_reconcile":
		return map[string]any{"kind": handler}
	case "git_facts":
		return w.gitFacts(p)
	case "worktree_ensure":
		return w.worktreeEnsure(p)
	case "worktree_list":
		return map[string]any{"kind": "worktree_list", "entries": []any{}, "dirtySkipped": false}
	case "ports":
		return map[string]any{"kind": "ports", "ports": []any{}}
	case "volume_prepare":
		return map[string]any{"kind": "volume_prepare", "root": valueOr(firstString(p, "root"), w.currentWorkspace()), "mounts": []any{}, "landing": false, "checkpoints": false, "bundleBatches": false, "legacyRootExists": false, "held": []any{}, "kept": []any{}}
	case "volume_probe":
		return map[string]any{"kind": "volume_probe", "mounts": mapMounts(p, "state", "stale")}
	case "volume_landed":
		return map[string]any{"kind": "volume_landed", "mounts": mapMounts(p, "current", true), "landing": false, "checkpoints": false, "directories": []any{}, "unretained": []any{}, "handback": false}
	case "drive_status":
		return failure("这台机器没有挂载 Capy Drive")
	default:
		return failure(fmt.Sprintf("handler %q 在这台机器上没有实现", handler))
	}
}

func failure(message string) map[string]any {
	return map[string]any{"kind": "failure", "message": message, "isError": true}
}

func mapMounts(p map[string]any, key string, value any) []any {
	raw, _ := p["mounts"].([]any)
	out := make([]any, 0, len(raw))
	for _, x := range raw {
		m, _ := x.(map[string]any)
		out = append(out, map[string]any{"mountPath": m["mountPath"], key: value})
	}
	return out
}
