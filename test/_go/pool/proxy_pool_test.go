package pool

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseProxyURLAndMasking(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8080",
		"https://127.0.0.1:8443",
		"socks5://user:password@127.0.0.1:1080",
		"socks5h://user:password@example.test:1080",
	} {
		if _, err := parseProxyURL(raw); err != nil {
			t.Errorf("parseProxyURL(%q): %v", raw, err)
		}
	}
	for _, raw := range []string{
		"127.0.0.1:8080",
		"ftp://127.0.0.1:21",
		"http://127.0.0.1",
		"http://127.0.0.1:0",
		"http://127.0.0.1:65536",
		"http://127.0.0.1:8080/path",
		"http://user:pass@127.0.0.1:8080?x=1",
	} {
		if _, err := parseProxyURL(raw); err == nil {
			t.Errorf("parseProxyURL(%q) unexpectedly succeeded", raw)
		}
	}
	got := proxyDisplayAddress("http://private-user:private-password@127.0.0.1:8080")
	if got != "http://***@127.0.0.1:8080" || strings.Contains(got, "private") {
		t.Fatalf("proxy credentials leaked in view: %q", got)
	}
}

func TestProxyStorePersistsPrivatelyAndReloads(t *testing.T) {
	dir := t.TempDir()
	store := &ProxyStore{db: testState(t, dir)}
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = append(cfg.Proxies, proxyRecord{ID: "px-test", Name: "local", URL: "http://user:secret@127.0.0.1:8080", Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(store.db.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("proxy config permissions %o, want 600", info.Mode().Perm())
	}
	loaded, err := (&ProxyStore{db: testState(t, dir)}).Load()
	if err != nil || len(loaded.Proxies) != 1 || loaded.Proxies[0].URL != "http://user:secret@127.0.0.1:8080" {
		t.Fatalf("reloaded proxy config %#v, err %v", loaded, err)
	}
}

func TestProxyPoolRoundRobinAndFailover(t *testing.T) {
	var firstCount, secondCount atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCount.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCount.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer second.Close()
	store := &ProxyStore{db: testState(t, t.TempDir())}
	proxyURL := func(server string) string { return "http" + strings.TrimPrefix(server, "http") }
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = []proxyRecord{
			{ID: "first", Name: "first", URL: proxyURL(first.URL), Enabled: true},
			{ID: "second", Name: "second", URL: proxyURL(second.URL), Enabled: true},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	transport := newProxyPoolTransport(store)
	for i := 0; i < 4; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://upstream.example/path", nil)
		response, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
	}
	if firstCount.Load() != 2 || secondCount.Load() != 2 {
		t.Fatalf("round robin counts: first=%d second=%d", firstCount.Load(), secondCount.Load())
	}

	// Replace the first entry with a closed localhost port. The retryable request
	// body must be replayed once through the next live proxy.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	badAddress := listener.Addr().String()
	listener.Close()
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = []proxyRecord{
			{ID: "bad", Name: "bad", URL: "http://" + badAddress, Enabled: true},
			{ID: "second", Name: "second", URL: proxyURL(second.URL), Enabled: true},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failingOver := newProxyPoolTransport(store).(*proxyPoolTransport)
	body := "repeatable payload"
	req, _ := http.NewRequest(http.MethodPost, "http://upstream.example/path", strings.NewReader(body))
	response, err := failingOver.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if secondCount.Load() != 3 {
		t.Fatalf("fallback proxy was not used: count=%d", secondCount.Load())
	}
}

func TestProxyPoolDoesNotBypassConfiguredProxy(t *testing.T) {
	var directHits atomic.Int32
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer direct.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bad := listener.Addr().String()
	listener.Close()
	store := &ProxyStore{db: testState(t, t.TempDir())}
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = []proxyRecord{{ID: "bad", Name: "bad", URL: "http://" + bad, Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	transport := newProxyPoolTransport(store)
	req, _ := http.NewRequest(http.MethodGet, direct.URL, nil)
	if _, err := transport.RoundTrip(req); err == nil {
		t.Fatal("expected proxy failure")
	}
	if directHits.Load() != 0 {
		t.Fatal("request unexpectedly bypassed the configured proxy")
	}
}

func TestProxyPoolUsesDirectWhenNoProxyIsEnabled(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer direct.Close()
	store := &ProxyStore{db: testState(t, t.TempDir())}
	if err := store.Edit(func(cfg *proxyConfig) error {
		cfg.Proxies = []proxyRecord{{ID: "off", Name: "off", URL: "http://127.0.0.1:8080", Enabled: false}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	transport := newProxyPoolTransport(store)
	req, _ := http.NewRequest(http.MethodGet, direct.URL, nil)
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
}

func TestSOCKS5DialContextAuthenticatesAndUsesRemoteDNS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		greeting := make([]byte, 3)
		if _, err := io.ReadFull(conn, greeting); err != nil {
			result <- err
			return
		}
		if string(greeting) != string([]byte{5, 1, 2}) {
			result <- errors.New("unexpected SOCKS greeting")
			return
		}
		_, _ = conn.Write([]byte{5, 2})
		authHead := make([]byte, 2)
		if _, err := io.ReadFull(conn, authHead); err != nil {
			result <- err
			return
		}
		user := make([]byte, int(authHead[1]))
		if _, err := io.ReadFull(conn, user); err != nil {
			result <- err
			return
		}
		passLen := []byte{0}
		if _, err := io.ReadFull(conn, passLen); err != nil {
			result <- err
			return
		}
		password := make([]byte, int(passLen[0]))
		if _, err := io.ReadFull(conn, password); err != nil {
			result <- err
			return
		}
		if string(user) != "proxy-user" || string(password) != "proxy-pass" {
			result <- errors.New("unexpected SOCKS credentials")
			return
		}
		_, _ = conn.Write([]byte{1, 0})
		connectHead := make([]byte, 5)
		if _, err := io.ReadFull(conn, connectHead); err != nil {
			result <- err
			return
		}
		if connectHead[0] != 5 || connectHead[1] != 1 || connectHead[3] != 3 {
			result <- errors.New("SOCKS destination was not a remote-DNS domain")
			return
		}
		domain := make([]byte, int(connectHead[4]))
		if _, err := io.ReadFull(conn, domain); err != nil {
			result <- err
			return
		}
		port := make([]byte, 2)
		if _, err := io.ReadFull(conn, port); err != nil {
			result <- err
			return
		}
		if string(domain) != "example.test" || binary.BigEndian.Uint16(port) != 443 {
			result <- errors.New("unexpected SOCKS destination")
			return
		}
		_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		result <- nil
		var discard [1]byte
		_, _ = conn.Read(discard[:])
	}()
	proxyURL, _ := url.Parse("socks5://proxy-user:proxy-pass@" + listener.Addr().String())
	conn, err := socks5DialContext(context.Background(), "tcp", proxyURL, "example.test:443")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
