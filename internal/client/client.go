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
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

const maxResponseBytes = 32 << 20 // 32 MiB safety cap per API call

// Client communicates with Elasticsearch and OpenSearch clusters via raw JSON HTTP.
type Client struct {
	baseURL           *url.URL
	cfg               config.Resolved
	httpClient        *http.Client
	useClusterManager atomic.Bool
}

// New constructs a Client from resolved configuration.
// TLS certificates are only read when the scheme is https and Insecure is false.
func New(cfg config.Resolved) (*Client, error) {
	if cfg.URL == "" {
		cfg.URL = config.DefaultURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = config.DefaultTimeout
	}

	u, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(err.Error(), cfg.Password, cfg.APIKey, cfg.Bearer)))
		return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid cluster URL %q", redact.URL(cfg.URL)), safeErr)
	}

	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if strings.EqualFold(u.Scheme, "https") {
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
		tr.TLSClientConfig = tlsCfg
	}

	httpClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &Client{
		baseURL:    u,
		cfg:        cfg,
		httpClient: httpClient,
	}, nil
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

func (c *Client) buildURL(rawPath string) string {
	p := strings.TrimSpace(rawPath)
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
	if fIdx := strings.IndexByte(rawQuery, '#'); fIdx >= 0 {
		rawQuery = rawQuery[:fIdx]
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

func (c *Client) applyAuth(req *http.Request) {
	switch {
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

func (c *Client) scrub(s string) string {
	if c == nil {
		return redact.ScrubSecrets(s)
	}
	secrets := make([]string, 0, 7)
	secrets = append(secrets, c.cfg.Password, c.cfg.APIKey, c.cfg.Bearer)
	if trimmedKey := strings.TrimSpace(c.cfg.APIKey); trimmedKey != "" {
		secrets = append(secrets, trimmedKey)
		if strings.Contains(trimmedKey, ":") {
			secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(trimmedKey)))
		}
	}
	if trimmedBearer := strings.TrimSpace(c.cfg.Bearer); trimmedBearer != "" {
		secrets = append(secrets, trimmedBearer)
	}
	if c.cfg.User != "" || c.cfg.Password != "" {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(c.cfg.User+":"+c.cfg.Password)))
	}
	return redact.ScrubSecrets(s, secrets...)
}

func (c *Client) doHTTP(ctx context.Context, method, rawPath string, body []byte) (int, http.Header, []byte, int64, error) {
	return c.doHTTPWithAccept(ctx, method, rawPath, body, "application/json")
}

func (c *Client) doHTTPWithAccept(ctx context.Context, method, rawPath string, body []byte, accept string) (int, http.Header, []byte, int64, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if err := CheckWriteGuard(m, rawPath, c.cfg.AllowWrite); err != nil {
		return 0, nil, nil, 0, err
	}

	safeM := redact.SanitizeInline(m)
	safePath := redact.SanitizeInline(c.scrub(redact.URL(rawPath)))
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
	c.applyAuth(req)

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(c.scrub(err.Error())))
		return 0, nil, nil, durMs, exitcode.New(exitcode.Connection, fmt.Sprintf("%s %s failed", safeM, safePath), safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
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
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return exitcode.New(exitcode.Auth, fmt.Sprintf("authentication/authorization failed on %s (HTTP %d)%s", safePath, status, suffix), nil)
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
		Error any `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &payload); err == nil && payload.Error != nil {
		switch v := payload.Error.(type) {
		case string:
			return strings.TrimSpace(v)
		case map[string]any:
			if reason, ok := v["reason"].(string); ok && reason != "" {
				return strings.TrimSpace(reason)
			}
			if typ, ok := v["type"].(string); ok && typ != "" {
				return strings.TrimSpace(typ)
			}
		}
	}
	return ""
}
