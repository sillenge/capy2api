package pool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

func decodeJS(raw json.RawMessage) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	return value
}

func jsRawTruthy(raw json.RawMessage) bool {
	return len(raw) > 0 && jsTruthy(decodeJS(raw))
}

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		n, err := v.Float64()
		return err == nil && n != 0
	default:
		return true
	}
}

func jsString(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return string(v)
		}
		if f == 0 {
			return "0"
		}
		abs := f
		if abs < 0 {
			abs = -abs
		}
		if abs >= 1e-6 && abs < 1e21 {
			return strconv.FormatFloat(f, 'f', -1, 64)
		}
		formatted := strconv.FormatFloat(f, 'e', -1, 64)
		parts := strings.SplitN(formatted, "e", 2)
		exponent, _ := strconv.Atoi(parts[1])
		if exponent >= 0 {
			return parts[0] + "e+" + strconv.Itoa(exponent)
		}
		return parts[0] + "e" + strconv.Itoa(exponent)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			if item != nil {
				items[i] = jsString(item)
			}
		}
		return strings.Join(items, ",")
	case map[string]any:
		return "[object Object]"
	default:
		return fmt.Sprint(v)
	}
}

func utf16Length(value string) int {
	length := 0
	for _, r := range value {
		if r > 0xffff {
			length += 2
		} else {
			length++
		}
	}
	return length
}

func sliceUTF16(value string, limit int) string {
	var result strings.Builder
	units := 0
	for _, r := range value {
		width := 1
		if r > 0xffff {
			width = 2
		}
		if units+width > limit {
			// A JS slice may split a surrogate pair. Go strings cannot represent an
			// unpaired surrogate, so U+FFFD is the closest valid UTF-8 equivalent.
			if units < limit {
				result.WriteRune('\uFFFD')
			}
			break
		}
		result.WriteRune(r)
		units += width
		if units == limit {
			break
		}
	}
	return result.String()
}

func isJSWhitespace(r rune) bool {
	switch r {
	case '\u0009', '\u000A', '\u000B', '\u000C', '\u000D', '\u0020', '\u00A0', '\u1680', '\u2028', '\u2029', '\u202F', '\u205F', '\u3000', '\uFEFF':
		return true
	default:
		return r >= '\u2000' && r <= '\u200A' || unicode.Is(unicode.Zs, r)
	}
}

func compressJSWhitespace(value string) string {
	var result strings.Builder
	space := false
	for _, r := range value {
		if isJSWhitespace(r) {
			if !space {
				result.WriteByte(' ')
				space = true
			}
			continue
		}
		result.WriteRune(r)
		space = false
	}
	return result.String()
}
