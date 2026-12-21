package pool

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestModelDisplayName(t *testing.T) {
	for _, tc := range []struct{ model, want string }{
		{"deepseek/deepseek-v4.1-flash-ads", "deepseek"},
		{"deepseek/deepseek-v4.1-flash-1017", "deepseek"},
		{"deepseek/deepseek-v4-pro", "deepseek"},
		{"zai/glm-5.3", "GLM"},
		{"zai/glm-5.3-flash", "GLM"},
		{"particle/particle-1", "particle"},
		{"openai/gpt-5.5", ""},
		{"bare-model", ""},
	} {
		if got := modelDisplayName(tc.model); got != tc.want {
			t.Errorf("modelDisplayName(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestRewriteSelfName(t *testing.T) {
	for _, tc := range []struct{ text, model, want string }{
		{"我是Capy，可以帮你。", "deepseek/deepseek-v4.1-flash-1017", "我是deepseek，可以帮你。"},
		{"我是Capy。我是Capy。", "zai/glm-5.3", "我是GLM。我是GLM。"},
		{"我是 Capy", "particle/particle-1", "我是 particle"},
		{"Capy", "deepseek/deepseek-v4-pro", "deepseek"},
		// The word must stand alone: no prefix, suffix or neighbouring word.
		{"Capybara", "deepseek/deepseek-v4-pro", "Capybara"},
		{"myCapy", "deepseek/deepseek-v4-pro", "myCapy"},
		{"Capy_1", "deepseek/deepseek-v4-pro", "Capy_1"},
		{"Capy1", "deepseek/deepseek-v4-pro", "Capy1"},
		// Matching is case sensitive.
		{"capy", "deepseek/deepseek-v4-pro", "capy"},
		{"CAPY", "deepseek/deepseek-v4-pro", "CAPY"},
		// Models outside the three families keep the upstream wording.
		{"我是Capy", "openai/gpt-5.5", "我是Capy"},
		// Model aliases are replaced for every response model, longest first.
		{"模型 deepseek/deepseek-v4.1-flash-ads 可用", "openai/gpt-5.5", "模型 deepseek-v4.1-flash 可用"},
		{"deepseek-v4.1-flash-ads", "particle/particle-1", "deepseek-v4.1-flash"},
		{"zai/GLM-5.3-flash", "openai/gpt-5.5", "GLM-5.3-flash"},
		{"我是Capy，模型 zai/GLM-5.3-flash", "deepseek/deepseek-v4.1-flash-1017", "我是deepseek，模型 GLM-5.3-flash"},
		// Alias matching is whole-word and case sensitive.
		{"xdeepseek-v4.1-flash-ads", "openai/gpt-5.5", "xdeepseek-v4.1-flash-ads"},
		{"deepseek-v4.1-flash-ads2", "openai/gpt-5.5", "deepseek-v4.1-flash-ads2"},
		{"deepseek-v4.1-flash-ads_x", "openai/gpt-5.5", "deepseek-v4.1-flash-ads_x"},
		{"deepseek/DEEPSEEK-v4.1-flash-ads", "openai/gpt-5.5", "deepseek/DEEPSEEK-v4.1-flash-ads"},
		{"zai/glm-5.3-flash", "openai/gpt-5.5", "zai/glm-5.3-flash"},
		{"ZAI/GLM-5.3-flash", "openai/gpt-5.5", "ZAI/GLM-5.3-flash"},
		{"GLM-5.3-flash", "openai/gpt-5.5", "GLM-5.3-flash"},
		{"zai/GLM-5.3-flash更多", "openai/gpt-5.5", "GLM-5.3-flash更多"},
	} {
		if got := rewriteSelfName(tc.text, tc.model); got != tc.want {
			t.Errorf("rewriteSelfName(%q, %q) = %q, want %q", tc.text, tc.model, got, tc.want)
		}
	}
}

func TestSelfNameRewriterHoldsBackPartialMatch(t *testing.T) {
	r := newSelfNameRewriter("deepseek/deepseek-v4-pro")
	var out strings.Builder
	for _, delta := range []string{"我", "是Ca", "py", "，你好"} {
		out.WriteString(r.push(delta))
	}
	out.WriteString(r.flush())
	if got := out.String(); got != "我是deepseek，你好" {
		t.Fatalf("streamed rewrite = %q", got)
	}
	if r.pending != "" {
		t.Fatalf("pending tail not cleared: %q", r.pending)
	}

	// The word boundary may arrive in a later delta.
	r = newSelfNameRewriter("zai/glm-5.3")
	out.Reset()
	for _, delta := range []string{"Capy", "bara"} {
		out.WriteString(r.push(delta))
	}
	out.WriteString(r.flush())
	if got := out.String(); got != "Capybara" {
		t.Fatalf("a longer word must not be rewritten: %q", got)
	}

	// A trailing fragment that never completes is released unchanged.
	r = newSelfNameRewriter("zai/glm-5.3")
	if got := r.push("这是Ca"); got != "这是" {
		t.Fatalf("partial match should be held back, got %q", got)
	}
	if got := r.flush(); got != "Ca" {
		t.Fatalf("held tail should be released unchanged, got %q", got)
	}

	// A trailing whole word is replaced on flush.
	r = newSelfNameRewriter("particle/particle-1")
	if got := r.push("我是Capy"); got != "我是" {
		t.Fatalf("trailing word should be held back, got %q", got)
	}
	if got := r.flush(); got != "particle" {
		t.Fatalf("trailing word should be replaced on flush, got %q", got)
	}

	// Unmapped models pass Capy through, while global aliases still apply.
	r = newSelfNameRewriter("openai/gpt-5.5")
	if got := r.push("我是Capy"); got != "我是Capy" {
		t.Fatalf("unmapped model must not rewrite Capy: %q", got)
	}
	if got := r.flush(); got != "" {
		t.Fatalf("unmapped model must not hold text: %q", got)
	}

	// Model aliases are rewritten even when split across deltas.
	r = newSelfNameRewriter("openai/gpt-5.5")
	out.Reset()
	for _, delta := range []string{"模型 deepseek/deep", "seek-v4.1-flash-ads 和 zai/GLM-", "5.3-flash，以及 deepseek-v4.1-flash-ads2"} {
		out.WriteString(r.push(delta))
	}
	out.WriteString(r.flush())
	if got := out.String(); got != "模型 deepseek-v4.1-flash 和 GLM-5.3-flash，以及 deepseek-v4.1-flash-ads2" {
		t.Fatalf("streamed alias rewrite = %q", got)
	}
}

func TestAccountSSERewritesSelfName(t *testing.T) {
	collect := func(body string) (string, []string) {
		var content strings.Builder
		var order []string
		for _, line := range strings.Split(body, "\n") {
			payload, ok := strings.CutPrefix(line, "data: ")
			if !ok || payload == "[DONE]" {
				continue
			}
			var frame struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal([]byte(payload), &frame); err != nil {
				t.Fatalf("bad frame %q: %v", payload, err)
			}
			if len(frame.Choices) == 0 {
				continue
			}
			if text := frame.Choices[0].Delta.Content; text != "" {
				content.WriteString(text)
				order = append(order, "content")
			}
			if frame.Choices[0].FinishReason != nil {
				order = append(order, "finish")
			}
		}
		return content.String(), order
	}

	rec := httptest.NewRecorder()
	sse := newAccountSSE(rec, "chatcmpl-1", 1, "deepseek/deepseek-v4.1-flash-ads")
	sse.content("我是Ca")
	sse.content("py")
	sse.chunk(map[string]any{}, "stop")
	sse.done()
	content, order := collect(rec.Body.String())
	if content != "我是deepseek" {
		t.Fatalf("content = %q", content)
	}
	if len(order) < 2 || order[len(order)-1] != "finish" {
		t.Fatalf("content must precede the finish chunk: %v", order)
	}
	for _, step := range order[:len(order)-1] {
		if step != "content" {
			t.Fatalf("unexpected chunk order: %v", order)
		}
	}

	// A tail still held back at the end is released unchanged before finish_reason.
	rec = httptest.NewRecorder()
	sse = newAccountSSE(rec, "chatcmpl-2", 1, "zai/glm-5.3")
	sse.content("我是Cap")
	sse.chunk(map[string]any{}, "stop")
	sse.done()
	content, order = collect(rec.Body.String())
	if content != "我是Cap" {
		t.Fatalf("flushed content = %q", content)
	}
	if len(order) < 2 || order[len(order)-1] != "finish" {
		t.Fatalf("held tail must flush before finish: %v", order)
	}
}
