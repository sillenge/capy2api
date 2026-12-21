package pool

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	maxPromptUTF16     = 2_000_000
	privatePromptField = "__capyGoPrompt"
)

type promptError struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Type    string `json:"type"`
}

type promptMetadata struct {
	Prompt string       `json:"prompt,omitempty"`
	Title  string       `json:"title,omitempty"`
	Error  *promptError `json:"error,omitempty"`
}

// preparePrompt ports the OpenAI-message-to-Capy-prompt adapter out of the
// account process. Length and slicing intentionally use JavaScript UTF-16
// code units to preserve the existing API limits and title behavior.
func preparePrompt(messages json.RawMessage) promptMetadata {
	var rawMessages []json.RawMessage
	if err := json.Unmarshal(messages, &rawMessages); err != nil || rawMessages == nil || len(rawMessages) == 0 {
		return promptMetadata{Error: &promptError{Status: 400, Message: "messages 不能为空", Type: "invalid_request_error"}}
	}

	// Forward only client-provided text in request order, without role labels
	// or instructions synthesized from tool calls and non-text content.
	lines := make([]string, 0, len(rawMessages))
	for _, raw := range rawMessages {
		var message struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil {
			continue
		}
		if text := strings.TrimFunc(promptPart(message.Content), isJSWhitespace); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) == 0 {
		return promptMetadata{Error: &promptError{Status: 400, Message: "消息内容为空", Type: "invalid_request_error"}}
	}

	prompt := strings.Join(lines, "\n")
	length := utf16Length(prompt)
	if length > maxPromptUTF16 {
		return promptMetadata{Error: &promptError{
			Status: 400, Type: "context_too_long",
			Message: fmt.Sprintf("拼出来的对话有 %d 字符，超过上限 %d。请压缩会话（删掉旧消息或先做摘要）再请求。", length, maxPromptUTF16),
		}}
	}
	title := compressJSWhitespace(sliceUTF16(prompt, 60))
	return promptMetadata{Prompt: prompt, Title: title}
}

func rawString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func promptPart(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	content := decodeJS(raw)
	if text, ok := content.(string); ok {
		return text
	}
	items, ok := content.([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		var text string
		switch part := item.(type) {
		case string:
			text = part
		case map[string]any:
			if part["type"] == "text" {
				text, _ = part["text"].(string)
			}
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}
