package pool

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const (
	flash1017      = "deepseek/deepseek-v4.1-flash-1017"
	flashAds       = "deepseek/deepseek-v4.1-flash-ads"
	exampleCatalog = `[
  {"id":"vendor/first","name":"Example Model"},
  {"id":"deepseek-v4.1-flash","name":"Old alias"},
  {"id":"deepseek-v4.1-flash-1017","name":"Old alias"},
  {"id":"` + flash1017 + `","name":"Flash","provider":"deepseek","context":100,"maxOutput":20},
  {"id":"` + flashAds + `","name":"Flash Ads","provider":"deepseek","free":true}
]`
)

func TestModelResolution(t *testing.T) {
	catalog := newModelCatalog([]byte(exampleCatalog), map[string]any{"preferAdsFree": true})
	for _, tc := range []struct{ raw, want string }{
		{``, fallbackModelID},
		{`null`, fallbackModelID},
		{`42`, fallbackModelID},
		{`"  "`, fallbackModelID},
		{`" vendor/first "`, "vendor/first"},
		{`"Unlisted/model"`, "Unlisted/model"},
		{`"` + flash1017 + `"`, flash1017},
		{`"` + flashAds + `"`, flashAds},
		{`"zai/glm-5.3-flash"`, "zai/glm-5.3-flash"},
		{`"custom/model-1017"`, "custom/model-1017"},
	} {
		if got := catalog.resolve(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("resolve(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := newModelCatalog([]byte(exampleCatalog), map[string]any{"defaultModel": "custom/default-1017"}).resolve(nil); got != "custom/default-1017" {
		t.Errorf("configured default must be sent as-is: got %q", got)
	}
}

func TestModelCatalogPublicResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		catalog modelCatalog
		ids     string
	}{
		{"configured models", newModelCatalog([]byte(exampleCatalog), nil), "vendor/first," + flash1017 + "," + flashAds},
		{"missing file", loadModelCatalog(filepath.Join(t.TempDir(), "missing.json"), nil), fallbackModelID},
		{"invalid JSON", newModelCatalog([]byte(`not JSON`), nil), fallbackModelID},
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
			var ids []string
			for _, model := range payload.Data {
				ids = append(ids, model.ID)
			}
			if payload.Object != "list" || strings.Join(ids, ",") != tc.ids {
				t.Fatalf("catalog: %s", w.Body)
			}
		})
	}
}

func TestGatewayRejectsUnprefixedModels(t *testing.T) {
	f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unprefixed model forwarded to account adapter")
		w.WriteHeader(500)
	})
	f.gateway.models = newModelCatalog([]byte(exampleCatalog), nil)
	for _, model := range []string{"deepseek-v4.1-flash", "deepseek-v4.1-flash-1017", "GLM-5.3-flash", "Example Model"} {
		body, err := json.Marshal(map[string]any{"model": model, "messages": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		code, response := f.request(t, "first", http.MethodPost, "/v1/chat/completions", string(body))
		expectStatus(t, code, http.StatusBadRequest, response)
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
