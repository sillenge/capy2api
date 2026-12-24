package pool

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

type accountSSE struct {
	w         http.ResponseWriter
	id, model string
	created   int64
	closed    bool
	emitted   strings.Builder
	rewriter  *selfNameRewriter
}

func newAccountSSE(w http.ResponseWriter, id string, created int64, model string) *accountSSE {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	s := &accountSSE{w: w, id: id, created: created, model: publicModelID(model), rewriter: newSelfNameRewriter(model)}
	s.chunk(map[string]any{"role": "assistant", "content": ""}, "")
	return s
}

func (s *accountSSE) chunk(delta map[string]any, finish string) {
	if s.closed {
		return
	}
	// A finish chunk must not overtake text the rewriter is still holding back.
	if finish != "" {
		s.flushContent()
	}
	var f any
	if finish != "" {
		f = finish
	}
	payload := map[string]any{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": f}}}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", jsonBytes(payload))
	s.flush()
}

// HTTP polling returns cumulative snapshots. Never replay a completed prefix
// or append a second, divergent version of a reply already sent over SSE.
func (s *accountSSE) snapshot(text string) {
	if rest, ok := strings.CutPrefix(text, s.emitted.String()); ok && rest != "" {
		s.content(rest)
	}
}

func (s *accountSSE) content(text string) {
	s.emitted.WriteString(text)
	if out := s.rewriter.push(text); out != "" {
		s.chunk(map[string]any{"content": out}, "")
	}
}

// flushContent emits the tail the rewriter held back while it waited for a
// possible match to complete.
func (s *accountSSE) flushContent() {
	if out := s.rewriter.flush(); out != "" {
		s.chunk(map[string]any{"content": out}, "")
	}
}

func (s *accountSSE) ping() {
	if s.closed {
		return
	}
	_, _ = io.WriteString(s.w, ": ping\n\n")
	s.flush()
}

func (s *accountSSE) usage(u tokenUsage) {
	if s.closed {
		return
	}
	p := map[string]any{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": []any{}, "usage": u.responseObject()}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", jsonBytes(p))
}

func (s *accountSSE) done() {
	if s.closed {
		return
	}
	s.flushContent()
	_, _ = io.WriteString(s.w, "data: [DONE]\n\n")
	s.closed = true
	s.flush()
}

func (s *accountSSE) writeError(p map[string]any) {
	if s.closed {
		return
	}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\ndata: [DONE]\n\n", jsonBytes(p))
	s.closed = true
}

func (s *accountSSE) flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}
