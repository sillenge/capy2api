package pool

import (
	"sort"
	"strings"
)

// capyWord is how the upstream assistant names itself. Only a whole word is
// replaced, so "Capybara", "myCapy" and "capy" stay untouched.
const capyWord = "Capy"

// outputContentRewrites are applied to every response's content regardless of
// the requested model. Matching is case sensitive and whole-word. Longer
// sources are listed first so a prefixed alias is not partially rewritten.
var outputContentRewrites = []textRewrite{
	{from: "deepseek-v4.1-flash-ads", to: "deepseek-v4.1-flash"},
	{from: "zai/GLM-5.3-flash", to: "GLM-5.3-flash"},
}

type textRewrite struct {
	from, to string
}

// modelDisplayName maps a resolved model ID to the word reported in place of
// Capy. Models outside the three free families keep the upstream wording.
func modelDisplayName(model string) string {
	lower := strings.ToLower(model)
	switch {
	case strings.Contains(lower, "deepseek"):
		return "deepseek"
	case strings.Contains(lower, "glm"):
		return "GLM"
	case strings.Contains(lower, "particle"):
		return "particle"
	}
	return ""
}

// isWordByte reports whether b continues a word. Only ASCII letters, digits and
// underscore count, so CJK text next to Capy still forms a word boundary.
func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// contentRewrites returns the ordered rewrite rules for one response: the
// global model-name replacements plus the model-specific Capy display name.
func contentRewrites(model string) []textRewrite {
	rules := append([]textRewrite(nil), outputContentRewrites...)
	for _, route := range modelRoutes {
		rules = append(rules, textRewrite{from: route.upstream, to: route.public})
	}
	if name := modelDisplayName(model); name != "" {
		rules = append(rules, textRewrite{from: capyWord, to: name})
	}
	sort.SliceStable(rules, func(i, j int) bool { return len(rules[i].from) > len(rules[j].from) })
	return rules
}

// selfNameRewriter replaces whole-word matches in streamed text. A trailing
// fragment that could still grow into a match is held back until the next
// delta or the end of the stream, so a match split across deltas still lands.
type selfNameRewriter struct {
	rules   []textRewrite
	pending string
	prev    byte
	started bool
}

func newSelfNameRewriter(model string) *selfNameRewriter {
	return &selfNameRewriter{rules: contentRewrites(model)}
}

// wordBefore reports whether the byte before index i continues a word. When i
// is the start of the buffer, the last byte already emitted decides.
func (r *selfNameRewriter) wordBefore(i int) bool {
	if i > 0 {
		return isWordByte(r.pending[i-1])
	}
	return r.started && isWordByte(r.prev)
}

func (r *selfNameRewriter) emitReplacement(out *strings.Builder, rule textRewrite) {
	out.WriteString(rule.to)
	if rule.to != "" {
		r.prev = rule.to[len(rule.to)-1]
	} else if rule.from != "" {
		r.prev = rule.from[len(rule.from)-1]
	}
	r.started = true
}

func (r *selfNameRewriter) emitByte(out *strings.Builder, b byte) {
	out.WriteByte(b)
	r.prev = b
	r.started = true
}

func (r *selfNameRewriter) partialMatch(rest string) bool {
	for _, rule := range r.rules {
		if len(rest) < len(rule.from) && strings.HasPrefix(rule.from, rest) {
			return true
		}
	}
	return false
}

// push returns the text that is safe to send now.
func (r *selfNameRewriter) push(text string) string {
	if r == nil {
		return text
	}
	r.pending += text
	var out strings.Builder
	i := 0
	for i < len(r.pending) {
		replaced, held := false, false
		for _, rule := range r.rules {
			if !strings.HasPrefix(r.pending[i:], rule.from) {
				continue
			}
			end := i + len(rule.from)
			if end == len(r.pending) {
				// The next byte decides whether this is a whole word.
				held = true
				break
			}
			if !isWordByte(r.pending[end]) && !r.wordBefore(i) {
				r.emitReplacement(&out, rule)
				i = end
				replaced = true
				break
			}
		}
		if replaced {
			continue
		}
		if held || r.partialMatch(r.pending[i:]) {
			// A partial word may still complete in the next delta.
			break
		}
		r.emitByte(&out, r.pending[i])
		i++
	}
	r.pending = r.pending[i:]
	return out.String()
}

// flush returns the held-back tail once the stream ends. A trailing match is a
// whole word there, because nothing follows it.
func (r *selfNameRewriter) flush() string {
	if r == nil || r.pending == "" {
		return ""
	}
	var out strings.Builder
	i := 0
	for i < len(r.pending) {
		replaced := false
		for _, rule := range r.rules {
			if !strings.HasPrefix(r.pending[i:], rule.from) {
				continue
			}
			end := i + len(rule.from)
			if !r.wordBefore(i) && (end == len(r.pending) || !isWordByte(r.pending[end])) {
				r.emitReplacement(&out, rule)
				i = end
				replaced = true
				break
			}
		}
		if replaced {
			continue
		}
		r.emitByte(&out, r.pending[i])
		i++
	}
	r.pending = ""
	return out.String()
}

// rewriteSelfName replaces every whole-word match in a complete response.
func rewriteSelfName(text, model string) string {
	rules := contentRewrites(model)
	var out strings.Builder
	i := 0
	for i < len(text) {
		replaced := false
		for _, rule := range rules {
			if !strings.HasPrefix(text[i:], rule.from) {
				continue
			}
			end := i + len(rule.from)
			before := i == 0 || !isWordByte(text[i-1])
			after := end == len(text) || !isWordByte(text[end])
			if before && after {
				out.WriteString(rule.to)
				i = end
				replaced = true
				break
			}
		}
		if replaced {
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}
