// Package client implements a raw REST HTTP client for Elasticsearch and OpenSearch.
package client

import (
	"fmt"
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
	"_plugins/_sql/_explain":      true,
	"_plugins/_ppl/_explain":      true,
	"_opendistro/_sql/_explain":   true,
	"_opendistro/_ppl/_explain":   true,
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
		case "scroll", "_method":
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
	}
	return true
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
