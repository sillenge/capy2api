package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

type browserTestConfig struct {
	Enabled bool
	Server  string
	Chrome  string
}

type runtimeConfig struct {
	browserTest    browserTestConfig
	host           string
	port           int
	timeout        time.Duration
	archive        bool
	strictModel    bool
	realtime       bool
	capabilityHint bool
	modelOptions   map[string]any
}

func loadRuntimeConfig(file string) (runtimeConfig, error) {
	raw := map[string]any{}
	data, err := os.ReadFile(file)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &raw); err != nil {
			return runtimeConfig{}, fmt.Errorf("配置文件格式错误 %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return runtimeConfig{}, err
	}
	if raw == nil {
		return runtimeConfig{}, errors.New("配置文件须为 JSON 对象")
	}
	archive, hasArchive := raw["archive"].(bool)
	strict, hasStrict := raw["strictModel"].(bool)
	cfg := runtimeConfig{
		host: "127.0.0.1", port: 8787, timeout: 180 * time.Second,
		archive: !hasArchive || archive, strictModel: !hasStrict || strict,
		realtime:       configTruthy(raw, "realtime", true) && os.Getenv("CAPY_NO_REALTIME") == "",
		capabilityHint: configTruthy(raw, "capabilityHint", true), modelOptions: raw,
	}
	if _, ok := raw["browserTest"]; ok {
		var extra struct{ BrowserTest browserTestConfig }
		if json.Unmarshal(data, &extra) != nil {
			return runtimeConfig{}, errors.New("browserTest 配置无效")
		}
		cfg.browserTest = extra.BrowserTest
		delete(raw, "browserTest")
	}
	if host, ok := raw["host"].(string); ok && host != "" {
		cfg.host = host
	}
	if port, ok := raw["port"].(float64); ok {
		if port < 0 || port > 65535 || port != float64(int(port)) {
			return runtimeConfig{}, errors.New("端口格式错误")
		}
		cfg.port = int(port)
	}
	if ms, ok := raw["timeoutMs"].(float64); ok && ms > 0 && ms <= 24*60*60*1000 {
		cfg.timeout = time.Duration(ms) * time.Millisecond
	}
	return cfg, nil
}

// configTruthy preserves the prior JavaScript adapter's truthiness for this
// boolean option while allowing Go to own prompt construction.
func configTruthy(config map[string]any, key string, fallback bool) bool {
	value, ok := config[key]
	if !ok {
		return fallback
	}
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	default:
		return true
	}
}
