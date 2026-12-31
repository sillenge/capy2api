package pool

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

const fallbackModelID = "particle/particle-1"

type modelDetails struct {
	Name      string `json:"name"`
	Context   int    `json:"context"`
	MaxOutput int    `json:"maxOutput"`
	Free      bool   `json:"free"`
}

type modelEntry struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	modelDetails
}

type listedModel struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int          `json:"created"`
	OwnedBy string       `json:"owned_by"`
	Capy    modelDetails `json:"capy"`
}

// Constructed before serving; catalog and routing use upstream model IDs as-is.
type modelCatalog struct {
	defaultID string
	listJSON  []byte
}

func loadModelCatalog(path string, config map[string]any) modelCatalog {
	raw, _ := os.ReadFile(path)
	return newModelCatalog(raw, config)
}

func newModelCatalog(raw []byte, config map[string]any) modelCatalog {
	var entries []modelEntry
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		entries = []modelEntry{{ID: fallbackModelID, modelDetails: modelDetails{
			Name: "Particle-1", Context: 1048576, MaxOutput: 131072, Free: true,
		}}}
	}
	defaultID, ok := config["defaultModel"].(string)
	if !ok {
		defaultID = fallbackModelID
	}
	return modelCatalog{defaultID: defaultID, listJSON: encodeModelList(entries)}
}

func (c modelCatalog) resolve(raw json.RawMessage) string {
	var requested string
	// As before, non-string values select the configured default.
	_ = json.Unmarshal(raw, &requested)
	if name := strings.TrimSpace(requested); name != "" {
		return name
	}
	return c.defaultID
}

func hasModelPrefix(id string) bool {
	provider, name, found := strings.Cut(id, "/")
	return found && strings.TrimSpace(provider) != "" && strings.TrimSpace(name) != ""
}

func encodeModelList(entries []modelEntry) []byte {
	list := make([]listedModel, 0, len(entries))
	for _, entry := range entries {
		if !hasModelPrefix(entry.ID) {
			continue
		}
		provider := entry.Provider
		if provider == "" {
			provider = "capy"
		}
		list = append(list, listedModel{ID: entry.ID, Object: "model", OwnedBy: provider, Capy: entry.modelDetails})
	}
	// All response fields are concrete JSON primitives.
	payload, _ := json.Marshal(struct {
		Object string        `json:"object"`
		Data   []listedModel `json:"data"`
	}{"list", list})
	return payload
}

func (c modelCatalog) serve(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Write(c.listJSON)
}
