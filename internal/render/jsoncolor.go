// Package render formats es9s diagnostics, schemas, and query results for humans and agents.
package render

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/ui"
)

// FormatJSON pretty-prints JSON bytes and applies syntax highlighting when styles.Color is true.
// Control sequences inside JSON values are sanitized before terminal output.
func FormatJSON(raw []byte, st ui.Styles) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}

	var buf bytes.Buffer
	if err := json.Indent(&buf, trimmed, "", "  "); err != nil {
		return redact.SanitizeTerminal(string(trimmed))
	}
	pretty := redact.SanitizeTerminal(buf.String())
	if !st.Color {
		return pretty
	}
	return highlightPrettyJSON(pretty, st)
}

func highlightPrettyJSON(src string, st ui.Styles) string {
	var out strings.Builder
	out.Grow(len(src) + len(src)/4)

	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == '"' {
			end := scanJSONStringEnd(src, i)
			token := src[i:end]

			// Look ahead past whitespace to distinguish object keys from string values.
			j := end
			for j < n && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			if j < n && src[j] == ':' {
				out.WriteString(st.Accent.Render(token))
			} else {
				out.WriteString(st.Pass.Render(token))
			}
			i = end
			continue
		}

		if c == '-' || (c >= '0' && c <= '9') {
			end := i + 1
			for end < n && isJSONNumChar(src[end]) {
				end++
			}
			if _, err := strconv.ParseFloat(src[i:end], 64); err == nil {
				out.WriteString(st.Warn.Render(src[i:end]))
				i = end
				continue
			}
		}

		if strings.HasPrefix(src[i:], "true") && isTokenBoundary(src, i+4) {
			out.WriteString(st.Title.Render("true"))
			i += 4
			continue
		}
		if strings.HasPrefix(src[i:], "false") && isTokenBoundary(src, i+5) {
			out.WriteString(st.Title.Render("false"))
			i += 5
			continue
		}
		if strings.HasPrefix(src[i:], "null") && isTokenBoundary(src, i+4) {
			out.WriteString(st.Dim.Render("null"))
			i += 4
			continue
		}

		out.WriteByte(c)
		i++
	}
	return out.String()
}

func scanJSONStringEnd(s string, start int) int {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '"' {
			return i + 1
		}
		i++
	}
	return len(s)
}

func isJSONNumChar(c byte) bool {
	return (c >= '0' && c <= '9') || c == '.' || c == 'e' || c == 'E' || c == '+' || c == '-'
}

func isTokenBoundary(s string, idx int) bool {
	if idx >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[idx:])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
}
