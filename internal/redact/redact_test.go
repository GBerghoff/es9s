package redact

import (
	"net/http"
	"testing"
)

func TestURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "plain http", in: "http://localhost:9200", want: "http://localhost:9200"},
		{name: "user and pass", in: "https://elastic:supersecret@es.internal:9200/_cat", want: "https://***@es.internal:9200/_cat"},
		{name: "user only", in: "http://admin@localhost:9200", want: "http://***@localhost:9200"},
		{name: "malformed url fallback", in: "https://user:pass@bad host:9200", want: "https://***@bad host:9200"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := URL(tc.in)
			if got != tc.want {
				t.Fatalf("URL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestHeaders(t *testing.T) {
	if Headers(nil) != nil {
		t.Fatal("expected nil for nil headers")
	}

	src := http.Header{
		"Authorization": []string{"ApiKey abc123"},
		"X-Api-Key":     []string{"secret"},
		"Set-Cookie":    []string{"sid=xyz"},
		"Content-Type":  []string{"application/json"},
	}
	got := Headers(src)

	if got.Get("Authorization") != RedactedValue {
		t.Fatalf("Authorization not redacted: %q", got.Get("Authorization"))
	}
	if got.Get("X-Api-Key") != RedactedValue {
		t.Fatalf("X-Api-Key not redacted: %q", got.Get("X-Api-Key"))
	}
	if got.Get("Set-Cookie") != RedactedValue {
		t.Fatalf("Set-Cookie not redacted: %q", got.Get("Set-Cookie"))
	}
	if got.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type altered: %q", got.Get("Content-Type"))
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
	want := `Get "https://***@host:9200": failed with token [REDACTED]`
	if scrubbed != want {
		t.Fatalf("ScrubSecrets() = %q, want %q", scrubbed, want)
	}
}

func TestSanitizeTerminal(t *testing.T) {
	in := "cluster\x1b[31m-evil\x1b[0m\x1b]0;pwned\x07\r\nline2\t\x00\x08ok\x7f"
	got := SanitizeTerminal(in)
	want := "cluster-evil\nline2\tok"
	if got != want {
		t.Fatalf("SanitizeTerminal() = %q, want %q", got, want)
	}
}
