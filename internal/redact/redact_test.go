package redact

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "plain http", in: "http://localhost:9200", want: "http://localhost:9200"},
		{name: "user and pass", in: "https://elastic:supersecret@es.internal:9200/_cat", want: "https://[REDACTED]@es.internal:9200/_cat"},
		{name: "user only", in: "http://admin@localhost:9200", want: "http://[REDACTED]@localhost:9200"},
		{name: "at in password", in: "https://elastic:p@ss@host:9200/_cat", want: "https://[REDACTED]@host:9200/_cat"},
		{name: "multiple at in password", in: "https://elastic:p@ss@w0rd@host:9200", want: "https://[REDACTED]@host:9200"},
		{name: "schemeless user pass", in: "user:pass@host:9200/_cat", want: "[REDACTED]@host:9200/_cat"},
		{name: "schemeless at in pass", in: "elastic:p@ss@host:9200", want: "[REDACTED]@host:9200"},
		{name: "schemeless query param", in: "host:9200/_search?token=secret123&size=10", want: "host:9200/_search?token=[REDACTED]&size=10"},
		{name: "path with query param", in: "/_search?api_key=abc&size=10", want: "/_search?api_key=[REDACTED]&size=10"},
		{name: "path with at not userinfo", in: "/my-index/_doc/user@example.com", want: "/my-index/_doc/user@example.com"},
		{name: "malformed url fallback", in: "https://user:pass@bad host:9200", want: "https://[REDACTED]@bad host:9200"},
		{name: "malformed at in pass and query", in: "https://elastic:p@ss@bad host:9200/?token=secret&ok=1", want: "https://[REDACTED]@bad host:9200/?token=[REDACTED]&ok=1"},
		{name: "already redacted idempotent", in: "https://[REDACTED]@host:9200/?token=[REDACTED]", want: "https://[REDACTED]@host:9200/?token=[REDACTED]"},
		{name: "sensitive query params", in: "https://host:9200/?access_token=a&apikey=b&bearer=c&password=d&x-amz-signature=e&safe=yes", want: "https://host:9200/?access_token=[REDACTED]&apikey=[REDACTED]&bearer=[REDACTED]&password=[REDACTED]&x-amz-signature=[REDACTED]&safe=yes"},
		{name: "url encoded query param key", in: "https://host:9200/?x%2dapi%2dkey=secret&q=ok", want: "https://host:9200/?x%2dapi%2dkey=[REDACTED]&q=ok"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := URL(tc.in)
			if got != tc.want {
				t.Fatalf("URL(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got2 := URL(got); got2 != got {
				t.Fatalf("URL not idempotent: URL(%q) = %q", got, got2)
			}
		})
	}
}

func TestHeaders(t *testing.T) {
	if Headers(nil) != nil {
		t.Fatal("expected nil for nil headers")
	}

	src := http.Header{
		"Authorization":        []string{"ApiKey abc123"},
		"Proxy-Authorization":  []string{"Basic dXNlcjpwYXNz"},
		"X-Api-Key":            []string{"secret"},
		"Set-Cookie":           []string{"sid=xyz"},
		"X-Amz-Signature":      []string{"deadbeef"},
		"Content-Type":         []string{"application/json\x1b[31m\nline2\t\u202e"},
		"X-Custom\x1b]0;a\x07": []string{"val\u009b31m"},
	}
	got := Headers(src)

	if got.Get("Authorization") != RedactedValue {
		t.Fatalf("Authorization not redacted: %q", got.Get("Authorization"))
	}
	if got.Get("Proxy-Authorization") != RedactedValue {
		t.Fatalf("Proxy-Authorization not redacted: %q", got.Get("Proxy-Authorization"))
	}
	if got.Get("X-Api-Key") != RedactedValue {
		t.Fatalf("X-Api-Key not redacted: %q", got.Get("X-Api-Key"))
	}
	if got.Get("Set-Cookie") != RedactedValue {
		t.Fatalf("Set-Cookie not redacted: %q", got.Get("Set-Cookie"))
	}
	if got.Get("X-Amz-Signature") != RedactedValue {
		t.Fatalf("X-Amz-Signature not redacted: %q", got.Get("X-Amz-Signature"))
	}
	if got.Get("Content-Type") != "application/json line2 " {
		t.Fatalf("Content-Type not sanitized inline: %q", got.Get("Content-Type"))
	}
	if got.Get("X-Custom") != "val" {
		t.Fatalf("sanitized header name/value mismatch: %q", got.Get("X-Custom"))
	}

	// Ensure original header map is not mutated.
	if src.Get("Authorization") != "ApiKey abc123" {
		t.Fatal("source header mutated")
	}
}

func TestSecretAndScrubSecrets(t *testing.T) {
	if Secret("") != "" {
		t.Fatal("expected empty for empty secret")
	}
	if Secret("tok") != RedactedValue {
		t.Fatal("expected redacted marker")
	}

	raw := `Get "https://elastic:my-pass@host:9200": failed with token my-secret-token`
	scrubbed := ScrubSecrets(raw, "", "my-pass", "my-secret-token")
	want := `Get "https://[REDACTED]@host:9200": failed with token [REDACTED]`
	if scrubbed != want {
		t.Fatalf("ScrubSecrets() = %q, want %q", scrubbed, want)
	}

	atPass := `Get "https://elastic:p@ss@host:9200/?token=abc&ok=1": dial tcp timeout`
	gotAt := ScrubSecrets(atPass)
	wantAt := `Get "https://[REDACTED]@host:9200/?token=[REDACTED]&ok=1": dial tcp timeout`
	if gotAt != wantAt {
		t.Fatalf("ScrubSecrets(atPass) = %q, want %q", gotAt, wantAt)
	}

	malformed := `parse "https://user:pass@bad host:9200/?token=toksecret": invalid character " "`
	gotMal := ScrubSecrets(malformed)
	wantMal := `parse "https://[REDACTED]@bad host:9200/?token=[REDACTED]": invalid character " "`
	if gotMal != wantMal {
		t.Fatalf("ScrubSecrets(malformed) = %q, want %q", gotMal, wantMal)
	}

	authCases := []struct {
		in   string
		want string
	}{
		{"Authorization: Bearer tok_12345", "Authorization: Bearer [REDACTED]"},
		{"proxy-authorization=Basic dXNlcjpwYXNz", "proxy-authorization=Basic [REDACTED]"},
		{"Authorization: ApiKey id:secret123", "Authorization: ApiKey [REDACTED]"},
	}
	for _, tc := range authCases {
		if got := ScrubSecrets(tc.in); got != tc.want {
			t.Fatalf("ScrubSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeTerminalAndInline(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "csi and osc bell",
			in:   "cluster\x1b[31m-evil\x1b[0m\x1b]0;pwned\x07\r\nline2\t\x00\x08ok\x7f",
			want: "cluster-evil\nline2\tok",
		},
		{
			name: "osc 52 with st",
			in:   "pre\x1b]52;c;dGVzdA==\x1b\\post",
			want: "prepost",
		},
		{
			name: "c1 csi and c1 osc",
			in:   "a\u009b31;1mb\u009d0;evil\u009cc",
			want: "abc",
		},
		{
			name: "dcs sixel and kitty apc",
			in:   "x\x1bPq#0;2;0;0;0\x1b\\y\x1b_Ga=T,f=100;AAAA\x1b\\z",
			want: "xyz",
		},
		{
			name: "c1 dcs and apc",
			in:   "1\u0090dcs\u009c2\u009fapc\u009c3\u0098sos\x074\u009epm\u009c5",
			want: "12345",
		},
		{
			name: "2 byte esc and lone cr",
			in:   "a\x1bMb\rc",
			want: "abc",
		},
		{
			name: "bidi controls",
			in:   "safe\u202eevil\u2066iso\u2069lrm\u200erlm\u200falm\u061cend",
			want: "safeevilisolrmrlmalmend",
		},
		{
			name: "unclosed c1 byte does not truncate following lines or json",
			in:   "{\"msg\":\"mojibake\u009dquote\",\n\"status\":200}",
			want: "{\"msg\":\"mojibakequote\",\n\"status\":200}",
		},
		{
			name: "invalid utf8 bytes",
			in:   "ok\xff\xfe\xc3bad",
			want: "okbad",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeTerminal(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeTerminal(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("SanitizeTerminal output not valid UTF-8: %q", got)
			}
			if SanitizeTerminal(got) != got {
				t.Fatalf("SanitizeTerminal not idempotent on %q", got)
			}
		})
	}

	inline := SanitizeInline("line1\r\nline2\tcol\x1b[31m\u202e")
	if inline != "line1 line2 col" {
		t.Fatalf("SanitizeInline() = %q, want %q", inline, "line1 line2 col")
	}
	if SanitizeInline(inline) != inline {
		t.Fatalf("SanitizeInline not idempotent: %q", SanitizeInline(inline))
	}
	if strings.ContainsAny(inline, "\r\n\t\x1b") {
		t.Fatalf("SanitizeInline retained whitespace/control: %q", inline)
	}
}

func TestSanitizeTerminalZeroAllocFastPath(t *testing.T) {
	clean := "es-node-1\tstatus=green\nindices: 42 🚀"
	allocs := testing.AllocsPerRun(100, func() {
		if got := SanitizeTerminal(clean); got != clean {
			t.Fatalf("unexpected change: %q", got)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs on clean fast path, got %.1f", allocs)
	}

	inlineClean := "es-node-1 status=green indices: 42 🚀"
	inlineAllocs := testing.AllocsPerRun(100, func() {
		if got := SanitizeInline(inlineClean); got != inlineClean {
			t.Fatalf("unexpected inline change: %q", got)
		}
	})
	if inlineAllocs != 0 {
		t.Fatalf("expected 0 allocs on inline clean fast path, got %.1f", inlineAllocs)
	}
}

func TestEscapeJSONControls(t *testing.T) {
	in := []byte("{\"idx\":\"evil\u009b31m\u202e\x7f\"}")
	out := EscapeJSONControls(in)
	if bytes.Contains(out, []byte("\u009b")) || bytes.Contains(out, []byte("\u202e")) || bytes.Contains(out, []byte{0x7f}) {
		t.Fatalf("raw C1/BiDi/DEL remained in JSON output: %q", out)
	}
	var parsed map[string]string
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("escaped JSON failed to parse: %v (%s)", err, out)
	}
	if parsed["idx"] != "evil\u009b31m\u202e\x7f" {
		t.Fatalf("round-trip JSON value changed: %q", parsed["idx"])
	}
}
