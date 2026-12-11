// Package server contains the HTTP entry point and shared transport helpers.
package server

import (
	"net/http"
	"strings"
)

const AdminAPIPrefix = "/admin/api/"

// NewHandler keeps the admin API, public assets and API-key gateway separate.
func NewHandler(admin, assets, gateway http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case strings.HasPrefix(path, AdminAPIPrefix):
			admin.ServeHTTP(w, r)
		case path == "/admin" || strings.HasPrefix(path, "/admin/"):
			assets.ServeHTTP(w, r)
		default:
			gateway.ServeHTTP(w, r)
		}
	})
}
