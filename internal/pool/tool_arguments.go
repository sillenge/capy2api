package pool

import (
	"bytes"
	"encoding/json"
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

// buildToolArguments adapts Capy's fixed handler arguments to the first
// matching key in the caller's JSON Schema. It intentionally mirrors the
// adapter's historical behavior rather than attempting full schema validation.
func buildToolArguments(handler string, args map[string]any, tool *clientToolSpec) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	kind := ""
	for _, item := range forwardableToolKinds {
		if item.handler == handler {
			kind = item.kind
			break
		}
	}
	if kind == "" {
		return args
	}
	properties := schemaProperties(tool)
	pick := func(group, fallback string) string {
		for _, candidate := range argumentKeys[group] {
			if _, ok := properties[candidate]; ok {
				return candidate
			}
		}
		return fallback
	}
	value := func(keys ...string) any {
		for _, key := range keys {
			if v, ok := args[key]; ok && v != nil {
				return v
			}
		}
		return nil
	}
	str := func(v any) string {
		if v == nil {
			return ""
		}
		return jsString(v)
	}
	switch kind {
	case "run":
		return map[string]any{pick("command", "command"): str(value("command", "cmd", "script"))}
	case "read":
		out := map[string]any{pick("path", "path"): str(value("path", "file_path"))}
		if offset, ok := args["offset"].(json.Number); ok {
			out[pick("offset", "offset")] = offset
		} else if offset, ok := args["offset"].(float64); ok {
			out[pick("offset", "offset")] = offset
		}
		if limit, ok := args["limit"].(json.Number); ok {
			out[pick("limit", "limit")] = limit
		} else if limit, ok := args["limit"].(float64); ok {
			out[pick("limit", "limit")] = limit
		}
		return out
	case "write":
		return map[string]any{
			pick("path", "path"):       str(value("path", "file_path")),
			pick("content", "content"): str(value("content")),
		}
	case "edit":
		return map[string]any{
			pick("path", "path"):      str(value("path", "file_path")),
			pick("old", "old_string"): str(value("oldString", "old_string")),
			pick("new", "new_string"): str(value("newString", "new_string")),
		}
	case "patch":
		return map[string]any{pick("patch", "patch"): str(value("patch", "diff"))}
	default:
		return args
	}
}

func schemaProperties(tool *clientToolSpec) map[string]json.RawMessage {
	if tool == nil || len(tool.Params) == 0 {
		return nil
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(tool.Params, &schema) != nil {
		return nil
	}
	return schema.Properties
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
	var args map[string]any
	if rawArgs := fn["arguments"]; len(rawArgs) > 0 {
		var asText string
		if json.Unmarshal(rawArgs, &asText) == nil {
			dec := json.NewDecoder(bytes.NewBufferString(asText))
			dec.UseNumber()
			_ = dec.Decode(&args)
		} else {
			dec := json.NewDecoder(bytes.NewReader(rawArgs))
			dec.UseNumber()
			_ = dec.Decode(&args)
		}
	}
	mappedArgs, err := json.Marshal(buildToolArguments(handler, args, target))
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
