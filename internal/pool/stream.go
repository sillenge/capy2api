package pool

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Complete SSE events are inspected before being exposed. A tool ID split
// across network packets cannot race the next tool-result request.
func forwardSSE(w http.ResponseWriter, reader io.Reader, inspect func([]byte) error, rewrite func([]byte) ([]byte, error)) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), responseLimit)
	var frame bytes.Buffer
	var data []string
	flush := func() error {
		output := frame.Bytes()
		if len(data) > 0 {
			payload := []byte(strings.Join(data, "\n"))
			if string(payload) == "[DONE]" {
				if err := inspect(nil); err != nil {
					return err
				}
			} else {
				if rewrite != nil {
					transformed, err := rewrite(payload)
					if err != nil {
						return err
					}
					output = replaceSSEData(output, transformed)
				}
				if len(payload) > 0 {
					if err := inspect(payload); err != nil {
						return err
					}
				}
			}
		}
		if _, err := w.Write(output); err != nil {
			return err
		}
		if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		frame.Reset()
		data = nil
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if frame.Len()+len(line)+1 > responseLimit {
			return errors.New("上游响应单帧过大")
		}
		frame.WriteString(line)
		frame.WriteByte('\n')
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if frame.Len() > 0 {
		frame.WriteByte('\n')
		if err := flush(); err != nil {
			return err
		}
	}
	return inspect(nil)
}

// Partial IDs belong to one response until a choice finishes. Registering prefixes
// globally would falsely collide when concurrent streams both begin with "call_".
func (l *lease) inspector() func([]byte) error { return l.responseInspector(nil) }

type responseError struct {
	Code         json.RawMessage `json:"code"`
	Type         string          `json:"type"`
	UpstreamCode string          `json:"upstream_code"`
	Message      string          `json:"message"`
}

// Never persist arbitrary upstream messages, which may echo client content.
func (e responseError) reason() string {
	if e.UpstreamCode == regionUnsupported {
		return "当前地区不支持所选模型"
	}
	switch e.Message {
	case "登录会话已失效，请在管理页重新登录", "工具结果来自不同对话，请分别回填", "工具调用已结束，请刷新对话", "等待上游对话超时，未收到完整回答，请检查设备工作区和上游状态":
		return e.Message
	}
	switch e.Type {
	case "authentication_error":
		return "账号认证失败"
	case "rate_limit_error":
		return "上游请求频率受限"
	case "invalid_request_error":
		return "请求参数无效"
	}
	return ""
}

func (l *lease) responseInspector(record *requestRecord) func([]byte) error {
	pending := map[int]map[int]string{}
	return func(data []byte) error {
		var v struct {
			Error   *responseError `json:"error"`
			Choices []struct {
				Index        int     `json:"index"`
				FinishReason *string `json:"finish_reason"`
				Message      *struct {
					Calls []toolCall `json:"tool_calls"`
				} `json:"message"`
				Delta *struct {
					Calls []toolCall `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if data != nil {
			if err := json.Unmarshal(data, &v); err != nil {
				return err
			}
		}
		if v.Error != nil {
			code := 502
			raw := strings.Trim(string(v.Error.Code), `"`)
			if n, err := strconv.Atoi(raw); err == nil {
				code = n
			} else if v.Error.Type == "authentication_error" {
				code = 401
			}
			if record != nil {
				record.Status = 502
				if code >= 400 && code <= 599 {
					record.Status = code
				}
				record.FailureReason = v.Error.reason()
			}
			if code == http.StatusGatewayTimeout {
				l.timeout()
				return errAccountTimeout
			}
			l.cooldown(code, "")
		}
		var complete []string
		for _, choice := range v.Choices {
			if choice.Message != nil {
				for _, call := range choice.Message.Calls {
					if call.ID != "" {
						complete = append(complete, call.ID)
					}
				}
			}
			if choice.Delta != nil {
				if pending[choice.Index] == nil {
					pending[choice.Index] = map[int]string{}
				}
				for i, call := range choice.Delta.Calls {
					index := i
					if call.Index != nil {
						index = *call.Index
					}
					id := pending[choice.Index][index] + call.ID
					if len(id) > 8192 {
						return errors.New("上游工具 ID 过长")
					}
					pending[choice.Index][index] = id
				}
			}
			if choice.FinishReason != nil {
				for _, id := range pending[choice.Index] {
					complete = append(complete, id)
				}
				delete(pending, choice.Index)
			}
		}
		if data == nil {
			for _, calls := range pending {
				for _, id := range calls {
					complete = append(complete, id)
				}
			}
			clear(pending)
		}
		return l.rememberTools(complete)
	}
}
func (l *lease) rememberTools(ids []string) error {
	l.engine.mu.Lock()
	defer l.engine.mu.Unlock()
	now := time.Now()
	for _, id := range ids {
		if len(id) > 8192 {
			return errors.New("上游工具 ID 过长")
		}
		previous, ok := l.engine.owners[id]
		if ok && previous.Expires.After(now) && (previous.Hash != l.key.Hash || previous.AccountID != l.state.ID || previous.Epoch != l.state.Epoch) {
			return errors.New("上游工具 ID 冲突")
		}
	}
	for _, id := range ids {
		if id != "" {
			l.state.toolUntil = now.Add(toolWaitTimeout)
			l.engine.owners[id] = owner{Hash: l.key.Hash, AccountID: l.state.ID, Epoch: l.state.Epoch, Expires: now.Add(ownerTTL)}
		}
	}
	return nil
}

type toolCall struct {
	ID    string `json:"id"`
	Index *int   `json:"index"`
}

// replaceSSEData updates a frame's data field without disturbing event, id, or
// retry metadata. Multiline data is collapsed because the rewritten JSON is a
// single event payload.
func replaceSSEData(frame, payload []byte) []byte {
	lines := strings.Split(string(frame), "\n")
	var out bytes.Buffer
	wroteData := false
	for _, line := range lines {
		if strings.HasPrefix(line, "data:") {
			if !wroteData {
				out.WriteString("data: ")
				out.Write(payload)
				out.WriteByte('\n')
				wroteData = true
			}
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}
