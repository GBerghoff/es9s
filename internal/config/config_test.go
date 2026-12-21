package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func TestResolvePrecedenceAndURLCredentials(t *testing.T) {
	file := &File{
		ActiveProfile: "dev",
		Profiles: map[string]Profile{
			"dev": {
				URL:      "http://profuser:profpass@dev.local:9200/",
				User:     "",
				Password: "",
				Timeout:  "20s",
			},
			"prod": {
				URL:      "https://prod.internal:9200",
				APIKey:   "prod-api-key",
				Insecure: false,
				Timeout:  "30s",
			},
		},
	}

	envMap := map[string]string{
		"ES_URL":      "https://envuser:envpass@env.local:9200/",
		"ES_INSECURE": "true",
	}
	env := func(k string) string { return envMap[k] }

	// Implicit active_profile ("dev") is NOT leaked when ES_URL targets a different host ("env.local:9200"),
	// so Timeout falls back to DefaultTimeout (15s) rather than dev's 20s, while ES_URL creds win.
	got, err := Resolve(file, env, Overrides{})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if got.URL != "https://env.local:9200" {
		t.Fatalf("URL = %q, want https://env.local:9200", got.URL)
	}
	if got.User != "envuser" || got.Password != "envpass" {
		t.Fatalf("got creds (%q, %q), want (envuser, envpass)", got.User, got.Password)
	}
	if got.ProfileName != "" {
		t.Fatalf("expected implicit profile not to bind to cross-host ES_URL, got %q", got.ProfileName)
	}
	if !got.Insecure {
		t.Fatal("expected Insecure=true from ES_INSECURE")
	}
	if got.Timeout != DefaultTimeout {
		t.Fatalf("Timeout = %v, want %v", got.Timeout, DefaultTimeout)
	}

	// Explicit CLI -P prod with -u cliuser overrides prod's APIKey cleanly (layer-atomic auth!).
	got2, err := Resolve(file, env, Overrides{
		Profile:     "prod",
		URL:         "https://cli.local:9200/",
		User:        "cliuser",
		Password:    "clipass",
		Insecure:    false,
		InsecureSet: true,
		Timeout:     "5s",
		AllowWrite:  true, AllowWriteSet: true,
	})
	if err != nil {
		t.Fatalf("Resolve with CLI overrides failed: %v", err)
	}
	if got2.URL != "https://cli.local:9200" || got2.User != "cliuser" || got2.Password != "clipass" || got2.APIKey != "" {
		t.Fatalf("unexpected resolved values (expected CLI basic auth to clear profile APIKey): %+v", got2)
	}
	if got2.Insecure {
		t.Fatal("expected CLI --insecure=false override to win over env")
	}
	if got2.Timeout != 5*time.Second || !got2.AllowWrite {
		t.Fatalf("unexpected timeout/allowWrite: %+v", got2)
	}

	// Explicit -P prod with --url override for port-forwarding (no CLI auth flags) keeps prod's APIKey.
	gotPortFwd, err := Resolve(file, nil, Overrides{
		Profile: "prod",
		URL:     "https://localhost:9200",
	})
	if err != nil || gotPortFwd.APIKey != "prod-api-key" || gotPortFwd.Timeout != 30*time.Second {
		t.Fatalf("expected explicit -P prod to retain APIKey on port-forward URL: got=%+v err=%v", gotPortFwd, err)
	}

	// Implicit active_profile ("prod") MUST NOT leak prod-api-key when --url points elsewhere without -P.
	fileProdActive := &File{ActiveProfile: "prod", Profiles: file.Profiles}
	gotCrossOrigin, err := Resolve(fileProdActive, nil, Overrides{URL: "http://other-host:9200"})
	if err != nil {
		t.Fatalf("cross-origin Resolve failed: %v", err)
	}
	if gotCrossOrigin.APIKey != "" || gotCrossOrigin.ProfileName != "" {
		t.Fatalf("CRITICAL: active_profile APIKey leaked to cross-origin --url! %+v", gotCrossOrigin)
	}

	red1 := got.RedactedSummary()
	if red1.Password != redact.RedactedValue {
		t.Fatalf("RedactedSummary leaked password: %+v", red1)
	}
	red2 := gotPortFwd.RedactedSummary()
	if red2.APIKey != redact.RedactedValue || red2.Password != "" {
		t.Fatalf("unexpected RedactedSummary for prod override: %+v", red2)
	}
}

func TestResolveEnvFallbacks(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"ES9S_URL", map[string]string{"ES9S_URL": "http://a:9200", "ES_URL": "http://b:9200"}, "http://a:9200"},
		{"ES_URL", map[string]string{"ES_URL": "http://b:9200", "ELASTICSEARCH_URL": "http://c:9200"}, "http://b:9200"},
		{"ELASTICSEARCH_URL", map[string]string{"ELASTICSEARCH_URL": "http://c:9200", "OPENSEARCH_URL": "http://d:9200"}, "http://c:9200"},
		{"OPENSEARCH_URL", map[string]string{"OPENSEARCH_URL": "http://d:9200"}, "http://d:9200"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Resolve(nil, func(k string) string { return tc.env[k] }, Overrides{})
			if err != nil {
				t.Fatalf("Resolve failed: %v", err)
			}
			if got.URL != tc.want {
				t.Fatalf("URL = %q, want %q", got.URL, tc.want)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	_, err := Resolve(&File{Profiles: map[string]Profile{}}, nil, Overrides{Profile: "missing"})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for missing profile, got %v", err)
	}

	_, err = Resolve(nil, nil, Overrides{URL: "ftp://localhost:9200"})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for bad scheme, got %v", err)
	}

	_, err = Resolve(nil, nil, Overrides{URL: "https://elastic:supersecret@bad host:9200/?token=toksecret"})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for malformed URL, got %v", err)
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "toksecret") {
		t.Fatalf("malformed URL error leaked credentials: %v", err)
	}

	// Whitespace inside URL userinfo password must never leak via wrapped *url.Error.
	_, err = Resolve(nil, nil, Overrides{URL: "https://admin:my secret pass@es.internal:9200"})
	if exitcode.CodeOf(err) != exitcode.BadRequest || strings.Contains(err.Error(), "my secret pass") {
		t.Fatalf("userinfo with spaces leaked or wrong code: %v", err)
	}

	// Conflicting CLI auth flags rejected.
	_, err = Resolve(nil, nil, Overrides{APIKey: "k", Bearer: "b"})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest on conflicting auth flags, got %v", err)
	}

	// Base URL ending in /_doc, mutating GET suffixes, or containing # fragment rejected.
	for _, badBase := range []string{
		"http://localhost:9200/my-index/_doc",
		"http://localhost:9200/_flush",
		"http://localhost:9200/_refresh",
		"http://localhost:9200/my-index/_refresh/",
		"http://localhost:9200/_synced_flush",
		"http://localhost:9200/_flush/synced",
		"http://localhost:9200/my-index/_flush//synced",
		"http://localhost:9200/%5frefresh",
		"http://localhost:9200/_forcemerge",
		"http://localhost:9200/_cache/clear",
		"http://localhost:9200/_search/scroll",
		"http://localhost:9200/_search/scroll/DXF1ZXJ5QW5kRmV0Y2gB",
		"http://localhost:9200/#frag",
		"http://localhost:9200/?scroll=1m",
	} {
		if _, err := Resolve(nil, nil, Overrides{URL: badBase}); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for unsafe base URL %q, got %v", badBase, err)
		}
	}

	// Huge timeout rejected before duration overflow.
	if _, err := Resolve(nil, nil, Overrides{Timeout: "999999h"}); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for oversized timeout, got %v", err)
	}
}

func TestLoadAndSavePreservesSymlink(t *testing.T) {
	tmpDir := t.TempDir()
	realDir := filepath.Join(tmpDir, "dotfiles")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realPath := filepath.Join(realDir, "es9s.yaml")
	if err := os.WriteFile(realPath, []byte("active_profile: local\nprofiles:\n  local:\n    url: http://localhost:9200\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.Symlink(realPath, linkPath); err != nil {
		// On Windows without Developer Mode or admin privileges, symlink creation returns privilege error.
		if strings.Contains(strings.ToLower(err.Error()), "privilege") || strings.Contains(strings.ToLower(err.Error()), "not held") {
			t.Skipf("symlink creation not permitted in this environment: %v", err)
		}
		t.Fatalf("Symlink failed: %v", err)
	}

	loaded, err := Load(linkPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	loaded.Profiles["staging"] = Profile{URL: "https://staging.local:9200"}
	loaded.ActiveProfile = "staging"

	if err := Save(linkPath, loaded); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("Save replaced symlink with a regular file")
	}

	reloaded, err := Load(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ActiveProfile != "staging" || reloaded.Profiles["staging"].URL != "https://staging.local:9200" {
		t.Fatalf("unexpected reloaded config from target: %+v", reloaded)
	}
}

func TestSaveAtomicRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	missing, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing failed: %v", err)
	}
	missing.ActiveProfile = "local"
	missing.Profiles["local"] = Profile{URL: "http://localhost:9200"}

	if err := Save(path, missing); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load saved failed: %v", err)
	}
	if reloaded.ActiveProfile != "local" || reloaded.Profiles["local"].URL != "http://localhost:9200" {
		t.Fatalf("unexpected reloaded config: %+v", reloaded)
	}
}

func makeCloudID(name, payload string, urlSafe, padded bool) string {
	var enc string
	switch {
	case urlSafe && padded:
		enc = base64.URLEncoding.EncodeToString([]byte(payload))
	case urlSafe && !padded:
		enc = base64.RawURLEncoding.EncodeToString([]byte(payload))
	case !urlSafe && padded:
		enc = base64.StdEncoding.EncodeToString([]byte(payload))
	default:
		enc = base64.RawStdEncoding.EncodeToString([]byte(payload))
	}
	return name + ":" + enc
}

func TestCloudIDDecodingAndPrecedence(t *testing.T) {
	cidStdPadded := makeCloudID("prod", "us-east-1.aws.found.io$4aaf36e15f90474394c1652ccb4bb7e5$41f18cddee104227b6ca4d413e5c900b", false, true)
	cidStdUnpadded := makeCloudID("prod", "us-east-1.aws.found.io$4aaf36e15f90474394c1652ccb4bb7e5$41f18cddee104227b6ca4d413e5c900b", false, false)
	cidURLPort := makeCloudID("custom", "us-central1.gcp.cloud.es.io:9243$esuuid999$kbuuid888", true, false)
	cidEnv := makeCloudID("envc", "eu-west-1.aws.found.io$envuuid$kb", true, true)
	cidCLI := makeCloudID("clic", "ap-Tokyo.aws.found.io:8443$cliuuid$kb", false, true)

	for _, cid := range []string{cidStdPadded, cidStdUnpadded} {
		u, err := ParseCloudID(cid)
		if err != nil {
			t.Fatalf("ParseCloudID(%q) failed: %v", cid, err)
		}
		want := "https://4aaf36e15f90474394c1652ccb4bb7e5.us-east-1.aws.found.io:443"
		if u != want {
			t.Fatalf("ParseCloudID = %q, want %q", u, want)
		}
	}

	uPort, err := ParseCloudID(cidURLPort)
	if err != nil || uPort != "https://esuuid999.us-central1.gcp.cloud.es.io:9243" {
		t.Fatalf("ParseCloudID with port = %q, err=%v", uPort, err)
	}

	// Profile url takes precedence over profile cloud_id, else profile cloud_id is used.
	file := &File{
		ActiveProfile: "cloud-only",
		Profiles: map[string]Profile{
			"cloud-only": {
				CloudID: cidStdPadded,
				APIKey:  "cloud-prof-key",
			},
			"both": {
				URL:     "https://explicit-profile.local:9200",
				CloudID: cidStdPadded,
			},
		},
	}

	resProfCloud, err := Resolve(file, nil, Overrides{})
	if err != nil || resProfCloud.URL != "https://4aaf36e15f90474394c1652ccb4bb7e5.us-east-1.aws.found.io:443" {
		t.Fatalf("expected profile cloud_id URL, got=%+v err=%v", resProfCloud, err)
	}

	resProfBoth, err := Resolve(file, nil, Overrides{Profile: "both"})
	if err != nil || resProfBoth.URL != "https://explicit-profile.local:9200" {
		t.Fatalf("expected profile url to win over profile cloud_id, got=%+v err=%v", resProfBoth, err)
	}

	// Cross-origin protection: implicit active_profile ("cloud-only") must NOT leak APIKey when --url or --cloud-id targets elsewhere.
	resCross, err := Resolve(file, nil, Overrides{CloudID: cidCLI})
	if err != nil {
		t.Fatalf("Resolve CLI cloud-id failed: %v", err)
	}
	if resCross.APIKey != "" || resCross.ProfileName != "" || resCross.URL != "https://cliuuid.ap-Tokyo.aws.found.io:8443" {
		t.Fatalf("cross-origin cloud_id leaked implicit profile creds: %+v", resCross)
	}

	// Env ES*_URL overrides profile cloud_id.
	resEnvURL, err := Resolve(file, func(k string) string {
		if k == "ES_URL" {
			return "https://env-override.local:9200"
		}
		return ""
	}, Overrides{Profile: "cloud-only"})
	if err != nil || resEnvURL.URL != "https://env-override.local:9200" {
		t.Fatalf("expected ES_URL to override profile cloud_id: got=%+v err=%v", resEnvURL, err)
	}

	// Explicit --cloud-id overrides env ELASTIC_CLOUD_ID/ES9S_CLOUD_ID, and explicit --url overrides --cloud-id.
	envWithCloud := func(k string) string {
		if k == "ELASTIC_CLOUD_ID" {
			return cidEnv
		}
		return ""
	}
	resEnvCID, err := Resolve(nil, envWithCloud, Overrides{})
	if err != nil || resEnvCID.URL != "https://envuuid.eu-west-1.aws.found.io:443" {
		t.Fatalf("expected ELASTIC_CLOUD_ID URL, got=%+v err=%v", resEnvCID, err)
	}
	resCLICID, err := Resolve(nil, envWithCloud, Overrides{CloudID: cidCLI})
	if err != nil || resCLICID.URL != "https://cliuuid.ap-Tokyo.aws.found.io:8443" {
		t.Fatalf("expected --cloud-id to override ELASTIC_CLOUD_ID, got=%+v err=%v", resCLICID, err)
	}
	resCLIURL, err := Resolve(nil, envWithCloud, Overrides{CloudID: cidCLI, URL: "https://flag-url.local:9200"})
	if err != nil || resCLIURL.URL != "https://flag-url.local:9200" {
		t.Fatalf("expected --url to override --cloud-id, got=%+v err=%v", resCLIURL, err)
	}

	// Invalid Cloud IDs must fail with exitcode.BadRequest.
	for _, bad := range []string{
		"",
		"nocolon",
		":dGVzdA==",
		"prod:",
		"prod:!!!notbase64!!!",
		"prod:dGVzdA===",
		makeCloudID("prod", "nodollarsign", false, true),
		makeCloudID("prod", "$esuuid", false, true),
		makeCloudID("prod", "found.io$", false, true),
		makeCloudID("prod", "found.io:notaport$esuuid", false, true),
		makeCloudID("prod", "found.io/evil$esuuid", false, true),
		makeCloudID("prod", "0.0.1:9200$127", false, true),
		makeCloudID("prod", "0.0.1$esuuid", false, true),
		makeCloudID("prod", "us-east-1.aws.found.io$1234567890", false, true),
		makeCloudID("prod", "us-east-1.aws.found.io$-leading", false, true),
		makeCloudID("prod", "us-east-1.aws.found.io$trailing-", false, true),
		makeCloudID("prod", "us-east-1.aws.found.io$"+strings.Repeat("a", 64), false, true),
		makeCloudID("prod", "localhost$esuuid1", false, true),
		makeCloudID("prod", "-bad.found.io$esuuid1", false, true),
		makeCloudID("prod", "bad-.found.io$esuuid1", false, true),
		makeCloudID("prod", "evil'sub.found.io$esuuid1", false, true),
		makeCloudID("prod", "evil;sub.found.io$esuuid1", false, true),
		makeCloudID("prod", "evil_sub.found.io$esuuid1", false, true),
		makeCloudID("prod", "[::1]:9200$esuuid1", false, true),
		makeCloudID("prod", "found.io:+443$esuuid1", false, true),
		"prod:\x1b[31m" + base64.StdEncoding.EncodeToString([]byte("found.io$uuid")),
	} {
		if _, err := Resolve(nil, nil, Overrides{CloudID: bad}); bad != "" && exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for invalid cloud ID %q, got %v", bad, err)
		}
	}
}

func TestAWSSigV4ConfigResolution(t *testing.T) {
	// Auto-detect service "es" and region from *.es.amazonaws.com.
	gotES, err := Resolve(nil, nil, Overrides{
		URL:         "https://search-logs-xyz.us-west-2.es.amazonaws.com",
		AWSSigV4:    true,
		AWSSigV4Set: true,
	})
	if err != nil {
		t.Fatalf("Resolve AWS ES failed: %v", err)
	}
	if !gotES.AWSSigV4 || gotES.AWSService != "es" || gotES.AWSRegion != "us-west-2" {
		t.Fatalf("unexpected AWS ES resolution: %+v", gotES)
	}

	// Auto-detect service "aoss" and region from *.aoss.amazonaws.com.
	gotAOSS, err := Resolve(nil, nil, Overrides{
		URL:         "https://abc123def.eu-central-1.aoss.amazonaws.com",
		AWSSigV4:    true,
		AWSSigV4Set: true,
	})
	if err != nil {
		t.Fatalf("Resolve AOSS failed: %v", err)
	}
	if gotAOSS.AWSService != "aoss" || gotAOSS.AWSRegion != "eu-central-1" {
		t.Fatalf("unexpected AOSS resolution: %+v", gotAOSS)
	}

	// China partition *.es.amazonaws.com.cn extraction.
	gotCN, err := Resolve(nil, nil, Overrides{
		URL:         "https://search-cn.cn-northwest-1.es.amazonaws.com.cn",
		AWSSigV4:    true,
		AWSSigV4Set: true,
	})
	if err != nil || gotCN.AWSRegion != "cn-northwest-1" || gotCN.AWSService != "es" {
		t.Fatalf("unexpected CN AWS resolution: %+v err=%v", gotCN, err)
	}

	// Custom domain fallback to ~/.aws/config (via AWS_CONFIG_FILE) for named profile.
	awsCfgPath := filepath.Join(t.TempDir(), "aws-config")
	awsCfgContent := "[default]\nregion = us-east-1\n\n[profile analytics]\nregion = ap-southeast-2\n"
	if err := os.WriteFile(awsCfgPath, []byte(awsCfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	gotCfgFallback, err := Resolve(nil, func(k string) string {
		if k == "AWS_CONFIG_FILE" {
			return awsCfgPath
		}
		return ""
	}, Overrides{
		URL:         "https://opensearch.internal.corp",
		AWSSigV4:    true,
		AWSSigV4Set: true,
		AWSProfile:  "analytics",
	})
	if err != nil {
		t.Fatalf("Resolve with ~/.aws/config fallback failed: %v", err)
	}
	if gotCfgFallback.AWSRegion != "ap-southeast-2" || gotCfgFallback.AWSService != "es" || !gotCfgFallback.AWSProfilePinned {
		t.Fatalf("unexpected ~/.aws/config fallback result: %+v", gotCfgFallback)
	}

	// Custom domain with missing region everywhere -> clear BadRequest.
	emptyCfg := filepath.Join(t.TempDir(), "missing-aws-config")
	_, err = Resolve(nil, func(k string) string {
		if k == "AWS_CONFIG_FILE" {
			return emptyCfg
		}
		return ""
	}, Overrides{
		URL:         "https://opensearch.internal.corp",
		AWSSigV4:    true,
		AWSSigV4Set: true,
	})
	if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "--aws-region") {
		t.Fatalf("expected BadRequest asking for --aws-region, got %v", err)
	}

	// Conflicting CLI auth flags (--aws-sigv4 + --api-key) rejected.
	_, err = Resolve(nil, nil, Overrides{
		URL:         "https://search-logs.us-east-1.es.amazonaws.com",
		AWSSigV4:    true,
		AWSSigV4Set: true,
		APIKey:      "id:secret",
	})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest on --aws-sigv4 + --api-key conflict, got %v", err)
	}
}

func TestMTLSAndCustomHeadersConfig(t *testing.T) {
	// Asymmetric --cert / --key must fail with BadRequest.
	if _, err := Resolve(nil, nil, Overrides{URL: "https://es.local:9200", Cert: "/tmp/c.pem"}); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for --cert without --key, got %v", err)
	}
	if _, err := Resolve(nil, nil, Overrides{URL: "https://es.local:9200", Key: "/tmp/k.pem"}); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for --key without --cert, got %v", err)
	}

	file := &File{
		ActiveProfile: "corp",
		Profiles: map[string]Profile{
			"corp": {
				URL:  "https://es.corp:9200",
				Cert: "/etc/es9s/client.crt",
				Key:  "/etc/es9s/client.key",
				Headers: map[string]string{
					"x-tenant-id":    "tenant-old",
					"CF-Access-Auth": "cf-super-secret",
				},
			},
		},
	}

	got, err := Resolve(file, nil, Overrides{
		Headers: []string{
			"X-Tenant-ID: tenant-new",
			"X-Request-Tag: ops, triage",
		},
	})
	if err != nil {
		t.Fatalf("Resolve with mTLS and headers failed: %v", err)
	}
	if got.Cert != "/etc/es9s/client.crt" || got.Key != "/etc/es9s/client.key" {
		t.Fatalf("unexpected mTLS paths: %+v", got)
	}
	if len(got.Headers) != 3 || got.Headers["X-Tenant-ID"] != "tenant-new" || got.Headers["CF-Access-Auth"] != "cf-super-secret" || got.Headers["X-Request-Tag"] != "ops, triage" {
		t.Fatalf("unexpected merged headers (case-insensitive replacement failed): %+v", got.Headers)
	}
	if _, dup := got.Headers["x-tenant-id"]; dup {
		t.Fatalf("expected lowercase x-tenant-id to be replaced by X-Tenant-ID: %+v", got.Headers)
	}

	// Redaction in Profile.Redacted() and Resolved.RedactedSummary() must replace header values without mutating originals.
	redProf := file.Profiles["corp"].Redacted()
	if redProf.Headers["CF-Access-Auth"] != redact.RedactedValue || file.Profiles["corp"].Headers["CF-Access-Auth"] != "cf-super-secret" {
		t.Fatalf("Profile.Redacted() failed or mutated original map: red=%+v orig=%+v", redProf.Headers, file.Profiles["corp"].Headers)
	}
	redRes := got.RedactedSummary()
	if redRes.Headers["X-Tenant-ID"] != redact.RedactedValue || redRes.Headers["CF-Access-Auth"] != redact.RedactedValue || got.Headers["CF-Access-Auth"] != "cf-super-secret" {
		t.Fatalf("Resolved.RedactedSummary() failed or mutated original map: red=%+v orig=%+v", redRes.Headers, got.Headers)
	}

	// Invalid headers must return BadRequest and never leak raw values without colons.
	for _, badHdr := range []string{
		"raw-secret-without-colon",
		": value",
		"   : value",
		"Host: evil.example.com",
		"host: evil.example.com",
		"Bad Name: value",
		"X-Evil: line1\r\nX-Injected: line2",
		"X-Ctrl: bad\x00byte",
	} {
		_, err := Resolve(nil, nil, Overrides{Headers: []string{badHdr}})
		if exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for header %q, got %v", badHdr, err)
		}
		if strings.Contains(err.Error(), "raw-secret-without-colon") {
			t.Fatalf("header parse error leaked raw unsplit value: %v", err)
		}
	}
}

func TestProfileEnvSecretsAndStdinReader(t *testing.T) {
	file := &File{
		Profiles: map[string]Profile{
			"p-apikey": {
				URL:       "https://es1.internal:9200",
				APIKeyEnv: "TEST_ES_API_KEY",
			},
			"p-pass": {
				URL:         "https://es2.internal:9200",
				User:        "elastic",
				PasswordEnv: "TEST_ES_PASS",
			},
			"p-bearer": {
				URL:       "https://es3.internal:9200",
				BearerEnv: "TEST_ES_BEARER",
			},
		},
	}

	// Unset env var returns BadRequest naming the profile and required env var.
	_, err := Resolve(file, nil, Overrides{Profile: "p-apikey"})
	if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), `profile "p-apikey" requires environment variable TEST_ES_API_KEY to be set`) {
		t.Fatalf("expected descriptive missing env error, got %v", err)
	}

	// Set env var resolves cleanly.
	envMap := map[string]string{
		"TEST_ES_API_KEY": "id:from-env",
		"TEST_ES_PASS":    "pass-from-env",
		"TEST_ES_BEARER":  "tok-from-env",
	}
	envFn := func(k string) string { return envMap[k] }

	r1, err := Resolve(file, envFn, Overrides{Profile: "p-apikey"})
	if err != nil || r1.APIKey != "id:from-env" {
		t.Fatalf("expected APIKey from APIKeyEnv, got=%+v err=%v", r1, err)
	}
	r2, err := Resolve(file, envFn, Overrides{Profile: "p-pass"})
	if err != nil || r2.User != "elastic" || r2.Password != "pass-from-env" {
		t.Fatalf("expected Password from PasswordEnv, got=%+v err=%v", r2, err)
	}
	r3, err := Resolve(file, envFn, Overrides{Profile: "p-bearer"})
	if err != nil || r3.Bearer != "tok-from-env" {
		t.Fatalf("expected Bearer from BearerEnv, got=%+v err=%v", r3, err)
	}

	// Missing profile *_env var is not an error if overridden by CLI auth flag or higher-precedence ES_* env.
	rOverrideFlag, err := Resolve(file, nil, Overrides{Profile: "p-apikey", Bearer: "cli-tok", BearerSet: true})
	if err != nil || rOverrideFlag.Bearer != "cli-tok" || rOverrideFlag.APIKey != "" {
		t.Fatalf("expected CLI --bearer to override missing APIKeyEnv cleanly: got=%+v err=%v", rOverrideFlag, err)
	}
	rOverrideEnv, err := Resolve(file, func(k string) string {
		if k == "ES_API_KEY" {
			return "ambient-override-key"
		}
		return ""
	}, Overrides{Profile: "p-apikey"})
	if err != nil || rOverrideEnv.APIKey != "ambient-override-key" {
		t.Fatalf("expected ES_API_KEY to override missing APIKeyEnv cleanly: got=%+v err=%v", rOverrideEnv, err)
	}

	// ReadStdinSecret handles BOM + CRLF, rejects empty and multi-line secrets.
	sec, err := ReadStdinSecret(strings.NewReader("\xef\xbb\xbfmy-stdin-key\r\n"), "api-key-stdin", true)
	if err != nil || sec != "my-stdin-key" {
		t.Fatalf("ReadStdinSecret BOM+CRLF = %q, err=%v", sec, err)
	}
	passWithSpace, err := ReadStdinSecret(strings.NewReader("  spaced pass  \n"), "password-stdin", false)
	if err != nil || passWithSpace != "  spaced pass  " {
		t.Fatalf("ReadStdinSecret password spaces = %q, err=%v", passWithSpace, err)
	}
	if _, err := ReadStdinSecret(strings.NewReader("   \r\n"), "api-key-stdin", true); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for empty stdin secret, got %v", err)
	}
	if _, err := ReadStdinSecret(strings.NewReader("line1\nline2\n"), "api-key-stdin", true); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for multi-line stdin secret, got %v", err)
	}
}

func TestLoadScrubsMalformedYAMLSecretsAndCapsFileSize(t *testing.T) {
	dir := t.TempDir()

	// 1. Malformed YAML values on secret fields must never leak in parse errors.
	malformedCases := []struct {
		name   string
		yaml   string
		secret string
	}{
		{
			name:   "scalar into headers map",
			yaml:   "profiles:\n  prod:\n    password: SuperSecretPassword123\n    headers: \"RawCustomHeaderSecret999\"\n",
			secret: "RawCustomHeaderSecret999",
		},
		{
			name:   "url with credentials in wrong type",
			yaml:   "profiles:\n  prod:\n    insecure: \"https://elastic:UrlPassSecret777@es.prod.internal:9200?api_key=QueryKeySecret888\"\n",
			secret: "UrlPassSecret777",
		},
		{
			name:   "auth bearer in scalar type error",
			yaml:   "profiles: \"Authorization: Bearer JwtSuperSecret555\\x1b[31m\"\n",
			secret: "JwtSuperSecret555",
		},
	}

	for _, tc := range malformedCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".yaml")
			if err := os.WriteFile(p, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(p)
			if exitcode.CodeOf(err) != exitcode.BadRequest {
				t.Fatalf("expected BadRequest on malformed YAML, got %v", err)
			}
			msg := err.Error()
			if strings.Contains(msg, tc.secret) || strings.Contains(msg, "SuperSecretPassword123") || strings.Contains(msg, "QueryKeySecret888") {
				t.Fatalf("Load YAML error leaked secret: %q", msg)
			}
			if strings.ContainsAny(msg, "\r\n\x1b") {
				t.Fatalf("Load YAML error contained unsanitized control/newline bytes: %q", msg)
			}
		})
	}

	// 2. Oversized > 4 MiB config and AWS config files are bounded without OOM.
	oversizedCfg := filepath.Join(dir, "huge-config.yaml")
	hugePayload := "[default]\nregion = us-west-2\n#" + strings.Repeat("x", (4<<20)+64)
	if err := os.WriteFile(oversizedCfg, []byte(hugePayload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(oversizedCfg); exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("expected BadRequest mentioning 4 MiB limit for oversized config, got %v", err)
	}
	if reg := LookupAWSConfigRegion(oversizedCfg, "default"); reg != "" {
		t.Fatalf("expected empty region for oversized >4 MiB AWS config file, got %q", reg)
	}
}

func TestNormalizeAndValidateBaseURLPath(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{"///", ""},
		{"/es", "/es"},
		{"/es/prod/", "/es/prod"},
		{"/api/v1/OpenSearch", "/api/v1/OpenSearch"},
	}
	for _, tc := range valid {
		got, err := NormalizeAndValidateBaseURLPath(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeAndValidateBaseURLPath(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		"/_cache",
		"/_search",
		"/_doc",
		"/_sql",
		"/_plugins",
		"/idx/_doc",
		"/idx/_cache",
		"/es/%5Fsearch",
		"/es/%5fcache",
		"/es/..",
		"/es/.",
		"/es/%2e%2e/prod",
		"/es%2Fprod",
		"/es%2F_doc",
		"/es;v=1",
		`/es\prod`,
		"/es?foo=1",
		"/es#frag",
		"/es\x00bad",
		"/es/%00bad",
		"/es/%zz",
	}
	for _, bad := range invalid {
		if got, err := NormalizeAndValidateBaseURLPath(bad); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("NormalizeAndValidateBaseURLPath(%q) = (%q, %v), want BadRequest", bad, got, err)
		}
	}
}

func TestValidateEnvVarNameDollarAndProfileAuthClearsURLUserinfo(t *testing.T) {
	err := ValidateEnvVarName("$ES_API_KEY")
	if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "must not start with '$'; pass VAR_NAME instead of $VAR_NAME") {
		t.Fatalf("expected clear leading '$' rejection, got %v", err)
	}

	file := &File{
		Profiles: map[string]Profile{
			"url-plus-apikey": {
				URL:    "https://urluser:urlpass@es.internal:9200",
				APIKey: "id:explicit-key",
			},
			"url-plus-bearer-env": {
				URL:       "https://urluser:urlpass@es.internal:9200",
				BearerEnv: "CUSTOM_BEARER_TOK",
			},
			"url-plus-sigv4": {
				URL:      "https://urluser:urlpass@search-prod.us-east-1.es.amazonaws.com",
				AWSSigV4: true,
			},
			"url-plus-diff-user": {
				URL:  "https://urluser:urlpass@es.internal:9200",
				User: "admin",
			},
			"bad-dollar-env": {
				URL:       "https://es.internal:9200",
				APIKeyEnv: "$MY_SECRET",
			},
		},
	}
	envFn := func(k string) string {
		if k == "CUSTOM_BEARER_TOK" {
			return "bearer-secret-tok"
		}
		return ""
	}

	rKey, err := Resolve(file, envFn, Overrides{Profile: "url-plus-apikey"})
	if err != nil || rKey.APIKey != "id:explicit-key" || rKey.User != "" || rKey.Password != "" {
		t.Fatalf("expected explicit profile APIKey to clear URL userinfo: got=%+v err=%v", rKey, err)
	}

	rBearer, err := Resolve(file, envFn, Overrides{Profile: "url-plus-bearer-env"})
	if err != nil || rBearer.Bearer != "bearer-secret-tok" || rBearer.User != "" || rBearer.Password != "" {
		t.Fatalf("expected explicit profile BearerEnv to clear URL userinfo: got=%+v err=%v", rBearer, err)
	}

	rSig, err := Resolve(file, envFn, Overrides{Profile: "url-plus-sigv4"})
	if err != nil || !rSig.AWSSigV4 || rSig.User != "" || rSig.Password != "" {
		t.Fatalf("expected explicit profile AWSSigV4 to clear URL userinfo: got=%+v err=%v", rSig, err)
	}

	rUser, err := Resolve(file, envFn, Overrides{Profile: "url-plus-diff-user"})
	if err != nil || rUser.User != "admin" || rUser.Password != "" {
		t.Fatalf("expected different profile User without Password to clear URL password: got=%+v err=%v", rUser, err)
	}

	if _, err := Resolve(file, envFn, Overrides{Profile: "bad-dollar-env"}); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for $MY_SECRET in profile, got %v", err)
	}
}

func TestMaskAmbientClusterEnv(t *testing.T) {
	ambient := map[string]string{
		"ES9S_PROFILE":                "wrong-prof",
		"ES9S_URL":                    "https://wrong1:9200",
		"ES_URL":                      "https://wrong2:9200",
		"ELASTICSEARCH_URL":           "https://wrong3:9200",
		"OPENSEARCH_URL":              "https://wrong4:9200",
		"ES9S_CLOUD_ID":               "bad:cloud",
		"ELASTIC_CLOUD_ID":            "bad:cloud",
		"ES9S_USER":                   "wrongu",
		"ES_PASSWORD":                 "wrongp",
		"ELASTICSEARCH_API_KEY":       "wrongk",
		"OPENSEARCH_BEARER_TOKEN":     "wrongb",
		"ES9S_INSECURE":               "true",
		"ES_CACERT":                   "/wrong/ca.pem",
		"ES9S_CERT":                   "/wrong/client.crt",
		"ES9S_KEY":                    "/wrong/client.key",
		"ES9S_AWS_SIGV4":              "true",
		"ES9S_AWS_REGION":             "eu-north-1",
		"ES9S_AWS_PROFILE":            "wrong-aws",
		"AWS_PROFILE":                 "ambient-aws",
		"TARGET_CLUSTER_API_KEY":      "target-id:target-secret",
		"ES9S_CONFIG":                 "/custom/es9s/config.yaml",
		"AWS_SHARED_CREDENTIALS_FILE": "/custom/aws/creds",
	}

	masked := MaskAmbientClusterEnv(func(k string) string { return ambient[k] })
	for k := range ambient {
		switch k {
		case "TARGET_CLUSTER_API_KEY", "ES9S_CONFIG", "AWS_SHARED_CREDENTIALS_FILE":
			if masked(k) != ambient[k] {
				t.Fatalf("expected %s to remain visible, got %q", k, masked(k))
			}
		default:
			if masked(k) != "" {
				t.Fatalf("expected ambient cluster variable %s to be masked, got %q", k, masked(k))
			}
		}
	}

	file := &File{
		Profiles: map[string]Profile{
			"staging": {
				URL:       "https://staging.internal:9200",
				APIKeyEnv: "TARGET_CLUSTER_API_KEY",
			},
		},
	}
	res, err := Resolve(file, masked, Overrides{Profile: "staging"})
	if err != nil {
		t.Fatalf("Resolve with MaskAmbientClusterEnv failed: %v", err)
	}
	if res.URL != "https://staging.internal:9200" || res.APIKey != "target-id:target-secret" || res.Insecure || res.AWSSigV4 || res.CACert != "" || res.Cert != "" {
		t.Fatalf("ambient env leaked into masked Resolve: %+v", res)
	}
}

func TestValidateHeaderBlocksMethodAndURLOverrideHeaders(t *testing.T) {
	blocked := []string{
		"X-HTTP-Method-Override: DELETE",
		"x-http-method-override: PUT",
		"X-HTTP-Method: DELETE",
		"X-Method-Override: POST",
		"X-Original-URL: /_all",
		"X-Rewrite-URL: /_cluster/settings",
		"X-Url-Override: /admin",
	}
	for _, hdr := range blocked {
		if _, err := Resolve(nil, nil, Overrides{Headers: []string{hdr}}); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for override header %q via CLI flag, got %v", hdr, err)
		}
	}

	for _, name := range []string{
		"X-HTTP-Method-Override",
		"x-http-method",
		"X-Method-Override",
		"x-original-url",
		"X-Rewrite-URL",
		"X-Url-Override",
	} {
		file := &File{
			Profiles: map[string]Profile{
				"bad": {
					URL:     "https://es.local:9200",
					Headers: map[string]string{name: "DELETE"},
				},
			},
		}
		if _, err := Resolve(file, nil, Overrides{Profile: "bad"}); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for profile header %q, got %v", name, err)
		}
	}
}

func TestCrossOriginAmbientEnvIsolation(t *testing.T) {
	envMap := map[string]string{
		"ES_URL":      "https://cluster-a.internal:9200",
		"ES_API_KEY":  "key-for-cluster-a",
		"ES_USER":     "user-a",
		"ES_PASSWORD": "pass-a",
		"ES_INSECURE": "true",
		"ES_CACERT":   "/etc/cluster-a/ca.pem",
	}
	envFn := func(k string) string { return envMap[k] }

	// Targeting a different origin via --url strips ambient ES_* auth and TLS settings.
	cross, err := Resolve(nil, envFn, Overrides{URL: "https://cluster-b.internal:9200"})
	if err != nil {
		t.Fatalf("cross-origin Resolve failed: %v", err)
	}
	if cross.URL != "https://cluster-b.internal:9200" {
		t.Fatalf("URL = %q, want https://cluster-b.internal:9200", cross.URL)
	}
	if cross.APIKey != "" || cross.User != "" || cross.Password != "" || cross.Bearer != "" || cross.Insecure || cross.CACert != "" {
		t.Fatalf("ambient env creds/TLS leaked across origins: %+v", cross)
	}

	// Same origin (including default port normalization) keeps ambient env creds and TLS settings.
	samePortEnv := map[string]string{
		"OPENSEARCH_URL":      "https://os-a.internal:443",
		"OPENSEARCH_USER":     "admin",
		"OPENSEARCH_PASSWORD": "os-secret-password",
		"OPENSEARCH_INSECURE": "true",
	}
	same, err := Resolve(nil, func(k string) string { return samePortEnv[k] }, Overrides{URL: "https://os-a.internal"})
	if err != nil {
		t.Fatalf("same-origin Resolve failed: %v", err)
	}
	if same.User != "admin" || same.Password != "os-secret-password" || !same.Insecure {
		t.Fatalf("expected same-origin ambient env to apply, got %+v", same)
	}

	// Different origin from OPENSEARCH_URL isolates OPENSEARCH_* creds and insecure flag.
	crossOS, err := Resolve(nil, func(k string) string { return samePortEnv[k] }, Overrides{URL: "https://os-b.internal:9200"})
	if err != nil {
		t.Fatalf("cross-origin OpenSearch Resolve failed: %v", err)
	}
	if crossOS.User != "" || crossOS.Password != "" || crossOS.Insecure {
		t.Fatalf("ambient OPENSEARCH_* env leaked across origins: %+v", crossOS)
	}

	// When ES_URL is not exported, ambient ES_API_KEY still applies with --url.
	keyOnlyEnv := func(k string) string {
		if k == "ES_API_KEY" {
			return "shared-ci-key"
		}
		return ""
	}
	withKeyOnly, err := Resolve(nil, keyOnlyEnv, Overrides{URL: "https://ci-target.internal:9200"})
	if err != nil || withKeyOnly.APIKey != "shared-ci-key" {
		t.Fatalf("expected ES_API_KEY to apply when ES_URL is unset, got=%+v err=%v", withKeyOnly, err)
	}

	// Explicit CLI flags still apply when ambient env is isolated across origins.
	crossWithFlag, err := Resolve(nil, envFn, Overrides{
		URL:         "https://cluster-b.internal:9200",
		APIKey:      "explicit-b-key",
		APIKeySet:   true,
		Insecure:    true,
		InsecureSet: true,
	})
	if err != nil || crossWithFlag.APIKey != "explicit-b-key" || !crossWithFlag.Insecure {
		t.Fatalf("expected explicit CLI flags to apply on cross-origin target, got=%+v err=%v", crossWithFlag, err)
	}
}
