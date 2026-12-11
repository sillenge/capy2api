package pool

import (
	"net/http"
	"strconv"
	"time"

	"capy-proxy/internal/server"
)

func (a *admin) usage(w http.ResponseWriter, r *http.Request) error {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			return reject(400, "使用明细条数须为 1–500")
		}
		limit = parsed
	}
	summary, requests, err := a.db.usageReport(r.Context(), time.Now().Add(-24*time.Hour), limit)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, map[string]any{
		"period":   "24h",
		"summary":  summary,
		"requests": requests,
		"privacy":  "仅记录访问密钥备注、号池账号、路由、时间、状态和可用的 token / 缓存统计；不记录提示词、密钥或客户端 IP。",
	})
	return nil
}
