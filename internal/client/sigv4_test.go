package client

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestSigV4DeterministicVectors(t *testing.T) {
	// Official AWS SigV4 documentation signing-key derivation test vector:
	// Secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", Date = "20150830", Region = "us-east-1", Service = "iam"
	gotKey := hex.EncodeToString(deriveSigV4SigningKey(
		"wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		"20150830",
		"us-east-1",
		"iam",
	))
	const wantOfficialAWSKey = "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9"
	if gotKey != wantOfficialAWSKey {
		t.Fatalf("deriveSigV4SigningKey = %s, want official AWS vector %s", gotKey, wantOfficialAWSKey)
	}

	fixedTime := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	creds := AWSCredentials{
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}

	// Empty-body GET against https://...:443 with unsorted + valueless query params and wildcard URI.
	req, err := http.NewRequest(
		http.MethodGet,
		"https://abc123.us-east-1.aoss.amazonaws.com:443/logs*,metrics*/_search?pretty&b=2&a=z&a=1",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	signRequestSigV4(req, nil, creds, "us-east-1", "aoss", fixedTime)

	const emptyBodySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := req.Header.Get("X-Amz-Date"); got != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date = %q, want 20150830T123600Z", got)
	}
	if got := req.Header.Get("X-Amz-Content-Sha256"); got != emptyBodySHA256 {
		t.Fatalf("X-Amz-Content-Sha256 = %q, want %s", got, emptyBodySHA256)
	}
	if req.Header.Get("X-Amz-Security-Token") != "" {
		t.Fatalf("unexpected X-Amz-Security-Token when SessionToken is empty")
	}
	// Default :443 port must be normalized out of req.Host.
	if req.Host != "abc123.us-east-1.aoss.amazonaws.com" {
		t.Fatalf("req.Host = %q, want abc123.us-east-1.aoss.amazonaws.com", req.Host)
	}

	// Independently verify canonical request and expected HMAC-SHA256 signature.
	wantCanonicalReq := strings.Join([]string{
		"GET",
		"/logs%2A%2Cmetrics%2A/_search",
		"a=1&a=z&b=2&pretty=",
		"host:abc123.us-east-1.aoss.amazonaws.com",
		"x-amz-content-sha256:" + emptyBodySHA256,
		"x-amz-date:20150830T123600Z",
		"",
		"host;x-amz-content-sha256;x-amz-date",
		emptyBodySHA256,
	}, "\n")
	crHash := sha256.Sum256([]byte(wantCanonicalReq))
	wantSTS := "AWS4-HMAC-SHA256\n20150830T123600Z\n20150830/us-east-1/aoss/aws4_request\n" + hex.EncodeToString(crHash[:])
	mac := hmac.New(sha256.New, deriveSigV4SigningKey(creds.SecretAccessKey, "20150830", "us-east-1", "aoss"))
	_, _ = mac.Write([]byte(wantSTS))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	wantAuth := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/aoss/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=" + wantSig

	if gotAuth := req.Header.Get("Authorization"); gotAuth != wantAuth {
		t.Fatalf("Authorization mismatch:\n got: %s\nwant: %s", gotAuth, wantAuth)
	}

	// Verify SessionToken adds x-amz-security-token to headers and SignedHeaders, and preserves %2F in date-math segment.
	stsCreds := AWSCredentials{
		AccessKeyID:     "ASIAEXAMPLE",
		SecretAccessKey: "stsSecretKeyExample123",
		SessionToken:    "FwoGZXIvYXdzEBYaDHsessionTokenExample==",
	}
	body := []byte(`{"query":{"match_all":{}}}`)
	postReq, err := http.NewRequest(http.MethodPost, "https://search-logs.eu-west-1.es.amazonaws.com/%3Clogs-%7Bnow%2Fd%7D%3E/_search", nil)
	if err != nil {
		t.Fatal(err)
	}
	signRequestSigV4(postReq, body, stsCreds, "eu-west-1", "es", fixedTime)

	if gotTok := postReq.Header.Get("X-Amz-Security-Token"); gotTok != stsCreds.SessionToken {
		t.Fatalf("X-Amz-Security-Token = %q, want %q", gotTok, stsCreds.SessionToken)
	}
	postAuth := postReq.Header.Get("Authorization")
	if !strings.Contains(postAuth, "Credential=ASIAEXAMPLE/20150830/eu-west-1/es/aws4_request") ||
		!strings.Contains(postAuth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date;x-amz-security-token") {
		t.Fatalf("unexpected STS Authorization header: %s", postAuth)
	}
	if canonicalSigV4URI(postReq.URL) != "/%253Clogs-%257Bnow%252Fd%257D%253E/_search" {
		t.Fatalf("date-math CanonicalURI = %q", canonicalSigV4URI(postReq.URL))
	}
}

func TestSigV4CredentialResolution(t *testing.T) {
	credsFile := filepath.Join(t.TempDir(), "credentials")
	credsINI := strings.Join([]string{
		"# shared credentials test",
		"[default]",
		"aws_access_key_id = AKIA_DEFAULT",
		"aws_secret_access_key = SECRET_DEFAULT",
		"",
		"[prod-es]",
		`aws_access_key_id = "AKIA_PROD"`,
		`aws_secret_access_key = "SECRET_PROD"`,
		`aws_session_token = "TOKEN_PROD"`,
	}, "\n")
	if err := os.WriteFile(credsFile, []byte(credsINI), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Unpinned: AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY env vars take precedence over ~/.aws/credentials.
	envWithStatic := map[string]string{
		"AWS_SHARED_CREDENTIALS_FILE": credsFile,
		"AWS_ACCESS_KEY_ID":           "AKIA_ENV",
		"AWS_SECRET_ACCESS_KEY":       "SECRET_ENV",
		"AWS_SESSION_TOKEN":           "TOK_ENV",
	}
	gotEnv, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true}, func(k string) string { return envWithStatic[k] })
	if err != nil {
		t.Fatalf("resolveAWSCredentials env failed: %v", err)
	}
	if gotEnv.AccessKeyID != "AKIA_ENV" || gotEnv.SecretAccessKey != "SECRET_ENV" || gotEnv.SessionToken != "TOK_ENV" {
		t.Fatalf("unexpected env credentials: %+v", gotEnv)
	}

	// 2. Pinned (--aws-profile / Profile.AWSProfile): explicit profile wins over ambient AWS_ACCESS_KEY_ID env vars.
	gotPinned, err := resolveAWSCredentials(config.Resolved{
		AWSSigV4:         true,
		AWSProfile:       "prod-es",
		AWSProfilePinned: true,
	}, func(k string) string { return envWithStatic[k] })
	if err != nil {
		t.Fatalf("resolveAWSCredentials pinned failed: %v", err)
	}
	if gotPinned.AccessKeyID != "AKIA_PROD" || gotPinned.SecretAccessKey != "SECRET_PROD" || gotPinned.SessionToken != "TOKEN_PROD" {
		t.Fatalf("expected pinned profile creds over ambient env, got: %+v", gotPinned)
	}

	// 3. Pinned missing profile MUST NOT fall back silently to ambient env vars.
	_, err = resolveAWSCredentials(config.Resolved{
		AWSSigV4:         true,
		AWSProfile:       "nonexistent-prof",
		AWSProfilePinned: true,
	}, func(k string) string { return envWithStatic[k] })
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for missing pinned AWS profile, got %v", err)
	}

	// 4. Unpinned without env vars falls back to [default] or AWS_PROFILE in shared credentials file.
	gotDefault, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true}, func(k string) string {
		if k == "AWS_SHARED_CREDENTIALS_FILE" {
			return credsFile
		}
		return ""
	})
	if err != nil || gotDefault.AccessKeyID != "AKIA_DEFAULT" || gotDefault.SecretAccessKey != "SECRET_DEFAULT" {
		t.Fatalf("expected [default] shared credentials, got=%+v err=%v", gotDefault, err)
	}

	gotEnvProf, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true}, func(k string) string {
		switch k {
		case "AWS_SHARED_CREDENTIALS_FILE":
			return credsFile
		case "AWS_PROFILE":
			return "prod-es"
		default:
			return ""
		}
	})
	if err != nil || gotEnvProf.AccessKeyID != "AKIA_PROD" {
		t.Fatalf("expected AWS_PROFILE shared credentials, got=%+v err=%v", gotEnvProf, err)
	}

	// 5. Incomplete env credentials rejected with BadRequest.
	_, err = resolveAWSCredentials(config.Resolved{AWSSigV4: true}, func(k string) string {
		if k == "AWS_ACCESS_KEY_ID" {
			return "AKIA_ONLY"
		}
		return ""
	})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for incomplete AWS env vars, got %v", err)
	}
}

func TestSigV4ClientEndToEndAndScrub(t *testing.T) {
	const (
		testAccessKey = "AKIAIOSFODNN7EXAMPLE"
		testSecretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYsuperSecretAWSKey"
		testSessToken = "AQoDYXdzEJr//sessionTokenSecretValue123"
		testRegion    = "us-west-2"
		testService   = "aoss"
	)
	fixedNow := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotAuth := r.Header.Get("Authorization")
		gotDate := r.Header.Get("X-Amz-Date")
		gotHash := r.Header.Get("X-Amz-Content-Sha256")
		gotTok := r.Header.Get("X-Amz-Security-Token")

		wantHash := sha256Hex(bodyBytes)
		if gotDate != "20261218T200000Z" || gotHash != wantHash || gotTok != testSessToken {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"missing or invalid x-amz headers"}`))
			return
		}

		// Re-compute expected SigV4 Authorization on the server side from the received wire request.
		verifyReq := r.Clone(r.Context())
		verifyReq.Host = r.Host
		signRequestSigV4(verifyReq, bodyBytes, AWSCredentials{
			AccessKeyID:     testAccessKey,
			SecretAccessKey: testSecretKey,
			SessionToken:    testSessToken,
		}, testRegion, testService, fixedNow)

		if gotAuth != verifyReq.Header.Get("Authorization") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"SignatureDoesNotMatch"}`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/_search") {
			_, _ = w.Write([]byte(`{"took":1,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"logs-1","_id":"1","_source":{"ok":true}}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"name":"aoss-1","cluster_name":"aoss-cluster","version":{"distribution":"opensearch","number":"2.17.0"}}`))
	}))
	defer srv.Close()

	envMap := map[string]string{
		"AWS_ACCESS_KEY_ID":     testAccessKey,
		"AWS_SECRET_ACCESS_KEY": testSecretKey,
		"AWS_SESSION_TOKEN":     testSessToken,
	}
	c, err := NewWithEnv(config.Resolved{
		URL:        srv.URL,
		AWSSigV4:   true,
		AWSRegion:  testRegion,
		AWSService: testService,
		Timeout:    5 * time.Second,
	}, func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatalf("NewWithEnv failed: %v", err)
	}
	c.nowFunc = func() time.Time { return fixedNow }
	defer c.Close()

	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("SigV4 GET Info failed: %v", err)
	}
	if info.ClusterName != "aoss-cluster" {
		t.Fatalf("unexpected cluster name: %q", info.ClusterName)
	}

	sr, err := c.Search(ctx, "logs*,metrics*", "status:500", nil, 5, "", nil)
	if err != nil {
		t.Fatalf("SigV4 POST wildcard Search failed: %v", err)
	}
	if sr.TotalHits != 1 {
		t.Fatalf("unexpected search hits: %+v", sr)
	}

	// Verify Client.Scrub scrubs both AWS SecretAccessKey and SessionToken.
	leaked := "err with " + testSecretKey + " and token " + testSessToken
	scrubbed := c.Scrub(leaked)
	if strings.Contains(scrubbed, testSecretKey) || strings.Contains(scrubbed, testSessToken) {
		t.Fatalf("Client.Scrub leaked AWS secret or session token: %q", scrubbed)
	}
}

func TestSigV4OversizedCredentialsFile(t *testing.T) {
	hugeCreds := filepath.Join(t.TempDir(), "huge-aws-creds")
	if err := os.WriteFile(hugeCreds, []byte("[default]\naws_access_key_id=AKIA\naws_secret_access_key=SEC\n#"+strings.Repeat("a", (4<<20)+64)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewWithEnv(config.Resolved{
		URL:        "https://search-test.us-east-1.es.amazonaws.com",
		AWSSigV4:   true,
		AWSRegion:  "us-east-1",
		AWSService: "es",
		Timeout:    5 * time.Second,
	}, func(k string) string {
		if k == "AWS_SHARED_CREDENTIALS_FILE" {
			return hugeCreds
		}
		return ""
	})
	if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("expected BadRequest mentioning 4 MiB for oversized AWS credentials file, got %v", err)
	}
}

func TestSigV4CanonicalHostLowercaseAndPathNormalization(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://Search-Logs.US-EAST-1.ES.AmazonAWS.COM:443/a//b/./c/../%3Clogs-%7Bnow%2Fd%7D%3E/_search/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotHost := canonicalSigV4Host(req); gotHost != "search-logs.us-east-1.es.amazonaws.com" {
		t.Fatalf("canonicalSigV4Host = %q, want lowercase host without :443", gotHost)
	}
	gotES := canonicalSigV4URIForService(req.URL, "es")
	wantES := "/a/b/%253Clogs-%257Bnow%252Fd%257D%253E/_search/"
	if gotES != wantES {
		t.Fatalf("canonicalSigV4URIForService(es) = %q, want %q", gotES, wantES)
	}
	gotS3 := canonicalSigV4URIForService(req.URL, "s3")
	wantS3 := "/a/b/%3Clogs-%7Bnow%2Fd%7D%3E/_search/"
	if gotS3 != wantS3 {
		t.Fatalf("canonicalSigV4URIForService(s3) = %q, want %q", gotS3, wantS3)
	}
}

func TestSigV4ECSContainerCredentials(t *testing.T) {
	var lastAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://127.0.0.1/v2/creds", http.StatusFound)
			return
		}
		if r.URL.Path != "/v2/creds" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"AccessKeyId":"ASIA_ECS_KEY","SecretAccessKey":"ECS_SECRET_VAL","Token":"ECS_SESSION_TOK"}`))
	}))
	defer srv.Close()

	// Relative URI resolves against ecsRelativeMetadataHost and honors env token.
	prevBase := ecsRelativeMetadataHost
	ecsRelativeMetadataHost = srv.URL
	defer func() { ecsRelativeMetadataHost = prevBase }()

	relEnv := map[string]string{
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/v2/creds",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN":      "Basic ecs-env-tok",
	}
	creds, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true, Timeout: 5 * time.Second}, func(k string) string { return relEnv[k] })
	if err != nil {
		t.Fatalf("ECS relative URI failed: %v", err)
	}
	if creds.AccessKeyID != "ASIA_ECS_KEY" || creds.SecretAccessKey != "ECS_SECRET_VAL" || creds.SessionToken != "ECS_SESSION_TOK" {
		t.Fatalf("unexpected ECS relative creds: %+v", creds)
	}
	if lastAuth != "Basic ecs-env-tok" {
		t.Fatalf("Authorization = %q, want %q", lastAuth, "Basic ecs-env-tok")
	}

	// Full URI on loopback honors AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE over env token.
	tokFile := filepath.Join(t.TempDir(), "ecs-token")
	if err := os.WriteFile(tokFile, []byte("Bearer file-token-value\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fullEnv := map[string]string{
		"AWS_CONTAINER_CREDENTIALS_FULL_URI":     srv.URL + "/v2/creds",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN":      "ignored-env-token",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": tokFile,
	}
	credsFull, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true, Timeout: 5 * time.Second}, func(k string) string { return fullEnv[k] })
	if err != nil || credsFull.AccessKeyID != "ASIA_ECS_KEY" {
		t.Fatalf("ECS full URI failed: creds=%+v err=%v", credsFull, err)
	}
	if lastAuth != "Bearer file-token-value" {
		t.Fatalf("expected token file precedence, got Authorization=%q", lastAuth)
	}

	// Reject disallowed external/IMDS hosts and redirects.
	for _, badURI := range []string{
		"http://169.254.169.254/latest/meta-data/iam/security-credentials",
		"https://evil.example.com/creds",
		"http://10.0.0.5/creds",
		srv.URL + "/redirect",
	} {
		badEnv := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": badURI}
		if _, err := resolveAWSCredentials(config.Resolved{AWSSigV4: true, Timeout: 5 * time.Second}, func(k string) string { return badEnv[k] }); err == nil {
			t.Fatalf("expected error for disallowed ECS full URI %q", badURI)
		}
	}
}
