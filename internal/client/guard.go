// Package client implements a raw REST HTTP client for Elasticsearch and OpenSearch.
package client

import (
	"fmt"
	"strings"

	"github.com/GBerghoff/es9s/internal/exitcode"
)

var safePostSingleSegments = map[string]bool{
	"_search":     true,
	"_msearch":    true,
	"_count":      true,
	"_explain":    true,
	"_sql":        true,
	"_ppl":        true,
	"_analyze":    true,
	"_field_caps": true,
}

var unsafeSegments = map[string]bool{
	"_delete_by_query": true,
	"_update_by_query": true,
	"_reindex":         true,
	"_bulk":            true,
	"_doc":             true,
	"_update":          true,
	"_refresh":         true,
	"_flush":           true,
	"_forcemerge":      true,
	"_close":           true,
	"_open":            true,
	"_rollover":        true,
	"_shrink":          true,
	"_split":           true,
	"_clone":           true,
}

// IsReadOnlyRequest reports whether an HTTP method and path are safe in read-only mode.
// GET, HEAD, and OPTIONS are always allowed; PUT, DELETE, and PATCH are blocked;
// POST is allowed only for known read-only search, explain, and query endpoints.
func IsReadOnlyRequest(method, rawPath string) bool {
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

func isSafePostPath(rawPath string) bool {
	p := strings.TrimSpace(rawPath)
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	p = strings.Trim(p, "/")
	if p == "" {
		return false
	}

	parts := strings.Split(p, "/")
	cleaned := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg != "" {
			cleaned = append(cleaned, strings.ToLower(seg))
		}
	}
	if len(cleaned) == 0 {
		return false
	}

	last := cleaned[len(cleaned)-1]
	if unsafeSegments[last] {
		return false
	}
	if safePostSingleSegments[last] {
		return true
	}

	if len(cleaned) >= 2 {
		prev := cleaned[len(cleaned)-2]
		two := prev + "/" + last
		if prev == "_explain" || two == "_validate/query" || two == "_render/search_template" || two == "_search/template" {
			return true
		}
	}
	if len(cleaned) >= 3 {
		n := len(cleaned)
		three := cleaned[n-3] + "/" + cleaned[n-2] + "/" + cleaned[n-1]
		if three == "_cluster/allocation/explain" {
			return true
		}
	}
	return false
}

// CheckWriteGuard returns a CodedError (exit code 5) if a mutating request is
// attempted while allowWrite is false.
func CheckWriteGuard(method, rawPath string, allowWrite bool) error {
	if allowWrite || IsReadOnlyRequest(method, rawPath) {
		return nil
	}
	m := strings.ToUpper(strings.TrimSpace(method))
	return exitcode.New(
		exitcode.BadRequest,
		fmt.Sprintf("read-only mode blocked %s %s (pass --allow-write to allow mutations)", m, rawPath),
		nil,
	)
}
