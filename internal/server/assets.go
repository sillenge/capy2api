package server

import (
	"bytes"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"text/template"
)

// Render static partials once at startup. Neither request data nor admin data
// enters these templates; only the entry points are served over HTTP.
func renderAsset(dir fs.FS, name, partials string) ([]byte, error) {
	files, err := fs.Glob(dir, partials)
	if err != nil {
		return nil, err
	}
	t, err := template.ParseFS(dir, append([]string{name}, files...)...)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, nil); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

var adminScripts = []string{
	"app.js",
	"js/account-editor.js",
	"js/account-import.js",
	"js/account-status.js",
	"js/accounts.js",
	"js/api.js",
	"js/auth.js",
	"js/batch.js",
	"js/groups.js",
	"js/gateway.js",
	"js/inventory.js",
	"js/job-history.js",
	"js/job-progress.js",
	"js/jobs.js",
	"js/keys.js",
	"js/mailbox/connection.js",
	"js/mailbox/fields.js",
	"js/mailbox/list.js",
	"js/mailbox/messages.js",
	"js/mailbox/profiles.js",
	"js/mailbox/status.js",
	"js/mailbox/workspace.js",
	"js/navigation.js",
	"js/overview.js",
	"js/proxies.js",
	"js/registration-account.js",
	"js/registration.js",
	"js/signup-fields.js",
	"js/state.js",
	"js/table-actions.js",
	"js/theme.js",
	"js/ui.js",
	"js/usage.js",
}

// Only the explicitly listed assets are public. The management API is
// authenticated separately; do not expose a directory file server here.
func LoadAdminAssets(root string) (http.Handler, error) {
	type asset struct {
		contentType string
		body        []byte
	}
	dir := os.DirFS(filepath.Join(root, "admin"))
	html, err := renderAsset(dir, "index.html", "views/*.html")
	if err != nil {
		return nil, err
	}
	styles, err := renderAsset(dir, "style.css", "styles/*.css")
	if err != nil {
		return nil, err
	}
	page := asset{"text/html; charset=utf-8", html}
	assets := map[string]asset{
		"/admin":           page,
		"/admin/":          page,
		"/admin/style.css": {"text/css; charset=utf-8", styles},
	}
	for _, name := range adminScripts {
		body, err := fs.ReadFile(dir, name)
		if err != nil {
			return nil, err
		}
		assets["/admin/"+name] = asset{"text/javascript; charset=utf-8", body}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		AdminHeaders(w)
		item, ok := assets[r.URL.Path]
		if !ok {
			OpenAIError(w, http.StatusNotFound, "页面不存在", "invalid_request_error")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			OpenAIError(w, http.StatusMethodNotAllowed, "不支持此请求方法", "invalid_request_error")
			return
		}
		w.Header().Set("Content-Type", item.contentType)
		w.Write(item.body)
	}), nil
}

func AdminHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
}
