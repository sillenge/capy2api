package netutil

import (
	"context"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const gnomeProxySchema = "org.gnome.system.proxy"

// ConfigureProxyEnvironment must run before the first outbound HTTP request:
// net/http caches the environment on first use. Setting it here also makes
// Go's default WebSocket transports and child processes inherit the same proxy.
func ConfigureProxyEnvironment() (source string, err error) {
	source, settings := proxyEnvironment(os.Getenv, desktopProxyEnvironment)
	for key, value := range settings {
		if err := os.Setenv(key, value); err != nil {
			return "", err
		}
	}
	return source, nil
}

func proxyEnvironment(getenv func(string) string, desktop func() (map[string]string, bool)) (string, map[string]string) {
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		if getenv(key) != "" {
			return "HTTP(S)_PROXY 环境变量", nil
		}
	}
	all := getenv("ALL_PROXY")
	if all == "" {
		all = getenv("all_proxy")
	}
	if all != "" {
		// Clash and some shells export socks://, while Go expects socks5://.
		if addr, ok := strings.CutPrefix(all, "socks://"); ok {
			all = "socks5://" + addr
		}
		return "ALL_PROXY 环境变量", map[string]string{"HTTP_PROXY": all, "HTTPS_PROXY": all}
	}
	if strings.EqualFold(strings.TrimSpace(getenv("CAPY_SYSTEM_PROXY")), "off") {
		return "", nil
	}
	settings, ok := desktop()
	if !ok {
		return "", nil
	}
	// Preserve operator bypass rules in addition to the desktop bypass list.
	bypass := getenv("NO_PROXY")
	if bypass == "" {
		bypass = getenv("no_proxy")
	}
	settings["NO_PROXY"] = strings.Trim(bypass+","+settings["NO_PROXY"], ",")
	return "GNOME 系统代理", settings
}

func desktopProxyEnvironment() (map[string]string, bool) {
	if runtime.GOOS != "linux" {
		return nil, false
	}
	gsettings, err := exec.LookPath("gsettings")
	if err != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	settings, ok := readGNOMEProxy(func(schema, key string) string {
		out, err := exec.CommandContext(ctx, gsettings, "get", schema, key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	})
	return settings, ok && ctx.Err() == nil
}

func readGNOMEProxy(get func(schema, key string) string) (map[string]string, bool) {
	if gvariantString(get(gnomeProxySchema, "mode")) != "manual" {
		return nil, false // Do not fetch or evaluate PAC scripts.
	}
	ignore := strings.TrimPrefix(get(gnomeProxySchema, "ignore-hosts"), "@as ")
	if !strings.HasPrefix(ignore, "[") || !strings.HasSuffix(ignore, "]") {
		return nil, false // Don't adopt a proxy without loading its bypass list.
	}
	var bypass []string
	for _, item := range strings.Split(ignore[1:len(ignore)-1], ",") {
		if host := gvariantString(strings.TrimSpace(item)); host != "" {
			bypass = append(bypass, host)
		}
	}
	endpoint := func(kind, scheme string) string {
		schema := gnomeProxySchema + "." + kind
		host := gvariantString(get(schema, "host"))
		if host == "" || strings.ContainsAny(host, "/?#@% \t\r\n[]") {
			return ""
		}
		if strings.ContainsRune(host, ':') {
			if _, err := netip.ParseAddr(host); err != nil {
				return ""
			}
		}
		port, err := strconv.Atoi(get(schema, "port"))
		if err != nil || port < 1 || port > 65535 {
			return ""
		}
		return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port))
	}
	httpProxy := endpoint("http", "http")
	var httpsProxy string
	if get(gnomeProxySchema, "use-same-proxy") != "true" || httpProxy == "" {
		// The GNOME "HTTPS" entry is an HTTP CONNECT proxy for HTTPS destinations.
		httpsProxy = endpoint("https", "http")
	}
	if httpsProxy == "" {
		httpsProxy = httpProxy
	}
	if httpProxy == "" || httpsProxy == "" {
		socks := endpoint("socks", "socks5")
		if httpProxy == "" {
			httpProxy = socks
		}
		if httpsProxy == "" {
			httpsProxy = socks
		}
	}
	if httpProxy == "" && httpsProxy == "" {
		return nil, false
	}
	return map[string]string{"HTTP_PROXY": httpProxy, "HTTPS_PROXY": httpsProxy, "NO_PROXY": strings.Join(bypass, ",")}, true
}

// The settings we consume (mode, hosts and bypass rules) are plain strings.
// Ignore escaped/quoted hostnames instead of interpreting GVariant escapes.
func gvariantString(value string) string {
	if len(value) < 2 || (value[0] != '\'' && value[0] != '"') || value[len(value)-1] != value[0] {
		return ""
	}
	value = value[1 : len(value)-1]
	if strings.ContainsAny(value, "\\'\", \t\r\n") {
		return ""
	}
	return value
}
