// Package config loads, resolves, and safely persists es9s connection profiles.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

const (
	// DefaultURL is used when no URL flag, env var, or profile URL is provided.
	DefaultURL = "http://localhost:9200"
	// DefaultTimeout is the default per-request HTTP timeout.
	DefaultTimeout = 15 * time.Second
)

// File represents the YAML configuration stored at ~/.config/es9s/config.yaml.
type File struct {
	ActiveProfile string             `yaml:"active_profile,omitempty"`
	Profiles      map[string]Profile `yaml:"profiles,omitempty"`
}

// Profile stores connection settings for one cluster.
type Profile struct {
	URL      string `yaml:"url"`
	User     string `yaml:"user,omitempty"`
	Password string `yaml:"password,omitempty"`
	APIKey   string `yaml:"api_key,omitempty"`
	Bearer   string `yaml:"bearer,omitempty"`
	CACert   string `yaml:"cacert,omitempty"`
	Insecure bool   `yaml:"insecure,omitempty"`
	Timeout  string `yaml:"timeout,omitempty"`
}

// Redacted returns a copy of p safe for displaying to terminals or logs.
func (p Profile) Redacted() Profile {
	out := p
	out.URL = redact.URL(p.URL)
	out.Password = redact.Secret(p.Password)
	out.APIKey = redact.Secret(p.APIKey)
	out.Bearer = redact.Secret(p.Bearer)
	return out
}

// Overrides carries explicit CLI flag values that take precedence over env vars and profiles.
type Overrides struct {
	Profile       string
	URL           string
	User          string
	Password      string
	APIKey        string
	Bearer        string
	CACert        string
	Insecure      bool
	InsecureSet   bool
	Timeout       string
	AllowWrite    bool
	AllowWriteSet bool
}

// Resolved holds the final connection configuration after applying precedence rules.
type Resolved struct {
	ProfileName string
	URL         string
	User        string
	Password    string
	APIKey      string
	Bearer      string
	CACert      string
	Insecure    bool
	Timeout     time.Duration
	AllowWrite  bool
}

// RedactedSummary returns a safe display representation with secrets scrubbed.
func (r Resolved) RedactedSummary() Resolved {
	out := r
	out.URL = redact.URL(r.URL)
	out.Password = redact.Secret(r.Password)
	out.APIKey = redact.Secret(r.APIKey)
	out.Bearer = redact.Secret(r.Bearer)
	return out
}

// DefaultPath returns the configuration file path using ES9S_CONFIG,
// XDG_CONFIG_HOME, or ~/.config/es9s/config.yaml.
func DefaultPath() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("ES9S_CONFIG")); explicit != "" {
		return explicit, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "es9s", "config.yaml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "es9s", "config.yaml"), nil
}

// Load reads the YAML config file at path. If path does not exist, an empty File is returned.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &File{Profiles: map[string]Profile{}}, nil
		}
		return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read config %s", path), err)
	}

	var f File
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := yaml.Unmarshal(data, &f); err != nil {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("parse config %s", path), err)
		}
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	return &f, nil
}

// resolveWriteTarget preserves symlinks by resolving the underlying file target
// before writing atomically.
func resolveWriteTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		linkTarget, rerr := os.Readlink(path)
		if rerr != nil {
			return "", rerr
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(path), linkTarget)
		}
		return filepath.Clean(linkTarget), nil
	}
	return "", err
}

// Save writes f atomically with 0600 permissions while preserving symlinks.
func Save(path string, f *File) error {
	if f == nil {
		f = &File{Profiles: map[string]Profile{}}
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}

	target, err := resolveWriteTarget(path)
	if err != nil {
		return fmt.Errorf("resolve config target %s: %w", path, err)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory %s: %w", dir, err)
	}

	data, err := yaml.Marshal(f)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".es9s-config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("set config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace config %s: %w", target, err)
	}
	return nil
}

// Resolve computes effective connection settings using precedence:
// CLI flags > environment variables > selected/active profile > defaults.
func Resolve(file *File, env func(string) string, ov Overrides) (Resolved, error) {
	if env == nil {
		env = func(string) string { return "" }
	}
	if file == nil {
		file = &File{Profiles: map[string]Profile{}}
	}

	res := Resolved{
		URL:     DefaultURL,
		Timeout: DefaultTimeout,
	}

	profileName := firstNonEmpty(ov.Profile, env("ES9S_PROFILE"), file.ActiveProfile)
	if err := applyProfileConfig(&res, file, profileName); err != nil {
		return Resolved{}, err
	}
	if err := applyEnvOverrides(&res, env); err != nil {
		return Resolved{}, err
	}
	if err := applyFlagOverrides(&res, ov); err != nil {
		return Resolved{}, err
	}
	if err := normalizeResolvedURL(&res); err != nil {
		return Resolved{}, err
	}
	return res, nil
}

func applyProfileConfig(res *Resolved, file *File, profileName string) error {
	if profileName == "" {
		return nil
	}
	prof, ok := file.Profiles[profileName]
	if !ok {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("profile %q not found", profileName), nil)
	}
	res.ProfileName = profileName
	if prof.URL != "" {
		res.URL = prof.URL
	}
	res.User = prof.User
	res.Password = prof.Password
	res.APIKey = prof.APIKey
	res.Bearer = prof.Bearer
	res.CACert = prof.CACert
	res.Insecure = prof.Insecure
	if prof.Timeout != "" {
		d, err := time.ParseDuration(prof.Timeout)
		if err != nil {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid timeout %q in profile %q", prof.Timeout, profileName), err)
		}
		res.Timeout = d
	}
	return nil
}

func applyEnvOverrides(res *Resolved, env func(string) string) error {
	if v := firstNonEmpty(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); v != "" {
		res.URL = v
	}
	if v := firstNonEmpty(env("ES9S_USER"), env("ES_USER"), env("ELASTICSEARCH_USER"), env("OPENSEARCH_USER")); v != "" {
		res.User = v
	}
	if v := firstNonEmpty(env("ES9S_PASSWORD"), env("ES_PASSWORD"), env("ELASTICSEARCH_PASSWORD"), env("OPENSEARCH_PASSWORD")); v != "" {
		res.Password = v
	}
	if v := firstNonEmpty(env("ES9S_API_KEY"), env("ES_API_KEY"), env("ELASTICSEARCH_API_KEY")); v != "" {
		res.APIKey = v
	}
	if v := firstNonEmpty(env("ES9S_BEARER_TOKEN"), env("ES_BEARER_TOKEN"), env("OPENSEARCH_BEARER_TOKEN")); v != "" {
		res.Bearer = v
	}
	if v := firstNonEmpty(env("ES9S_CACERT"), env("ES_CACERT"), env("ELASTICSEARCH_CACERT")); v != "" {
		res.CACert = v
	}
	if v := firstNonEmpty(env("ES9S_INSECURE"), env("ES_INSECURE")); v != "" {
		parsed, err := parseBoolEnv(v)
		if err != nil {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid insecure env value %q", v), err)
		}
		res.Insecure = parsed
	}
	if v := strings.TrimSpace(env("ES9S_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid ES9S_TIMEOUT %q", v), err)
		}
		res.Timeout = d
	}
	return nil
}

func applyFlagOverrides(res *Resolved, ov Overrides) error {
	if ov.URL != "" {
		res.URL = ov.URL
	}
	if ov.User != "" {
		res.User = ov.User
	}
	if ov.Password != "" {
		res.Password = ov.Password
	}
	if ov.APIKey != "" {
		res.APIKey = ov.APIKey
	}
	if ov.Bearer != "" {
		res.Bearer = ov.Bearer
	}
	if ov.CACert != "" {
		res.CACert = ov.CACert
	}
	if ov.InsecureSet {
		res.Insecure = ov.Insecure
	}
	if ov.Timeout != "" {
		d, err := time.ParseDuration(ov.Timeout)
		if err != nil {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid --timeout %q", ov.Timeout), err)
		}
		res.Timeout = d
	}
	if ov.AllowWriteSet {
		res.AllowWrite = ov.AllowWrite
	}
	if res.Timeout <= 0 {
		return exitcode.New(exitcode.BadRequest, "timeout must be positive", nil)
	}
	return nil
}

func normalizeResolvedURL(res *Resolved) error {
	u, err := url.Parse(strings.TrimSpace(res.URL))
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(err.Error(), res.Password, res.APIKey, res.Bearer)))
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid URL %q", redact.SanitizeInline(redact.URL(res.URL))), safeErr)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("unsupported URL scheme %q (expected http or https)", redact.SanitizeInline(u.Scheme)), nil)
	}
	if u.Host == "" {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("URL missing host: %q", redact.SanitizeInline(redact.URL(res.URL))), nil)
	}
	if u.User != nil {
		if res.User == "" {
			res.User = u.User.Username()
		}
		if pass, ok := u.User.Password(); ok && res.Password == "" {
			res.Password = pass
		}
		u.User = nil
	}
	res.URL = strings.TrimRight(u.String(), "/")
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseBoolEnv(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return strconv.ParseBool(raw)
	}
}
