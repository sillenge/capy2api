package pool

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const maxProxyRecords = 256

type proxyRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
}

type proxyConfig struct {
	Version int           `json:"version"`
	Proxies []proxyRecord `json:"proxies"`
}

type ProxyStore struct {
	db    *stateDB
	cache documentCache[proxyConfig]
}

func (s *ProxyStore) Load() (proxyConfig, error) {
	return s.cache.load(s.db, proxiesDoc, decodeProxies)
}

func decodeProxies(data []byte) (proxyConfig, error) {
	var cfg proxyConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return proxyConfig{}, errors.New("IP 代理池配置格式错误")
	}
	return cfg, validateProxies(cfg)
}

func validateProxies(cfg proxyConfig) error {
	if cfg.Version != 1 || cfg.Proxies == nil || len(cfg.Proxies) > maxProxyRecords {
		return errors.New("IP 代理池记录数量或格式无效")
	}
	seen := make(map[string]bool, len(cfg.Proxies))
	for _, row := range cfg.Proxies {
		if !validID.MatchString(row.ID) || seen[row.ID] || strings.TrimSpace(row.Name) == "" || len(row.Name) > 160 {
			return errors.New("IP 代理池记录格式错误")
		}
		if _, err := parseProxyURL(row.URL); err != nil {
			return errors.New("IP 代理池地址格式错误")
		}
		seen[row.ID] = true
	}
	return nil
}

func (s *ProxyStore) Edit(edit func(*proxyConfig) error) error {
	return s.db.write(func(tx *sql.Tx) error {
		data, _, err := stateDocument(tx, "", proxiesDoc)
		if err != nil {
			return err
		}
		cfg, err := decodeProxies(data)
		if err != nil {
			return err
		}
		if err := edit(&cfg); err != nil {
			return err
		}
		if err := validateProxies(cfg); err != nil {
			return err
		}
		return putState(tx, "", proxiesDoc, cfg)
	})
}

func parseProxyURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Opaque != "" || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("地址无效")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return nil, errors.New("仅支持 HTTP、HTTPS 和 SOCKS5 代理")
	}
	port := u.Port()
	if port == "" {
		return nil, errors.New("代理地址必须包含端口")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, errors.New("代理端口无效")
	}
	if u.User != nil {
		user := u.User.Username()
		password, hasPassword := u.User.Password()
		if user == "" || len(user) > 255 || (hasPassword && len(password) > 255) {
			return nil, errors.New("代理认证信息无效")
		}
	}
	u.Scheme = scheme
	return u, nil
}

func proxyDisplayAddress(raw string) string {
	u, err := parseProxyURL(raw)
	if err != nil {
		return "无效地址"
	}
	if u.User != nil {
		return u.Scheme + "://***@" + u.Host
	}
	return u.Scheme + "://" + u.Host
}
