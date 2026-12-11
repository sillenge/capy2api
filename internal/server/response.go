package server

import (
	"encoding/json"
	"net/http"
)

func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func OpenAIError(w http.ResponseWriter, status int, message, kind string) {
	JSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": kind, "code": status}})
}
