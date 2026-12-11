package register

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed preview.html
var previewPage string

type pageEvent struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	reply chan string
	sent  chan struct{}
}

type fixture struct {
	url    string
	events chan pageEvent
	close  func() error
}

func newFixture(ctx context.Context, cfg Config, onAccess func(access)) (*fixture, error) {
	if !cfg.validInput() {
		return nil, errors.New("浏览器测试参数无效")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	origin := "http://" + ln.Addr().String()
	nonce := make([]byte, 24)
	rand.Read(nonce)
	path := "/" + hex.EncodeToString(nonce)
	srv := &http.Server{ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	f := &fixture{url: origin + path, events: make(chan pageEvent), close: srv.Close}
	pace := "250"
	if cfg.Mode == ModeWindow {
		pace = "1100"
	}
	var html string
	if cfg.Signup != nil {
		// A unique, inert tab identifies this instance; no form data is served locally.
		html = "<!doctype html><title>Capy</title>"
		onAccess = func(access) {}
	} else {
		html = strings.NewReplacer("STEP_DELAY", pace, "WINDOW_MODE", strconv.FormatBool(cfg.Mode == ModeWindow)).Replace(previewPage)
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ln.Addr().String() || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; frame-ancestors 'none'")
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, html)
			onAccess(access{Method: "GET", Status: 200})
			return
		}
		if cfg.Signup != nil {
			http.NotFound(w, r)
			return
		}
		var ev pageEvent
		if r.Method != "POST" || r.Header.Get("Origin") != origin || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&ev) != nil {
			http.Error(w, "invalid", 400)
			if r.Method == "POST" {
				onAccess(access{Method: "POST", Status: 400})
			}
			return
		}
		ev.reply = make(chan string, 1)
		ev.sent = make(chan struct{})
		defer close(ev.sent)
		select {
		case f.events <- ev:
		case <-ctx.Done():
			return
		case <-r.Context().Done():
			return
		}
		select {
		case answer, ok := <-ev.reply:
			if !ok {
				http.Error(w, "invalid stage", 422)
				onAccess(access{Method: "POST", Status: 422})
				return
			}
			io.WriteString(w, answer)
			onAccess(access{Method: "POST", Status: 200, Stage: ev.Name})
		case <-ctx.Done():
		case <-r.Context().Done():
		}
	})
	go srv.Serve(ln)
	return f, nil
}
