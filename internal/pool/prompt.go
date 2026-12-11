package pool

import (
	"bytes"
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
func preparePrompt(messages json.RawMessage, capabilityHint bool) promptMetadata {
	var rawMessages []json.RawMessage
	if err := json.Unmarshal(messages, &rawMessages); err != nil || rawMessages == nil || len(rawMessages) == 0 {
		return promptMetadata{Error: &promptError{Status: 400, Message: "messages 不能为空", Type: "invalid_request_error"}}
	}

	type turn struct{ role, text string }
	turns := make([]turn, 0, len(rawMessages))
	for _, raw := range rawMessages {
		var message map[string]json.RawMessage
		if json.Unmarshal(raw, &message) != nil || message == nil {
			continue
		}
		role := rawString(message["role"])
		text := strings.TrimFunc(promptPart(message["content"]), isJSWhitespace)
		if role == "assistant" {
			var calls []json.RawMessage
			if json.Unmarshal(message["tool_calls"], &calls) == nil && len(calls) > 0 {
				formatted := make([]string, 0, len(calls))
				for _, call := range calls {
					formatted = append(formatted, promptToolCall(call))
				}
				callText := "（上一轮调用工具：" + strings.Join(formatted, "；") + "）"
				if text != "" {
					text += "\n" + callText
				} else {
					text = callText
				}
			}
		}
		if text != "" {
			turns = append(turns, turn{role: role, text: text})
		}
	}
	if len(turns) == 0 {
		return promptMetadata{Error: &promptError{Status: 400, Message: "消息内容为空", Type: "invalid_request_error"}}
	}

	systems := make([]string, 0, len(turns))
	rest := make([]turn, 0, len(turns))
	for _, item := range turns {
		if item.role == "system" {
			systems = append(systems, item.text)
		} else {
			rest = append(rest, item)
		}
	}

	var prompt string
	if len(systems) == 0 && len(rest) == 1 && rest[0].role == "user" {
		prompt = rest[0].text
	} else {
		lines := make([]string, 0, len(turns)+8)
		if len(systems) > 0 {
			lines = append(lines, "以下是系统指示，请在整段对话中始终遵守：")
			lines = append(lines, systems...)
			lines = append(lines, "")
		}
		if capabilityHint {
			lines = append(lines,
				"补充事实：你通过接口为远程调用方服务。你可以调用 bash，但命令会在调用方自己的电脑上执行，不在服务器上。",
				"需要真实数据时先执行再回答，不要声称自己「没有执行环境」。",
				"")
		}
		lines = append(lines, "以下是对话记录，最后一条是你要回复的：")
		for _, item := range rest {
			label := "用户"
			if item.role == "assistant" {
				label = "助手"
			} else if item.role == "tool" {
				label = "工具结果"
			}
			lines = append(lines, "【"+label+"】"+item.text)
		}
		lines = append(lines, "【助手】")
		prompt = strings.Join(lines, "\n")
	}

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
		var value any
		switch part := item.(type) {
		case string:
			value = part
		case map[string]any:
			switch part["type"] {
			case "text":
				value = part["text"]
			case "image_url":
				value = "[图片：当前通道不支持，请改用文字描述]"
			}
		}
		if jsTruthy(value) {
			parts = append(parts, jsString(value))
		}
	}
	return strings.Join(parts, "\n")
}

func promptToolCall(raw json.RawMessage) string {
	var call map[string]json.RawMessage
	_ = json.Unmarshal(raw, &call)
	function := call
	if fnRaw := call["function"]; jsRawTruthy(fnRaw) {
		var fn map[string]json.RawMessage
		if json.Unmarshal(fnRaw, &fn) == nil && fn != nil {
			function = fn
		} else {
			function = nil
		}
	}
	name := "tool"
	if function != nil {
		if nameRaw := function["name"]; jsRawTruthy(nameRaw) {
			name = jsString(decodeJS(nameRaw))
		}
	}

	args := "{}"
	if function != nil {
		if argsRaw, exists := function["arguments"]; exists {
			value := decodeJS(argsRaw)
			if value != nil {
				if _, isString := value.(string); isString {
					args = value.(string)
				} else if jsTruthy(value) {
					var compact bytes.Buffer
					if json.Compact(&compact, argsRaw) == nil {
						args = compact.String()
					} else {
						args = ""
					}
				} else {
					args = jsString(value)
				}
			}
		}
	}
	return name + "(" + sliceUTF16(args, 400) + ")"
}
