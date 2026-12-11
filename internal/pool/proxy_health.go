package pool

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const proxyEgressCheckURL = "https://api.ipify.org"

type proxyHealthResult struct {
	ID        string    `json:"id,omitempty"`
	Status    string    `json:"status"`
	EgressIP  string    `json:"egressIP,omitempty"`
	LatencyMS int64     `json:"latencyMs,omitempty"`
	CheckedAt time.Time `json:"checkedAt,omitempty"`
	Error     string    `json:"error,omitempty"`
}
type proxyHealthSnapshot struct {
	Running   bool                `json:"running"`
	UpdatedAt time.Time           `json:"updatedAt,omitempty"`
	Direct    proxyHealthResult   `json:"direct"`
	Proxies   []proxyHealthResult `json:"proxies"`
}
type proxyHealthManager struct {
	mu       sync.RWMutex
	wg       sync.WaitGroup
	closed   bool
	ctx      context.Context
	store    *ProxyStore
	checkURL string
	state    proxyHealthSnapshot
}

func newProxyHealthManager(ctx context.Context, store *ProxyStore) *proxyHealthManager {
	manager := &proxyHealthManager{ctx: ctx, store: store, checkURL: proxyEgressCheckURL,
		state: proxyHealthSnapshot{Direct: proxyHealthResult{Status: "unknown"}, Proxies: []proxyHealthResult{}}}
	var saved proxyHealthSnapshot
	if readState(store.db, "", healthDoc, &saved) == nil {
		manager.state = saved
		manager.state.Running = false
		if manager.state.Proxies == nil {
			manager.state.Proxies = []proxyHealthResult{}
		}
	}
	return manager
}
func (m *proxyHealthManager) snapshot() proxyHealthSnapshot {
	if m == nil {
		return proxyHealthSnapshot{Direct: proxyHealthResult{Status: "unknown"}, Proxies: []proxyHealthResult{}}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	copy := m.state
	copy.Proxies = append([]proxyHealthResult(nil), m.state.Proxies...)
	return copy
}
func (m *proxyHealthManager) start() bool {
	m.mu.Lock()
	if m.closed || m.state.Running {
		m.mu.Unlock()
		return false
	}
	m.state.Running = true
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		m.probe()
	}()
	return true
}
func (m *proxyHealthManager) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.wg.Wait()
}

func (m *proxyHealthManager) probe() {
	defer func() {
		m.mu.Lock()
		m.state.Running = false
		m.state.UpdatedAt = time.Now().UTC()
		state := m.state
		state.Proxies = append([]proxyHealthResult(nil), m.state.Proxies...)
		m.mu.Unlock()
		_ = putState(m.store.db, "", healthDoc, state)
	}()
	cfg, err := m.store.Load()
	if err != nil {
		m.mu.Lock()
		m.state.Direct = proxyHealthResult{Status: "unknown", Error: "无法读取代理池配置"}
		m.state.Proxies = []proxyHealthResult{}
		m.mu.Unlock()
		return
	}
	results := make([]proxyHealthResult, len(cfg.Proxies))
	for i, row := range cfg.Proxies {
		results[i] = proxyHealthResult{ID: row.ID, Status: "disabled"}
		if row.Enabled {
			results[i].Status = "checking"
		}
	}
	checker := newProxyPoolTransport(nil).(*proxyPoolTransport)
	defer checker.CloseIdleConnections()
	m.mu.Lock()
	m.state.Proxies = results
	m.state.Direct = proxyHealthResult{Status: "checking"}
	m.mu.Unlock()

	type result struct {
		index  int
		row    proxyRecord
		health proxyHealthResult
	}
	resultsCh := make(chan result, len(cfg.Proxies))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, row := range cfg.Proxies {
		if !row.Enabled {
			continue
		}
		wg.Add(1)
		go func(index int, proxy proxyRecord) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-m.ctx.Done():
				resultsCh <- result{index: index, row: proxy, health: proxyHealthResult{ID: proxy.ID, Status: "unknown", Error: "检测已取消"}}
				return
			}
			defer func() { <-sem }()
			transport, transportErr := checker.transport(proxy)
			var health proxyHealthResult
			if transportErr != nil {
				health = proxyHealthResult{ID: proxy.ID, Status: "unhealthy", Error: "代理配置无法使用", CheckedAt: time.Now().UTC()}
			} else {
				health = probeEgressIP(m.ctx, m.checkURL, transport, proxy.ID)
			}
			resultsCh <- result{index: index, row: proxy, health: health}
		}(i, row)
	}
	// Probe the server's direct route alongside the proxy checks.
	directCh := make(chan proxyHealthResult, 1)
	go func() { directCh <- probeEgressIP(m.ctx, m.checkURL, checker.direct, "direct") }()
	go func() { wg.Wait(); close(resultsCh) }()
	for answer := range resultsCh {
		results[answer.index] = answer.health
	}
	direct := <-directCh
	m.mu.Lock()
	m.state.Direct = direct
	m.state.Proxies = results
	m.mu.Unlock()
}
func probeEgressIP(parent context.Context, endpoint string, transport http.RoundTripper, id string) proxyHealthResult {
	result := proxyHealthResult{ID: id, Status: "unhealthy"}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		result.Error = "无法建立出口探测请求"
		return result
	}
	started := time.Now()
	response, err := (&http.Client{Transport: transport}).Do(request)
	result.CheckedAt = time.Now().UTC()
	result.LatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		result.Error = "连接或出口探测失败"
		return result
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 128))
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		result.Error = "出口探测服务未返回有效结果"
		return result
	}
	ip := net.ParseIP(strings.TrimSpace(string(body)))
	if ip == nil {
		result.Error = "出口探测结果不是有效 IP"
		return result
	}
	result.Status = "healthy"
	result.EgressIP = ip.String()
	return result
}

func proxyExitIPs(db *stateDB) map[string]string {
	result := map[string]string{}
	if db == nil {
		return result
	}
	var snapshot proxyHealthSnapshot
	if readState(db, "", healthDoc, &snapshot) != nil {
		return result
	}
	if snapshot.Direct.Status == "healthy" {
		result["direct"] = snapshot.Direct.EgressIP
	}
	for _, row := range snapshot.Proxies {
		if row.Status == "healthy" && row.EgressIP != "" {
			result[row.ID] = row.EgressIP
		}
	}
	return result
}
func proxyHealthResults(snapshot proxyHealthSnapshot) map[string]proxyHealthResult {
	result := make(map[string]proxyHealthResult, len(snapshot.Proxies))
	for _, row := range snapshot.Proxies {
		result[row.ID] = row
	}
	return result
}
