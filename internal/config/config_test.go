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

	// Env overrides profile.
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
	if !got.Insecure {
		t.Fatal("expected Insecure=true from ES_INSECURE")
	}
	if got.Timeout != 20*time.Second {
		t.Fatalf("Timeout = %v, want 20s", got.Timeout)
	}

	// CLI flags override env and profile.
	got2, err := Resolve(file, env, Overrides{
		Profile:     "prod",
		URL:         "https://cli.local:9200/",
		User:        "cliuser",
		Insecure:    false,
		InsecureSet: true,
		Timeout:     "5s",
		AllowWrite:  true, AllowWriteSet: true,
	})
	if err != nil {
		t.Fatalf("Resolve with CLI overrides failed: %v", err)
	}
	if got2.URL != "https://cli.local:9200" || got2.User != "cliuser" || got2.APIKey != "prod-api-key" {
		t.Fatalf("unexpected resolved values: %+v", got2)
	}
	if got2.Insecure {
		t.Fatal("expected CLI --insecure=false override to win over env")
	}
	if got2.Timeout != 5*time.Second || !got2.AllowWrite {
		t.Fatalf("unexpected timeout/allowWrite: %+v", got2)
	}

	red1 := got.RedactedSummary()
	if red1.Password != redact.RedactedValue {
		t.Fatalf("RedactedSummary leaked password: %+v", red1)
	}
	red2 := got2.RedactedSummary()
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
