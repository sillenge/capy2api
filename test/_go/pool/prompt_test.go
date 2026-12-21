package pool

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreparePromptSingleTurnAndMultimodalContent(t *testing.T) {
	got := preparePrompt(json.RawMessage(`[{"role":"user","content":"  hello  "}]`))
	if got.Error != nil || got.Prompt != "hello" || got.Title != "hello" {
		t.Fatalf("unexpected single-turn prompt: %#v", got)
	}

	got = preparePrompt(json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,hidden"}}]}]`))
	if got.Error != nil || got.Prompt != "look" || got.Title != "look" {
		t.Fatalf("unexpected multimodal prompt: %#v", got)
	}
}

func TestPreparePromptConversationAndHistoryToolCalls(t *testing.T) {
	messages := json.RawMessage(`[
		{"role":"user","content":"first"},
		{"role":"system","content":"be concise"},
		{"role":"assistant","content":"checking"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call-1","function":{"name":"lookup","arguments":{"query":"cats","n":2}}}]},
		{"role":"tool","tool_call_id":"call-1","content":"found 3"},
		{"role":"user","content":"summarize"}
	]`)
	got := preparePrompt(messages)
	if got.Error != nil {
		t.Fatal(got.Error)
	}
	want := "first\nbe concise\nchecking\nfound 3\nsummarize"
	if got.Prompt != want {
		t.Fatalf("prompt mismatch\n got: %q\nwant: %q", got.Prompt, want)
	}
	if got.Title != compressJSWhitespace(sliceUTF16(want, 60)) {
		t.Fatalf("title mismatch: %q", got.Title)
	}
}

func TestPreparePromptErrorsAndUTF16Limits(t *testing.T) {
	for _, tc := range []struct {
		name, messages, want string
	}{
		{"image only", `[{"role":"user","content":[{"type":"image_url"}]}]`, "消息内容为空"},
		{"empty array", `[]`, "messages 不能为空"},
		{"empty content", `[{"role":"user","content":"  "}]`, "消息内容为空"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := preparePrompt(json.RawMessage(tc.messages))
			if got.Error == nil || got.Error.Status != 400 || got.Error.Message != tc.want {
				t.Fatalf("unexpected error: %#v", got.Error)
			}
		})
	}

	accepted := preparePrompt(json.RawMessage(`[{"role":"user","content":"` + strings.Repeat("😀", 1_000_000) + `"}]`))
	if accepted.Error != nil || utf16Length(accepted.Prompt) != maxPromptUTF16 {
		t.Fatalf("exact UTF-16 limit should pass: error=%#v length=%d", accepted.Error, utf16Length(accepted.Prompt))
	}
	rejected := preparePrompt(json.RawMessage(`[{"role":"user","content":"` + strings.Repeat("😀", 1_000_001) + `"}]`))
	if rejected.Error == nil || rejected.Error.Type != "context_too_long" || !strings.Contains(rejected.Error.Message, "2000002 字符") {
		t.Fatalf("unexpected over-limit result: %#v", rejected.Error)
	}
}

func TestPreparePromptTitleUsesUTF16SliceAndWhitespace(t *testing.T) {
	text := strings.Repeat("a", 59) + "😀" + "  rest"
	got := preparePrompt(json.RawMessage(`[{"role":"user","content":` + mustJSON(t, text) + `}]`))
	want := strings.Repeat("a", 59) + "�"
	if got.Error != nil || got.Title != want {
		t.Fatalf("expected UTF-16 boundary title %q, got %#v", want, got)
	}

	got = preparePrompt(json.RawMessage(`[{"role":"user","content":"a\n\n  b"}]`))
	if got.Title != "a b" {
		t.Fatalf("whitespace was not compressed: %q", got.Title)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
