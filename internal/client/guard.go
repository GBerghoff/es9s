// Package client implements a raw REST HTTP client for Elasticsearch and OpenSearch.
package client

import (
	"fmt"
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
	"_plugins/_sql":           true,
	"_plugins/_ppl":           true,
	"_opendistro/_sql":        true,
	"_opendistro/_ppl":        true,
	"_query/async":            true,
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

// IsReadOnlyRequest reports whether an HTTP method and path are safe in read-only mode.
// GET, HEAD, and OPTIONS are allowed when rawPath contains no control bytes;
// PUT, DELETE, and PATCH are blocked; POST is allowed only for known read-only
// search, explain, and query route shapes.
func IsReadOnlyRequest(method, rawPath string) bool {
	if hasControlByte(rawPath) {
		return false
	}
	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case "GET", "HEAD", "OPTIONS":
		return true
	case "POST":
		return isSafePostPath(rawPath)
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

func validTarget(seg string) bool {
	return seg == "_all" || (seg != "" && !strings.HasPrefix(seg, "_"))
}

func isSafePostPath(rawPath string) bool {
	p := strings.TrimSpace(rawPath)
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	if strings.ContainsAny(p, "%;\\") {
		return false
	}

	parts := strings.Split(p, "/")
	segs := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return false
		}
		segs = append(segs, strings.ToLower(seg))
	}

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
