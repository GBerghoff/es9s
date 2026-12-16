// Package redact scrubs credentials from URLs, headers, and errors,
// and strips terminal escape sequences from untrusted cluster payloads.
package redact

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// RedactedValue replaces secret values in display and log output.
const RedactedValue = "[REDACTED]"

var (
	rawURLCredsRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/@\s]+)@`)
	ansiCSIRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCRe     = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiSingleRe  = regexp.MustCompile(`\x1b[@-Z\\-_]`)
	secretKeyRes  = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^authorization$`),
		regexp.MustCompile(`(?i)^proxy-authorization$`),
		regexp.MustCompile(`(?i)^x-api-key$`),
		regexp.MustCompile(`(?i)^api[-_]?key$`),
		regexp.MustCompile(`(?i)password`),
		regexp.MustCompile(`(?i)secret`),
		regexp.MustCompile(`(?i)token`),
		regexp.MustCompile(`(?i)auth`),
		regexp.MustCompile(`(?i)credential`),
		regexp.MustCompile(`(?i)cookie`),
		regexp.MustCompile(`(?i)session`),
		regexp.MustCompile(`(?i)bearer`),
		regexp.MustCompile(`(?i)jwt`),
	}
)

// URL removes embedded userinfo from raw URLs before display or logging.
func URL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return rawURLCredsRe.ReplaceAllString(raw, "${1}***@")
	}
	if u.User == nil {
		return u.String()
	}
	u.User = nil
	cleaned := u.String()
	if idx := strings.Index(cleaned, "://"); idx >= 0 {
		prefix := cleaned[:idx+3]
		rest := cleaned[idx+3:]
		return prefix + "***@" + rest
	}
	return cleaned
}

// Headers clones h and masks sensitive header values with RedactedValue.
func Headers(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vals := range h {
		if isSensitiveHeader(k) {
			out[k] = []string{RedactedValue}
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

func isSensitiveHeader(name string) bool {
	for _, re := range secretKeyRes {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// Secret returns RedactedValue if val is non-empty, or an empty string otherwise.
func Secret(val string) string {
	if val == "" {
		return ""
	}
	return RedactedValue
}

// ScrubSecrets replaces any non-empty secret strings in s with RedactedValue
// and strips embedded URL credentials.
func ScrubSecrets(s string, secrets ...string) string {
	out := rawURLCredsRe.ReplaceAllString(s, "${1}***@")
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		out = strings.ReplaceAll(out, sec, RedactedValue)
	}
	return out
}

// SanitizeTerminal strips ANSI escape sequences and C0 control characters
// (other than newline and tab) from cluster-supplied text.
func SanitizeTerminal(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	s = ansiSingleRe.ReplaceAllString(s, "")

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
