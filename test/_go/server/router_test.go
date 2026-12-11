package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRouteSeparationAndAssetAllowlist(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "admin")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range append([]string{"index.html", "style.css", "private.json", "js/private.js"}, adminScripts...) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	assets, err := LoadAdminAssets(root)
	if err != nil {
		t.Fatal(err)
	}
	admin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Handler", "admin-api")
		w.WriteHeader(http.StatusUnauthorized)
	})
	gateway := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Handler", "gateway")
		w.WriteHeader(http.StatusNoContent)
	})
	h := NewHandler(admin, assets, gateway)
	for _, tt := range []struct {
		method, path, handler, body string
		status                      int
	}{
		{http.MethodGet, "/admin", "", "index.html", http.StatusOK},
		{http.MethodGet, "/admin/", "", "index.html", http.StatusOK},
		{http.MethodGet, "/admin/app.js", "", "app.js", http.StatusOK},
		{http.MethodGet, "/admin/style.css", "", "style.css", http.StatusOK},
		{http.MethodGet, "/admin/js/private.js", "", "", http.StatusNotFound},
		{http.MethodGet, "/admin/private.json", "", "", http.StatusNotFound},
		{http.MethodGet, "/admin/../private.json", "", "", http.StatusNotFound},
		{http.MethodPost, "/admin/app.js", "", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/admin/api/overview", "admin-api", "", http.StatusUnauthorized},
		{http.MethodGet, "/admin/api/unknown", "admin-api", "", http.StatusUnauthorized},
		{http.MethodGet, "/v1/models", "gateway", "", http.StatusNoContent},
		{http.MethodOptions, "/admin-not-api", "gateway", "", http.StatusNoContent},
	} {
		t.Run(tt.method+tt.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, nil))
			if w.Code != tt.status || w.Header().Get("X-Handler") != tt.handler {
				t.Fatalf("got status %d and handler %q; want %d and %q", w.Code, w.Header().Get("X-Handler"), tt.status, tt.handler)
			}
			if tt.handler == "" && (w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store") {
				t.Fatalf("missing admin asset headers: %v", w.Header())
			}
			if tt.body != "" && w.Body.String() != tt.body {
				t.Fatalf("body = %q, want %q", w.Body.String(), tt.body)
			}
		})
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	res, err := ts.Client().Head(ts.URL + "/admin/app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || len(body) != 0 || res.StatusCode != http.StatusOK {
		t.Fatalf("HEAD: status %d, body length %d, err %v", res.StatusCode, len(body), err)
	}
}
