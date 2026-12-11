package pool

import (
	"net/http"
	"strings"
	"time"

	"capy-proxy/internal/server"
)

type proxyView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	Scheme      string    `json:"scheme"`
	Enabled     bool      `json:"enabled"`
	Health      string    `json:"health"`
	EgressIP    string    `json:"egressIP,omitempty"`
	CheckedAt   time.Time `json:"checkedAt,omitempty"`
	LatencyMS   int64     `json:"latencyMs,omitempty"`
	HealthError string    `json:"healthError,omitempty"`
}

func (a *admin) proxyViews() ([]proxyView, error) {
	cfg, err := a.proxyStore.Load()
	if err != nil {
		return nil, err
	}
	views := make([]proxyView, 0, len(cfg.Proxies))
	health := proxyHealthResults(a.proxyHealth.snapshot())
	for _, row := range cfg.Proxies {
		u, _ := parseProxyURL(row.URL) // Store.Load has already validated this URL.
		view := proxyView{ID: row.ID, Name: row.Name, Address: proxyDisplayAddress(row.URL), Scheme: u.Scheme, Enabled: row.Enabled, Health: "unknown"}
		if result, ok := health[row.ID]; ok {
			view.Health, view.EgressIP, view.CheckedAt, view.LatencyMS, view.HealthError = result.Status, result.EgressIP, result.CheckedAt, result.LatencyMS, result.Error
		}
		if !row.Enabled {
			view.Health = "disabled"
		}
		views = append(views, view)
	}
	return views, nil
}

func (a *admin) createProxy(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name, URL string }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	name, err := requestText(in.Name, "代理备注", 80)
	if err != nil {
		return err
	}
	proxyURL, err := parseProxyURL(in.URL)
	if err != nil {
		return reject(400, "代理地址无效。请使用带端口的 HTTP、HTTPS 或 SOCKS5 地址")
	}
	id := "px-" + randomHex(8)
	row := proxyRecord{ID: id, Name: name, URL: proxyURL.String(), Enabled: true}
	if err := a.proxyStore.Edit(func(cfg *proxyConfig) error {
		if len(cfg.Proxies) >= maxProxyRecords {
			return reject(400, "代理池最多支持 256 条记录")
		}
		for _, existing := range cfg.Proxies {
			if strings.EqualFold(existing.URL, row.URL) {
				return reject(409, "该代理地址已存在")
			}
		}
		cfg.Proxies = append(cfg.Proxies, row)
		return nil
	}); err != nil {
		return err
	}
	server.JSON(w, 201, proxyView{ID: id, Name: row.Name, Address: proxyDisplayAddress(row.URL), Scheme: proxyURL.Scheme, Enabled: true})
	return nil
}

func (a *admin) toggleProxy(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct{ Enabled *bool }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	if in.Enabled == nil {
		return reject(400, "请指定启用状态")
	}
	if err := a.proxyStore.Edit(func(cfg *proxyConfig) error {
		for i := range cfg.Proxies {
			if cfg.Proxies[i].ID == id {
				cfg.Proxies[i].Enabled = *in.Enabled
				return nil
			}
		}
		return reject(404, "代理记录不存在")
	}); err != nil {
		return err
	}
	writeOK(w)
	return nil
}

func (a *admin) deleteProxy(w http.ResponseWriter, id string) error {
	found := false
	if err := a.proxyStore.Edit(func(cfg *proxyConfig) error {
		kept := cfg.Proxies[:0]
		for _, row := range cfg.Proxies {
			if row.ID == id {
				found = true
				continue
			}
			kept = append(kept, row)
		}
		cfg.Proxies = kept
		if !found {
			return reject(404, "代理记录不存在")
		}
		return nil
	}); err != nil {
		return err
	}
	writeOK(w)
	return nil
}

func (a *admin) probeProxies(w http.ResponseWriter, _ *http.Request) error {
	if a.proxyHealth == nil {
		return reject(503, "代理健康探测暂不可用")
	}
	started := a.proxyHealth.start()
	server.JSON(w, http.StatusAccepted, map[string]bool{"running": a.proxyHealth.snapshot().Running || started})
	return nil
}
