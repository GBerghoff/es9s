package client

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GBerghoff/es9s/internal/exitcode"
)

func FuzzIsReadOnlyRequest(f *testing.F) {
	f.Add("GET", "/_cluster/health")
	f.Add("POST", "/_search?size=10")
	f.Add("POST", "/_query/async")
	f.Add("POST", "/app-logs/_doc/1/_explain")
	f.Add("POST", "/my-index/_doc/_search")
	f.Add("POST", "/app-logs%2f_search")
	f.Add("POST", "/donn%C3%A9es-*/_search")
	f.Add("POST", "/%3Clogs-%7Bnow%2Fd%7D%3E/_search")
	f.Add("POST", "/app-logs/../_search")
	f.Add("POST", "/app-logs;v=1/_search")
	f.Add("POST", `/app-logs\_search`)
	f.Add("GET", "/_cluster/health\r\nEvil: 1")
	f.Add("DELETE", "/app-logs\x1b[31m?token=sec")
	f.Add("GET", "/_sql?source=%7B%22query%22%3A%22DELETE+FROM+logs%22%7D")
	f.Add("GET", "/_search?source=%7B%22query%22%3A%7B%7D%7D")

	f.Fuzz(func(t *testing.T, method, rawPath string) {
		verifyFuzzReadOnlyInvariants(t, method, rawPath)
	})
}

func verifyFuzzReadOnlyInvariants(t *testing.T, method, rawPath string) {
	t.Helper()
	got := IsReadOnlyRequest(method, rawPath)

	if hasControlByte(rawPath) && got {
		t.Fatalf("IsReadOnlyRequest allowed control byte path %q (%q)", method, rawPath)
	}

	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case "GET", "HEAD", "OPTIONS":
	case "POST":
		if got {
			verifySafePostPath(t, rawPath)
		}
	default:
		if got {
			t.Fatalf("IsReadOnlyRequest allowed non-readonly method %q on %q", method, rawPath)
		}
	}

	if err := CheckWriteGuard(method, rawPath, true); err != nil {
		t.Fatalf("CheckWriteGuard with allowWrite=true returned error: %v", err)
	}
	err := CheckWriteGuard(method, rawPath, false)
	if !got {
		if exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("CheckWriteGuard expected BadRequest, got %v", err)
		}
		if !utf8.ValidString(err.Error()) {
			t.Fatalf("CheckWriteGuard produced invalid UTF-8 error: %q", err.Error())
		}
	} else if err != nil {
		t.Fatalf("CheckWriteGuard returned error for safe request (%q, %q): %v", method, rawPath, err)
	}
}

func verifySafePostPath(t *testing.T, rawPath string) {
	t.Helper()
	p := strings.TrimSpace(rawPath)
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	if strings.ContainsAny(p, ";\\") {
		t.Fatalf("IsReadOnlyRequest allowed path-confusion chars in %q", rawPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			t.Fatalf("IsReadOnlyRequest allowed dot segment in %q", rawPath)
		}
		if !strings.Contains(seg, "%") {
			continue
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil {
			t.Fatalf("IsReadOnlyRequest allowed invalid percent escape in %q: %v", rawPath, err)
		}
		if unesc == "." || unesc == ".." || strings.ContainsAny(unesc, "#;\\?") {
			t.Fatalf("IsReadOnlyRequest allowed unsafe encoded segment in %q", rawPath)
		}
		if strings.Contains(unesc, "/") && !isDateMathTarget(unesc) {
			t.Fatalf("IsReadOnlyRequest allowed encoded slash outside date-math in %q", rawPath)
		}
	}
}

func FuzzClientParsers(f *testing.F) {
	f.Add(`"12345"`, "42.5%", "1.5s", "::: {es-node-1}{id1}{127.0.0.1}\n  80% cpu")
	f.Add(`null`, "-", "250micros", "")
	f.Add(`99999999999999999999`, "?", "10d", "plain line\r\n::: [n2]\n  body")
	f.Add(`{"error":{"reason":"bad"}}`, "NaN", "1.2ns", "\xff\xfe")

	f.Fuzz(func(t *testing.T, jsonStr, numStr, durStr, hotStr string) {
		var fs FlexString
		_ = fs.UnmarshalJSON([]byte(jsonStr))
		_ = parseInt64(FlexString(numStr))
		_ = parseFloat64(FlexString(numStr))
		_ = parseRunningTimeNs(durStr)
		_ = parseHotThreads(hotStr)
		_ = extractErrorReason([]byte(jsonStr))
	})
}
