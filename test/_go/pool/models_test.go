package pool

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const exampleCatalog = `[
  {"id":"vendor/first","name":"short"},
  {"id":"vendor/short","name":"Example Model"},
  {"id":"other/short","name":"short-id-duplicate"},
  {"id":"deepseek/deepseek-v4.1-flash-1017","name":"Flash","provider":"deepseek","context":100,"maxOutput":20,"free":false}
]`

func TestModelResolution(t *testing.T) {
	catalog := newModelCatalog([]byte(exampleCatalog), nil)
	for _, tc := range []struct{ raw, want string }{
		{``, fallbackModelID},
		{`null`, fallbackModelID},
		{`42`, fallbackModelID},
		{`"  "`, fallbackModelID},
		{`"vendor/first"`, "vendor/first"},
		{`" short "`, "vendor/short"},
		{`"EXAMPLE MODEL"`, "vendor/short"},
		{`"Unlisted/model"`, "Unlisted/model"},
		{`"Flash"`, catalogAliases[0].twin},
		{`"deepseek-v4.1-flash-1017"`, flash1017},
		{`"deepseek-v4.1-flash"`, flashAds},
		{`"GLM-5.3-flash"`, "zai/glm-5.3-flash"},
		{`"custom/model-1017"`, "custom/model-ads"},
	} {
		if got := catalog.resolve(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("resolve(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := newModelCatalog([]byte(exampleCatalog), map[string]any{"preferAdsFree": false}).resolve(json.RawMessage(`"Flash"`)); got != catalogAliases[0].base {
		t.Errorf("disabled alias: got %q", got)
	}
	if got := newModelCatalog([]byte(exampleCatalog), map[string]any{"defaultModel": "custom/default-1017"}).resolve(nil); got != "custom/default-1017" {
		t.Errorf("configured default must be sent as-is: got %q", got)
	}
}

func TestPublicModelRoutes(t *testing.T) {
	for _, preferAds := range []bool{true, false} {
		for _, route := range modelRoutes {
			catalog := newModelCatalog([]byte(exampleCatalog), map[string]any{"defaultModel": route.public, "preferAdsFree": preferAds})
			for _, name := range []string{"", route.public, route.upstream} {
				raw, _ := json.Marshal(name)
				if got := catalog.resolve(raw); got != route.upstream {
					t.Errorf("resolve(%q), preferAds=%v: got %q, want %q", name, preferAds, got, route.upstream)
				}
			}
			detail := chatErrorPayload(502, "模型 "+route.upstream+" 不可用", "")["error"].(map[string]any)
			if detail["message"] != "模型 "+route.public+" 不可用" {
				t.Errorf("unexpected model error: %v", detail)
			}
		}
	}
}

func TestModelCatalogPublicResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		catalog modelCatalog
		count   int
		first   string
		twin    modelDetails
	}{
		{"advertised twin", newModelCatalog([]byte(exampleCatalog), map[string]any{"preferAdsFree": false}), 5, "vendor/first", modelDetails{"Flash（广告免费版）", 100, 20, true}},
		{"existing twin", newModelCatalog([]byte(`[{"id":"`+catalogAliases[0].twin+`","name":"already listed","provider":"deepseek","context":10,"maxOutput":5,"free":true}]`), nil), 1, "deepseek-v4.1-flash", modelDetails{"already listed", 10, 5, true}},
		{"missing file", loadModelCatalog(filepath.Join(t.TempDir(), "missing.json"), nil), 2, fallbackModelID, modelDetails{"deepseek-v4.1-flash", 1048576, 384000, true}},
		{"invalid JSON", newModelCatalog([]byte(`not JSON`), nil), 2, fallbackModelID, modelDetails{"deepseek-v4.1-flash", 1048576, 384000, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.catalog.serve(w)
			var payload struct {
				Object string        `json:"object"`
				Data   []listedModel `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Object != "list" || len(payload.Data) != tc.count || payload.Data[0].ID != tc.first {
				t.Fatalf("catalog: %s", w.Body)
			}
			if got := payload.Data[len(payload.Data)-1]; got != (listedModel{ID: "deepseek-v4.1-flash", Object: "model", OwnedBy: "deepseek", Capy: tc.twin}) {
				t.Errorf("advertised model: %+v", got)
			}
		})
	}
}

func TestGatewayModelCatalogDoesNotContactAdapter(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("model discovery forwarded to account adapter")
		w.WriteHeader(500)
	})
	// A configured account can be reconnecting before its first heartbeat.
	f.pool.Keys[0].AccountID = "alice"
	f.save(t)
	f.engine.states["alice"].Ready = false
	for _, route := range []string{"/v1/models", "/models"} {
		code, body := f.request(t, "first", http.MethodGet, route, "")
		expectStatus(t, code, 200, body)
		if !strings.Contains(body, `"id":"`+fallbackModelID+`"`) {
			t.Fatalf("model missing: %s", body)
		}
	}
	code, body := f.request(t, "first", http.MethodPost, "/v1/chat/completions", `{"messages":[]}`)
	expectStatus(t, code, http.StatusServiceUnavailable, body)
}

func TestGatewayCreatesPrivatePromptMetadata(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var got promptMetadata
		if err := json.Unmarshal(fields[privatePromptField], &got); err != nil {
			t.Errorf("decode private prompt: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if got.Error != nil || got.Prompt != "hello" || got.Title != "hello" {
			t.Errorf("public metadata was not replaced: %#v", got)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	})
	code, body := f.request(t, "first", http.MethodPost, "/v1/chat/completions", `{
		"messages":[{"role":"user","content":"hello"}],
		"__capyGoPrompt":{"prompt":"forged","title":"forged"}
	}`)
	expectStatus(t, code, http.StatusOK, body)
}

func TestGatewayNormalizesOnlyChatModel(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		for key, expected := range map[string]string{
			"model":          `"` + flash1017 + `"`,
			"messages":       `[{"role":"user","content":"hello"}]`,
			"stream_options": `{"include_usage":true}`,
			"extra":          `{"number":9007199254740993}`,
		} {
			if got := string(fields[key]); got != expected {
				t.Errorf("field %s: got %s, want %s", key, got, expected)
			}
		}
		w.Write([]byte(`{"ok":true}`))
	})
	code, body := f.request(t, "first", http.MethodPost, "/v1/chat/completions", `{
		"model":"deepseek/deepseek-v4.1-flash-1017", "messages":[{"role":"user","content":"hello"}],
		"stream_options":{"include_usage":true}, "extra":{"number":9007199254740993}
	}`)
	expectStatus(t, code, 200, body)
}
