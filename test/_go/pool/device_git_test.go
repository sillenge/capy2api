package pool

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceWorkspaceCaptureAndNextInvocation(t *testing.T) {
	w := &worker{root: t.TempDir(), epoch: "fixture", repos: map[string]map[string]any{}, jobs: map[string]*invocationJob{}, aborters: map[string]context.CancelFunc{}}
	dir := filepath.Join(w.root, "jam_test")
	request := func(path string, body any) map[string]any {
		t.Helper()
		done := make(chan deviceResponse, 1)
		go func() {
			response, _ := w.handleRequest(t.Context(), deviceRequest{Method: http.MethodPost, Path: path, Body: jsonBytes(body)})
			done <- response
		}()
		select {
		case response := <-done:
			var data map[string]any
			if response.Status != 200 || json.Unmarshal(response.Body, &data) != nil || data["status"] != "succeeded" {
				t.Fatalf("%s: %s", path, response.Body)
			}
			return data
		case <-time.After(3 * time.Second):
			t.Fatalf("device hung on %s", path)
			return nil
		}
	}
	invoke := func(handler string) map[string]any {
		return request("/v1/invocations?wait=0&hold=2000", map[string]any{"invocationId": handler, "handler": handler, "params": map[string]any{"root": dir}})["result"].(map[string]any)
	}
	if got := invoke("worktree_ensure"); got["created"] != true {
		t.Fatal(got)
	}
	snapshot := request("/v1/git/capture", map[string]any{"repos": []string{dir}})
	if snapshot["seq"] != float64(1) || len(snapshot["repos"].([]any)) != 1 {
		t.Fatal(snapshot)
	}
	if got := request("/v1/git/state", nil); got["seq"] != float64(1) {
		t.Fatal(got)
	}
	for _, name := range []string{"context_scan", "volume_trees", "volume_reconcile"} {
		if got := invoke(name); got["kind"] != name {
			t.Fatal(got)
		}
	}
}
