package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

const (
	maxResponseBytes         = 32 << 20   // 32 MiB safety cap per API call
	maxResponsePreallocBytes = 256 * 1024 // cap untrusted Content-Length pre-allocation
)

// Client communicates with Elasticsearch and OpenSearch clusters via raw JSON HTTP.
type Client struct {
	baseURL           *url.URL
	basePath          string
	cfg               config.Resolved
	awsCreds          *AWSCredentials
	nowFunc           func() time.Time
	httpClient        *http.Client
	secretReplacer    *strings.Replacer
	secretValues      []string
	scrubReady        bool
	useClusterManager atomic.Bool
}

// New constructs a Client from resolved configuration using os.Getenv for AWS SigV4 credential lookups.
// TLS CA certificates are read when the scheme is https and Insecure is false;
// mTLS client certificates are loaded whenever scheme is https.
func New(cfg config.Resolved) (*Client, error) {
	return NewWithEnv(cfg, os.Getenv)
}

// NewWithEnv constructs a Client using a custom environment lookup function for AWS SigV4 resolution.
func NewWithEnv(cfg config.Resolved, env func(string) string) (*Client, error) {
	if env == nil {
		env = os.Getenv
	}
	if cfg.URL == "" {
		cfg.URL = config.DefaultURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = config.DefaultTimeout
	}
	if (strings.TrimSpace(cfg.Cert) != "") != (strings.TrimSpace(cfg.Key) != "") {
		return nil, exitcode.New(exitcode.BadRequest, "mTLS requires both --cert and --key to be set", nil)
	}
	for k, v := range cfg.Headers {
		if err := config.ValidateHeader(strings.TrimSpace(k), strings.TrimSpace(v)); err != nil {
			return nil, err
		}
	}

	u, basePath, err := parseAndValidateBaseURL(&cfg)
	if err != nil {
		return nil, err
	}

	var awsCreds *AWSCredentials
	if cfg.AWSSigV4 {
		if err := config.ResolveAWSTarget(&cfg, env); err != nil {
			return nil, err
		}
		creds, cerr := resolveAWSCredentials(cfg, env)
		if cerr != nil {
			return nil, cerr
		}
		awsCreds = &creds
	}

	tr, err := buildHTTPTransport(u.Scheme, cfg)
	if err != nil {
		return nil, err
	}

	httpClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	secretRepl, secretVals := buildClientSecretReplacer(cfg, awsCreds)
	return &Client{
		baseURL:        u,
		basePath:       basePath,
		cfg:            cfg,
		awsCreds:       awsCreds,
		httpClient:     httpClient,
		secretReplacer: secretRepl,
		secretValues:   secretVals,
		scrubReady:     true,
	}, nil
}

func parseAndValidateBaseURL(cfg *config.Resolved) (*url.URL, string, error) {
	trimmedURL := strings.TrimSpace(cfg.URL)
	if strings.ContainsAny(trimmedURL, "?#") {
		return nil, "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid cluster URL %q: query parameters and # fragments are not allowed", redact.URL(trimmedURL)), nil)
	}

	u, err := url.Parse(strings.TrimRight(trimmedURL, "/"))
	if err != nil {
		inner := err
		var ue *url.Error
		if errors.As(err, &ue) && ue.Err != nil {
			inner = ue.Err
		}
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(inner.Error(), cfg.Password, cfg.APIKey, cfg.Bearer)))
		return nil, "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid cluster URL %q", redact.URL(cfg.URL)), safeErr)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("unsupported cluster URL scheme %q (expected http or https)", redact.SanitizeInline(u.Scheme)), nil)
	}
	if u.Host == "" {
		return nil, "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid cluster URL %q: missing host", redact.SanitizeInline(redact.URL(trimmedURL))), nil)
	}

	rawURLPath := u.Path
	if u.RawPath != "" {
		rawURLPath = u.RawPath
	}
	cleanBasePath, err := config.NormalizeAndValidateBaseURLPath(rawURLPath)
	if err != nil {
		return nil, "", err
	}
	u.Path = cleanBasePath
	u.RawPath = ""
	return u, cleanBasePath, nil
}

func buildHTTPTransport(scheme string, cfg config.Resolved) (*http.Transport, error) {
	dialer := &net.Dialer{
		Timeout:   min(5*time.Second, cfg.Timeout),
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if strings.EqualFold(scheme, "https") {
		//nolint:gosec // InsecureSkipVerify is explicitly controlled by user flag --insecure / ES_INSECURE.
		tlsCfg := &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: cfg.Insecure,
		}
		if cfg.CACert != "" && !cfg.Insecure {
			pemBytes, rerr := os.ReadFile(cfg.CACert)
			if rerr != nil {
				return nil, exitcode.New(exitcode.Connection, fmt.Sprintf("load CA cert %s", cfg.CACert), rerr)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, exitcode.New(exitcode.Connection, fmt.Sprintf("parse CA cert %s: no valid PEM certificates found", cfg.CACert), nil)
			}
			tlsCfg.RootCAs = pool
		}
		if strings.TrimSpace(cfg.Cert) != "" && strings.TrimSpace(cfg.Key) != "" {
			pair, kerr := tls.LoadX509KeyPair(strings.TrimSpace(cfg.Cert), strings.TrimSpace(cfg.Key))
			if kerr != nil {
				return nil, exitcode.New(exitcode.Connection, fmt.Sprintf("load client certificate (%s, %s)", cfg.Cert, cfg.Key), kerr)
			}
			tlsCfg.Certificates = []tls.Certificate{pair}
		}
		tr.TLSClientConfig = tlsCfg
	}
	return tr, nil
}

// Close releases idle HTTP keep-alive connections held by this client.
func (c *Client) Close() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// Config returns a redacted summary of the client's connection settings.
func (c *Client) Config() config.Resolved {
	return c.cfg.RedactedSummary()
}

// AllowWrite reports whether mutating requests are enabled on this client.
func (c *Client) AllowWrite() bool {
	return c.cfg.AllowWrite
}

// Timeout returns the configured HTTP request timeout.
func (c *Client) Timeout() time.Duration {
	return c.cfg.Timeout
}

func (c *Client) hasConfiguredAuth() bool {
	if c.cfg.AWSSigV4 || c.cfg.APIKey != "" || c.cfg.Bearer != "" || c.cfg.User != "" || c.cfg.Password != "" {
		return true
	}
	for k := range c.cfg.Headers {
		if strings.EqualFold(strings.TrimSpace(k), "Authorization") {
			return true
		}
	}
	return false
}

func (c *Client) buildURL(rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if fIdx := strings.IndexByte(p, '#'); fIdx >= 0 {
		p = p[:fIdx]
	}
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}

	pathPart := p
	rawQuery := ""
	if qIdx := strings.IndexByte(p, '?'); qIdx >= 0 {
		pathPart = p[:qIdx]
		rawQuery = p[qIdx+1:]
	}

	basePath := strings.TrimRight(c.baseURL.Path, "/")
	fullPath := basePath + pathPart
	segs := strings.Split(fullPath, "/")
	decodedSegs := make([]string, len(segs))
	rawSegs := make([]string, len(segs))
	rawValid := true
	escReplacer := strings.NewReplacer("%2A", "*", "%2C", ",")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil {
			rawValid = false
			break
		}
		decodedSegs[i] = unesc
		rawSegs[i] = escReplacer.Replace(url.PathEscape(unesc))
	}

	u := *c.baseURL
	if rawValid {
		u.Path = strings.Join(decodedSegs, "/")
		u.RawPath = strings.Join(rawSegs, "/")
	} else {
		u.Path = fullPath
		u.RawPath = ""
	}
	u.RawQuery = rawQuery
	return u.String()
}

func (c *Client) applyCustomHeaders(req *http.Request) {
	for k, v := range c.cfg.Headers {
		name := strings.TrimSpace(k)
		if name == "" || strings.EqualFold(name, "Host") {
			continue
		}
		req.Header.Set(name, strings.TrimSpace(v))
	}
}

func (c *Client) applyAuth(req *http.Request, body []byte) {
	switch {
	case c.cfg.AWSSigV4 && c.awsCreds != nil:
		now := time.Now()
		if c.nowFunc != nil {
			now = c.nowFunc()
		}
		signRequestSigV4(req, body, *c.awsCreds, c.cfg.AWSRegion, c.cfg.AWSService, now)
	case c.cfg.APIKey != "":
		key := strings.TrimSpace(c.cfg.APIKey)
		if strings.Contains(key, ":") {
			key = base64.StdEncoding.EncodeToString([]byte(key))
		}
		req.Header.Set("Authorization", "ApiKey "+key)
	case c.cfg.Bearer != "":
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.cfg.Bearer))
	case c.cfg.User != "" || c.cfg.Password != "":
		req.SetBasicAuth(c.cfg.User, c.cfg.Password)
	}
}

// Scrub redacts any configured password, API key, bearer token, AWS secret/token,
// custom header value, or secret pattern from s.
func (c *Client) Scrub(s string) string {
	return c.scrub(s)
}

func buildClientSecretReplacer(cfg config.Resolved, awsCreds *AWSCredentials) (*strings.Replacer, []string) {
	candidates := make([]string, 0, 9+len(cfg.Headers)*2)
	candidates = append(candidates, cfg.Password, cfg.APIKey, cfg.Bearer)
	if trimmedKey := strings.TrimSpace(cfg.APIKey); trimmedKey != "" {
		candidates = append(candidates, trimmedKey)
		if strings.Contains(trimmedKey, ":") {
			candidates = append(candidates, base64.StdEncoding.EncodeToString([]byte(trimmedKey)))
		}
	}
	if trimmedBearer := strings.TrimSpace(cfg.Bearer); trimmedBearer != "" {
		candidates = append(candidates, trimmedBearer)
	}
	if cfg.User != "" || cfg.Password != "" {
		candidates = append(candidates, base64.StdEncoding.EncodeToString([]byte(cfg.User+":"+cfg.Password)))
	}
	if awsCreds != nil {
		candidates = append(candidates, awsCreds.SecretAccessKey, awsCreds.SessionToken)
	}
	for hk, hv := range cfg.Headers {
		if redact.IsSensitiveHeader(hk) {
			candidates = append(candidates, hv, strings.TrimSpace(hv))
		}
	}

	seen := make(map[string]struct{}, len(candidates))
	unique := make([]string, 0, len(candidates))
	for _, sec := range candidates {
		if len(sec) < 4 {
			continue
		}
		if _, dup := seen[sec]; dup {
			continue
		}
		seen[sec] = struct{}{}
		unique = append(unique, sec)
	}
	if len(unique) == 0 {
		return nil, nil
	}
	sort.Slice(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) > len(unique[j])
		}
		return unique[i] < unique[j]
	})
	pairs := make([]string, 0, len(unique)*2)
	for _, sec := range unique {
		pairs = append(pairs, sec, redact.RedactedValue)
	}
	return strings.NewReplacer(pairs...), unique
}

func (c *Client) clientSecretReplacerAndValues() (*strings.Replacer, []string) {
	if c == nil {
		return nil, nil
	}
	if c.scrubReady {
		return c.secretReplacer, c.secretValues
	}
	return buildClientSecretReplacer(c.cfg, c.awsCreds)
}

func (c *Client) containsAnyClientSecret(s string) bool {
	_, vals := c.clientSecretReplacerAndValues()
	for _, sec := range vals {
		if strings.Contains(s, sec) {
			return true
		}
	}
	return false
}

func (c *Client) scrubClientSecretsOnly(s string) string {
	if s == "" {
		return ""
	}
	repl, vals := c.clientSecretReplacerAndValues()
	if repl == nil {
		return s
	}
	for _, sec := range vals {
		if strings.Contains(s, sec) {
			return repl.Replace(s)
		}
	}
	return s
}

func (c *Client) scrub(s string) string {
	if s == "" {
		return ""
	}
	out := redact.ScrubSecrets(s)
	return c.scrubClientSecretsOnly(out)
}

func (c *Client) scrubResponseJSONValues(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	if !redact.MightContainSecret(string(raw)) && !c.containsAnyClientSecret(string(raw)) {
		return raw
	}
	if out, ok := redact.ScrubJSONValues(raw, c.scrub); ok {
		return out
	}
	return raw
}

func readBoundedResponseBody(body io.Reader, contentLength int64) ([]byte, error) {
	limited := io.LimitReader(body, maxResponseBytes+1)
	if contentLength > 0 {
		prealloc := min(contentLength, maxResponsePreallocBytes)
		var buf bytes.Buffer
		buf.Grow(int(prealloc) + bytes.MinRead)
		if _, err := buf.ReadFrom(limited); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return io.ReadAll(limited)
}

func (c *Client) doHTTP(ctx context.Context, method, rawPath string, body []byte) (int, http.Header, []byte, int64, error) {
	return c.doHTTPWithAccept(ctx, method, rawPath, body, "application/json")
}

func countBaseSegments(basePath string) int {
	cnt := 0
	for _, s := range strings.Split(basePath, "/") {
		if s != "" {
			cnt++
		}
	}
	return cnt
}

func isSingleUnderscoreEndpoint(rawPath string) bool {
	segs, ok := parsePathOnlySegments(rawPath)
	return ok && len(segs) == 1 && strings.HasPrefix(segs[0], "_")
}

func (c *Client) doHTTPWithAccept(ctx context.Context, method, rawPath string, body []byte, accept string) (int, http.Header, []byte, int64, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if err := CheckWriteGuardWithBody(m, rawPath, body, c.cfg.AllowWrite); err != nil {
		return 0, nil, nil, 0, err
	}

	safeM := redact.SanitizeInline(m)
	safePath := redact.SanitizeInline(c.scrub(redact.URL(rawPath)))
	basePath := c.basePath
	if basePath == "" && c.baseURL != nil {
		basePath = strings.TrimRight(c.baseURL.Path, "/")
	}
	if !c.cfg.AllowWrite && basePath != "" && m == "POST" && countBaseSegments(basePath) >= 2 && isSingleUnderscoreEndpoint(rawPath) {
		return 0, nil, nil, 0, exitcode.New(
			exitcode.BadRequest,
			fmt.Sprintf("read-only mode blocked %s %s with multi-segment base URL path %q (pass --allow-write to allow mutations)", safeM, safePath, redact.SanitizeInline(basePath)),
			nil,
		)
	}
	targetURL := c.buildURL(rawPath)

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, m, targetURL, bodyReader)
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(c.scrub(err.Error())))
		return 0, nil, nil, 0, exitcode.New(exitcode.BadRequest, fmt.Sprintf("build %s request for %s", safeM, safePath), safeErr)
	}

	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "es9s")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	c.applyCustomHeaders(req)
	c.applyAuth(req, body)

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		errText := redact.SanitizeInline(c.scrub(err.Error()))
		if hint := connectionErrorHint(errText); hint != "" {
			errText += " " + hint
		}
		return 0, nil, nil, durMs, exitcode.New(exitcode.Connection, fmt.Sprintf("%s %s failed", safeM, safePath), errors.New(errText))
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := readBoundedResponseBody(resp.Body, resp.ContentLength)
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(c.scrub(err.Error())))
		return resp.StatusCode, redact.Headers(resp.Header), nil, durMs, exitcode.New(exitcode.Connection, fmt.Sprintf("read response for %s %s", safeM, safePath), safeErr)
	}
	if len(respBytes) > maxResponseBytes {
		return resp.StatusCode, redact.Headers(resp.Header), nil, durMs, exitcode.New(
			exitcode.Connection,
			fmt.Sprintf("response for %s %s exceeded %d MiB limit; narrow your query or pattern", safeM, safePath, maxResponseBytes>>20),
			nil,
		)
	}
	return resp.StatusCode, redact.Headers(resp.Header), respBytes, durMs, nil
}

func connectionErrorHint(errText string) string {
	lower := strings.ToLower(errText)
	switch {
	case strings.Contains(lower, "x509:") || strings.Contains(lower, "unknown authority"):
		return "(hint: pass --cacert <pem> or --insecure)"
	case strings.Contains(lower, `\x15\x03`) || strings.Contains(lower, "http response to https client") || strings.Contains(lower, "malformed http response"):
		return "(hint: check http:// vs https:// in --url)"
	default:
		return ""
	}
}

// Do executes an HTTP request and maps non-2xx responses to exit-code-backed CodedErrors.
func (c *Client) Do(ctx context.Context, method, rawPath string, body []byte) (int, []byte, error) {
	status, _, respBytes, _, err := c.doHTTP(ctx, method, rawPath, body)
	if err != nil {
		return status, respBytes, err
	}
	if err := c.mapHTTPError(status, respBytes, rawPath); err != nil {
		return status, respBytes, err
	}
	return status, respBytes, nil
}

// IsHTTPForbidden reports whether err represents an HTTP 403 Forbidden response.
func IsHTTPForbidden(err error) bool {
	return err != nil && exitcode.CodeOf(err) == exitcode.Auth && strings.Contains(err.Error(), "(HTTP 403)")
}

func (c *Client) mapHTTPError(status int, body []byte, rawPath string) error {
	if status >= 200 && status < 300 {
		return nil
	}
	safePath := redact.SanitizeInline(c.scrub(redact.URL(rawPath)))
	reason := redact.SanitizeInline(c.scrub(extractErrorReason(body)))
	suffix := ""
	if reason != "" {
		suffix = ": " + reason
	}

	switch {
	case status >= 300 && status < 400:
		return exitcode.New(exitcode.Connection, fmt.Sprintf("%s returned redirect HTTP %d (redirects are disabled)", safePath, status), nil)
	case status == http.StatusUnauthorized:
		hint := ""
		if !c.hasConfiguredAuth() {
			hint = " (hint: pass -u/-p, --api-key, --bearer, --aws-sigv4, or -P <profile>)"
		}
		return exitcode.New(exitcode.Auth, fmt.Sprintf("authentication failed on %s (HTTP %d)%s%s", safePath, status, suffix, hint), nil)
	case status == http.StatusForbidden:
		return exitcode.New(exitcode.Auth, fmt.Sprintf("authorization failed on %s (HTTP %d)%s", safePath, status, suffix), nil)
	case status >= 400 && status < 500:
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("request %s failed (HTTP %d)%s", safePath, status, suffix), nil)
	default:
		return exitcode.New(exitcode.Critical, fmt.Sprintf("cluster error on %s (HTTP %d)%s", safePath, status, suffix), nil)
	}
}

func extractErrorReason(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var payload struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &payload); err == nil {
		if payload.Error != nil {
			if msg := formatErrorField(payload.Error); msg != "" {
				return msg
			}
		}
		if strings.TrimSpace(payload.Message) != "" {
			return strings.TrimSpace(payload.Message)
		}
	}
	if len(trimmed) <= 160 && trimmed[0] != '<' && !bytes.ContainsAny(trimmed, "\r\n") {
		return string(trimmed)
	}
	return ""
}

func formatErrorField(errVal any) string {
	switch v := errVal.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		reason, _ := v["reason"].(string)
		details, _ := v["details"].(string)
		reason = strings.TrimSpace(reason)
		details = strings.TrimSpace(details)
		if reason != "" && details != "" && !strings.Contains(reason, details) {
			return reason + " (" + details + ")"
		}
		if reason != "" {
			return reason
		}
		if details != "" {
			return details
		}
		if typ, ok := v["type"].(string); ok && strings.TrimSpace(typ) != "" {
			return strings.TrimSpace(typ)
		}
	}
	return ""
}
