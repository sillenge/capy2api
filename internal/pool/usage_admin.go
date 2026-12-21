package pool

import (
	"net/http"
	"strconv"
	"time"

	"capy-proxy/internal/server"
)

func (a *admin) usage(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			return reject(400, "使用明细条数须为 1–500")
		}
		limit = parsed
	}
	offset := 0
	if raw := query.Get("offset"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed >= maxUsageRecords {
			return reject(400, "使用明细起始位置超出范围")
		}
		offset = parsed
	}
	summary, requests, total, err := a.db.usageReport(r.Context(), time.Now().Add(-24*time.Hour), limit, offset)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, map[string]any{
		"period":   "24h",
		"summary":  summary,
		"total":    total,
		"requests": requests,
		"privacy":  "仅记录访问密钥备注、号池账号、路由、时间、状态和可用的 token / 缓存统计；不记录提示词、密钥或客户端 IP。",
	})
	return nil
}
