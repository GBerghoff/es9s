// Package config loads, resolves, and safely persists es9s connection profiles.
package config

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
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
	// MaxStdinSecretBytes bounds secret payloads read via --password-stdin, --api-key-stdin, or --bearer-stdin.
	MaxStdinSecretBytes = 64 << 10

	maxConfigFileBytes = 4 << 20
	maxSymlinkHops     = 40
)

// File represents the YAML configuration stored at ~/.config/es9s/config.yaml.
type File struct {
	ActiveProfile string             `yaml:"active_profile,omitempty" json:"active_profile,omitempty"`
	Profiles      map[string]Profile `yaml:"profiles,omitempty" json:"profiles,omitempty"`
}

// Profile stores connection settings for one cluster.
type Profile struct {
	URL         string            `yaml:"url,omitempty" json:"url,omitempty"`
	CloudID     string            `yaml:"cloud_id,omitempty" json:"cloud_id,omitempty"`
	User        string            `yaml:"user,omitempty" json:"user,omitempty"`
	Password    string            `yaml:"password,omitempty" json:"password,omitempty"`
	PasswordEnv string            `yaml:"password_env,omitempty" json:"password_env,omitempty"`
	APIKey      string            `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	APIKeyEnv   string            `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Bearer      string            `yaml:"bearer,omitempty" json:"bearer,omitempty"`
	BearerEnv   string            `yaml:"bearer_env,omitempty" json:"bearer_env,omitempty"`
	AWSSigV4    bool              `yaml:"aws_sigv4,omitempty" json:"aws_sigv4,omitempty"`
	AWSRegion   string            `yaml:"aws_region,omitempty" json:"aws_region,omitempty"`
	AWSService  string            `yaml:"aws_service,omitempty" json:"aws_service,omitempty"`
	AWSProfile  string            `yaml:"aws_profile,omitempty" json:"aws_profile,omitempty"`
	CACert      string            `yaml:"cacert,omitempty" json:"cacert,omitempty"`
	Cert        string            `yaml:"cert,omitempty" json:"cert,omitempty"`
	Key         string            `yaml:"key,omitempty" json:"key,omitempty"`
	Headers     map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Insecure    bool              `yaml:"insecure,omitempty" json:"insecure,omitempty"`
	Timeout     string            `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// Redacted returns a copy of p safe for displaying to terminals or logs.
func (p Profile) Redacted() Profile {
	out := p
	out.URL = redact.URL(p.URL)
	out.Password = redact.Secret(p.Password)
	out.APIKey = redact.Secret(p.APIKey)
	out.Bearer = redact.Secret(p.Bearer)
	out.Headers = redactHeadersMap(p.Headers)
	return out
}

// Overrides carries explicit CLI flag values that take precedence over env vars and profiles.
type Overrides struct {
	Profile       string
	URL           string
	CloudID       string
	User          string
	UserSet       bool
	Password      string
	PasswordSet   bool
	APIKey        string
	APIKeySet     bool
	Bearer        string
	BearerSet     bool
	AWSSigV4      bool
	AWSSigV4Set   bool
	AWSRegion     string
	AWSService    string
	AWSProfile    string
	CACert        string
	Cert          string
	Key           string
	Headers       []string
	Insecure      bool
	InsecureSet   bool
	Timeout       string
	AllowWrite    bool
	AllowWriteSet bool
}

// Resolved holds the final connection configuration after applying precedence rules.
type Resolved struct {
	ProfileName      string
	URL              string
	CloudID          string
	User             string
	Password         string
	APIKey           string
	Bearer           string
	AWSSigV4         bool
	AWSRegion        string
	AWSService       string
	AWSProfile       string
	AWSProfilePinned bool
	CACert           string
	Cert             string
	Key              string
	Headers          map[string]string
	Insecure         bool
	Timeout          time.Duration
	AllowWrite       bool
}

// RedactedSummary returns a safe display representation with secrets scrubbed.
func (r Resolved) RedactedSummary() Resolved {
	out := r
	out.URL = redact.URL(r.URL)
	out.Password = redact.Secret(r.Password)
	out.APIKey = redact.Secret(r.APIKey)
	out.Bearer = redact.Secret(r.Bearer)
	out.Headers = redactHeadersMap(r.Headers)
	return out
}

func redactHeadersMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k := range in {
		out[k] = redact.RedactedValue
	}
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

func readBoundedFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxConfigFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigFileBytes {
		return nil, fmt.Errorf("file exceeds %d MiB limit", maxConfigFileBytes>>20)
	}
	return data, nil
}

// Load reads the YAML config file at path. If path does not exist, an empty File is returned.
func Load(path string) (*File, error) {
	data, err := readBoundedFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &File{Profiles: map[string]Profile{}}, nil
		}
		return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read config %s", redact.SanitizeInline(path)), err)
	}

	var f File
	if len(bytes.TrimSpace(data)) > 0 {
		if err := yaml.Unmarshal(data, &f); err != nil {
			safeErr := scrubYAMLUnmarshalError(err, &f)
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("parse config %s", redact.SanitizeInline(path)), safeErr)
		}
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	return &f, nil
}

func scrubYAMLUnmarshalError(err error, partial *File) error {
	var secrets []string
	if partial != nil {
		for _, p := range partial.Profiles {
			secrets = append(secrets, p.Password, p.APIKey, p.Bearer)
			for _, hv := range p.Headers {
				secrets = append(secrets, hv, strings.TrimSpace(hv))
			}
		}
	}
	msg := redactBacktickScalars(err.Error())
	msg = redact.SanitizeInline(redact.ScrubSecrets(msg, secrets...))
	return errors.New(msg)
}

func redactBacktickScalars(s string) string {
	if !strings.Contains(s, "`") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for {
		openIdx := strings.IndexByte(s, '`')
		if openIdx < 0 {
			b.WriteString(s)
			break
		}
		closeIdx := strings.IndexByte(s[openIdx+1:], '`')
		if closeIdx < 0 {
			b.WriteString(s[:openIdx+1])
			b.WriteString(redact.RedactedValue)
			break
		}
		b.WriteString(s[:openIdx+1])
		b.WriteString(redact.RedactedValue)
		b.WriteByte('`')
		s = s[openIdx+1+closeIdx+1:]
	}
	return b.String()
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

	data, err := yaml.Marshal(f)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := WriteAtomic0600(path, data); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

// ParseCloudID decodes an Elastic Cloud ID (<name>:<base64>) into an https://<es_uuid>.<domain>:443 URL.
func ParseCloudID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || hasControlBytes(trimmed) {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: empty or contains control characters", nil)
	}
	name, encoded, ok := strings.Cut(trimmed, ":")
	if !ok || name == "" || encoded == "" || strings.ContainsAny(name, " \t") || strings.ContainsAny(encoded, " \t") {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: expected '<name>:<base64>' format", nil)
	}

	stripped := strings.TrimRight(encoded, "=")
	if stripped == "" || len(encoded)-len(stripped) > 2 {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed base64 padding", nil)
	}

	var decoded []byte
	var err error
	if strings.ContainsAny(stripped, "-_") {
		decoded, err = base64.RawURLEncoding.DecodeString(stripped)
	} else {
		decoded, err = base64.RawStdEncoding.DecodeString(stripped)
	}
	if err != nil {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed base64 payload", nil)
	}

	if hasControlBytes(string(decoded)) {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: payload contains control characters", nil)
	}
	parts := strings.Split(string(decoded), "$")
	if len(parts) < 2 {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: missing Elasticsearch endpoint segment", nil)
	}
	domain := strings.TrimSpace(parts[0])
	esUUID := strings.TrimSpace(parts[1])
	if !isValidCloudESUUID(esUUID) {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed Elasticsearch UUID", nil)
	}

	domainHost := domain
	port := "443"
	if strings.Contains(domain, ":") {
		if strings.ContainsAny(domain, "[]") || strings.Count(domain, ":") != 1 {
			return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed domain host:port", nil)
		}
		h, p, serr := net.SplitHostPort(domain)
		if serr != nil || h == "" || p == "" || !isAllASCIIDigits(p) {
			return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed domain host:port", nil)
		}
		portNum, perr := strconv.Atoi(p)
		if perr != nil || portNum < 1 || portNum > 65535 {
			return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: invalid port in domain", nil)
		}
		domainHost = h
		port = p
	}
	if !isValidCloudDomainHost(domainHost) || len(esUUID)+1+len(domainHost) > 253 {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: malformed domain", nil)
	}

	constructed := "https://" + esUUID + "." + domainHost + ":" + port
	u, uerr := url.Parse(constructed)
	if uerr != nil || !strings.EqualFold(u.Hostname(), esUUID+"."+domainHost) {
		return "", exitcode.New(exitcode.BadRequest, "invalid cloud ID: constructed URL is invalid", nil)
	}
	return constructed, nil
}

func isValidCloudESUUID(s string) bool {
	return isValidASCIIDNSLabel(s) && !isAllASCIIDigits(s)
}

func isValidCloudDomainHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lbl := range labels {
		if !isValidASCIIDNSLabel(lbl) {
			return false
		}
	}
	tld := labels[len(labels)-1]
	return len(tld) >= 2 && isAllASCIIAlpha(tld)
}

func isValidASCIIDNSLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isAllASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

func hasControlBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ParseHeaderLine parses and validates one "Name: Value" custom HTTP header flag.
func ParseHeaderLine(raw string) (string, string, error) {
	if hasControlBytes(raw) {
		return "", "", exitcode.New(exitcode.BadRequest, "invalid HTTP header: CR, LF, and control bytes are not allowed", nil)
	}
	namePart, valPart, ok := strings.Cut(raw, ":")
	if !ok {
		return "", "", exitcode.New(exitcode.BadRequest, "invalid HTTP header: expected 'Name: Value'", nil)
	}
	name := strings.TrimSpace(namePart)
	val := strings.TrimSpace(valPart)
	if err := ValidateHeader(name, val); err != nil {
		return "", "", err
	}
	return name, val, nil
}

// ParseHeaders parses multiple "-H Name: Value" entries with case-insensitive key replacement.
func ParseHeaders(lines []string) (map[string]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(lines))
	for _, line := range lines {
		name, val, err := ParseHeaderLine(line)
		if err != nil {
			return nil, err
		}
		mergeHeaderCaseInsensitive(out, name, val)
	}
	return out, nil
}

var blockedOverrideHeaders = map[string]struct{}{
	"x-http-method-override": {},
	"x-http-method":          {},
	"x-method-override":      {},
	"x-original-url":         {},
	"x-rewrite-url":          {},
	"x-url-override":         {},
}

// ValidateHeader checks that an HTTP header name and value are safe and do not override
// Host or HTTP method/URL routing headers.
func ValidateHeader(name, val string) error {
	if name == "" {
		return exitcode.New(exitcode.BadRequest, "invalid HTTP header: header name cannot be empty", nil)
	}
	if hasControlBytes(name) || hasControlBytes(val) {
		return exitcode.New(exitcode.BadRequest, "invalid HTTP header: CR, LF, and control bytes are not allowed", nil)
	}
	if !isValidHTTPHeaderToken(name) {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid HTTP header name %q", redact.SanitizeInline(name)), nil)
	}
	if strings.EqualFold(name, "Host") {
		return exitcode.New(exitcode.BadRequest, "custom HTTP header cannot override Host", nil)
	}
	if _, blocked := blockedOverrideHeaders[strings.ToLower(name)]; blocked {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("custom HTTP header %q is not allowed", redact.SanitizeInline(name)), nil)
	}
	return nil
}

func isValidHTTPHeaderToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func mergeHeaderCaseInsensitive(dst map[string]string, name, val string) {
	for k := range dst {
		if strings.EqualFold(k, name) && k != name {
			delete(dst, k)
		}
	}
	dst[name] = val
}

// ValidateEnvVarName checks that an environment variable reference in a profile is syntactically valid.
func ValidateEnvVarName(name string) error {
	trimmed := strings.TrimSpace(name)
	if strings.HasPrefix(trimmed, "$") {
		return exitcode.New(exitcode.BadRequest, "environment variable name must not start with '$'; pass VAR_NAME instead of $VAR_NAME", nil)
	}
	if trimmed == "" || hasControlBytes(trimmed) || strings.ContainsAny(trimmed, "= \t") {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid environment variable name %q", redact.SanitizeInline(name)), nil)
	}
	return nil
}

var maskedAmbientClusterEnvVars = map[string]struct{}{
	"AWS_PROFILE":                {},
	"ELASTIC_CLOUD_ID":           {},
	"ELASTICSEARCH_API_KEY":      {},
	"ELASTICSEARCH_BEARER_TOKEN": {},
	"ELASTICSEARCH_CACERT":       {},
	"ELASTICSEARCH_CERT":         {},
	"ELASTICSEARCH_CLOUD_ID":     {},
	"ELASTICSEARCH_INSECURE":     {},
	"ELASTICSEARCH_KEY":          {},
	"ELASTICSEARCH_PASSWORD":     {},
	"ELASTICSEARCH_URL":          {},
	"ELASTICSEARCH_USER":         {},
	"ES9S_API_KEY":               {},
	"ES9S_BEARER_TOKEN":          {},
	"ES9S_CACERT":                {},
	"ES9S_CERT":                  {},
	"ES9S_CLOUD_ID":              {},
	"ES9S_INSECURE":              {},
	"ES9S_KEY":                   {},
	"ES9S_PASSWORD":              {},
	"ES9S_PROFILE":               {},
	"ES9S_URL":                   {},
	"ES9S_USER":                  {},
	"ES_API_KEY":                 {},
	"ES_BEARER_TOKEN":            {},
	"ES_CACERT":                  {},
	"ES_CERT":                    {},
	"ES_CLOUD_ID":                {},
	"ES_INSECURE":                {},
	"ES_KEY":                     {},
	"ES_PASSWORD":                {},
	"ES_TOKEN":                   {},
	"ES_URL":                     {},
	"ES_USER":                    {},
	"ES_USERNAME":                {},
	"OPENSEARCH_API_KEY":         {},
	"OPENSEARCH_BEARER_TOKEN":    {},
	"OPENSEARCH_CACERT":          {},
	"OPENSEARCH_CERT":            {},
	"OPENSEARCH_CLOUD_ID":        {},
	"OPENSEARCH_INSECURE":        {},
	"OPENSEARCH_KEY":             {},
	"OPENSEARCH_PASSWORD":        {},
	"OPENSEARCH_TOKEN":           {},
	"OPENSEARCH_URL":             {},
	"OPENSEARCH_USER":            {},
	"OPENSEARCH_USERNAME":        {},
}

// MaskAmbientClusterEnv wraps baseEnv so ambient single-cluster ES9S_*, ES_*,
// ELASTICSEARCH_*, OPENSEARCH_*, and AWS_PROFILE variables are hidden while
// preserving profile-specific *_env secret lookups and system paths.
func MaskAmbientClusterEnv(baseEnv func(string) string) func(string) string {
	if baseEnv == nil {
		return func(string) string { return "" }
	}
	return func(key string) string {
		upper := strings.ToUpper(strings.TrimSpace(key))
		if _, masked := maskedAmbientClusterEnvVars[upper]; masked {
			return ""
		}
		if strings.HasPrefix(upper, "ES9S_AWS_") {
			return ""
		}
		return baseEnv(key)
	}
}

// ReadStdinSecret reads a single-line secret from in, stripping an optional UTF-8 BOM and trailing CR/LF.
func ReadStdinSecret(in io.Reader, flagName string, trimSpaces bool) (string, error) {
	if in == nil {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cannot read --%s: stdin is nil", flagName), nil)
	}
	b, err := io.ReadAll(io.LimitReader(in, MaxStdinSecretBytes+1))
	if err != nil {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("read --%s from stdin", flagName), err)
	}
	if len(b) > MaxStdinSecretBytes {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("--%s input exceeded %d KiB limit", flagName, MaxStdinSecretBytes>>10), nil)
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	val := strings.TrimRight(string(b), "\r\n")
	if trimSpaces {
		val = strings.TrimSpace(val)
	}
	if val == "" {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("--%s received empty secret from stdin", flagName), nil)
	}
	if strings.ContainsAny(val, "\r\n") {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("--%s secret must be a single line", flagName), nil)
	}
	return val, nil
}

type missingAuthKind int

const (
	missingNone missingAuthKind = iota
	missingPassword
	missingAPIKey
	missingBearer
)

type missingProfileEnv struct {
	kind missingAuthKind
	msg  string
}

// Resolve computes effective connection settings using precedence:
// CLI flags > environment variables > selected/active profile > defaults.
// When no profile is explicitly requested (-P / ES9S_PROFILE) and --url, --cloud-id,
// ES*_URL, or *_CLOUD_ID targets a different origin than active_profile,
// active_profile credentials are not inherited.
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
		if shouldApplyImplicitProfile(file, file.ActiveProfile, env, ov) {
			profileName = file.ActiveProfile
		}
	}

	missingEnv, err := applyProfileConfig(&res, file, profileName, env)
	if err != nil {
		return Resolved{}, err
	}
	envForOverrides := env
	if shouldIsolateAmbientEnv(env, ov) {
		envForOverrides = MaskAmbientClusterEnv(env)
	}
	if err := applyEnvOverrides(&res, envForOverrides, &missingEnv); err != nil {
		return Resolved{}, err
	}
	if err := applyFlagOverrides(&res, ov, &missingEnv); err != nil {
		return Resolved{}, err
	}
	if missingEnv.kind != missingNone {
		return Resolved{}, exitcode.New(exitcode.BadRequest, missingEnv.msg, nil)
	}
	if (res.Cert != "") != (res.Key != "") {
		return Resolved{}, exitcode.New(exitcode.BadRequest, "mTLS requires both --cert and --key to be set", nil)
	}
	if err := validateResolvedURL(&res); err != nil {
		return Resolved{}, err
	}
	if res.AWSSigV4 {
		if err := ResolveAWSTarget(&res, env); err != nil {
			return Resolved{}, err
		}
	}
	if res.Timeout <= 0 {
		return Resolved{}, exitcode.New(exitcode.BadRequest, "timeout must be positive", nil)
	}
	if res.Timeout > MaxTimeout {
		return Resolved{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("timeout cannot exceed %s", MaxTimeout), nil)
	}
	return res, nil
}

func shouldApplyImplicitProfile(file *File, activeName string, env func(string) string, ov Overrides) bool {
	overrideURL, hasOverride := effectiveOverrideTargetURL(env, ov)
	if !hasOverride {
		return true
	}
	if overrideURL == "" {
		return false
	}
	prof, ok := file.Profiles[activeName]
	if !ok {
		return true
	}
	profURL := strings.TrimSpace(prof.URL)
	if profURL == "" && strings.TrimSpace(prof.CloudID) != "" {
		parsed, err := ParseCloudID(prof.CloudID)
		if err != nil {
			return false
		}
		profURL = parsed
	}
	profOrigin, ok1 := parseOrigin(profURL)
	ovOrigin, ok2 := parseOrigin(overrideURL)
	if !ok1 || !ok2 {
		return false
	}
	return strings.EqualFold(profOrigin, ovOrigin)
}

func shouldIsolateAmbientEnv(env func(string) string, ov Overrides) bool {
	cliURL, hasCLI := explicitCLITargetURL(ov)
	if !hasCLI {
		return false
	}
	envURL, hasEnv := ambientEnvTargetURL(env)
	if !hasEnv {
		return false
	}
	cliOrigin, ok1 := parseOrigin(cliURL)
	envOrigin, ok2 := parseOrigin(envURL)
	if !ok1 || !ok2 {
		return true
	}
	return !strings.EqualFold(cliOrigin, envOrigin)
}

func explicitCLITargetURL(ov Overrides) (string, bool) {
	if strings.TrimSpace(ov.URL) != "" {
		return strings.TrimSpace(ov.URL), true
	}
	if strings.TrimSpace(ov.CloudID) != "" {
		parsed, err := ParseCloudID(ov.CloudID)
		if err != nil {
			return "", true
		}
		return parsed, true
	}
	return "", false
}

func ambientEnvTargetURL(env func(string) string) (string, bool) {
	if envURL := firstNonEmpty(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); envURL != "" {
		return envURL, true
	}
	if envCID := firstNonEmpty(env("ES9S_CLOUD_ID"), env("ELASTIC_CLOUD_ID")); envCID != "" {
		parsed, err := ParseCloudID(envCID)
		if err != nil {
			return "", true
		}
		return parsed, true
	}
	return "", false
}

func effectiveOverrideTargetURL(env func(string) string, ov Overrides) (string, bool) {
	if cliURL, ok := explicitCLITargetURL(ov); ok {
		return cliURL, true
	}
	return ambientEnvTargetURL(env)
}

func parseOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, true
	}
	return scheme + "://" + host, true
}

func applyProfileConfig(res *Resolved, file *File, profileName string, env func(string) string) (missingProfileEnv, error) {
	if profileName == "" {
		return missingProfileEnv{}, nil
	}
	prof, ok := file.Profiles[profileName]
	if !ok {
		return missingProfileEnv{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("profile %q not found", profileName), nil)
	}
	res.ProfileName = profileName

	if err := applyProfileEndpoint(res, prof); err != nil {
		return missingProfileEnv{}, err
	}
	missing, err := applyProfileAuth(res, profileName, prof, env)
	if err != nil {
		return missingProfileEnv{}, err
	}

	res.AWSRegion = strings.TrimSpace(prof.AWSRegion)
	res.AWSService = strings.TrimSpace(prof.AWSService)
	if ap := strings.TrimSpace(prof.AWSProfile); ap != "" {
		res.AWSProfile = ap
		res.AWSProfilePinned = true
	}
	res.CACert = prof.CACert
	res.Cert = strings.TrimSpace(prof.Cert)
	res.Key = strings.TrimSpace(prof.Key)
	res.Insecure = prof.Insecure

	if len(prof.Headers) > 0 {
		keys := make([]string, 0, len(prof.Headers))
		for k := range prof.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		res.Headers = make(map[string]string, len(prof.Headers))
		for _, k := range keys {
			name := strings.TrimSpace(k)
			val := strings.TrimSpace(prof.Headers[k])
			if err := ValidateHeader(name, val); err != nil {
				return missingProfileEnv{}, err
			}
			mergeHeaderCaseInsensitive(res.Headers, name, val)
		}
	}

	if prof.Timeout != "" {
		d, err := time.ParseDuration(prof.Timeout)
		if err != nil {
			return missingProfileEnv{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid timeout %q in profile %q", prof.Timeout, profileName), err)
		}
		res.Timeout = d
	}
	return missing, nil
}

func applyProfileEndpoint(res *Resolved, prof Profile) error {
	if strings.TrimSpace(prof.CloudID) != "" {
		cloudURL, err := ParseCloudID(prof.CloudID)
		if err != nil {
			return err
		}
		res.CloudID = strings.TrimSpace(prof.CloudID)
		res.URL = cloudURL
	}
	if strings.TrimSpace(prof.URL) != "" {
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(prof.URL)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		res.CloudID = ""
		if hasUser {
			res.User = uUser
			res.Password = uPass
		}
	}
	return nil
}

func applyProfileAuth(res *Resolved, profileName string, prof Profile, env func(string) string) (missingProfileEnv, error) {
	for _, envRef := range []string{prof.PasswordEnv, prof.APIKeyEnv, prof.BearerEnv} {
		if envRef != "" {
			if err := ValidateEnvVarName(envRef); err != nil {
				return missingProfileEnv{}, err
			}
		}
	}

	var missing missingProfileEnv
	switch {
	case prof.AWSSigV4:
		clearAuth(res)
		res.AWSSigV4 = true
	case prof.APIKey != "" || prof.APIKeyEnv != "":
		clearAuth(res)
		if prof.APIKey != "" {
			res.APIKey = prof.APIKey
		} else {
			envKey := strings.TrimSpace(prof.APIKeyEnv)
			if v := strings.TrimSpace(env(envKey)); v != "" {
				res.APIKey = v
			} else {
				missing = missingProfileEnv{
					kind: missingAPIKey,
					msg:  fmt.Sprintf("profile %q requires environment variable %s to be set", profileName, envKey),
				}
			}
		}
	case prof.Bearer != "" || prof.BearerEnv != "":
		clearAuth(res)
		if prof.Bearer != "" {
			res.Bearer = prof.Bearer
		} else {
			envKey := strings.TrimSpace(prof.BearerEnv)
			if v := strings.TrimSpace(env(envKey)); v != "" {
				res.Bearer = v
			} else {
				missing = missingProfileEnv{
					kind: missingBearer,
					msg:  fmt.Sprintf("profile %q requires environment variable %s to be set", profileName, envKey),
				}
			}
		}
	case prof.User != "" || prof.Password != "" || prof.PasswordEnv != "":
		prevUser, prevPass := res.User, res.Password
		clearAuth(res)
		res.User = prevUser
		res.Password = prevPass
		if prof.User != "" {
			res.User = prof.User
			if prof.Password == "" && prof.PasswordEnv == "" && prof.User != prevUser {
				res.Password = ""
			}
		}
		if prof.Password != "" {
			res.Password = prof.Password
		} else if prof.PasswordEnv != "" {
			envKey := strings.TrimSpace(prof.PasswordEnv)
			if v := env(envKey); v != "" {
				res.Password = v
			} else {
				res.Password = ""
				missing = missingProfileEnv{
					kind: missingPassword,
					msg:  fmt.Sprintf("profile %q requires environment variable %s to be set", profileName, envKey),
				}
			}
		}
	}
	return missing, nil
}

func applyEnvOverrides(res *Resolved, env func(string) string, missing *missingProfileEnv) error {
	if cid := firstNonEmpty(env("ES9S_CLOUD_ID"), env("ELASTIC_CLOUD_ID")); cid != "" {
		cloudURL, err := ParseCloudID(cid)
		if err != nil {
			return err
		}
		res.URL = cloudURL
		res.CloudID = cid
	}

	var urlUser, urlPass string
	var urlHasUser bool
	if v := firstNonEmpty(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); v != "" {
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(v)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		res.CloudID = ""
		urlUser, urlPass, urlHasUser = uUser, uPass, hasUser
	}

	var envSigV4Set, envSigV4 bool
	if v := strings.TrimSpace(env("ES9S_AWS_SIGV4")); v != "" {
		parsed, err := parseBoolEnv(v)
		if err != nil {
			return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid ES9S_AWS_SIGV4 value %q", v), err)
		}
		envSigV4Set, envSigV4 = true, parsed
	}

	envUser := firstNonEmpty(env("ES9S_USER"), env("ES_USER"), env("ELASTICSEARCH_USER"), env("OPENSEARCH_USER"))
	envPass := firstNonEmpty(env("ES9S_PASSWORD"), env("ES_PASSWORD"), env("ELASTICSEARCH_PASSWORD"), env("OPENSEARCH_PASSWORD"))
	envAPIKey := firstNonEmpty(env("ES9S_API_KEY"), env("ES_API_KEY"), env("ELASTICSEARCH_API_KEY"), env("OPENSEARCH_API_KEY"))
	envBearer := firstNonEmpty(env("ES9S_BEARER_TOKEN"), env("ES_BEARER_TOKEN"), env("ELASTICSEARCH_BEARER_TOKEN"), env("OPENSEARCH_BEARER_TOKEN"))

	switch {
	case envSigV4Set && envSigV4:
		clearAuth(res)
		res.AWSSigV4 = true
		*missing = missingProfileEnv{}
	case envAPIKey != "":
		clearAuth(res)
		res.APIKey = envAPIKey
		*missing = missingProfileEnv{}
	case envBearer != "":
		clearAuth(res)
		res.Bearer = envBearer
		*missing = missingProfileEnv{}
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
		if missing.kind != missingPassword || envPass != "" || urlHasUser || (envUser != "" && envUser != prevUser) {
			*missing = missingProfileEnv{}
		}
	}
	if envSigV4Set && !envSigV4 {
		res.AWSSigV4 = false
	}

	applyEnvAWSAndTLS(res, env)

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

func applyEnvAWSAndTLS(res *Resolved, env func(string) string) {
	if v := firstNonEmpty(env("ES9S_AWS_REGION"), env("AWS_REGION"), env("AWS_DEFAULT_REGION")); v != "" {
		res.AWSRegion = v
	}
	if v := strings.TrimSpace(env("ES9S_AWS_SERVICE")); v != "" {
		res.AWSService = v
	}
	if v := strings.TrimSpace(env("ES9S_AWS_PROFILE")); v != "" {
		res.AWSProfile = v
		res.AWSProfilePinned = true
	} else if v := strings.TrimSpace(env("AWS_PROFILE")); v != "" && !res.AWSProfilePinned {
		res.AWSProfile = v
	}
	if v := firstNonEmpty(env("ES9S_CACERT"), env("ES_CACERT"), env("ELASTICSEARCH_CACERT"), env("OPENSEARCH_CACERT")); v != "" {
		res.CACert = v
	}
	if v := strings.TrimSpace(env("ES9S_CERT")); v != "" {
		res.Cert = v
	}
	if v := strings.TrimSpace(env("ES9S_KEY")); v != "" {
		res.Key = v
	}
}

func applyFlagOverrides(res *Resolved, ov Overrides, missing *missingProfileEnv) error {
	hasBasicFlag := ov.UserSet || ov.PasswordSet || ov.User != "" || ov.Password != ""
	hasAPIKeyFlag := ov.APIKeySet || ov.APIKey != ""
	hasBearerFlag := ov.BearerSet || ov.Bearer != ""
	hasSigV4Flag := ov.AWSSigV4Set && ov.AWSSigV4

	authWays := 0
	for _, set := range []bool{hasBasicFlag, hasAPIKeyFlag, hasBearerFlag, hasSigV4Flag} {
		if set {
			authWays++
		}
	}
	if authWays > 1 {
		return exitcode.New(exitcode.BadRequest, "conflicting authentication flags: specify only one of --api-key, --bearer, --user/--password, or --aws-sigv4", nil)
	}

	if strings.TrimSpace(ov.CloudID) != "" {
		cloudURL, err := ParseCloudID(ov.CloudID)
		if err != nil {
			return err
		}
		res.URL = cloudURL
		res.CloudID = strings.TrimSpace(ov.CloudID)
	}

	var urlUser, urlPass string
	var urlHasUser bool
	if ov.URL != "" {
		cleanURL, uUser, uPass, hasUser, err := extractURLUserinfo(ov.URL)
		if err != nil {
			return err
		}
		res.URL = cleanURL
		res.CloudID = ""
		urlUser, urlPass, urlHasUser = uUser, uPass, hasUser
	}

	switch {
	case hasSigV4Flag:
		clearAuth(res)
		res.AWSSigV4 = true
		*missing = missingProfileEnv{}
	case hasAPIKeyFlag:
		clearAuth(res)
		res.APIKey = ov.APIKey
		*missing = missingProfileEnv{}
	case hasBearerFlag:
		clearAuth(res)
		res.Bearer = ov.Bearer
		*missing = missingProfileEnv{}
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
		if missing.kind != missingPassword || ov.PasswordSet || ov.Password != "" || urlHasUser || ((ov.UserSet || ov.User != "") && ov.User != prevUser) {
			*missing = missingProfileEnv{}
		}
	}
	if ov.AWSSigV4Set && !ov.AWSSigV4 {
		res.AWSSigV4 = false
	}

	return applyNonAuthFlagOverrides(res, ov)
}

func applyNonAuthFlagOverrides(res *Resolved, ov Overrides) error {
	if v := strings.TrimSpace(ov.AWSRegion); v != "" {
		res.AWSRegion = v
	}
	if v := strings.TrimSpace(ov.AWSService); v != "" {
		res.AWSService = v
	}
	if v := strings.TrimSpace(ov.AWSProfile); v != "" {
		res.AWSProfile = v
		res.AWSProfilePinned = true
	}
	if ov.CACert != "" {
		res.CACert = ov.CACert
	}
	if v := strings.TrimSpace(ov.Cert); v != "" {
		res.Cert = v
	}
	if v := strings.TrimSpace(ov.Key); v != "" {
		res.Key = v
	}
	if len(ov.Headers) > 0 {
		if res.Headers == nil {
			res.Headers = make(map[string]string, len(ov.Headers))
		}
		for _, line := range ov.Headers {
			name, val, err := ParseHeaderLine(line)
			if err != nil {
				return err
			}
			mergeHeaderCaseInsensitive(res.Headers, name, val)
		}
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

// InferAWSServiceAndRegion derives default AWS SigV4 service ("aoss" or "es") and
// extracts region from *.es.amazonaws.com / *.aoss.amazonaws.com(.cn) URLs.
func InferAWSServiceAndRegion(rawURL string) (service string, region string) {
	service = "es"
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return service, ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasSuffix(host, ".aoss.amazonaws.com") || strings.HasSuffix(host, ".aoss.amazonaws.com.cn") {
		service = "aoss"
	}
	for _, suffix := range []string{
		".es.amazonaws.com",
		".aoss.amazonaws.com",
		".es.amazonaws.com.cn",
		".aoss.amazonaws.com.cn",
	} {
		if strings.HasSuffix(host, suffix) {
			prefix := strings.TrimSuffix(host, suffix)
			if dot := strings.LastIndexByte(prefix, '.'); dot > 0 && dot < len(prefix)-1 {
				region = prefix[dot+1:]
			}
			break
		}
	}
	return service, region
}

// ResolveAWSTarget populates missing AWSService and AWSRegion on res when AWSSigV4 is active.
func ResolveAWSTarget(res *Resolved, env func(string) string) error {
	if env == nil {
		env = os.Getenv
	}
	inferredSvc, inferredReg := InferAWSServiceAndRegion(res.URL)
	if strings.TrimSpace(res.AWSService) == "" {
		res.AWSService = inferredSvc
	}
	if strings.TrimSpace(res.AWSRegion) == "" {
		res.AWSRegion = firstNonEmpty(env("ES9S_AWS_REGION"), env("AWS_REGION"), env("AWS_DEFAULT_REGION"))
	}
	if strings.TrimSpace(res.AWSRegion) == "" {
		res.AWSRegion = inferredReg
	}
	if strings.TrimSpace(res.AWSRegion) == "" {
		cfgPath := strings.TrimSpace(env("AWS_CONFIG_FILE"))
		if cfgPath == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				cfgPath = filepath.Join(home, ".aws", "config")
			}
		}
		profName := strings.TrimSpace(res.AWSProfile)
		if profName == "" {
			profName = strings.TrimSpace(env("AWS_PROFILE"))
		}
		if profName == "" {
			profName = "default"
		}
		if cfgPath != "" {
			res.AWSRegion = LookupAWSConfigRegion(cfgPath, profName)
		}
	}
	if strings.TrimSpace(res.AWSRegion) == "" {
		return exitcode.New(exitcode.BadRequest, "AWS SigV4 requires a region: specify --aws-region or set AWS_REGION", nil)
	}
	return nil
}

// LookupAWSConfigRegion reads the region setting for profileName from an ~/.aws/config INI file.
func LookupAWSConfigRegion(configPath, profileName string) string {
	data, err := readBoundedFile(configPath)
	if err != nil {
		return ""
	}
	if profileName == "" {
		profileName = "default"
	}
	inTarget := false
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inTarget = matchesAWSConfigSection(sec, profileName)
			continue
		}
		if !inTarget {
			continue
		}
		k, v, ok := splitINIKV(line)
		if ok && strings.EqualFold(k, "region") && v != "" {
			return v
		}
	}
	return ""
}

func matchesAWSConfigSection(sec, profileName string) bool {
	if sec == profileName {
		return true
	}
	fields := strings.Fields(sec)
	return len(fields) == 2 && fields[0] == "profile" && fields[1] == profileName
}

func splitINIKV(line string) (string, string, bool) {
	eq := strings.IndexByte(line, '=')
	col := strings.IndexByte(line, ':')
	sep := eq
	if sep < 0 || (col >= 0 && col < sep) {
		sep = col
	}
	if sep <= 0 {
		return "", "", false
	}
	k := strings.TrimSpace(line[:sep])
	v := strings.TrimSpace(line[sep+1:])
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return k, v, true
}

func clearAuth(res *Resolved) {
	res.User = ""
	res.Password = ""
	res.APIKey = ""
	res.Bearer = ""
	res.AWSSigV4 = false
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

// NormalizeAndValidateBaseURLPath normalizes a cluster base URL path and rejects
// control bytes, traversal segments, percent-encoded slashes, query/fragment/matrix
// delimiters, and '_'-prefixed Elasticsearch or OpenSearch endpoint segments.
func NormalizeAndValidateBaseURLPath(rawPath string) (string, error) {
	if rawPath == "" {
		return "", nil
	}
	if hasControlBytes(rawPath) {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains control characters", redact.SanitizeInline(rawPath)), nil)
	}
	if strings.ContainsAny(rawPath, "#;\\?") {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q must not contain '#', ';', '\\', or '?'", redact.SanitizeInline(rawPath)), nil)
	}

	parts := strings.Split(rawPath, "/")
	segs := make([]string, 0, len(parts))
	for _, rawSeg := range parts {
		if rawSeg == "" {
			continue
		}
		if rawSeg == "." || rawSeg == ".." {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains invalid path traversal segment", redact.SanitizeInline(rawPath)), nil)
		}
		unesc, err := url.PathUnescape(rawSeg)
		if err != nil {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains invalid percent-encoding", redact.SanitizeInline(rawPath)), nil)
		}
		if unesc == "" || unesc == "." || unesc == ".." {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains invalid path traversal segment", redact.SanitizeInline(rawPath)), nil)
		}
		if hasControlBytes(unesc) || strings.ContainsAny(unesc, "#;\\?/") {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q contains forbidden encoded characters", redact.SanitizeInline(rawPath)), nil)
		}
		if strings.HasPrefix(unesc, "_") {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("cluster base URL path %q cannot contain '_'-prefixed endpoint segment %q", redact.SanitizeInline(rawPath), redact.SanitizeInline(unesc)), nil)
		}
		segs = append(segs, unesc)
	}
	if len(segs) == 0 {
		return "", nil
	}
	return "/" + strings.Join(segs, "/"), nil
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
	rawURLPath := u.Path
	if u.RawPath != "" {
		rawURLPath = u.RawPath
	}
	cleanPath, err := NormalizeAndValidateBaseURLPath(rawURLPath)
	if err != nil {
		return err
	}
	u.Path = cleanPath
	u.RawPath = ""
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
