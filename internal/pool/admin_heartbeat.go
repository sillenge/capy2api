package pool

import (
	"net/http"
	"time"

	"capy-proxy/internal/server"
)

// Manual tests share the scheduled probe slot, but never change routing,
// failure counters or the next scheduled check.
func (a *admin) testHeartbeat(w http.ResponseWriter, r *http.Request, id string) error {
	e := a.engine
	p, err := e.Store.Load()
	if err != nil {
		return err
	}
	account, err := accountRecord(p, id)
	if err != nil {
		return err
	}
	if !account.Enabled {
		return reject(409, "账号已停用，请先启用")
	}
	if gw := a.jobs.runtime.gateway; gw != nil {
		start := time.Now()
		healthy := gw.ProbeManaged(r.Context(), id)
		message := ""
		if !healthy {
			message = "Capy 会话检查失败，请检查账号登录和网络"
		}
		server.JSON(w, 200, map[string]any{"healthy": healthy, "message": message, "elapsedMs": time.Since(start).Milliseconds()})
		return nil
	}
	e.mu.Lock()
	s := e.states[id]
	if e.heartbeatClosed || s == nil || s.Revision != account.Revision || !s.Ready || s.Failed || s.Stopping {
		e.mu.Unlock()
		return reject(409, "账号设备尚未就绪，请稍后重试")
	}
	if e.heartbeatActive || e.initialProbes > 0 || s.heartbeat.inFlight {
		e.mu.Unlock()
		return reject(409, "正在执行心跳探测，请稍后重试")
	}
	generation := s.heartbeat.generation
	e.heartbeatActive = true
	s.heartbeat.inFlight = true
	e.heartbeatWG.Add(1)
	e.mu.Unlock()
	defer e.heartbeatWG.Done()
	start := time.Now()
	message := e.probeHeartbeat(r.Context(), s)
	elapsed := time.Since(start).Milliseconds()
	e.mu.Lock()
	s.heartbeat.inFlight = false
	e.heartbeatActive = false
	stale := e.states[id] != s || s.heartbeat.generation != generation || !s.Ready || s.Stopping || s.Failed
	e.mu.Unlock()
	if stale {
		return reject(409, "测试期间设备连接已变化，请重新测试")
	}
	server.JSON(w, 200, map[string]any{"healthy": message == "", "message": message, "elapsedMs": elapsed})
	return nil
}
