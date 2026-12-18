package pool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

var argumentKeys = map[string][]string{
	"command": {"command", "cmd", "shell_command", "script", "input", "code", "command_line"},
	"path":    {"path", "file_path", "filepath", "filename", "file", "target_file", "absolute_path"},
	"content": {"content", "text", "file_text", "contents", "new_content", "data"},
	"old":     {"old_string", "oldString", "old_text", "oldText", "find", "search", "pattern"},
	"new":     {"new_string", "newString", "new_text", "newText", "replace", "replacement", "replace_with"},
	"patch":   {"patch", "diff", "patch_text", "input"},
	"offset":  {"offset", "start_line", "startLine", "from"},
	"limit":   {"limit", "lines", "num_lines", "numLines", "count", "to"},
}

type argumentSchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
	Additional json.RawMessage            `json:"additionalProperties"`
}

type toolArgumentError struct{ message string }

func (e *toolArgumentError) Error() string { return e.message }

// Adapt the top-level argument names, not the contents of user files or commands.
// Forward only declared extensions; private handler metadata must stay private.
func buildToolArguments(handler string, args map[string]any, tool *clientToolSpec) (map[string]any, error) {
	if tool == nil {
		return args, nil
	}
	var schema argumentSchema
	if len(tool.Params) > 0 && json.Unmarshal(tool.Params, &schema) != nil {
		return nil, &toolArgumentError{fmt.Sprintf("工具 %q 的参数 Schema 无效", tool.Name)}
	}
	strict := string(schema.Additional) == "false"
	required := make(map[string]bool, len(schema.Required))
	for _, key := range schema.Required {
		required[key] = true
	}
	out := make(map[string]any)
	for key, v := range args {
		if _, ok := schema.Properties[key]; ok || (!strict && required[key]) {
			out[key] = v
		}
	}
	// Prefer a required alias over an optional one. Never synthesize an empty
	// command, path or file content when the upstream argument is absent.
	mapField := func(group, fallback string, sources ...string) {
		dest := ""
		for _, key := range argumentKeys[group] {
			if _, ok := schema.Properties[key]; !ok && (strict || !required[key]) {
				continue
			}
			if dest == "" || required[key] {
				dest = key
			}
			if required[key] {
				break
			}
		}
		if dest == "" {
			if strict {
				return
			}
			dest = fallback
		}
		for _, src := range sources {
			if v, ok := args[src]; ok && v != nil {
				out[dest] = v
				return
			}
		}
	}
	kind := ""
	for _, item := range forwardableToolKinds {
		if item.handler == handler {
			kind = item.kind
			break
		}
	}
	var description string
	switch kind {
	case "run":
		mapField("command", "command", "command", "cmd", "script")
		description = "Run a shell command"
	case "read":
		mapField("path", "path", "path", "file_path")
		mapField("offset", "offset", "offset")
		mapField("limit", "limit", "limit")
		description = "Read a file"
	case "write":
		mapField("path", "path", "path", "file_path")
		mapField("content", "content", "content")
		description = "Write a file"
	case "edit":
		mapField("path", "path", "path", "file_path")
		mapField("old", "old_string", "oldString", "old_string")
		mapField("new", "new_string", "newString", "new_string")
		description = "Edit a file"
	case "patch":
		mapField("patch", "patch", "patch", "diff")
		description = "Apply a patch"
	default:
		return args, nil
	}
	for _, key := range schema.Required {
		v, ok := out[key]
		if key == "description" {
			text, _ := v.(string)
			if strings.TrimSpace(text) != "" {
				continue
			}
			raw, declared := schema.Properties[key]
			if (!strict || declared) && acceptsDescription(raw, description) {
				out[key] = description
				continue
			}
		} else if ok {
			continue
		}
		return nil, &toolArgumentError{fmt.Sprintf("工具 %q 缺少可用的必填参数 %q，无法自动补齐", tool.Name, key)}
	}
	return out, nil
}

// Do not invent a value for a non-string or constrained description.
func acceptsDescription(raw json.RawMessage, description string) bool {
	if len(raw) == 0 || string(raw) == "true" {
		return true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for name, value := range fields {
		switch name {
		case "type":
			var types []string
			if string(value) != `"string"` && (json.Unmarshal(value, &types) != nil || !slices.Contains(types, "string")) {
				return false
			}
		case "minLength", "maxLength":
			var n int
			// All generated descriptions are ASCII.
			if json.Unmarshal(value, &n) != nil || (name == "minLength" && len(description) < n) || (name == "maxLength" && len(description) > n) {
				return false
			}
		case "description", "title", "examples", "default", "$comment":
		default:
			return false
		}
	}
	return true
}

// rewriteToolCallPayload translates private Capy handler names and arguments
// to the public tool names and shapes for both non-stream and SSE responses.
func rewriteToolCallPayload(data []byte, scope privateToolScope) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	var choices []json.RawMessage
	if json.Unmarshal(root["choices"], &choices) != nil {
		return data, nil
	}
	changed := false
	for i, rawChoice := range choices {
		var choice map[string]json.RawMessage
		if json.Unmarshal(rawChoice, &choice) != nil {
			continue
		}
		for _, field := range []string{"message", "delta"} {
			rawMessage, ok := choice[field]
			if !ok {
				continue
			}
			var message map[string]json.RawMessage
			if json.Unmarshal(rawMessage, &message) != nil {
				continue
			}
			rawCalls, ok := message["tool_calls"]
			if !ok {
				continue
			}
			var calls []json.RawMessage
			if json.Unmarshal(rawCalls, &calls) != nil {
				continue
			}
			for j, rawCall := range calls {
				mapped, didChange, err := rewriteToolCall(rawCall, scope)
				if err != nil {
					return nil, err
				}
				if didChange {
					calls[j] = mapped
					changed = true
				}
			}
			if changed {
				encodedCalls, err := json.Marshal(calls)
				if err != nil {
					return nil, err
				}
				message["tool_calls"] = encodedCalls
				encodedMessage, err := json.Marshal(message)
				if err != nil {
					return nil, err
				}
				choice[field] = encodedMessage
			}
		}
		encodedChoice, err := json.Marshal(choice)
		if err != nil {
			return nil, err
		}
		choices[i] = encodedChoice
	}
	if !changed {
		return data, nil
	}
	encodedChoices, err := json.Marshal(choices)
	if err != nil {
		return nil, err
	}
	root["choices"] = encodedChoices
	return json.Marshal(root)
}

func rewriteToolCall(rawCall json.RawMessage, scope privateToolScope) (json.RawMessage, bool, error) {
	var call map[string]json.RawMessage
	if json.Unmarshal(rawCall, &call) != nil {
		return rawCall, false, nil
	}
	var fn map[string]json.RawMessage
	if json.Unmarshal(call["function"], &fn) != nil || fn == nil {
		return rawCall, false, nil
	}
	var handler string
	if json.Unmarshal(fn["name"], &handler) != nil {
		return rawCall, false, nil
	}
	mappedName := scope.HandlerTools[handler]
	if mappedName == "" {
		return rawCall, false, nil
	}
	var target *clientToolSpec
	for i := range scope.Tools {
		if scope.Tools[i].Name == mappedName {
			target = &scope.Tools[i]
			break
		}
	}
	rawArgs := fn["arguments"]
	var asText string
	if len(rawArgs) > 0 && rawArgs[0] == '"' && json.Unmarshal(rawArgs, &asText) == nil {
		rawArgs = []byte(asText)
	}
	var args map[string]any
	dec := json.NewDecoder(bytes.NewReader(rawArgs))
	dec.UseNumber()
	if !json.Valid(rawArgs) || dec.Decode(&args) != nil || args == nil {
		return nil, false, &toolArgumentError{fmt.Sprintf("工具 %q 的参数不是有效的 JSON 对象", mappedName)}
	}
	adapted, err := buildToolArguments(handler, args, target)
	if err != nil {
		return nil, false, err
	}
	mappedArgs, err := json.Marshal(adapted)
	if err != nil {
		return nil, false, err
	}
	name, _ := json.Marshal(mappedName)
	arguments, _ := json.Marshal(string(mappedArgs))
	fn["name"] = name
	fn["arguments"] = arguments
	encodedFunction, err := json.Marshal(fn)
	if err != nil {
		return nil, false, err
	}
	call["function"] = encodedFunction
	encodedCall, err := json.Marshal(call)
	return encodedCall, true, err
}
