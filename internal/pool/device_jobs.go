package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"sync"
	"time"
)

type invocationJob struct {
	mu       sync.Mutex
	snapshot map[string]any
	done     chan struct{}
	cancel   context.CancelFunc
}

func (w *worker) startInvocation(parent context.Context, u *url.URL, raw []byte) (deviceResponse, error) {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return jsonResponse(400, map[string]any{"code": "Vm.InvalidRequest", "message": "Body is not a valid invocation request"}), nil
	}
	id, _ := body["invocationId"].(string)
	handler, _ := body["handler"].(string)
	if id == "" || handler == "" {
		return jsonResponse(200, map[string]any{"status": "succeeded", "result": map[string]any{"kind": "noop"}}), nil
	}
	w.mu.Lock()
	job := w.jobs[id]
	if job == nil {
		ctx, cancel := context.WithCancel(context.Background())
		job = &invocationJob{snapshot: map[string]any{"status": "running"}, done: make(chan struct{}), cancel: cancel}
		w.jobs[id] = job
		w.aborters[id] = cancel
		go w.executeJob(ctx, id, body, job)
	}
	w.mu.Unlock()
	wait := queryMillis(u, "wait", 0)
	if wait == 0 {
		wait = queryMillis(u, "hold", 0)
	}
	snap := w.waitSpecific(parent, job, time.Duration(wait)*time.Millisecond)
	return jsonResponse(200, snap), nil
}

func (w *worker) waitSpecific(ctx context.Context, j *invocationJob, d time.Duration) map[string]any {
	j.mu.Lock()
	snap := maps.Clone(j.snapshot)
	done := j.done
	j.mu.Unlock()
	if snap["status"] != "running" || d <= 0 {
		return snap
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return maps.Clone(j.snapshot)
}

func (w *worker) waitJob(ctx context.Context, id string, ms int) map[string]any {
	w.mu.Lock()
	j := w.jobs[id]
	w.mu.Unlock()
	if j == nil {
		return nil
	}
	return w.waitSpecific(ctx, j, time.Duration(ms)*time.Millisecond)
}

func (w *worker) cancelInvocation(id string) (deviceResponse, error) {
	w.mu.Lock()
	job := w.jobs[id]
	w.mu.Unlock()
	if job == nil {
		return jsonResponse(404, map[string]any{"status": 404, "body": map[string]any{"code": "Vm.UnknownInvocation", "message": "Unknown invocation id"}}), nil
	}
	job.mu.Lock()
	running := job.snapshot["status"] == "running"
	job.mu.Unlock()
	if running {
		job.cancel()
		w.mu.Lock()
		if cancel := w.aborters[id]; cancel != nil {
			cancel()
		}
		w.mu.Unlock()
		return jsonResponse(200, map[string]any{"status": "cancelled"}), nil
	}
	job.mu.Lock()
	snap := maps.Clone(job.snapshot)
	job.mu.Unlock()
	return jsonResponse(200, snap), nil
}

func (w *worker) executeJob(ctx context.Context, id string, body map[string]any, j *invocationJob) {
	defer func() { w.mu.Lock(); delete(w.aborters, id); w.mu.Unlock() }()
	result := w.runInvocation(ctx, body)
	j.mu.Lock()
	if ctx.Err() != nil {
		j.snapshot = map[string]any{"status": "cancelled"}
	} else {
		j.snapshot = map[string]any{"status": "succeeded", "result": result}
	}
	close(j.done)
	j.mu.Unlock()
	time.AfterFunc(180*time.Second, func() {
		w.mu.Lock()
		if w.jobs[id] == j {
			delete(w.jobs, id)
		}
		w.mu.Unlock()
	})
}

func (w *worker) runInvocation(ctx context.Context, body map[string]any) map[string]any {
	handler, _ := body["handler"].(string)
	params, _ := body["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	if handler == "bash_output" {
		id, _ := params["operationId"].(string)
		w.mu.Lock()
		j := w.jobs[id]
		w.mu.Unlock()
		if j != nil {
			j.mu.Lock()
			running := j.snapshot["status"] == "running"
			j.mu.Unlock()
			if running {
				return map[string]any{"kind": "output", "output": ""}
			}
		}
		return map[string]any{"kind": "not-running"}
	}
	if handler == "operation_kill" {
		id, _ := params["operationId"].(string)
		w.mu.Lock()
		j := w.jobs[id]
		cancel := w.aborters[id]
		w.mu.Unlock()
		if j != nil && cancel != nil {
			cancel()
			return map[string]any{"kind": "killed", "stop": map[string]any{"outcome": "confirmed"}}
		}
		return map[string]any{"kind": "killed", "stop": map[string]any{"outcome": "unknown", "reason": "operation not found"}}
	}
	if isForwardHandler(handler) {
		result := w.forward(ctx, body, handler, params)
		if result["forwarded"] == true {
			return shapeToolResult(handler, params, fmt.Sprint(result["text"]), result["isError"] == true)
		}
		return map[string]any{"kind": "failure", "isError": true, "message": result["failure"]}
	}
	return w.invokeDevice(ctx, handler, params)
}
