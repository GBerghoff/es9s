package config

import (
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

	// Base URL ending in /_doc or containing # fragment rejected.
	for _, badBase := range []string{
		"http://localhost:9200/my-index/_doc",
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
