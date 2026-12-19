// Package client implements a raw REST HTTP client for Elasticsearch and OpenSearch.
package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

var safePostRootEndpoints = map[string]bool{
	"_search":        true,
	"_msearch":       true,
	"_count":         true,
	"_sql":           true,
	"_ppl":           true,
	"_query":         true,
	"_analyze":       true,
	"_field_caps":    true,
	"_rank_eval":     true,
	"_search_shards": true,
	"_terms_enum":    true,
}

var safePostTwoClusterEndpoints = map[string]bool{
	"_search/template":        true,
	"_msearch/template":       true,
	"_render/search_template": true,
	"_validate/query":         true,
	"_sql/translate":          true,
	"_plugins/_sql":           true,
	"_plugins/_ppl":           true,
	"_opendistro/_sql":        true,
	"_opendistro/_ppl":        true,
}

var safePostTargetOps = map[string]bool{
	"_search":        true,
	"_msearch":       true,
	"_count":         true,
	"_analyze":       true,
	"_field_caps":    true,
	"_rank_eval":     true,
	"_search_shards": true,
	"_terms_enum":    true,
}

var safePostThreeClusterEndpoints = map[string]bool{
	"_cluster/allocation/explain": true,
	"_ingest/pipeline/_simulate":  true,
	"_plugins/_sql/_explain":      true,
	"_plugins/_ppl/_explain":      true,
	"_opendistro/_sql/_explain":   true,
	"_opendistro/_ppl/_explain":   true,
	"_plugins/_ism/explain":       true,
	"_opendistro/_ism/explain":    true,
}

var safePostThreeTargetOps = map[string]bool{
	"_search/template":  true,
	"_msearch/template": true,
	"_validate/query":   true,
}

var blockedGetEndpoints = map[string]bool{
	"_flush":        true,
	"_refresh":      true,
	"_synced_flush": true,
	"_forcemerge":   true,
}

var blockedGetTwoSegs = map[string]bool{
	"_cache/clear":   true,
	"_search/scroll": true,
	"_flush/synced":  true,
}

// IsReadOnlyRequest reports whether an HTTP method and path are safe in read-only mode.
// GET, HEAD, and OPTIONS are allowed when rawPath has no traversal, fragment, matrix,
// scroll-allocating, or mutating (_flush / _refresh) segments; PUT, DELETE, and PATCH
// are blocked; POST is allowed only for known read-only search, explain, and query routes.
func IsReadOnlyRequest(method, rawPath string) bool {
	if hasControlByte(rawPath) {
		return false
	}
	p := strings.TrimSpace(rawPath)
	if strings.ContainsAny(p, "#;\\") {
		return false
	}

	pathPart := p
	rawQuery := ""
	if qIdx := strings.IndexByte(p, '?'); qIdx >= 0 {
		pathPart = p[:qIdx]
		rawQuery = p[qIdx+1:]
	}
	if !isSafeReadOnlyQuery(rawQuery) {
		return false
	}

	segs, ok := parseAndValidateSegments(pathPart)
	if !ok {
		return false
	}

	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case "GET", "HEAD", "OPTIONS":
		return isSafeGetSegments(segs)
	case "POST":
		return isSafePostSegments(segs)
	default:
		return false
	}
}

func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isSafeReadOnlyQuery(rawQuery string) bool {
	if rawQuery == "" {
		return true
	}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		keyRaw := part
		if eq := strings.IndexByte(part, '='); eq >= 0 {
			keyRaw = part[:eq]
		}
		key, err := url.QueryUnescape(keyRaw)
		if err != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "scroll", "_method", "sql", "keep_alive":
			return false
		}
	}
	return true
}

func parseAndValidateSegments(pathPart string) ([]string, bool) {
	parts := strings.Split(pathPart, "/")
	segs := make([]string, 0, len(parts))
	for _, rawSeg := range parts {
		if rawSeg == "" {
			continue
		}
		if rawSeg == "." || rawSeg == ".." {
			return nil, false
		}
		unesc, err := url.PathUnescape(rawSeg)
		if err != nil || unesc == "" || unesc == "." || unesc == ".." {
			return nil, false
		}
		if hasControlByte(unesc) || strings.ContainsAny(unesc, "#;\\?") {
			return nil, false
		}
		if strings.Contains(unesc, "/") && !isDateMathTarget(unesc) {
			return nil, false
		}
		segs = append(segs, strings.ToLower(unesc))
	}
	return segs, true
}

func isDateMathTarget(unesc string) bool {
	for _, item := range strings.Split(unesc, ",") {
		part := strings.TrimSpace(item)
		if !strings.Contains(part, "/") {
			continue
		}
		if !strings.HasPrefix(part, "<") || !strings.HasSuffix(part, ">") {
			return false
		}
		if strings.Contains(part, "..") {
			return false
		}
		if !hasSlashesOnlyInsideBraces(part) {
			return false
		}
	}
	return true
}

func hasSlashesOnlyInsideBraces(part string) bool {
	depth := 0
	sawBraces := false
	for i := 0; i < len(part); i++ {
		switch part[i] {
		case '{':
			depth++
			sawBraces = true
		case '}':
			depth--
			if depth < 0 {
				return false
			}
		case '/':
			if depth <= 0 {
				return false
			}
		}
	}
	return sawBraces && depth == 0
}

func isSafeGetSegments(segs []string) bool {
	if len(segs) == 0 {
		return true
	}
	last := segs[len(segs)-1]
	if blockedGetEndpoints[last] {
		return false
	}
	if len(segs) >= 2 && blockedGetTwoSegs[segs[len(segs)-2]+"/"+last] {
		return false
	}
	if segs[0] == "_search" && len(segs) >= 2 && segs[1] == "scroll" {
		return false
	}
	return true
}

func validTarget(seg string) bool {
	return seg == "_all" || (seg != "" && !strings.HasPrefix(seg, "_"))
}

func isSafePostSegments(segs []string) bool {
	switch len(segs) {
	case 1:
		return safePostRootEndpoints[segs[0]]
	case 2:
		if safePostTwoClusterEndpoints[segs[0]+"/"+segs[1]] {
			return true
		}
		return validTarget(segs[0]) && safePostTargetOps[segs[1]]
	case 3:
		if safePostThreeClusterEndpoints[segs[0]+"/"+segs[1]+"/"+segs[2]] {
			return true
		}
		if !validTarget(segs[0]) {
			return false
		}
		if safePostThreeTargetOps[segs[1]+"/"+segs[2]] {
			return true
		}
		return segs[1] == "_explain" && segs[2] != ""
	case 4:
		prefix3 := segs[0] + "/" + segs[1] + "/" + segs[2]
		if (prefix3 == "_plugins/_ism/explain" || prefix3 == "_opendistro/_ism/explain") && validTarget(segs[3]) {
			return true
		}
		if segs[0] == "_ingest" && segs[1] == "pipeline" && segs[2] != "" && !strings.HasPrefix(segs[2], "_") && segs[3] == "_simulate" {
			return true
		}
		return validTarget(segs[0]) && segs[1] != "" && segs[2] != "" && segs[3] == "_explain"
	default:
		return false
	}
}

// CheckWriteGuard returns a CodedError (exit code 5) if a mutating request is
// attempted while allowWrite is false.
func CheckWriteGuard(method, rawPath string, allowWrite bool) error {
	if allowWrite || IsReadOnlyRequest(method, rawPath) {
		return nil
	}
	m := redact.SanitizeInline(strings.ToUpper(strings.TrimSpace(method)))
	safePath := redact.SanitizeInline(redact.URL(rawPath))
	return exitcode.New(
		exitcode.BadRequest,
		fmt.Sprintf("read-only mode blocked %s %s (pass --allow-write to allow mutations)", m, safePath),
		nil,
	)
}

// CheckWriteGuardWithBody enforces CheckWriteGuard and additionally rejects
// non-empty bodies on GET/HEAD/OPTIONS, async-search persistence keys on POST /_query,
// and mutating SQL statements on SQL execution endpoints when allowWrite is false.
func CheckWriteGuardWithBody(method, rawPath string, body []byte, allowWrite bool) error {
	if err := CheckWriteGuard(method, rawPath, allowWrite); err != nil {
		return err
	}
	if allowWrite {
		return nil
	}

	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case "GET", "HEAD", "OPTIONS":
		if len(bytes.TrimSpace(body)) > 0 {
			safeM := redact.SanitizeInline(m)
			safePath := redact.SanitizeInline(redact.URL(rawPath))
			return exitcode.New(
				exitcode.BadRequest,
				fmt.Sprintf("read-only mode blocked non-empty request body on %s %s (pass --allow-write to allow mutations)", safeM, safePath),
				nil,
			)
		}
		return nil
	case "POST":
	default:
		return nil
	}

	segs, ok := parsePathOnlySegments(rawPath)
	if !ok {
		return nil
	}
	if len(segs) == 1 && segs[0] == "_query" {
		if !isSafeReadOnlyESQLQueryBody(body) {
			safeM := redact.SanitizeInline(m)
			safePath := redact.SanitizeInline(redact.URL(rawPath))
			return exitcode.New(
				exitcode.BadRequest,
				fmt.Sprintf("read-only mode blocked async persistence parameters on %s %s (pass --allow-write to allow mutations)", safeM, safePath),
				nil,
			)
		}
		return nil
	}
	if !isSQLExecSegments(segs) {
		return nil
	}
	if isSafeReadOnlySQLBody(body) {
		return nil
	}
	safeM := redact.SanitizeInline(m)
	safePath := redact.SanitizeInline(redact.URL(rawPath))
	return exitcode.New(
		exitcode.BadRequest,
		fmt.Sprintf("read-only mode blocked mutating SQL query on %s %s (pass --allow-write to allow mutations)", safeM, safePath),
		nil,
	)
}

func parsePathOnlySegments(rawPath string) ([]string, bool) {
	p := strings.TrimSpace(rawPath)
	if qIdx := strings.IndexByte(p, '?'); qIdx >= 0 {
		p = p[:qIdx]
	}
	return parseAndValidateSegments(p)
}

func isSQLExecSegments(segs []string) bool {
	switch len(segs) {
	case 1:
		return segs[0] == "_sql"
	case 2:
		two := segs[0] + "/" + segs[1]
		return two == "_plugins/_sql" || two == "_opendistro/_sql"
	default:
		return false
	}
}

func isSafeReadOnlyESQLQueryBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	if trimmed[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	for dec.More() {
		kTok, kerr := dec.Token()
		if kerr != nil {
			return false
		}
		key, ok := kTok.(string)
		if !ok {
			return false
		}
		var rawVal json.RawMessage
		if verr := dec.Decode(&rawVal); verr != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "keep_on_completion", "wait_for_completion_timeout", "keep_alive":
			return false
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return false
	}
	_, err = dec.Token()
	return err == io.EOF
}

func isSafeReadOnlySQLBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}

	queryKeys := 0
	hasCursor := false
	for dec.More() {
		kTok, kerr := dec.Token()
		if kerr != nil {
			return false
		}
		key, ok := kTok.(string)
		if !ok {
			return false
		}
		var rawVal json.RawMessage
		if verr := dec.Decode(&rawVal); verr != nil {
			return false
		}
		switch {
		case strings.EqualFold(key, "query"):
			queryKeys++
			if queryKeys > 1 {
				return false
			}
			var q string
			if uerr := json.Unmarshal(rawVal, &q); uerr != nil || !isReadOnlySQLQuery(q) {
				return false
			}
		case strings.EqualFold(key, "cursor"):
			var cur string
			if uerr := json.Unmarshal(rawVal, &cur); uerr == nil && strings.TrimSpace(cur) != "" {
				hasCursor = true
			}
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return queryKeys == 1 || (queryKeys == 0 && hasCursor)
}

var forbiddenSQLKeywords = map[string]bool{
	"ALTER":    true,
	"ANALYZE":  true,
	"CREATE":   true,
	"DELETE":   true,
	"DROP":     true,
	"GRANT":    true,
	"INSERT":   true,
	"INTO":     true,
	"MERGE":    true,
	"REPLACE":  true,
	"REVOKE":   true,
	"TRUNCATE": true,
	"UPDATE":   true,
}

func isReadOnlySQLQuery(sql string) bool {
	pos, ok := skipSQLTrivia(sql, 0, true)
	if !ok || pos >= len(sql) || !isASCIIAlpha(sql[pos]) {
		return false
	}
	end := pos + 1
	for end < len(sql) && isSQLIdentByte(sql[end]) {
		end++
	}
	switch strings.ToUpper(sql[pos:end]) {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "WITH":
	default:
		return false
	}
	return isSingleReadOnlySQLStatement(sql, end)
}

func skipSQLTrivia(s string, i int, allowOpenParen bool) (int, bool) {
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' || (allowOpenParen && c == '(') {
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "--") {
			nl := strings.IndexByte(s[i+2:], '\n')
			if nl < 0 {
				return len(s), true
			}
			i += 2 + nl + 1
			continue
		}
		if strings.HasPrefix(s[i:], "/*") {
			if i+2 < len(s) && s[i+2] == '!' {
				return 0, false
			}
			closeIdx := strings.Index(s[i+2:], "*/")
			if closeIdx < 0 {
				return 0, false
			}
			i += 2 + closeIdx + 2
			continue
		}
		break
	}
	return i, true
}

func isSingleReadOnlySQLStatement(s string, i int) bool {
	for i < len(s) {
		next, ok := skipSQLTrivia(s, i, false)
		if !ok {
			return false
		}
		i = next
		if i >= len(s) {
			return true
		}
		switch s[i] {
		case '\'', '"', '`':
			endQuote, qok := skipSQLQuoted(s, i)
			if !qok {
				return false
			}
			i = endQuote
		case '#':
			return false
		case ';':
			for i < len(s) && s[i] == ';' {
				rest, rok := skipSQLTrivia(s, i+1, false)
				if !rok {
					return false
				}
				i = rest
			}
			return i >= len(s)
		default:
			if isSQLIdentByte(s[i]) {
				start := i
				i++
				for i < len(s) && isSQLIdentByte(s[i]) {
					i++
				}
				if forbiddenSQLKeywords[strings.ToUpper(s[start:i])] {
					return false
				}
				continue
			}
			i++
		}
	}
	return true
}

func skipSQLQuoted(s string, start int) (int, bool) {
	quote := s[start]
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' && quote != '`' {
			if i+1 >= len(s) {
				return 0, false
			}
			i += 2
			continue
		}
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i += 2
				continue
			}
			return i + 1, true
		}
		i++
	}
	return 0, false
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isSQLIdentByte(c byte) bool {
	return isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '_' || c == '$'
}
