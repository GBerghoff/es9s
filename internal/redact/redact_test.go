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
		{name: "gcs signed query params and auth_code without corrupting code=500", in: "https://storage.googleapis.com/bkt/obj?x-goog-credential=svc%40proj&x-goog-signature=deadbeef&x-goog-security-token=gtok&auth_code=ac1&access_code=ac2&code=500", want: "https://storage.googleapis.com/bkt/obj?x-goog-credential=[REDACTED]&x-goog-signature=[REDACTED]&x-goog-security-token=[REDACTED]&auth_code=[REDACTED]&access_code=[REDACTED]&code=500"},
		{name: "url encoded query param key", in: "https://host:9200/?x%2dapi%2dkey=secret&q=ok", want: "https://host:9200/?x%2dapi%2dkey=[REDACTED]&q=ok"},
		{name: "slack webhook url", in: "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX", want: "https://hooks.slack.com/services/[REDACTED]"},
		{name: "schemeless slack webhook url", in: "hooks.slack.com/services/T000/B000/SECRET", want: "hooks.slack.com/services/[REDACTED]"},
		{name: "discord webhook url", in: "https://discord.com/api/webhooks/123456789/abcdefSecretToken", want: "https://discord.com/api/webhooks/[REDACTED]"},
		{name: "discordapp v10 webhook url", in: "https://discordapp.com/api/v10/webhooks/123456789/abcdefSecretToken?wait=true", want: "https://discordapp.com/api/v10/webhooks/[REDACTED]?wait=true"},
		{name: "teams office webhook url", in: "https://contoso.webhook.office.com/webhookb2/guid1@guid2/IncomingWebhook/secret123/guid3", want: "https://contoso.webhook.office.com/[REDACTED]"},
		{name: "pagerduty events webhook url", in: "https://events.pagerduty.com/integration/0123456789abcdef/enqueue", want: "https://events.pagerduty.com/[REDACTED]"},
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
		{"Authorization: Token tok_abc", "Authorization: Token [REDACTED]"},
		{"Authorization: Negotiate YIIGZAYGKwYBBQUCoIIGWDCCBlSg", "Authorization: Negotiate [REDACTED]"},
		{"Authorization: Digest username=\"elastic\", realm=\"es\", nonce=\"n1\", uri=\"/\", response=\"deadbeef\"", "Authorization: Digest [REDACTED]"},
		{"Authorization: OAuth oauth_consumer_key=\"ck\", oauth_signature=\"sig123\"", "Authorization: OAuth [REDACTED]"},
		{"Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20261219/us-east-1/es/aws4_request, SignedHeaders=host;x-amz-date, Signature=0123456789abcdef", "Authorization: AWS4-HMAC-SHA256 [REDACTED]"},
		{"Credential=AKIAIOSFODNN7EXAMPLE/20261219/us-east-1/es/aws4_request Signature=0123456789abcdef", "Credential=[REDACTED] Signature=[REDACTED]"},
		{"X-API-Key: my-secret-api-key", "X-API-Key: [REDACTED]"},
		{"x-api-key=my-secret-api-key", "x-api-key=[REDACTED]"},
		{"X-Amz-Security-Token: FwoGZXIvYXdzEBYaDHsession", "X-Amz-Security-Token: [REDACTED]"},
		{"Proxy-Authorization: custom-proxy-secret", "Proxy-Authorization: [REDACTED]"},
		{"Cookie: es_session=sec123; csrf=tok456", "Cookie: [REDACTED]"},
		{"Set-Cookie: sid=sec123; Path=/; HttpOnly; Secure", "Set-Cookie: [REDACTED]"},
		{"cookie=sid123&code=500&auth_code=ac999", "cookie=[REDACTED]&code=500&auth_code=[REDACTED]"},
		{"key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtest\n-----END RSA PRIVATE KEY-----\ndone", "key:\n[REDACTED]\ndone"},
		{"-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIA==\n-----END PRIVATE KEY-----", "[REDACTED]"},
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

func TestIsSensitiveHeaderAndScrubSensitiveJSON(t *testing.T) {
	for _, h := range []string{"Authorization", "Cookie", "Set-Cookie", "X-API-Key", "X-Custom-Key", "CF-Access-Token", "X-Proxy-Secret", "X-Auth-User"} {
		if !IsSensitiveHeader(h) {
			t.Fatalf("expected IsSensitiveHeader(%q) = true", h)
		}
	}
	for _, h := range []string{"", "Accept", "Content-Type", "X-Debug", "X-Tenant", "X-Request-ID"} {
		if IsSensitiveHeader(h) {
			t.Fatalf("expected IsSensitiveHeader(%q) = false", h)
		}
	}

	payload := []byte(`{
		"persistent": {
			"xpack.notification.slack.account.monitoring.url": "https://hooks.slack.com/services/T111/B222/SlackSecret333",
			"xpack.security.authc.realms.ldap.ldap1.secure_bind_password": "LdapBindPassword123",
			"s3.client.default.secret_key": "AwsSecretKey999",
			"s3.client.default.access_key": "AKIAEXAMPLE123",
			"cluster.max_shards_per_node": 1734468010123456789
		},
		"s3-repo": {
			"type": "s3",
			"settings": {
				"bucket": "prod-backups",
				"client_secret": "GcsClientSecret",
				"private_key": "-----BEGIN PRIVATE KEY-----\nSECRETKEY\n-----END PRIVATE KEY-----",
				"sas_token": "sv=2024&sig=AzureSas",
				"session_token": "StsSessionTok",
				"refresh_token": "OauthRefreshTok",
				"password": "RepoPassword",
				"api_key": "RepoApiKey",
				"client_key": "RepoClientKey"
			}
		}
	}`)

	scrubbed := ScrubSensitiveJSON(payload)
	s := string(scrubbed)
	for _, leaked := range []string{
		"SlackSecret333",
		"LdapBindPassword123",
		"AwsSecretKey999",
		"AKIAEXAMPLE123",
		"GcsClientSecret",
		"SECRETKEY",
		"AzureSas",
		"StsSessionTok",
		"OauthRefreshTok",
		"RepoPassword",
		"RepoApiKey",
		"RepoClientKey",
	} {
		if strings.Contains(s, leaked) {
			t.Fatalf("ScrubSensitiveJSON leaked %q in %s", leaked, s)
		}
	}
	if !strings.Contains(s, "https://hooks.slack.com/services/[REDACTED]") {
		t.Fatalf("expected redacted Slack webhook URL in %s", s)
	}
	if !strings.Contains(s, "1734468010123456789") || !strings.Contains(s, `"prod-backups"`) {
		t.Fatalf("expected 64-bit integer precision and bucket preserved in %s", s)
	}
	var decoded map[string]any
	if err := json.Unmarshal(scrubbed, &decoded); err != nil {
		t.Fatalf("ScrubSensitiveJSON output is not valid JSON: %v", err)
	}

	// Non-JSON text (such as hot_threads) is returned untouched.
	plain := []byte("::: {node-1}\n   80% cpu")
	if got := ScrubSensitiveJSON(plain); !bytes.Equal(got, plain) {
		t.Fatalf("expected plain text untouched, got %q", got)
	}
}

func TestScrubSecretsPreScreenAndTokenPatterns(t *testing.T) {
	for key := range sensitiveQueryParams {
		sample := "GET /_search?" + key + "=secretval123&ok=1"
		if !MightContainSecret(sample) {
			t.Fatalf("MightContainSecret(%q) = false, want true", sample)
		}
		got := ScrubSecrets(sample)
		want := "GET /_search?" + key + "=[REDACTED]&ok=1"
		if got != want {
			t.Fatalf("ScrubSecrets(%q) = %q, want %q", sample, got, want)
		}
	}

	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6ImFkbWluIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	cases := []struct {
		name string
		in   string
		leak string
	}{
		{"stripe live key", "key=sk-live-" + "secret9876543210", "secret9876543210"},
		{"stripe underscore key", "token=sk_live_" + "51AbCdEfGhIjKlMnOpQr", "51AbCdEfGhIjKlMnOpQr"},
		{"stripe restricted key", "token=rk_live_" + "9876543210abcdef", "9876543210abcdef"},
		{"stripe publishable live key", "token=pk_live_" + "1234567890abcdef", "1234567890abcdef"},
		{"aws access key", "aws=AKIA" + "IOSFODNN7EXAMPLE", "AKIA" + "IOSFODNN7EXAMPLE"},
		{"aws sts key", "aws=ASIA" + "IOSFODNN7EXAMPLE", "ASIA" + "IOSFODNN7EXAMPLE"},
		{"github classic pat", "gh=ghp_" + "1234567890abcdefghij1234567890", "ghp_" + "1234567890"},
		{"github fine grained pat", "gh=github_pat_" + "11ABCDEFG_1234567890abcdefghij", "github_pat_" + "11ABCDEFG"},
		{"gitlab pat", "gl=glpat-" + "AbCdEfGhIjKlMnOpQrSt", "glpat-" + "AbCdEfGhIjKlMnOpQrSt"},
		{"slack bot token", "sl=xoxb-" + "1234567890-abcdef123456", "xoxb-" + "1234567890"},
		{"standalone bearer jwt", `Bearer ` + jwt, "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		{"standalone jwt", `jwt=` + jwt, "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		{"schemeless slack webhook", `notify hooks.slack.com/services/T111/B222/SecretTail999 done`, "SecretTail999"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !MightContainSecret(tc.in) {
				t.Fatalf("MightContainSecret(%q) = false, want true", tc.in)
			}
			got := ScrubSecrets(tc.in)
			if strings.Contains(got, tc.leak) {
				t.Fatalf("ScrubSecrets(%q) leaked %q in %q", tc.in, tc.leak, got)
			}
			if ScrubSecrets(got) != got {
				t.Fatalf("ScrubSecrets not idempotent: %q -> %q", got, ScrubSecrets(got))
			}
		})
	}

	clean := `{"took":4,"hits":{"total":{"value":42,"relation":"eq"},"hits":[{"_index":"logs-2026","_id":"1","_source":{"service":"checkout","status":200,"latency_ms":12.5,"message":"order completed"}}]}}`
	if MightContainSecret(clean) {
		t.Fatalf("expected MightContainSecret false on clean JSON")
	}
	allocs := testing.AllocsPerRun(200, func() {
		if got := ScrubSecrets(clean); got != clean {
			t.Fatalf("clean JSON altered: %q", got)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs on clean ScrubSecrets fast path, got %.1f", allocs)
	}
}

func TestScrubJSONValuesAndSensitiveYAML(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signaturePayload12345"
	rawJSON := []byte(`{"id":1734468010123456789,"msg":"Authorization: Digest username=\"admin\", response=\"deadbeef\"","key":"sk-live-secret123456","aws":"AKIAIOSFODNN7EXAMPLE","auth":"Bearer ` + jwt + `","url":"https://user:pass@db.internal:5432/app","hook":"https://hooks.slack.com/services/T1/B2/SlackTok999"}`)
	scrubbed, ok := ScrubJSONValues(rawJSON, func(s string) string { return ScrubSecrets(s) })
	if !ok {
		t.Fatal("expected ScrubJSONValues to recognize valid JSON")
	}
	var parsed map[string]any
	dec := json.NewDecoder(bytes.NewReader(scrubbed))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("ScrubJSONValues produced invalid JSON: %v (%s)", err, scrubbed)
	}
	outStr := string(scrubbed)
	for _, leaked := range []string{"deadbeef", "secret123456", "AKIAIOSFODNN7EXAMPLE", "signaturePayload12345", "user:pass", "SlackTok999"} {
		if strings.Contains(outStr, leaked) {
			t.Fatalf("ScrubJSONValues leaked %q in %s", leaked, outStr)
		}
	}
	if !strings.Contains(outStr, "1734468010123456789") {
		t.Fatalf("ScrubJSONValues lost 64-bit integer precision: %s", outStr)
	}

	ndjson := []byte("{\"msg\":\"ok\"}\n{\"msg\":\"sk-live-ndjsonsecret123\"}\n")
	scrubbedND, okND := ScrubJSONValues(ndjson, func(s string) string { return ScrubSecrets(s) })
	if !okND || strings.Contains(string(scrubbedND), "ndjsonsecret123") {
		t.Fatalf("ScrubJSONValues failed on NDJSON: ok=%v out=%q", okND, scrubbedND)
	}

	yamlIn := []byte("persistent:\n  cluster.name: prod\n  s3.client.default.secret_key: TopSecretYamlKey\n  xpack.security.authc.realms.ldap.l1.secure_bind_password: LdapYamlPass\n")
	yamlOut := string(ScrubSensitiveYAML(yamlIn))
	if strings.Contains(yamlOut, "TopSecretYamlKey") || strings.Contains(yamlOut, "LdapYamlPass") {
		t.Fatalf("ScrubSensitiveYAML leaked secret: %s", yamlOut)
	}
	if !strings.Contains(yamlOut, "cluster.name: prod") {
		t.Fatalf("ScrubSensitiveYAML altered non-secret field: %s", yamlOut)
	}
}

func BenchmarkScrubSecretsCleanJSON(b *testing.B) {
	chunk := `{"_index":"logs-app-2026.12.20","_id":"doc-0001","_score":1.0,"_source":{"timestamp":"2026-12-20T12:00:00Z","service":"payments","status":200,"latency_ms":14.2,"region":"us-east-1","message":"processed checkout request cleanly"}},`
	clean := `{"took":5,"timed_out":false,"hits":{"total":{"value":100,"relation":"eq"},"hits":[` + strings.Repeat(chunk, 64) + `{}]}}`
	b.SetBytes(int64(len(clean)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := ScrubSecrets(clean); len(got) != len(clean) {
			b.Fatal("unexpected length change")
		}
	}
}

func BenchmarkScrubSecretsClean25MB(b *testing.B) {
	chunk := `{"_index":"logs-app-2026.12.20","_id":"doc-0001","_score":1.0,"_source":{"timestamp":"2026-12-20T12:00:00Z","service":"payments","status":200,"latency_ms":14.2,"region":"us-east-1","message":"processed checkout request cleanly"}},`
	reps := (25 << 20) / len(chunk)
	clean := `{"hits":[` + strings.Repeat(chunk, reps) + `{}]}`
	b.SetBytes(int64(len(clean)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := ScrubSecrets(clean); len(got) != len(clean) {
			b.Fatal("unexpected length change")
		}
	}
}
