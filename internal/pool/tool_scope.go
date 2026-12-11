package pool

import (
	"encoding/json"
	"strconv"
	"strings"
)

const (
	privateToolScopeField = "__capyGoToolScope"
	maxClientTools        = 256
)

type clientToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Params      json.RawMessage `json:"params"`
}

type toolChoiceSpec struct {
	Mode string  `json:"mode"`
	Name *string `json:"name"`
}

type privateToolScope struct {
	Tools        []clientToolSpec  `json:"tools"`
	Choice       toolChoiceSpec    `json:"choice"`
	Parallel     bool              `json:"parallel"`
	HandlerTools map[string]string `json:"handlerTools"`
}

type toolKindSpec struct {
	handler string
	kind    string
}

var forwardableToolKinds = [...]toolKindSpec{
	{"bash", "run"},
	{"read", "read"},
	{"file_read", "read"},
	{"file_write", "write"},
	{"edit", "edit"},
	{"apply_patch", "patch"},
}

var toolAliases = map[string][]string{
	"run":   {"execute_command", "run_command", "run_shell_command", "run_terminal_cmd", "shell_exec", "execute_bash", "terminal", "shell", "bash", "exec", "command", "execute", "run"},
	"read":  {"read_file", "file_read", "view_file", "read_text_file", "open_file", "cat", "read", "view"},
	"write": {"write_file", "file_write", "create_file", "write_to_file", "save_file", "write_file_content", "write"},
	"edit":  {"edit_file", "replace_in_file", "str_replace_editor", "str_replace", "edit", "modify_file"},
	"patch": {"apply_patch", "patch_file", "patch"},
}

type toolKeywords struct{ hit, miss []string }

var toolKeywordRules = map[string]toolKeywords{
	"run":   {[]string{"exec", "command", "shell", "bash", "terminal"}, []string{"read", "write", "edit", "patch", "list", "glob", "search"}},
	"read":  {[]string{"read", "cat", "view", "open", "load", "head", "tail"}, []string{"write", "save", "create", "edit", "patch", "replace", "delete", "remove"}},
	"write": {[]string{"write", "save", "create", "put", "append"}, []string{"read", "edit", "patch", "replace", "delete", "remove", "list"}},
	"edit":  {[]string{"edit", "replace", "modify", "update", "str_replace"}, []string{"read", "write", "create", "delete", "remove", "list"}},
	"patch": {[]string{"patch", "diff"}, []string{"read", "write", "create", "delete", "remove"}},
}

// prepareToolScope translates untrusted OpenAI tool declarations into a small,
// private scope consumed by the account adapter. The caller must overwrite any
// body field with the same name before forwarding it over the account socket.
func prepareToolScope(rawTools, rawChoice, rawParallel json.RawMessage) (privateToolScope, error) {
	tools := parseClientToolSpecs(rawTools)
	if len(tools) > maxClientTools {
		return privateToolScope{}, reject(400, "tools 最多 256 个，当前 "+strconv.Itoa(len(tools))+" 个。请精简后再请求。")
	}
	var parallelValue any
	_ = json.Unmarshal(rawParallel, &parallelValue)
	parallel := true
	if b, ok := parallelValue.(bool); ok && !b {
		parallel = false
	}
	return privateToolScope{
		Tools:        tools,
		Choice:       parseToolChoiceSpec(rawChoice),
		Parallel:     parallel,
		HandlerTools: mapHandlerTools(tools),
	}, nil
}

func parseClientToolSpecs(raw json.RawMessage) []clientToolSpec {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]clientToolSpec, 0, len(list))
	for _, rawTool := range list {
		var tool map[string]json.RawMessage
		if json.Unmarshal(rawTool, &tool) != nil || tool == nil {
			continue
		}
		fn := tool
		if nested := tool["function"]; len(nested) != 0 {
			var value map[string]json.RawMessage
			if json.Unmarshal(nested, &value) == nil && value != nil {
				fn = value
			}
		}
		var name string
		if json.Unmarshal(fn["name"], &name) != nil || name == "" {
			continue
		}
		var description string
		_ = json.Unmarshal(fn["description"], &description)
		params := fn["parameters"]
		if !jsonTruthy(params) {
			params = fn["input_schema"]
		}
		if !jsonTruthy(params) {
			params = nil
		}
		out = append(out, clientToolSpec{Name: name, Description: description, Params: params})
	}
	return out
}

func jsonTruthy(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	default:
		return true
	}
}

func parseToolChoiceSpec(raw json.RawMessage) toolChoiceSpec {
	choice := toolChoiceSpec{Mode: "auto"}
	var value any
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return choice
	}
	if s, ok := value.(string); ok {
		switch s {
		case "none", "required", "auto":
			choice.Mode = s
		}
		return choice
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return choice
	}
	if obj["type"] == "function" {
		if fn, ok := obj["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				choice.Mode, choice.Name = "function", &name
				return choice
			}
		}
	}
	if mode, ok := obj["type"].(string); ok && (mode == "auto" || mode == "none" || mode == "required") {
		choice.Mode = mode
	}
	return choice
}

func toolNameNorm(value string) string {
	value = strings.ToLower(value)
	var b strings.Builder
	underscore := false
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			underscore = false
		} else if !underscore && b.Len() > 0 {
			b.WriteByte('_')
			underscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func matchClientToolSpec(kind string, tools []clientToolSpec) *clientToolSpec {
	if len(tools) == 0 {
		return nil
	}
	for _, alias := range toolAliases[kind] {
		for i := range tools {
			if toolNameNorm(tools[i].Name) == alias {
				return &tools[i]
			}
		}
	}
	rule, ok := toolKeywordRules[kind]
	if !ok {
		return nil
	}
	for i := range tools {
		name := toolNameNorm(tools[i].Name)
		if hasAny(name, rule.miss) {
			continue
		}
		if hasAny(name, rule.hit) {
			return &tools[i]
		}
	}
	for i := range tools {
		description := toolNameNorm(tools[i].Description)
		if description == "" || hasAny(description, rule.miss) {
			continue
		}
		if hasAny(description, rule.hit) {
			return &tools[i]
		}
	}
	return nil
}

func hasAny(value string, words []string) bool {
	for _, word := range words {
		if strings.Contains(value, word) {
			return true
		}
	}
	return false
}

func mapHandlerTools(tools []clientToolSpec) map[string]string {
	result := make(map[string]string, len(forwardableToolKinds))
	for _, handler := range forwardableToolKinds {
		if tool := matchClientToolSpec(handler.kind, tools); tool != nil {
			result[handler.handler] = tool.Name
		}
	}
	return result
}

func allowedToolHandlers(scope privateToolScope) []string {
	if scope.Choice.Mode == "none" {
		return []string{}
	}
	out := make([]string, 0, len(scope.HandlerTools))
	for _, handler := range forwardableToolKinds {
		name := scope.HandlerTools[handler.handler]
		if name == "" {
			continue
		}
		if scope.Choice.Mode == "function" && (scope.Choice.Name == nil || name != *scope.Choice.Name) {
			continue
		}
		out = append(out, handler.handler)
	}
	return out
}

func isAllowedToolHandler(scope privateToolScope, handler string) bool {
	for _, candidate := range allowedToolHandlers(scope) {
		if candidate == handler {
			return true
		}
	}
	return false
}
