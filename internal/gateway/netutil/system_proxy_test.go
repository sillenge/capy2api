package netutil

import (
	"maps"
	"testing"
)

func TestProxyEnvironmentPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		env        map[string]string
		useDesktop bool
		want       map[string]string
	}{
		{
			name: "explicit HTTPS proxy takes precedence over ALL_PROXY and desktop",
			env:  map[string]string{"https_proxy": "http://manual:8080", "ALL_PROXY": "socks5://all:1080"},
		},
		{
			name: "ALL_PROXY is also used for HTTPS",
			env:  map[string]string{"ALL_PROXY": "socks://all:1080", "all_proxy": "http://ignored:8080"},
			want: map[string]string{"HTTP_PROXY": "socks5://all:1080", "HTTPS_PROXY": "socks5://all:1080"},
		},
		{
			name: "opt out of desktop detection",
			env:  map[string]string{"CAPY_SYSTEM_PROXY": "off"},
		},
		{
			name:       "inherit desktop and preserve explicit bypass rules",
			env:        map[string]string{"no_proxy": ".example.test"},
			useDesktop: true,
			want:       map[string]string{"HTTP_PROXY": "http://desktop:8080", "HTTPS_PROXY": "http://desktop:8080", "NO_PROXY": ".example.test,localhost,::1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			_, got := proxyEnvironment(func(key string) string { return tc.env[key] }, func() (map[string]string, bool) {
				called = true
				return map[string]string{"HTTP_PROXY": "http://desktop:8080", "HTTPS_PROXY": "http://desktop:8080", "NO_PROXY": "localhost,::1"}, true
			})
			if called != tc.useDesktop || !maps.Equal(got, tc.want) {
				t.Fatalf("desktop called = %v, env = %v; want %v, %v", called, got, tc.useDesktop, tc.want)
			}
		})
	}
}

func TestReadGNOMEProxy(t *testing.T) {
	manual := map[string]string{
		"mode": "'manual'", "ignore-hosts": "['localhost', '::1', '10.0.0.0/8', '*.example.test']",
		"http.host": "'127.0.0.1'", "http.port": "7897",
		"https.host": "'::1'", "https.port": "8080",
	}
	for _, tc := range []struct {
		name string
		over map[string]string
		want map[string]string
	}{
		{"split HTTP and HTTPS", nil, map[string]string{"HTTP_PROXY": "http://127.0.0.1:7897", "HTTPS_PROXY": "http://[::1]:8080", "NO_PROXY": "localhost,::1,10.0.0.0/8,*.example.test"}},
		{"shared HTTP proxy", map[string]string{"use-same-proxy": "true", "ignore-hosts": "@as []"}, map[string]string{"HTTP_PROXY": "http://127.0.0.1:7897", "HTTPS_PROXY": "http://127.0.0.1:7897", "NO_PROXY": ""}},
		{"HTTP proxy fallback for HTTPS", map[string]string{"https.host": "''", "ignore-hosts": "@as []"}, map[string]string{"HTTP_PROXY": "http://127.0.0.1:7897", "HTTPS_PROXY": "http://127.0.0.1:7897", "NO_PROXY": ""}},
		{"SOCKS fallback", map[string]string{"http.host": "''", "https.port": "65536", "socks.host": "'127.0.0.1'", "socks.port": "1080", "ignore-hosts": "@as []"}, map[string]string{"HTTP_PROXY": "socks5://127.0.0.1:1080", "HTTPS_PROXY": "socks5://127.0.0.1:1080", "NO_PROXY": ""}},
		{"disabled", map[string]string{"mode": "'none'"}, nil},
		{"PAC is unsupported", map[string]string{"mode": "'auto'"}, nil},
		{"missing bypass settings", map[string]string{"ignore-hosts": ""}, nil},
		{"bad host or port", map[string]string{"http.host": "'http://unexpected'", "https.port": "0"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readGNOMEProxy(func(schema, key string) string {
				if child := schema[len(gnomeProxySchema):]; child != "" {
					key = child[1:] + "." + key
				}
				if v, exists := tc.over[key]; exists {
					return v
				}
				return manual[key]
			})
			if ok != (tc.want != nil) || !maps.Equal(got, tc.want) {
				t.Fatalf("readGNOMEProxy = %v, %v; want %v", got, ok, tc.want)
			}
		})
	}
}
