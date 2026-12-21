// Package redact scrubs credentials from URLs, headers, and errors,
// and strips terminal escape sequences from untrusted cluster payloads.
package redact

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// RedactedValue replaces secret values in display and log output.
const RedactedValue = "[REDACTED]"

var (
	pemPrivateKeyRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	embeddedURLRe   = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>` + "`" + `]+`)
	authMultiRe     = regexp.MustCompile(
		`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*(?:aws4-hmac-sha256|digest|oauth)\s+)` +
			`(?:[a-z0-9_.-]+=(?:"[^"\r\n]*"|[^\s,"']+)(?:(?:\s*,\s*|\s+)[a-z0-9_.-]+=(?:"[^"\r\n]*"|[^\s,"']+))*|[^\s"'<>` + "`" + `]+)`,
	)
	authHeaderRe        = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*(?:bearer|apikey|basic|token|negotiate)\s+)[^\s"'<>` + "`" + `]+`)
	sigv4ParamRe        = regexp.MustCompile(`(?i)(\b(?:x-amz-)?(?:credential|signature)=)[^\s,&"'<>` + "`" + `;]+`)
	standaloneTokenRe   = regexp.MustCompile(`(?i)(^|[^a-z0-9_-])((?:x-api-key|x-amz-security-token)\s*[:=]\s*)[^\s&"'<>` + "`" + `;,]+`)
	proxyAuthRawRe      = regexp.MustCompile(`(?i)(^|[^a-z0-9_-])(proxy-authorization\s*[:=]\s*)([^\s&"'<>` + "`" + `;,]+)`)
	cookieColonRe       = regexp.MustCompile(`(?i)(^|[^a-z0-9_-])((?:set-)?cookie\s*:\s*)[^\r\n"'<>` + "`" + `]+`)
	cookieEqualsRe      = regexp.MustCompile(`(?i)(^|[^a-z0-9_-])((?:set-)?cookie\s*=\s*)[^\s&"'<>` + "`" + `]+`)
	standaloneBearerRe  = regexp.MustCompile(`(?i)(\bbearer\s+)(?:eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|[A-Za-z0-9._~+/=-]{16,})`)
	jwtRe               = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	awsAccessKeyRe      = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	providerKeyRe       = regexp.MustCompile(`\b(?:sk-(?:live|test|proj|ant|svcacct)-[A-Za-z0-9_-]{6,}|sk-[A-Za-z0-9_-]{16,}|(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{10,}|rk-[A-Za-z0-9_-]{16,})\b`)
	gitTokenRe          = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,})\b`)
	slackTokenRe        = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	schemelessWebhookRe = regexp.MustCompile(`(?i)\b(?:hooks\.slack(?:-gov)?\.com/(?:services|workflows|triggers)/|discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/|(?:[a-z0-9-]+\.)?webhook\.office\.com/|events\.pagerduty\.com/)[^\s"'<>` + "`" + `]+`)
	queryParamRe        = buildSensitiveQueryParamRegexp()

	oscANSIRe   = regexp.MustCompile(`\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)?`)
	oscC1Re     = regexp.MustCompile(`\x{009d}[^\x07\x{009c}\n]*(?:\x07|\x{009c})`)
	dcsANSIRe   = regexp.MustCompile(`\x1b[PX^_][\s\S]*?(?:\x07|\x1b\\)|\x1b[PX^_][^\n]*`)
	dcsC1Re     = regexp.MustCompile(`[\x{0090}\x{0098}\x{009e}\x{009f}][^\x07\x{009c}\n]*(?:\x07|\x{009c})`)
	csiANSIRe   = regexp.MustCompile(`\x1b\[[0-9:;<=>?]*[ -/]*[@-~]?`)
	csiC1Re     = regexp.MustCompile(`\x{009b}[0-9:;<=>?]*[ -/]*[@-~]?`)
	escSingleRe = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

func buildSensitiveQueryParamRegexp() *regexp.Regexp {
	keys := make([]string, 0, len(sensitiveQueryParams))
	for k := range sensitiveQueryParams {
		keys = append(keys, regexp.QuoteMeta(k))
	}
	sort.Strings(keys)
	return regexp.MustCompile(`(?i)([?&](?:` + strings.Join(keys, "|") + `)=)[^&#\s"'<>` + "`" + `]+`)
}

var sensitiveQueryParams = map[string]struct{}{
	"access_code":           {},
	"access_token":          {},
	"api_key":               {},
	"apikey":                {},
	"auth":                  {},
	"auth_code":             {},
	"auth_token":            {},
	"bearer":                {},
	"client_secret":         {},
	"credential":            {},
	"credentials":           {},
	"id_token":              {},
	"jwt":                   {},
	"key":                   {},
	"passwd":                {},
	"password":              {},
	"private_key":           {},
	"refresh_token":         {},
	"secret":                {},
	"session":               {},
	"session_id":            {},
	"sig":                   {},
	"signature":             {},
	"token":                 {},
	"x-amz-credential":      {},
	"x-amz-security-token":  {},
	"x-amz-signature":       {},
	"x-api-key":             {},
	"x-goog-credential":     {},
	"x-goog-security-token": {},
	"x-goog-signature":      {},
}

var sensitiveExactHeaders = map[string]struct{}{
	"authorization":       {},
	"cookie":              {},
	"proxy-authorization": {},
	"set-cookie":          {},
	"x-api-key":           {},
	"x-auth-token":        {},
	"x-csrf-token":        {},
	"x-xsrf-token":        {},
}

var sensitiveHeaderSubstrings = []string{
	"secret",
	"token",
	"password",
	"passwd",
	"credential",
	"session",
	"cookie",
	"bearer",
	"jwt",
	"api-key",
	"api_key",
	"apikey",
	"access-key",
	"access_key",
	"private-key",
	"private_key",
	"key",
	"signature",
	"auth",
}

// URL removes embedded userinfo, secret webhook path tails, and sensitive query
// parameter values from raw URLs before display or logging.
func URL(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") && (strings.ContainsAny(raw, "@?") || looksLikeSchemelessWebhook(raw)) {
		return strings.TrimPrefix(URL("https://"+raw), "https://")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return scrubRawUserinfo(raw)
	}

	changed := false
	hadUser := u.User != nil
	if hadUser {
		u.User = nil
		changed = true
	}

	webhookChanged := scrubWebhookPath(u)
	if webhookChanged {
		changed = true
	}

	if u.RawQuery != "" {
		scrubbedQuery, queryChanged := scrubRawQuery(u.RawQuery)
		if queryChanged {
			u.RawQuery = scrubbedQuery
			changed = true
		}
	}

	if !changed {
		return raw
	}

	out := u.String()
	if webhookChanged || strings.Contains(u.Path, RedactedValue) {
		out = strings.ReplaceAll(out, "%5BREDACTED%5D", RedactedValue)
	}
	if hadUser {
		out = insertUserRedacted(out)
	}
	return out
}

func looksLikeSchemelessWebhook(raw string) bool {
	if strings.HasPrefix(raw, "/") {
		return false
	}
	slashIdx := strings.IndexByte(raw, '/')
	if slashIdx <= 0 {
		return false
	}
	host := raw[:slashIdx]
	if colon := strings.IndexByte(host, ':'); colon >= 0 {
		host = host[:colon]
	}
	return isWebhookHost(strings.ToLower(strings.TrimSpace(host)))
}

func isWebhookHost(host string) bool {
	switch {
	case host == "hooks.slack.com" || host == "hooks.slack-gov.com":
		return true
	case host == "discord.com" || host == "discordapp.com" ||
		strings.HasSuffix(host, ".discord.com") || strings.HasSuffix(host, ".discordapp.com"):
		return true
	case host == "webhook.office.com" || strings.HasSuffix(host, ".webhook.office.com"):
		return true
	case host == "events.pagerduty.com":
		return true
	default:
		return false
	}
}

func scrubWebhookPath(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	lowerPath := strings.ToLower(u.Path)
	switch {
	case host == "hooks.slack.com" || host == "hooks.slack-gov.com":
		for _, pref := range []string{"/services/", "/workflows/", "/triggers/"} {
			if strings.HasPrefix(lowerPath, pref) {
				return setRedactedPathTail(u, len(pref))
			}
		}
		return false
	case host == "discord.com" || host == "discordapp.com" ||
		strings.HasSuffix(host, ".discord.com") || strings.HasSuffix(host, ".discordapp.com"):
		if prefLen, ok := matchDiscordWebhookPrefixLen(lowerPath); ok {
			return setRedactedPathTail(u, prefLen)
		}
		return false
	case host == "webhook.office.com" || strings.HasSuffix(host, ".webhook.office.com"):
		return setRedactedPathTail(u, 1)
	case host == "events.pagerduty.com":
		return setRedactedPathTail(u, 1)
	default:
		return false
	}
}

func matchDiscordWebhookPrefixLen(lowerPath string) (int, bool) {
	const stdPref = "/api/webhooks/"
	if strings.HasPrefix(lowerPath, stdPref) {
		return len(stdPref), true
	}
	const verStart = "/api/v"
	if !strings.HasPrefix(lowerPath, verStart) {
		return 0, false
	}
	rest := lowerPath[len(verStart):]
	slashIdx := strings.IndexByte(rest, '/')
	if slashIdx <= 0 {
		return 0, false
	}
	for i := 0; i < slashIdx; i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return 0, false
		}
	}
	const webhooksSeg = "/webhooks/"
	if !strings.HasPrefix(rest[slashIdx:], webhooksSeg) {
		return 0, false
	}
	return len(verStart) + slashIdx + len(webhooksSeg), true
}

func setRedactedPathTail(u *url.URL, prefixLen int) bool {
	if len(u.Path) <= prefixLen {
		return false
	}
	tail := strings.Trim(u.Path[prefixLen:], "/")
	if tail == "" || tail == RedactedValue {
		return false
	}
	u.Path = u.Path[:prefixLen] + RedactedValue
	u.RawPath = ""
	return true
}

func insertUserRedacted(u string) string {
	if idx := strings.Index(u, "://"); idx >= 0 {
		return u[:idx+3] + RedactedValue + "@" + u[idx+3:]
	}
	return RedactedValue + "@" + u
}

func scrubRawUserinfo(raw string) string {
	schemeIdx := strings.Index(raw, "://")
	start := 0
	if schemeIdx >= 0 {
		start = schemeIdx + 3
	}
	rest := raw[start:]
	slashIdx := strings.IndexAny(rest, "/?#")
	authority := rest
	suffix := ""
	if slashIdx >= 0 {
		authority = rest[:slashIdx]
		suffix = rest[slashIdx:]
	}
	if atIdx := strings.LastIndexByte(authority, '@'); atIdx >= 0 {
		authority = RedactedValue + "@" + authority[atIdx+1:]
	}
	if qIdx := strings.IndexByte(suffix, '?'); qIdx >= 0 {
		queryPart := suffix[qIdx+1:]
		frag := ""
		if fIdx := strings.IndexByte(queryPart, '#'); fIdx >= 0 {
			frag = queryPart[fIdx:]
			queryPart = queryPart[:fIdx]
		}
		if scrubbed, changed := scrubRawQuery(queryPart); changed {
			suffix = suffix[:qIdx+1] + scrubbed + frag
		}
	}
	return raw[:start] + authority + suffix
}

func scrubRawQuery(rawQuery string) (string, bool) {
	parts := strings.Split(rawQuery, "&")
	changed := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			continue
		}
		keyRaw := part[:eq]
		key, err := url.QueryUnescape(keyRaw)
		if err != nil {
			key = keyRaw
		}
		if _, sensitive := sensitiveQueryParams[strings.ToLower(strings.TrimSpace(key))]; sensitive {
			val := part[eq+1:]
			if val != "" && val != RedactedValue {
				parts[i] = keyRaw + "=" + RedactedValue
				changed = true
			}
		}
	}
	if !changed {
		return rawQuery, false
	}
	return strings.Join(parts, "&"), true
}

// Headers clones h, masks sensitive header values with RedactedValue, and
// sanitizes header names and non-sensitive values via SanitizeInline.
func Headers(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vals := range h {
		safeKey := SanitizeInline(k)
		if IsSensitiveHeader(k) || IsSensitiveHeader(safeKey) {
			out[safeKey] = []string{RedactedValue}
			continue
		}
		cp := make([]string, len(vals))
		for i, v := range vals {
			cp[i] = SanitizeInline(v)
		}
		out[safeKey] = cp
	}
	return out
}

// IsSensitiveHeader reports whether an HTTP header name commonly carries credentials or tokens.
func IsSensitiveHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if _, ok := sensitiveExactHeaders[lower]; ok {
		return true
	}
	for _, sub := range sensitiveHeaderSubstrings {
		if strings.Contains(lower, sub) {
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

const (
	trigNone uint8 = iota
	trigColon
	trigDash
	trigQuery
	trigEqual
	trigZ
	trigK
	trigUpperJ
	trigUpperI
	trigB
	trigX
	trigG
	trigDot
)

var secretPreScreenTable = func() [256]uint8 {
	var t [256]uint8
	t[':'] = trigColon
	t['-'] = trigDash
	t['?'] = trigQuery
	t['&'] = trigQuery
	t['='] = trigEqual
	t['z'] = trigZ
	t['Z'] = trigZ
	t['k'] = trigK
	t['K'] = trigK
	t['J'] = trigUpperJ
	t['I'] = trigUpperI
	t['b'] = trigB
	t['B'] = trigB
	t['x'] = trigX
	t['X'] = trigX
	t['g'] = trigG
	t['.'] = trigDot
	return t
}()

func hasASCIIPrefixFold(s, lowerPrefix string) bool {
	if len(s) < len(lowerPrefix) {
		return false
	}
	for i := 0; i < len(lowerPrefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isASCIIWhite(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func hasSensitiveQueryParamAt(s string) bool {
	const maxKeyLen = 22
	limit := len(s)
	if limit > maxKeyLen+1 {
		limit = maxKeyLen + 1
	}
	eq := -1
	for i := 0; i < limit; i++ {
		c := s[i]
		if c == '=' {
			eq = i
			break
		}
		if c == '&' || c == '?' || c == '#' || c == ' ' || c == '"' || c == '\'' || c == '\n' || c == '\r' {
			return false
		}
	}
	if eq <= 0 || eq+1 >= len(s) {
		return false
	}
	key := s[:eq]
	switch eq {
	case 3:
		return hasASCIIPrefixFold(key, "jwt") || hasASCIIPrefixFold(key, "key") || hasASCIIPrefixFold(key, "sig")
	case 4:
		return hasASCIIPrefixFold(key, "auth")
	case 5:
		return hasASCIIPrefixFold(key, "token")
	case 6:
		return hasASCIIPrefixFold(key, "apikey") || hasASCIIPrefixFold(key, "bearer") || hasASCIIPrefixFold(key, "passwd") || hasASCIIPrefixFold(key, "secret")
	case 7:
		return hasASCIIPrefixFold(key, "api_key") || hasASCIIPrefixFold(key, "session")
	case 8:
		return hasASCIIPrefixFold(key, "id_token") || hasASCIIPrefixFold(key, "password")
	case 9:
		return hasASCIIPrefixFold(key, "auth_code") || hasASCIIPrefixFold(key, "signature") || hasASCIIPrefixFold(key, "x-api-key")
	case 10:
		return hasASCIIPrefixFold(key, "auth_token") || hasASCIIPrefixFold(key, "credential") || hasASCIIPrefixFold(key, "session_id")
	case 11:
		return hasASCIIPrefixFold(key, "access_code") || hasASCIIPrefixFold(key, "credentials") || hasASCIIPrefixFold(key, "private_key")
	case 12:
		return hasASCIIPrefixFold(key, "access_token")
	case 13:
		return hasASCIIPrefixFold(key, "client_secret") || hasASCIIPrefixFold(key, "refresh_token")
	case 15:
		return hasASCIIPrefixFold(key, "x-amz-signature")
	case 16:
		return hasASCIIPrefixFold(key, "x-amz-credential") || hasASCIIPrefixFold(key, "x-goog-signature")
	case 17:
		return hasASCIIPrefixFold(key, "x-goog-credential")
	case 20:
		return hasASCIIPrefixFold(key, "x-amz-security-token")
	case 21:
		return hasASCIIPrefixFold(key, "x-goog-security-token")
	default:
		return false
	}
}

// MightContainSecret performs a zero-allocation linear pre-screen returning false
// only when s cannot match any built-in secret pattern in ScrubSecrets.
func MightContainSecret(s string) bool {
	return mightContainSecret(s)
}

func mightContainSecret(s string) bool {
	for i := 0; i < len(s); i++ {
		m := secretPreScreenTable[s[i]]
		if m != 0 && matchSecretTrigger(s, i, m) {
			return true
		}
	}
	return false
}

func matchSecretTrigger(s string, i int, m uint8) bool {
	n := len(s)
	switch m {
	case trigColon:
		return i+2 < n && s[i+1] == '/' && s[i+2] == '/'
	case trigDash:
		return matchDashTrigger(s, i, n)
	case trigQuery:
		return hasSensitiveQueryParamAt(s[i+1:])
	case trigEqual:
		return (i >= 10 && hasASCIIPrefixFold(s[i-10:], "credential")) ||
			(i >= 9 && hasASCIIPrefixFold(s[i-9:], "signature"))
	case trigZ:
		return i >= 7 && hasASCIIPrefixFold(s[i-7:], "authorization")
	case trigK:
		return matchKTrigger(s, i, n)
	case trigUpperJ:
		return i >= 2 && s[i-2] == 'e' && s[i-1] == 'y'
	case trigUpperI:
		return i >= 2 && i+1 < n && s[i-2] == 'A' && (s[i-1] == 'K' || s[i-1] == 'S') && s[i+1] == 'A'
	case trigB:
		return i+6 < n && isASCIIWhite(s[i+6]) && hasASCIIPrefixFold(s[i:], "bearer")
	case trigX:
		return matchXTrigger(s, i, n)
	case trigG:
		return matchGTrigger(s, i, n)
	case trigDot:
		return matchWebhookDotTrigger(s, i)
	default:
		return false
	}
}

func matchDashTrigger(s string, i, n int) bool {
	if i+10 < n && s[i+1] == '-' && s[i+2] == '-' && s[i+3] == '-' && s[i+4] == '-' && hasASCIIPrefixFold(s[i+5:], "begin") {
		return true
	}
	return i >= 5 && s[i-5] == 'g' && s[i-4] == 'l' && s[i-3] == 'p' && s[i-2] == 'a' && s[i-1] == 't'
}

func matchKTrigger(s string, i, n int) bool {
	if i >= 3 && hasASCIIPrefixFold(s[i-3:], "cookie") {
		return true
	}
	if s[i] == 'k' && i >= 1 && i+1 < n && (s[i+1] == '-' || s[i+1] == '_') {
		prev := s[i-1]
		return prev == 's' || prev == 'r' || prev == 'p'
	}
	return false
}

func matchXTrigger(s string, i, n int) bool {
	if i+1 < n && s[i+1] == '-' && (hasASCIIPrefixFold(s[i:], "x-api-key") || hasASCIIPrefixFold(s[i:], "x-amz-security-token")) {
		return true
	}
	return s[i] == 'x' && i+2 < n && s[i+1] == 'o' && s[i+2] == 'x'
}

func matchGTrigger(s string, i, n int) bool {
	if i+3 >= n {
		return false
	}
	if s[i+1] == 'h' && s[i+3] == '_' {
		c := s[i+2]
		return c == 'p' || c == 'o' || c == 'u' || c == 's' || c == 'r'
	}
	return s[i+1] == 'i' && strings.HasPrefix(s[i:], "github_pat_")
}

func matchWebhookDotTrigger(s string, i int) bool {
	return (i >= 5 && hasASCIIPrefixFold(s[i-5:], "hooks.slack")) ||
		(i >= 7 && hasASCIIPrefixFold(s[i-7:], "discord.com")) ||
		(i >= 10 && hasASCIIPrefixFold(s[i-10:], "discordapp.com")) ||
		(i >= 7 && hasASCIIPrefixFold(s[i-7:], "webhook.office.com")) ||
		(i >= 6 && hasASCIIPrefixFold(s[i-6:], "events.pagerduty.com"))
}

// ScrubSecrets replaces PEM private keys, embedded URL credentials/tokens, authentication
// headers, sensitive query parameters, provider API keys, JWTs, and any non-empty secret
// strings in s with RedactedValue.
func ScrubSecrets(s string, secrets ...string) string {
	if s == "" {
		return s
	}
	if !mightContainSecret(s) {
		if len(secrets) == 0 {
			return s
		}
		return replaceSecrets(s, secrets)
	}
	out := s
	if strings.Contains(out, "-----BEGIN") {
		out = pemPrivateKeyRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.Contains(out, "://") {
		out = embeddedURLRe.ReplaceAllStringFunc(out, URL)
	}
	if strings.ContainsAny(out, "?&") {
		out = queryParamRe.ReplaceAllString(out, "${1}"+RedactedValue)
	}
	if strings.ContainsAny(out, "zZ") {
		out = authMultiRe.ReplaceAllString(out, "${1}"+RedactedValue)
		out = authHeaderRe.ReplaceAllString(out, "${1}"+RedactedValue)
		out = scrubStandaloneProxyAuth(out)
	}
	if strings.ContainsRune(out, '=') {
		out = sigv4ParamRe.ReplaceAllString(out, "${1}"+RedactedValue)
	}
	if strings.ContainsAny(out, "xX") {
		out = standaloneTokenRe.ReplaceAllString(out, "${1}${2}"+RedactedValue)
		out = slackTokenRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.ContainsAny(out, "kK") {
		out = cookieColonRe.ReplaceAllString(out, "${1}${2}"+RedactedValue)
		out = cookieEqualsRe.ReplaceAllString(out, "${1}${2}"+RedactedValue)
		out = providerKeyRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.ContainsAny(out, "bB") {
		out = standaloneBearerRe.ReplaceAllString(out, "${1}"+RedactedValue)
	}
	if strings.Contains(out, "eyJ") {
		out = jwtRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.Contains(out, "AKIA") || strings.Contains(out, "ASIA") {
		out = awsAccessKeyRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.ContainsRune(out, 'g') {
		out = gitTokenRe.ReplaceAllString(out, RedactedValue)
	}
	if strings.ContainsRune(out, '.') {
		out = schemelessWebhookRe.ReplaceAllStringFunc(out, URL)
	}
	if len(secrets) == 0 {
		return out
	}
	return replaceSecrets(out, secrets)
}

var knownAuthSchemes = map[string]struct{}{
	"aws4-hmac-sha256": {},
	"apikey":           {},
	"basic":            {},
	"bearer":           {},
	"digest":           {},
	"negotiate":        {},
	"oauth":            {},
	"token":            {},
}

func scrubStandaloneProxyAuth(s string) string {
	if !strings.Contains(strings.ToLower(s), "proxy-authorization") {
		return s
	}
	return proxyAuthRawRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := proxyAuthRawRe.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		tok := strings.ToLower(strings.TrimSpace(sub[3]))
		if _, isScheme := knownAuthSchemes[tok]; isScheme {
			return m
		}
		return sub[1] + sub[2] + RedactedValue
	})
}

var alwaysSensitiveJSONKeys = map[string]struct{}{
	"access_key":            {},
	"access_key_id":         {},
	"access_token":          {},
	"auth_token":            {},
	"aws_access_key_id":     {},
	"aws_secret_access_key": {},
	"bind_password":         {},
	"client_secret":         {},
	"private_key":           {},
	"private_key_id":        {},
	"refresh_token":         {},
	"sas_token":             {},
	"secret_access_key":     {},
	"secret_key":            {},
	"secure_bind_password":  {},
	"security_token":        {},
	"session_token":         {},
}

var contextualSensitiveJSONKeys = map[string]struct{}{
	"api_key":    {},
	"apikey":     {},
	"client_key": {},
	"password":   {},
	"passwd":     {},
	"secret":     {},
}

var sensitiveJSONContainers = map[string]struct{}{
	"account":        {},
	"auth":           {},
	"authc":          {},
	"authentication": {},
	"authz":          {},
	"azure":          {},
	"credentials":    {},
	"defaults":       {},
	"gcs":            {},
	"ldap":           {},
	"pagerduty":      {},
	"persistent":     {},
	"realms":         {},
	"repositories":   {},
	"repository":     {},
	"s3":             {},
	"settings":       {},
	"slack":          {},
	"ssl":            {},
	"tls":            {},
	"transient":      {},
	"users":          {},
	"watch":          {},
	"watcher":        {},
	"webhook":        {},
}

// ScrubSensitiveJSON walks a JSON payload, redacts string values of known credential
// settings and secret webhook/credential URLs, and re-marshals valid JSON while
// preserving numeric precision. Non-JSON inputs and clean payloads are returned unchanged.
func ScrubSensitiveJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return raw
	}
	if _, err := dec.Token(); err != io.EOF {
		return raw
	}

	scrubbed, changed := scrubJSONNode(root, false, false)
	if !changed {
		return raw
	}

	var buf bytes.Buffer
	buf.Grow(len(raw))
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(scrubbed); err != nil {
		return raw
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func scrubJSONNode(node any, inDocSource, inCredContainer bool) (any, bool) {
	switch v := node.(type) {
	case map[string]any:
		changed := false
		for k, val := range v {
			lowerK := strings.ToLower(strings.TrimSpace(k))
			childInDoc := inDocSource
			childInCred := inCredContainer
			if lowerK == "_source" || lowerK == "fields" {
				childInDoc = true
			}
			if hasSensitiveJSONContainerSegment(lowerK) {
				childInCred = true
				childInDoc = false
			}
			if strVal, ok := val.(string); ok {
				if newStr, strChanged := scrubJSONKeyString(lowerK, strVal, childInDoc, childInCred); strChanged {
					v[k] = newStr
					changed = true
				}
				continue
			}
			if newChild, childChanged := scrubJSONNode(val, childInDoc, childInCred); childChanged {
				v[k] = newChild
				changed = true
			}
		}
		return v, changed
	case []any:
		changed := false
		for i, item := range v {
			if strVal, ok := item.(string); ok {
				if newStr, strChanged := scrubJSONFreeString(strVal); strChanged {
					v[i] = newStr
					changed = true
				}
				continue
			}
			if newItem, itemChanged := scrubJSONNode(item, inDocSource, inCredContainer); itemChanged {
				v[i] = newItem
				changed = true
			}
		}
		return v, changed
	default:
		return node, false
	}
}

func hasSensitiveJSONContainerSegment(lowerKey string) bool {
	for _, seg := range strings.Split(lowerKey, ".") {
		if _, ok := sensitiveJSONContainers[seg]; ok {
			return true
		}
	}
	return false
}

func isSecurePrefixedSecretKey(leaf string) bool {
	if !strings.HasPrefix(leaf, "secure_") {
		return false
	}
	for _, suf := range []string{"_password", "_passwd", "_secret", "_token", "_key"} {
		if strings.HasSuffix(leaf, suf) {
			return true
		}
	}
	return false
}

func scrubJSONKeyString(lowerKey, val string, inDocSource, inCredContainer bool) (string, bool) {
	if val == "" || val == RedactedValue {
		return val, false
	}
	leaf := lowerKey
	if dot := strings.LastIndexByte(lowerKey, '.'); dot >= 0 {
		leaf = lowerKey[dot+1:]
	}
	_, alwaysSens := alwaysSensitiveJSONKeys[leaf]
	_, ctxSens := contextualSensitiveJSONKeys[leaf]
	if alwaysSens || isSecurePrefixedSecretKey(leaf) || (ctxSens && (inCredContainer || !inDocSource)) {
		return RedactedValue, true
	}
	return scrubJSONFreeString(val)
}

func scrubJSONFreeString(val string) (string, bool) {
	if val == "" || val == RedactedValue {
		return val, false
	}
	out := ScrubSecrets(val)
	if out == val && looksLikeSchemelessWebhook(out) {
		trimmed := strings.TrimSpace(out)
		if !strings.ContainsAny(trimmed, " \t\r\n\"'<>") {
			out = URL(trimmed)
		}
	}
	return out, out != val
}

// ScrubJSONValues walks a valid JSON or NDJSON payload and applies scrubFn to every
// string value while keeping valid JSON structure and numeric precision intact.
// It returns (scrubbed, true) when raw is valid JSON or NDJSON, or (nil, false) otherwise.
func ScrubJSONValues(raw []byte, scrubFn func(string) string) ([]byte, bool) {
	if scrubFn == nil {
		return raw, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		if out, changed, ok := scrubSingleJSONValues(trimmed, scrubFn); ok {
			if !changed {
				return raw, true
			}
			return out, true
		}
	}
	if !bytes.ContainsRune(trimmed, '\n') {
		return nil, false
	}
	lines := bytes.Split(raw, []byte{'\n'})
	anyJSON := false
	anyChanged := false
	outLines := make([][]byte, len(lines))
	for i, line := range lines {
		lt := bytes.TrimSpace(line)
		if len(lt) == 0 {
			outLines[i] = line
			continue
		}
		if lt[0] != '{' && lt[0] != '[' {
			return nil, false
		}
		scrubbedLine, changed, ok := scrubSingleJSONValues(lt, scrubFn)
		if !ok {
			return nil, false
		}
		anyJSON = true
		if changed {
			anyChanged = true
			outLines[i] = scrubbedLine
		} else {
			outLines[i] = line
		}
	}
	if !anyJSON {
		return nil, false
	}
	if !anyChanged {
		return raw, true
	}
	return bytes.Join(outLines, []byte{'\n'}), true
}

func scrubSingleJSONValues(trimmed []byte, scrubFn func(string) string) ([]byte, bool, bool) {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, false, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false, false
	}
	scrubbed, changed := walkJSONValues(root, scrubFn)
	if !changed {
		return trimmed, false, true
	}
	var buf bytes.Buffer
	buf.Grow(len(trimmed))
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(scrubbed); err != nil {
		return nil, false, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true, true
}

func walkJSONValues(node any, scrubFn func(string) string) (any, bool) {
	switch v := node.(type) {
	case map[string]any:
		changed := false
		for k, val := range v {
			if strVal, ok := val.(string); ok {
				if newStr := scrubFn(strVal); newStr != strVal {
					v[k] = newStr
					changed = true
				}
				continue
			}
			if newChild, childChanged := walkJSONValues(val, scrubFn); childChanged {
				v[k] = newChild
				changed = true
			}
		}
		return v, changed
	case []any:
		changed := false
		for i, item := range v {
			if strVal, ok := item.(string); ok {
				if newStr := scrubFn(strVal); newStr != strVal {
					v[i] = newStr
					changed = true
				}
				continue
			}
			if newItem, itemChanged := walkJSONValues(item, scrubFn); itemChanged {
				v[i] = newItem
				changed = true
			}
		}
		return v, changed
	default:
		return node, false
	}
}

// ScrubSensitiveYAML redacts scalar values of known credential keys in YAML admin
// metadata responses (such as ?format=yaml on settings or cluster state endpoints).
func ScrubSensitiveYAML(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	lines := bytes.Split(raw, []byte{'\n'})
	changed := false
	for i, line := range lines {
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		keyPart := strings.TrimSpace(string(line[:colon]))
		keyPart = strings.TrimPrefix(keyPart, "-")
		keyPart = strings.Trim(strings.TrimSpace(keyPart), `"'`)
		if keyPart == "" {
			continue
		}
		lowerKey := strings.ToLower(keyPart)
		leaf := lowerKey
		if dot := strings.LastIndexByte(lowerKey, '.'); dot >= 0 {
			leaf = lowerKey[dot+1:]
		}
		_, alwaysSens := alwaysSensitiveJSONKeys[leaf]
		_, ctxSens := contextualSensitiveJSONKeys[leaf]
		if !alwaysSens && !ctxSens && !isSecurePrefixedSecretKey(leaf) {
			continue
		}
		valPart := strings.TrimSpace(string(line[colon+1:]))
		if valPart == "" || valPart == RedactedValue || valPart == `"`+RedactedValue+`"` ||
			valPart == "null" || valPart == "~" || valPart == "{}" || valPart == "[]" ||
			strings.HasPrefix(valPart, "#") {
			continue
		}
		lines[i] = append(append([]byte(nil), line[:colon+1]...), []byte(" "+RedactedValue)...)
		changed = true
	}
	if !changed {
		return raw
	}
	return bytes.Join(lines, []byte{'\n'})
}

func replaceSecrets(s string, secrets []string) string {
	switch len(secrets) {
	case 0:
		return s
	case 1:
		if secrets[0] == "" {
			return s
		}
		return strings.ReplaceAll(s, secrets[0], RedactedValue)
	}
	unique := make([]string, 0, len(secrets))
	seen := make(map[string]struct{}, len(secrets))
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		if _, ok := seen[sec]; ok {
			continue
		}
		seen[sec] = struct{}{}
		unique = append(unique, sec)
	}
	switch len(unique) {
	case 0:
		return s
	case 1:
		return strings.ReplaceAll(s, unique[0], RedactedValue)
	}

	sort.Slice(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) > len(unique[j])
		}
		return unique[i] < unique[j]
	})

	pairs := make([]string, 0, len(unique)*2)
	for _, sec := range unique {
		pairs = append(pairs, sec, RedactedValue)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// SanitizeTerminal strips terminal escape sequences (OSC, DCS/SOS/PM/APC, CSI,
// 2-byte ESC), invalid UTF-8 bytes, C0/DEL/C1 control characters (other than
// newline and tab), and Unicode BiDi controls from cluster-supplied text.
// Clean strings return s without allocating.
func SanitizeTerminal(s string) string {
	if s == "" || !needsTerminalSanitize(s) {
		return s
	}

	cleaned := strings.ReplaceAll(s, "\r\n", "\n")
	cleaned = oscANSIRe.ReplaceAllString(cleaned, "")
	cleaned = oscC1Re.ReplaceAllString(cleaned, "")
	cleaned = dcsANSIRe.ReplaceAllString(cleaned, "")
	cleaned = dcsC1Re.ReplaceAllString(cleaned, "")
	cleaned = csiANSIRe.ReplaceAllString(cleaned, "")
	cleaned = csiC1Re.ReplaceAllString(cleaned, "")
	cleaned = escSingleRe.ReplaceAllString(cleaned, "")

	var b strings.Builder
	b.Grow(len(cleaned))
	for i := 0; i < len(cleaned); {
		r, width := utf8.DecodeRuneInString(cleaned[i:])
		if !isDirtyTerminalRune(r, width) {
			b.WriteRune(r)
		}
		i += width
	}
	return b.String()
}

// SanitizeInline sanitizes s via SanitizeTerminal and replaces newlines and
// tabs with spaces for single-line output.
func SanitizeInline(s string) string {
	cleaned := SanitizeTerminal(s)
	if !strings.ContainsAny(cleaned, "\n\t") {
		return cleaned
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] == '\n' || cleaned[i] == '\t' {
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(cleaned[i])
	}
	return b.String()
}

func needsTerminalSanitize(s string) bool {
	for i := 0; i < len(s); {
		r, width := utf8.DecodeRuneInString(s[i:])
		if isDirtyTerminalRune(r, width) {
			return true
		}
		i += width
	}
	return false
}

func isDirtyTerminalRune(r rune, width int) bool {
	if r == utf8.RuneError && width == 1 {
		return true
	}
	if r == '\n' || r == '\t' {
		return false
	}
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r)
}

func isBiDiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) ||
		(r >= 0x2066 && r <= 0x2069) ||
		r == 0x200e ||
		r == 0x200f ||
		r == 0x061c
}

const hexDigits = "0123456789abcdef"

// EscapeJSONControls replaces DEL (0x7f), UTF-8 C1 control characters (U+0080..U+009F),
// and Unicode BiDi override characters in encoded JSON with valid \uXXXX JSON escapes
// so raw terminal control or Trojan-Source sequences are never written to stdout.
func EscapeJSONControls(b []byte) []byte {
	if !needsJSONControlEscape(b) {
		return b
	}
	out := make([]byte, 0, len(b)+16)
	for i := 0; i < len(b); {
		r, width := utf8.DecodeRune(b[i:])
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r) {
			out = append(out, '\\', 'u',
				hexDigits[(r>>12)&0xf],
				hexDigits[(r>>8)&0xf],
				hexDigits[(r>>4)&0xf],
				hexDigits[r&0xf],
			)
			i += width
			continue
		}
		out = append(out, b[i:i+width]...)
		i += width
	}
	return out
}

func needsJSONControlEscape(b []byte) bool {
	for i := 0; i < len(b); {
		if b[i] < 0x7f {
			i++
			continue
		}
		r, width := utf8.DecodeRune(b[i:])
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r) {
			return true
		}
		i += width
	}
	return false
}
