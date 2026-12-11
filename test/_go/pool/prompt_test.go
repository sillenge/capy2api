package pool

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreparePromptSingleTurnAndMultimodalContent(t *testing.T) {
	got := preparePrompt(json.RawMessage(`[{"role":"user","content":"  hello  "}]`), true)
	if got.Error != nil || got.Prompt != "hello" || got.Title != "hello" {
		t.Fatalf("unexpected single-turn prompt: %#v", got)
	}

	got = preparePrompt(json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,hidden"}}]}]`), false)
	want := "look\n[图片：当前通道不支持，请改用文字描述]"
	if got.Error != nil || got.Prompt != want || got.Title != "look [图片：当前通道不支持，请改用文字描述]" {
		t.Fatalf("unexpected multimodal prompt: %#v", got)
	}
}

func TestPreparePromptConversationAndHistoryToolCalls(t *testing.T) {
	messages := json.RawMessage(`[
		{"role":"system","content":"be concise"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call-1","function":{"name":"lookup","arguments":{"query":"cats","n":2}}}]},
		{"role":"tool","tool_call_id":"call-1","content":"found 3"},
		{"role":"user","content":"summarize"}
	]`)
	got := preparePrompt(messages, true)
	if got.Error != nil {
		t.Fatal(got.Error)
	}
	want := "以下是系统指示，请在整段对话中始终遵守：\n" +
		"be concise\n\n" +
		"补充事实：你通过接口为远程调用方服务。你可以调用 bash，但命令会在调用方自己的电脑上执行，不在服务器上。\n" +
		"需要真实数据时先执行再回答，不要声称自己「没有执行环境」。\n\n" +
		"以下是对话记录，最后一条是你要回复的：\n" +
		"【助手】（上一轮调用工具：lookup({\"query\":\"cats\",\"n\":2})）\n" +
		"【工具结果】found 3\n" +
		"【用户】summarize\n【助手】"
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
		{"empty array", `[]`, "messages 不能为空"},
		{"empty content", `[{"role":"user","content":"  "}]`, "消息内容为空"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := preparePrompt(json.RawMessage(tc.messages), true)
			if got.Error == nil || got.Error.Status != 400 || got.Error.Message != tc.want {
				t.Fatalf("unexpected error: %#v", got.Error)
			}
		})
	}

	accepted := preparePrompt(json.RawMessage(`[{"role":"user","content":"`+strings.Repeat("😀", 1_000_000)+`"}]`), false)
	if accepted.Error != nil || utf16Length(accepted.Prompt) != maxPromptUTF16 {
		t.Fatalf("exact UTF-16 limit should pass: error=%#v length=%d", accepted.Error, utf16Length(accepted.Prompt))
	}
	rejected := preparePrompt(json.RawMessage(`[{"role":"user","content":"`+strings.Repeat("😀", 1_000_001)+`"}]`), false)
	if rejected.Error == nil || rejected.Error.Type != "context_too_long" || !strings.Contains(rejected.Error.Message, "2000002 字符") {
		t.Fatalf("unexpected over-limit result: %#v", rejected.Error)
	}
}

func TestPreparePromptTitleUsesUTF16SliceAndWhitespace(t *testing.T) {
	text := strings.Repeat("a", 59) + "😀" + "  rest"
	got := preparePrompt(json.RawMessage(`[{"role":"user","content":`+mustJSON(t, text)+`}]`), false)
	want := strings.Repeat("a", 59) + "�"
	if got.Error != nil || got.Title != want {
		t.Fatalf("expected UTF-16 boundary title %q, got %#v", want, got)
	}

	got = preparePrompt(json.RawMessage(`[{"role":"user","content":"a\n\n  b"}]`), false)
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
