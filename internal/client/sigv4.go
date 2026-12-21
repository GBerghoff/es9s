package client

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

const (
	sigv4Algorithm                 = "AWS4-HMAC-SHA256"
	upperHexDigits                 = "0123456789ABCDEF"
	maxCredentialsFileBytes        = 4 << 20
	maxECSCredentialsResponseBytes = 1 << 20
	maxECSTokenFileBytes           = 64 << 10
)

var (
	errCredentialsFileTooLarge = errors.New("AWS credentials file exceeds 4 MiB limit")
	ecsRelativeMetadataHost    = "http://169.254.170.2"
)

// AWSCredentials holds resolved static or temporary AWS IAM credentials for SigV4 signing.
type AWSCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

func resolveAWSCredentials(cfg config.Resolved, env func(string) string) (AWSCredentials, error) {
	if env == nil {
		env = os.Getenv
	}

	credsPath := strings.TrimSpace(env("AWS_SHARED_CREDENTIALS_FILE"))
	if credsPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			credsPath = filepath.Join(home, ".aws", "credentials")
		}
	}

	profName := strings.TrimSpace(cfg.AWSProfile)
	if profName == "" {
		profName = strings.TrimSpace(env("AWS_PROFILE"))
	}
	if profName == "" {
		profName = "default"
	}

	if cfg.AWSProfilePinned {
		if credsPath == "" {
			return AWSCredentials{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("cannot resolve ~/.aws/credentials for pinned AWS profile %q", profName), nil)
		}
		creds, ok, err := loadAWSSharedCredentials(credsPath, profName)
		if err != nil {
			return AWSCredentials{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read AWS credentials file %s for profile %q", credsPath, profName), err)
		}
		if !ok {
			return AWSCredentials{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("AWS profile %q not found or incomplete in %s", profName, credsPath), nil)
		}
		return creds, nil
	}

	envAccess := strings.TrimSpace(env("AWS_ACCESS_KEY_ID"))
	envSecret := strings.TrimSpace(env("AWS_SECRET_ACCESS_KEY"))
	envToken := strings.TrimSpace(env("AWS_SESSION_TOKEN"))
	if envAccess != "" && envSecret != "" {
		return AWSCredentials{
			AccessKeyID:     envAccess,
			SecretAccessKey: envSecret,
			SessionToken:    envToken,
		}, nil
	}
	if (envAccess != "") != (envSecret != "") {
		return AWSCredentials{}, exitcode.New(exitcode.BadRequest, "incomplete AWS environment credentials: set both AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY", nil)
	}

	hasContainerCredEnv := strings.TrimSpace(env("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI")) != "" ||
		strings.TrimSpace(env("AWS_CONTAINER_CREDENTIALS_FULL_URI")) != ""
	explicitProfileOrFile := strings.TrimSpace(cfg.AWSProfile) != "" ||
		strings.TrimSpace(env("AWS_PROFILE")) != "" ||
		strings.TrimSpace(env("AWS_SHARED_CREDENTIALS_FILE")) != ""

	if hasContainerCredEnv && !explicitProfileOrFile {
		return resolveECSContainerCredentials(cfg, env)
	}

	if credsPath != "" {
		creds, ok, err := loadAWSSharedCredentials(credsPath, profName)
		if errors.Is(err, errCredentialsFileTooLarge) {
			return AWSCredentials{}, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read AWS credentials file %s", credsPath), err)
		}
		if err == nil && ok {
			return creds, nil
		}
	}

	if hasContainerCredEnv {
		return resolveECSContainerCredentials(cfg, env)
	}

	return AWSCredentials{}, exitcode.New(
		exitcode.BadRequest,
		fmt.Sprintf("AWS SigV4 credentials not found: set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY or configure [%s] in ~/.aws/credentials", profName),
		nil,
	)
}

func resolveECSContainerCredentials(cfg config.Resolved, env func(string) string) (AWSCredentials, error) {
	targetURL, err := resolveECSContainerCredentialsURL(env)
	if err != nil {
		return AWSCredentials{}, err
	}
	authHeader, err := resolveECSContainerAuthHeader(env)
	if err != nil {
		return AWSCredentials{}, err
	}

	timeout := 5 * time.Second
	if cfg.Timeout > 0 && cfg.Timeout < timeout {
		timeout = cfg.Timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(err.Error(), authHeader)))
		return AWSCredentials{}, exitcode.New(exitcode.BadRequest, "build ECS container credentials request", safeErr)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}

	hc := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: timeout,
			}).DialContext,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := hc.Do(req)
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(err.Error(), authHeader)))
		return AWSCredentials{}, exitcode.New(exitcode.Connection, "fetch AWS container credentials", safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxECSCredentialsResponseBytes+1))
	if err != nil {
		safeErr := errors.New(redact.SanitizeInline(redact.ScrubSecrets(err.Error(), authHeader)))
		return AWSCredentials{}, exitcode.New(exitcode.Connection, "read AWS container credentials response", safeErr)
	}
	if len(body) > maxECSCredentialsResponseBytes {
		return AWSCredentials{}, exitcode.New(exitcode.Connection, "AWS container credentials response exceeded 1 MiB limit", nil)
	}
	if resp.StatusCode != http.StatusOK {
		return AWSCredentials{}, exitcode.New(exitcode.Auth, fmt.Sprintf("AWS container credentials endpoint returned HTTP %d", resp.StatusCode), nil)
	}

	var payload struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return AWSCredentials{}, exitcode.New(exitcode.BadRequest, "decode AWS container credentials response", nil)
	}
	accessKey := strings.TrimSpace(payload.AccessKeyID)
	secretKey := strings.TrimSpace(payload.SecretAccessKey)
	if accessKey == "" || secretKey == "" {
		return AWSCredentials{}, exitcode.New(exitcode.BadRequest, "AWS container credentials response missing AccessKeyId or SecretAccessKey", nil)
	}
	return AWSCredentials{
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		SessionToken:    strings.TrimSpace(payload.Token),
	}, nil
}

func resolveECSContainerCredentialsURL(env func(string) string) (string, error) {
	if rel := strings.TrimSpace(env("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI")); rel != "" {
		if hasControlByte(rel) || !strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "//") || strings.ContainsAny(rel, "\\@") {
			return "", exitcode.New(exitcode.BadRequest, "invalid AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", nil)
		}
		return strings.TrimRight(ecsRelativeMetadataHost, "/") + rel, nil
	}

	full := strings.TrimSpace(env("AWS_CONTAINER_CREDENTIALS_FULL_URI"))
	if full == "" {
		return "", exitcode.New(exitcode.BadRequest, "missing AWS container credentials URI", nil)
	}
	if hasControlByte(full) {
		return "", exitcode.New(exitcode.BadRequest, "invalid AWS_CONTAINER_CREDENTIALS_FULL_URI: control characters not allowed", nil)
	}
	u, err := url.Parse(full)
	if err != nil || u.Host == "" || u.User != nil {
		return "", exitcode.New(exitcode.BadRequest, "invalid AWS_CONTAINER_CREDENTIALS_FULL_URI", nil)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", exitcode.New(exitcode.BadRequest, "invalid AWS_CONTAINER_CREDENTIALS_FULL_URI scheme: expected http or https", nil)
	}
	if !isAllowedECSFullURIHost(u.Hostname()) {
		return "", exitcode.New(
			exitcode.BadRequest,
			fmt.Sprintf("AWS_CONTAINER_CREDENTIALS_FULL_URI host %q is not allowed (must be loopback, 169.254.170.2, or 169.254.170.23)", redact.SanitizeInline(u.Hostname())),
			nil,
		)
	}
	return u.String(), nil
}

func isAllowedECSFullURIHost(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() ||
		ip.Equal(net.ParseIP("169.254.170.2")) ||
		ip.Equal(net.ParseIP("169.254.170.23")) ||
		ip.Equal(net.ParseIP("fd00:ec2::23"))
}

func resolveECSContainerAuthHeader(env func(string) string) (string, error) {
	if tokenFile := strings.TrimSpace(env("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE")); tokenFile != "" {
		f, err := os.Open(tokenFile)
		if err != nil {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("read AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE %s", redact.SanitizeInline(tokenFile)), err)
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, maxECSTokenFileBytes+1))
		if err != nil {
			return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("read AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE %s", redact.SanitizeInline(tokenFile)), err)
		}
		if len(data) > maxECSTokenFileBytes {
			return "", exitcode.New(exitcode.BadRequest, "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE exceeds 64 KiB limit", nil)
		}
		tok := strings.TrimRight(string(data), "\r\n")
		if tok == "" || hasControlByte(tok) {
			return "", exitcode.New(exitcode.BadRequest, "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE is empty or contains control characters", nil)
		}
		return tok, nil
	}
	if tok := strings.TrimSpace(env("AWS_CONTAINER_AUTHORIZATION_TOKEN")); tok != "" {
		if hasControlByte(tok) {
			return "", exitcode.New(exitcode.BadRequest, "AWS_CONTAINER_AUTHORIZATION_TOKEN contains control characters", nil)
		}
		return tok, nil
	}
	return "", nil
}

func loadAWSSharedCredentials(path, profileName string) (AWSCredentials, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return AWSCredentials{}, false, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxCredentialsFileBytes+1))
	if err != nil {
		return AWSCredentials{}, false, err
	}
	if len(data) > maxCredentialsFileBytes {
		return AWSCredentials{}, false, errCredentialsFileTooLarge
	}
	if profileName == "" {
		profileName = "default"
	}

	var creds AWSCredentials
	foundSection := false
	inTarget := false

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inTarget = matchesCredentialSection(sec, profileName)
			if inTarget {
				foundSection = true
			}
			continue
		}
		if !inTarget {
			continue
		}
		k, v, ok := parseCredINILine(line)
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "aws_access_key_id":
			creds.AccessKeyID = v
		case "aws_secret_access_key":
			creds.SecretAccessKey = v
		case "aws_session_token":
			creds.SessionToken = v
		case "aws_security_token":
			if creds.SessionToken == "" {
				creds.SessionToken = v
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return AWSCredentials{}, false, err
	}
	if !foundSection || creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return AWSCredentials{}, false, nil
	}
	return creds, true, nil
}

func matchesCredentialSection(sec, profileName string) bool {
	if sec == profileName {
		return true
	}
	fields := strings.Fields(sec)
	return len(fields) == 2 && fields[0] == "profile" && fields[1] == profileName
}

func parseCredINILine(line string) (string, string, bool) {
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

// signRequestSigV4 signs req in place using AWS Signature Version 4 (AWS4-HMAC-SHA256).
func signRequestSigV4(req *http.Request, body []byte, creds AWSCredentials, region, service string, now time.Time) {
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")
	payloadHash := sha256Hex(body)

	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	} else {
		req.Header.Del("X-Amz-Security-Token")
	}

	host := canonicalSigV4Host(req)
	req.Host = host

	canonicalHeaders, signedHeaders := canonicalSigV4Headers(req, host)
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	var rawQuery string
	if req.URL != nil {
		rawQuery = req.URL.RawQuery
	}

	canonicalReq := method + "\n" +
		canonicalSigV4URIForService(req.URL, service) + "\n" +
		canonicalSigV4Query(rawQuery) + "\n" +
		canonicalHeaders + "\n" +
		signedHeaders + "\n" +
		payloadHash

	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := sigv4Algorithm + "\n" +
		amzDate + "\n" +
		scope + "\n" +
		sha256Hex([]byte(canonicalReq))

	signingKey := deriveSigV4SigningKey(creds.SecretAccessKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	req.Header.Set(
		"Authorization",
		fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s", sigv4Algorithm, creds.AccessKeyID, scope, signedHeaders, signature),
	)
}

func canonicalSigV4Host(req *http.Request) string {
	host := strings.TrimSpace(req.Host)
	if host == "" && req.URL != nil {
		host = strings.TrimSpace(req.URL.Host)
	}
	if req.URL != nil {
		if h, p, err := net.SplitHostPort(host); err == nil {
			if (strings.EqualFold(req.URL.Scheme, "https") && p == "443") ||
				(strings.EqualFold(req.URL.Scheme, "http") && p == "80") {
				if strings.Contains(h, ":") {
					host = "[" + h + "]"
				} else {
					host = h
				}
			}
		}
	}
	return strings.ToLower(host)
}

func canonicalSigV4URI(u *url.URL) string {
	return canonicalSigV4URIForService(u, "es")
}

func canonicalSigV4URIForService(u *url.URL, service string) string {
	if u == nil {
		return "/"
	}
	escaped := u.EscapedPath()
	if escaped == "" || escaped == "/" {
		return "/"
	}
	singleEncode := strings.EqualFold(strings.TrimSpace(service), "s3")
	hasTrailingSlash := strings.HasSuffix(escaped, "/")
	rawSegs := strings.Split(escaped, "/")
	stack := make([]string, 0, len(rawSegs))
	endedWithDot := false
	for _, seg := range rawSegs {
		switch seg {
		case "":
			continue
		case ".":
			endedWithDot = true
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			endedWithDot = true
		default:
			stack = append(stack, seg)
			endedWithDot = false
		}
	}
	if len(stack) == 0 {
		return "/"
	}
	encoded := make([]string, len(stack))
	for i, seg := range stack {
		if singleEncode {
			unesc, err := url.PathUnescape(seg)
			if err != nil {
				unesc = seg
			}
			encoded[i] = rfc3986Encode(unesc)
		} else {
			encoded[i] = rfc3986Encode(seg)
		}
	}
	res := "/" + strings.Join(encoded, "/")
	if hasTrailingSlash || endedWithDot {
		res += "/"
	}
	return res
}

type sigv4QueryKV struct {
	k string
	v string
}

func canonicalSigV4Query(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	kvs := make([]sigv4QueryKV, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		rawK, rawV, _ := strings.Cut(part, "=")
		unescK, err := url.QueryUnescape(rawK)
		if err != nil {
			unescK = rawK
		}
		unescV, err := url.QueryUnescape(rawV)
		if err != nil {
			unescV = rawV
		}
		kvs = append(kvs, sigv4QueryKV{
			k: rfc3986Encode(unescK),
			v: rfc3986Encode(unescV),
		})
	}
	sort.Slice(kvs, func(i, j int) bool {
		if kvs[i].k != kvs[j].k {
			return kvs[i].k < kvs[j].k
		}
		return kvs[i].v < kvs[j].v
	})
	out := make([]string, len(kvs))
	for i, kv := range kvs {
		out[i] = kv.k + "=" + kv.v
	}
	return strings.Join(out, "&")
}

func canonicalSigV4Headers(req *http.Request, host string) (string, string) {
	hdrMap := make(map[string][]string, 4)
	hdrMap["host"] = []string{collapseHeaderSpaces(host)}

	for k, vals := range req.Header {
		lk := strings.ToLower(strings.TrimSpace(k))
		if !strings.HasPrefix(lk, "x-amz-") {
			continue
		}
		cleaned := make([]string, 0, len(vals))
		for _, v := range vals {
			cleaned = append(cleaned, collapseHeaderSpaces(v))
		}
		hdrMap[lk] = append(hdrMap[lk], cleaned...)
	}

	names := make([]string, 0, len(hdrMap))
	for k := range hdrMap {
		names = append(names, k)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(strings.Join(hdrMap[name], ","))
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(names, ";")
}

func collapseHeaderSpaces(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.ContainsAny(trimmed, " \t") {
		return trimmed
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	inSpace := false
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ' ' || trimmed[i] == '\t' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteByte(trimmed[i])
	}
	return b.String()
}

func rfc3986Encode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHexDigits[c>>4])
			b.WriteByte(upperHexDigits[c&0x0f])
		}
	}
	return b.String()
}

func deriveSigV4SigningKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
