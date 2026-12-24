package pool

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

const fallbackModelID = "particle/particle-1"

const (
	flash1017 = "deepseek/deepseek-v4.1-flash-1017"
	flashAds  = "deepseek/deepseek-v4.1-flash-ads"
)

// Explicit public IDs select a specific upstream, even with preferAdsFree.
var modelRoutes = [...]struct{ public, upstream string }{
	{"deepseek-v4.1-flash", flashAds},
	{"deepseek-v4.1-flash-1017", flash1017},
	{"GLM-5.3-flash", "zai/glm-5.3-flash"},
}

func publicModelID(id string) string {
	for _, route := range modelRoutes {
		if strings.EqualFold(id, route.upstream) {
			return route.public
		}
	}
	return id
}

// Explicit aliases also appear in the public catalog, even when their advertised
// IDs are absent from models.json. Keep this ordered if more aliases are added.
var catalogAliases = [...]struct{ base, twin, provider string }{
	{flash1017, flashAds, "deepseek"},
}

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

// Constructed before serving; the same snapshot drives discovery and routing.
type modelCatalog struct {
	entries   []modelEntry
	defaultID string
	preferAds bool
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
	preferAds, ok := config["preferAdsFree"].(bool)
	return modelCatalog{entries: entries, defaultID: defaultID, preferAds: !ok || preferAds, listJSON: encodeModelList(entries)}
}

func (c modelCatalog) resolve(raw json.RawMessage) string {
	var requested string
	// As before, non-string values select the configured default.
	_ = json.Unmarshal(raw, &requested)
	name := strings.TrimSpace(requested)
	useDefault := name == ""
	if useDefault {
		name = c.defaultID
	}
	for _, route := range modelRoutes {
		if strings.EqualFold(name, route.public) || strings.EqualFold(name, route.upstream) {
			return route.upstream
		}
	}
	if useDefault {
		return c.defaultID
	}

	// Exact ID takes precedence over short ID, which takes precedence over
	// case-insensitive display name. Within a tier, prefer the first entry.
	var shortID, displayID string
	lower := strings.ToLower(name)
	for _, entry := range c.entries {
		if entry.ID == name {
			return c.alias(entry.ID)
		}
		if shortID == "" && strings.HasSuffix(entry.ID, "/"+name) {
			shortID = entry.ID
		}
		if displayID == "" && strings.ToLower(entry.Name) == lower {
			displayID = entry.ID
		}
	}
	if shortID != "" {
		return c.alias(shortID)
	}
	if displayID != "" {
		return c.alias(displayID)
	}
	return c.alias(name)
}

func (c modelCatalog) alias(id string) string {
	if !c.preferAds {
		return id
	}
	for _, alias := range catalogAliases {
		if id == alias.base {
			return alias.twin
		}
	}
	if base, found := strings.CutSuffix(id, "-1017"); found {
		return base + "-ads"
	}
	return id
}

func encodeModelList(entries []modelEntry) []byte {
	list := make([]listedModel, 0, len(entries)+len(catalogAliases))
	add := func(entry modelEntry) {
		entry.Name = publicModelID(entry.Name)
		provider := entry.Provider
		if provider == "" {
			provider = "capy"
		}
		list = append(list, listedModel{ID: publicModelID(entry.ID), Object: "model", OwnedBy: provider, Capy: entry.modelDetails})
	}
	for _, entry := range entries {
		add(entry)
	}
	for _, alias := range catalogAliases {
		var base *modelEntry
		twinExists := false
		for i := range entries {
			entry := &entries[i]
			if entry.ID == alias.twin {
				twinExists = true
				break
			}
			if base == nil && entry.ID == alias.base {
				base = entry
			}
		}
		if twinExists {
			continue
		}
		twin := modelEntry{ID: alias.twin, Provider: alias.provider, modelDetails: modelDetails{
			Name: publicModelID(alias.twin), Context: 1048576, MaxOutput: 384000, Free: true,
		}}
		if base != nil {
			twin.modelDetails = base.modelDetails
			twin.Name = publicModelID(twin.Name) + "（广告免费版）"
			twin.Free = true
		}
		add(twin)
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
