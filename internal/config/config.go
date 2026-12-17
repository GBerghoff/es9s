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
	// MaxTimeout bounds per-request timeout so duration arithmetic never overflows.
	MaxTimeout = 24 * time.Hour

	maxSymlinkHops = 40
)

// File represents the YAML configuration stored at ~/.config/es9s/config.yaml.
type File struct {
	ActiveProfile string             `yaml:"active_profile,omitempty" json:"active_profile,omitempty"`
	Profiles      map[string]Profile `yaml:"profiles,omitempty" json:"profiles,omitempty"`
}

// Profile stores connection settings for one cluster.
type Profile struct {
	URL      string `yaml:"url" json:"url"`
	User     string `yaml:"user,omitempty" json:"user,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
	APIKey   string `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	Bearer   string `yaml:"bearer,omitempty" json:"bearer,omitempty"`
	CACert   string `yaml:"cacert,omitempty" json:"cacert,omitempty"`
	Insecure bool   `yaml:"insecure,omitempty" json:"insecure,omitempty"`
	Timeout  string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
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
	UserSet       bool
	Password      string
	PasswordSet   bool
	APIKey        string
	APIKeySet     bool
	Bearer        string
	BearerSet     bool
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
	return DefaultPathFromEnv(os.Getenv)
}

// DefaultPathFromEnv resolves the configuration file path using a custom env lookup function.
func DefaultPathFromEnv(env func(string) string) (string, error) {
	if env == nil {
		env = os.Getenv
	}
	if explicit := strings.TrimSpace(env("ES9S_CONFIG")); explicit != "" {
		return explicit, nil
	}
	if xdg := strings.TrimSpace(env("XDG_CONFIG_HOME")); xdg != "" {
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

// resolveWriteTarget preserves symlinks (including multi-hop chains whose final target
// does not exist yet) by resolving the underlying file path before writing atomically.
func resolveWriteTarget(path string) (string, error) {
	cur := path
	for hop := 0; hop < maxSymlinkHops; hop++ {
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cur, nil
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		linkTarget, rerr := os.Readlink(cur)
		if rerr != nil {
			return "", rerr
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
		}
		cur = filepath.Clean(linkTarget)
	}
	return "", fmt.Errorf("too many symlink levels resolving %s", path)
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
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp config: %w", err)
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
// When no profile is explicitly requested (-P / ES9S_PROFILE) and --url or ES*_URL
// targets a different origin than active_profile, active_profile credentials are not inherited.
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

	explicitProfile := firstNonEmpty(ov.Profile, env("ES9S_PROFILE"))
	profileName := explicitProfile
	if profileName == "" && file.ActiveProfile != "" {
		overrideURL := firstNonEmpty(
			ov.URL,
			env("ES9S_URL"),
			env("ES_URL"),
			env("ELASTICSEARCH_URL"),
			env("OPENSEARCH_URL"),
		)
		if shouldApplyImplicitProfile(file, file.ActiveProfile, overrideURL) {
			profileName = file.ActiveProfile
		}
	}

	if err := applyProfileConfig(&res, file, profileName); err != nil {
		return Resolved{}, err
	}
	if err := applyEnvOverrides(&res, env); err != nil {
		return Resolved{}, err
	}
	if err := applyFlagOverrides(&res, ov); err != nil {
		return Resolved{}, err
	}
	if err := validateResolvedURL(&res); err != nil {
		return Resolved{}, err
	}
	if res.Timeout <= 0 {
		return Resolved{}, exitcode.New(exitcode.BadRequest, "timeout must be positive", nil)
	}
	if res.Timeout > MaxTimeout {
		return Resolved{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("timeout cannot exceed %s", MaxTimeout), nil)
	}
	return res, nil
}

func shouldApplyImplicitProfile(file *File, activeName, overrideURL string) bool {
	if strings.TrimSpace(overrideURL) == "" {
		return true
	}
	prof, ok := file.Profiles[activeName]
	if !ok {
		return true
	}
	profOrigin, ok1 := parseOrigin(prof.URL)
	ovOrigin, ok2 := parseOrigin(overrideURL)
	if !ok1 || !ok2 {
		return false
	}
	return strings.EqualFold(profOrigin, ovOrigin)
}

func parseOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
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
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(prof.URL)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		if hasUser {
			res.User = uUser
			res.Password = uPass
		}
	}
	if prof.User != "" {
		res.User = prof.User
	}
	if prof.Password != "" {
		res.Password = prof.Password
	}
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
	var urlUser, urlPass string
	var urlHasUser bool
	if v := firstNonEmpty(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); v != "" {
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(v)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		urlUser, urlPass, urlHasUser = uUser, uPass, hasUser
	}

	envUser := firstNonEmpty(env("ES9S_USER"), env("ES_USER"), env("ELASTICSEARCH_USER"), env("OPENSEARCH_USER"))
	envPass := firstNonEmpty(env("ES9S_PASSWORD"), env("ES_PASSWORD"), env("ELASTICSEARCH_PASSWORD"), env("OPENSEARCH_PASSWORD"))
	envAPIKey := firstNonEmpty(env("ES9S_API_KEY"), env("ES_API_KEY"), env("ELASTICSEARCH_API_KEY"), env("OPENSEARCH_API_KEY"))
	envBearer := firstNonEmpty(env("ES9S_BEARER_TOKEN"), env("ES_BEARER_TOKEN"), env("ELASTICSEARCH_BEARER_TOKEN"), env("OPENSEARCH_BEARER_TOKEN"))

	switch {
	case envAPIKey != "":
		clearAuth(res)
		res.APIKey = envAPIKey
	case envBearer != "":
		clearAuth(res)
		res.Bearer = envBearer
	case envUser != "" || envPass != "" || urlHasUser:
		prevUser, prevPass := res.User, res.Password
		clearAuth(res)
		if urlHasUser {
			res.User = urlUser
			res.Password = urlPass
		} else {
			res.User = prevUser
			res.Password = prevPass
		}
		if envUser != "" {
			res.User = envUser
			if envPass == "" && !urlHasUser && envUser != prevUser {
				res.Password = ""
			}
		}
		if envPass != "" {
			res.Password = envPass
		}
	}

	if v := firstNonEmpty(env("ES9S_CACERT"), env("ES_CACERT"), env("ELASTICSEARCH_CACERT"), env("OPENSEARCH_CACERT")); v != "" {
		res.CACert = v
	}
	if v := firstNonEmpty(env("ES9S_INSECURE"), env("ES_INSECURE"), env("ELASTICSEARCH_INSECURE"), env("OPENSEARCH_INSECURE")); v != "" {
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
	hasBasicFlag := ov.UserSet || ov.PasswordSet || ov.User != "" || ov.Password != ""
	hasAPIKeyFlag := ov.APIKeySet || ov.APIKey != ""
	hasBearerFlag := ov.BearerSet || ov.Bearer != ""

	authWays := 0
	if hasBasicFlag {
		authWays++
	}
	if hasAPIKeyFlag {
		authWays++
	}
	if hasBearerFlag {
		authWays++
	}
	if authWays > 1 {
		return exitcode.New(exitcode.BadRequest, "conflicting authentication flags: specify only one of --api-key, --bearer, or --user/--password", nil)
	}

	var urlUser, urlPass string
	var urlHasUser bool
	if ov.URL != "" {
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(ov.URL)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		urlUser, urlPass, urlHasUser = uUser, uPass, hasUser
	}

	switch {
	case hasAPIKeyFlag:
		clearAuth(res)
		res.APIKey = ov.APIKey
	case hasBearerFlag:
		clearAuth(res)
		res.Bearer = ov.Bearer
	case hasBasicFlag || urlHasUser:
		prevUser, prevPass := res.User, res.Password
		clearAuth(res)
		if urlHasUser {
			res.User = urlUser
			res.Password = urlPass
		} else {
			res.User = prevUser
			res.Password = prevPass
		}
		if ov.UserSet || ov.User != "" {
			res.User = ov.User
			if !ov.PasswordSet && ov.Password == "" && !urlHasUser && ov.User != prevUser {
				res.Password = ""
			}
		}
		if ov.PasswordSet || ov.Password != "" {
			res.Password = ov.Password
		}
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
	return nil
}

func clearAuth(res *Resolved) {
	res.User = ""
	res.Password = ""
	res.APIKey = ""
	res.Bearer = ""
}

func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

func extractURLUserinfo(rawURL string) (clean string, user string, pass string, hasUser bool, err error) {
	trimmed := strings.TrimSpace(rawURL)
	u, perr := url.Parse(trimmed)
	if perr != nil {
		inner := unwrapURLError(perr)
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(inner.Error())))
		return "", "", "", false, exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid URL %q", redact.SanitizeInline(redact.URL(trimmed))), safeErr)
	}
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
		hasUser = true
		u.User = nil
	}
	return u.String(), user, pass, hasUser, nil
}

var forbiddenBasePathSuffixes = []string{
	"/_doc",
	"/_create",
	"/_update",
	"/_bulk",
	"/_delete_by_query",
	"/_update_by_query",
	"/_reindex",
}

func validateResolvedURL(res *Resolved) error {
	trimmed := strings.TrimSpace(res.URL)
	if strings.ContainsAny(trimmed, "?#") {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL %q must not include query parameters or # fragments", redact.SanitizeInline(redact.URL(trimmed))), nil)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		inner := unwrapURLError(err)
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(inner.Error(), res.Password, res.APIKey, res.Bearer)))
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid URL %q", redact.SanitizeInline(redact.URL(trimmed))), safeErr)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("unsupported URL scheme %q (expected http or https)", redact.SanitizeInline(u.Scheme)), nil)
	}
	if u.Host == "" {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("URL missing host: %q", redact.SanitizeInline(redact.URL(trimmed))), nil)
	}
	if u.User != nil {
		u.User = nil
	}
	cleanPath := strings.ToLower(strings.TrimRight(u.Path, "/"))
	for _, suf := range forbiddenBasePathSuffixes {
		if strings.HasSuffix(cleanPath, suf) {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q cannot end with endpoint suffix %q", redact.SanitizeInline(u.Path), suf), nil)
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		unesc, uerr := url.PathUnescape(seg)
		if uerr != nil || unesc == "." || unesc == ".." {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains invalid path traversal segment", redact.SanitizeInline(u.Path)), nil)
		}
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
