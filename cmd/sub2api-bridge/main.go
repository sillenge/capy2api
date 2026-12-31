// Command sub2api-bridge exposes the host's API inside sub2api's network namespace.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: sub2api-bridge PORT")
	}
	addr := net.JoinHostPort("127.0.0.1", os.Args[1])
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addr})
	proxy.Transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", "/gateway.sock")
		},
	}
	// Do not forward management routes, including the legacy key-based panel.
	mux := http.NewServeMux()
	for _, route := range []string{
		"GET /v1", "GET /v1/{$}", "GET /v1/models",
		"POST /v1/chat/completions", "POST /v1/responses",
		"POST /v1/messages", "POST /v1/messages/count_tokens",
	} {
		mux.Handle(route, proxy)
	}
	server := &http.Server{
		Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
	}
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("sub2api Base URL: http://%s/v1", addr)
	log.Fatal(server.Serve(listener))
}
