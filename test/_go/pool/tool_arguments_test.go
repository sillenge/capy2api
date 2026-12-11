package pool

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestBuildToolArgumentsUsesDeclaredSchema(t *testing.T) {
	scope, err := prepareToolScope(json.RawMessage(`[
		{"type":"function","function":{"name":"execute_command","parameters":{"properties":{"cmd":{}}}}},
		{"type":"function","function":{"name":"read_file","parameters":{"properties":{"file_path":{},"start_line":{},"num_lines":{}}}}},
		{"type":"function","function":{"name":"write_file","parameters":{"properties":{"path":{},"text":{}}}}},
		{"type":"function","function":{"name":"edit_file","parameters":{"properties":{"path":{},"find":{},"replace":{}}}}},
		{"type":"function","function":{"name":"apply_patch","parameters":{"properties":{"diff":{}}}}}
	]`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		handler string
		args    map[string]any
		want    string
	}{
		{"bash", map[string]any{"command": "ls -la", "extra": true}, `{"cmd":"ls -la"}`},
		{"read", map[string]any{"path": "/tmp/a", "offset": json.Number("3"), "limit": json.Number("20")}, `{"file_path":"/tmp/a","num_lines":20,"start_line":3}`},
		{"file_write", map[string]any{"path": "a.txt", "content": "hello"}, `{"path":"a.txt","text":"hello"}`},
		{"edit", map[string]any{"path": "a.txt", "oldString": "old", "newString": "new"}, `{"find":"old","path":"a.txt","replace":"new"}`},
		{"apply_patch", map[string]any{"patch": "*** Begin Patch"}, `{"diff":"*** Begin Patch"}`},
	}
	for _, tc := range cases {
		t.Run(tc.handler, func(t *testing.T) {
			mapped := scope.HandlerTools[tc.handler]
			var tool *clientToolSpec
			for i := range scope.Tools {
				if scope.Tools[i].Name == mapped {
					tool = &scope.Tools[i]
				}
			}
			got, err := json.Marshal(buildToolArguments(tc.handler, tc.args, tool))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRewriteToolCallPayloadForCompletionAndStream(t *testing.T) {
	scope, err := prepareToolScope(json.RawMessage(`[
		{"type":"function","function":{"name":"execute_command","parameters":{"properties":{"cmd":{}}}}},
		{"type":"function","function":{"name":"read_file","parameters":{"properties":{"file_path":{}}}}}
	]`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"choices":[{"message":{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"read","arguments":"{\"path\":\"/tmp/a\"}"}}]}}]}`,
	} {
		got, err := rewriteToolCallPayload([]byte(input), scope)
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Choices []struct {
				Message map[string]json.RawMessage `json:"message"`
				Delta   map[string]json.RawMessage `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(got, &payload); err != nil {
			t.Fatal(err)
		}
		container := payload.Choices[0].Message
		if container == nil {
			container = payload.Choices[0].Delta
		}
		var calls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		if err := json.Unmarshal(container["tool_calls"], &calls); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || calls[0].ID == "" {
			t.Fatalf("tool call identity was not preserved: %s", got)
		}
		if strings.Contains(input, `"name":"bash"`) {
			if calls[0].Function.Name != "execute_command" || calls[0].Function.Arguments != `{"cmd":"pwd"}` {
				t.Fatalf("unexpected command mapping: %#v", calls[0])
			}
		} else if calls[0].Function.Name != "read_file" || calls[0].Function.Arguments != `{"file_path":"/tmp/a"}` {
			t.Fatalf("unexpected read mapping: %#v", calls[0])
		}
	}
}

func TestGatewayRewritesRawToolCallsForJSONAndSSE(t *testing.T) {
	const body = `{"messages":[],"tools":[{"type":"function","function":{"name":"execute_command","parameters":{"properties":{"cmd":{}}}}}]}`
	t.Run("json", func(t *testing.T) {
		f := newGateway(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"call_json","type":"function","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}}]}`))
		})
		status, got := f.request(t, "first", http.MethodPost, "/v1/chat/completions", body)
		expectStatus(t, status, http.StatusOK, got)
		assertMappedToolResponse(t, got, false)
	})
	t.Run("sse", func(t *testing.T) {
		f := newGateway(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_sse\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":\"{\\\"command\\\":\\\"pwd\\\"}\"}}]}}]}\n\ndata: [DONE]\n\n"))
		})
		status, got := f.request(t, "first", http.MethodPost, "/v1/chat/completions", body)
		expectStatus(t, status, http.StatusOK, got)
		assertMappedToolResponse(t, got, true)
	})
}

func assertMappedToolResponse(t *testing.T, response string, sse bool) {
	t.Helper()
	payload := response
	if sse {
		for _, line := range strings.Split(response, "\n") {
			if strings.HasPrefix(line, "data: ") && line != "data: [DONE]" {
				payload = strings.TrimPrefix(line, "data: ")
				break
			}
		}
	}
	var root struct {
		Choices []struct {
			Message map[string]json.RawMessage `json:"message"`
			Delta   map[string]json.RawMessage `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(payload), &root); err != nil {
		t.Fatalf("invalid tool response: %v: %s", err, response)
	}
	if len(root.Choices) != 1 {
		t.Fatalf("unexpected choices: %s", response)
	}
	container := root.Choices[0].Message
	if container == nil {
		container = root.Choices[0].Delta
	}
	var calls []struct {
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(container["tool_calls"], &calls); err != nil || len(calls) != 1 {
		t.Fatalf("missing mapped tool call: %v: %s", err, response)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid mapped arguments: %v", err)
	}
	if calls[0].Function.Name != "execute_command" || args["cmd"] != "pwd" || len(args) != 1 {
		t.Fatalf("unexpected mapped tool call: %#v args=%#v", calls[0], args)
	}
}
