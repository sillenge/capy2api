package pool

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestPrepareToolScopeAcceptsNestedAndFlatDeclarations(t *testing.T) {
	scope, err := prepareToolScope(json.RawMessage(`[
		{"type":"function","function":{"name":"run_shell_command","description":"Run a shell command","parameters":{"properties":{"cmd":{"type":"string"}}}}},
		{"name":"read_file","parameters":{"properties":{"file_path":{"type":"string"}}}}
	]`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope.Tools) != 2 || scope.Tools[0].Name != "run_shell_command" || scope.Tools[1].Name != "read_file" {
		t.Fatalf("unexpected normalized tools: %#v", scope.Tools)
	}
	if scope.HandlerTools["bash"] != "run_shell_command" || scope.HandlerTools["read"] != "read_file" {
		t.Fatalf("unexpected handler mapping: %#v", scope.HandlerTools)
	}
}

func TestToolMatchingUsesAliasesThenSafeKeywordFallback(t *testing.T) {
	tools := parseClientToolSpecs(json.RawMessage(`[
		{"name":"write_file","description":"read data"},
		{"name":"device_exec"},
		{"name":"view_source"},
		{"name":"apply_patch"}
	]`))
	mapping := mapHandlerTools(tools)
	if mapping["bash"] != "device_exec" {
		t.Fatalf("keyword fallback did not find command tool: %#v", mapping)
	}
	if mapping["read"] != "view_source" {
		t.Fatalf("write_file was incorrectly matched as read: %#v", mapping)
	}
	if mapping["apply_patch"] != "apply_patch" {
		t.Fatalf("patch alias not found: %#v", mapping)
	}
}

func TestToolMatchingPrefersAliasOrderAndToolInputOrder(t *testing.T) {
	tools := []clientToolSpec{{Name: "shell"}, {Name: "run_shell_command"}, {Name: "execute_command"}}
	got := matchClientToolSpec("run", tools)
	if got == nil || got.Name != "execute_command" {
		t.Fatalf("expected alias priority to select execute_command, got %#v", got)
	}
	tools = []clientToolSpec{{Name: "custom_exec"}, {Name: "custom_command"}}
	got = matchClientToolSpec("run", tools)
	if got == nil || got.Name != "custom_exec" {
		t.Fatalf("expected input order for keyword fallback, got %#v", got)
	}
}

func TestParseToolChoiceAndAllowedHandlers(t *testing.T) {
	tools := []clientToolSpec{{Name: "execute_command"}, {Name: "read_file"}}
	mapping := mapHandlerTools(tools)
	cases := []struct {
		choice string
		want   []string
	}{
		{`"none"`, []string{}},
		{`"auto"`, []string{"bash", "read", "file_read"}},
		{`{"type":"function","function":{"name":"read_file"}}`, []string{"read", "file_read"}},
		{`{"type":"function","function":{"name":"missing"}}`, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.choice, func(t *testing.T) {
			scope := privateToolScope{Tools: tools, HandlerTools: mapping, Choice: parseToolChoiceSpec(json.RawMessage(tc.choice))}
			got := allowedToolHandlers(scope)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
				return
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestPrepareToolScopePreservesSchemaAndParallelSetting(t *testing.T) {
	scope, err := prepareToolScope(
		json.RawMessage(`[{"type":"function","function":{"name":"write_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]`),
		json.RawMessage(`"required"`),
		json.RawMessage(`false`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if scope.Choice.Mode != "required" || scope.Choice.Name != nil || scope.Parallel {
		t.Fatalf("unexpected scope flags: %#v", scope)
	}
	var schema map[string]any
	if err := json.Unmarshal(scope.Tools[0].Params, &schema); err != nil || schema["type"] != "object" {
		t.Fatalf("schema was not preserved: %s, err=%v", scope.Tools[0].Params, err)
	}
}

func TestPrepareToolScopeRejectsTooManyValidTools(t *testing.T) {
	tools := make([]map[string]any, maxClientTools+1)
	for i := range tools {
		tools[i] = map[string]any{"name": "tool" + strconv.Itoa(i)}
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	_, err = prepareToolScope(raw, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "tools 最多 256 个，当前 257 个") {
		t.Fatalf("expected tool limit error, got %v", err)
	}
}

func TestParseToolChoiceInvalidDefaultsToAuto(t *testing.T) {
	for _, raw := range []string{`null`, `17`, `"invalid"`, `{"type":"function","function":{"name":7}}`} {
		if got := parseToolChoiceSpec(json.RawMessage(raw)); got.Mode != "auto" || got.Name != nil {
			t.Errorf("%s: got %#v, want auto", raw, got)
		}
	}
}
