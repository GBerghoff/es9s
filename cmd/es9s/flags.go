package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

const maxStdinBodyBytes = 4 << 20 // 4 MiB limit for -d - / -d @-

type cliRuntime struct {
	stdin  io.Reader
	stdout io.Writer
	out    io.Writer
	stderr io.Writer
	env    func(string) string
	isTTY  func(any) bool

	url           string
	cloudID       string
	user          string
	password      string
	passwordStdin bool
	apiKey        string
	apiKeyStdin   bool
	bearer        string
	bearerStdin   bool
	awsSigV4      bool
	awsRegion     string
	awsService    string
	awsProfile    string
	cacert        string
	cert          string
	key           string
	headers       []string
	insecure      bool
	timeout       string
	profile       string
	configPath    string
	jsonFlag      bool
	textFlag      bool
	shortFlag     bool
	compactFlag   bool
	allowWrite    bool
	noColor       bool
	darkBgCached  bool
	darkBgVal     bool
}

func defaultRuntime() *cliRuntime {
	return &cliRuntime{
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		env:    os.Getenv,
		isTTY:  isTerminal,
	}
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	if !ok || f == nil {
		return false
	}
	return term.IsTerminal(f.Fd())
}

func (rt *cliRuntime) registerFlags(cmd *cobra.Command) {
	pf := cmd.PersistentFlags()
	pf.StringVar(&rt.url, "url", "", "Cluster base URL (overrides ES9S_URL/ES_URL/ELASTICSEARCH_URL/OPENSEARCH_URL)")
	pf.StringVar(&rt.cloudID, "cloud-id", "", "Elastic Cloud ID (<name>:<base64>, overrides ES9S_CLOUD_ID/ELASTIC_CLOUD_ID)")
	pf.StringVarP(&rt.user, "user", "u", "", "Basic auth username")
	pf.StringVarP(&rt.password, "password", "p", "", "Basic auth password")
	pf.BoolVar(&rt.passwordStdin, "password-stdin", false, "Read basic auth password from stdin (cannot combine with '-' stdin query/body)")
	pf.StringVar(&rt.apiKey, "api-key", "", "API key (id:api_key or base64)")
	pf.BoolVar(&rt.apiKeyStdin, "api-key-stdin", false, "Read API key from stdin (cannot combine with '-' stdin query/body)")
	pf.StringVar(&rt.bearer, "bearer", "", "Bearer token")
	pf.BoolVar(&rt.bearerStdin, "bearer-stdin", false, "Read bearer token from stdin (cannot combine with '-' stdin query/body)")
	pf.BoolVar(&rt.awsSigV4, "aws-sigv4", false, "Sign requests with AWS Signature Version 4 (es or aoss)")
	pf.StringVar(&rt.awsRegion, "aws-region", "", "AWS region for SigV4 signing (auto-detected from *.amazonaws.com URLs)")
	pf.StringVar(&rt.awsService, "aws-service", "", "AWS service for SigV4 signing (defaults to aoss or es)")
	pf.StringVar(&rt.awsProfile, "aws-profile", "", "AWS shared credentials profile name")
	pf.StringVar(&rt.cacert, "cacert", "", "Path to CA certificate PEM file")
	pf.StringVar(&rt.cert, "cert", "", "Path to client certificate PEM file for mTLS")
	pf.StringVar(&rt.key, "key", "", "Path to client private key PEM file for mTLS")
	pf.StringArrayVarP(&rt.headers, "header", "H", nil, "Custom HTTP header 'Name: Value' (repeatable)")
	pf.BoolVarP(&rt.insecure, "insecure", "k", false, "Skip TLS certificate verification")
	pf.StringVar(&rt.timeout, "timeout", "", "HTTP request timeout (e.g. 15s)")
	pf.StringVarP(&rt.profile, "profile", "P", "", "Profile name from config file (overrides ES9S_PROFILE)")
	pf.StringVar(&rt.configPath, "config", "", "Path to config file (defaults to ~/.config/es9s/config.yaml)")
	pf.BoolVar(&rt.jsonFlag, "json", false, "Emit machine-readable JSON output (default when piped)")
	pf.BoolVar(&rt.textFlag, "text", false, "Force human-readable text output even when piped")
	pf.BoolVarP(&rt.shortFlag, "short", "s", false, "Print a compact summary (overrides piped JSON auto-switch)")
	pf.BoolVarP(&rt.compactFlag, "compact", "c", false, "Emit compact single-line JSON")
	pf.BoolVar(&rt.allowWrite, "allow-write", false, "Allow mutating PUT/POST/DELETE/PATCH requests")
	pf.BoolVar(&rt.noColor, "no-color", false, "Disable ANSI terminal colors")
}

func (rt *cliRuntime) stdinSecretFlagCount() int {
	n := 0
	if rt.passwordStdin {
		n++
	}
	if rt.apiKeyStdin {
		n++
	}
	if rt.bearerStdin {
		n++
	}
	return n
}

func (rt *cliRuntime) validateOutputFlags() error {
	if rt.jsonFlag && (rt.shortFlag || rt.textFlag) {
		return exitcode.New(exitcode.BadRequest, "--json cannot be combined with --short or --text", nil)
	}
	if rt.compactFlag && (rt.shortFlag || rt.textFlag) {
		return exitcode.New(exitcode.BadRequest, "--compact cannot be combined with --short or --text", nil)
	}
	if rt.shortFlag && rt.textFlag {
		return exitcode.New(exitcode.BadRequest, "--short cannot be combined with --text", nil)
	}
	if rt.stdinSecretFlagCount() > 1 {
		return exitcode.New(exitcode.BadRequest, "specify at most one of --password-stdin, --api-key-stdin, or --bearer-stdin", nil)
	}
	return nil
}

func (rt *cliRuntime) useJSON() bool {
	if rt.jsonFlag || rt.compactFlag {
		return true
	}
	if rt.textFlag || rt.shortFlag {
		return false
	}
	return !rt.isTTY(rt.stdout)
}

func (rt *cliRuntime) output() io.Writer {
	if rt.out != nil {
		return rt.out
	}
	return rt.stdout
}

func (rt *cliRuntime) writeJSON(v any) error {
	if rt.compactFlag {
		return render.WriteJSONCompact(rt.output(), v)
	}
	return render.WriteJSON(rt.output(), v)
}

func (rt *cliRuntime) styles() ui.Styles {
	termVal := strings.TrimSpace(rt.env("TERM"))
	color := !rt.noColor && rt.env("NO_COLOR") == "" && !strings.EqualFold(termVal, "dumb") && rt.isTTY(rt.stdout) && !rt.useJSON()
	if !color {
		return ui.NewStylesWithBg(false, true)
	}
	return ui.NewStylesWithBg(true, rt.detectDarkBackground())
}

func (rt *cliRuntime) detectDarkBackground() bool {
	if rt.darkBgCached {
		return rt.darkBgVal
	}
	darkBg := true
	if envDark, ok := parseColorFGBGDark(rt.env("COLORFGBG")); ok {
		darkBg = envDark
	} else if fIn, ok1 := rt.stdin.(*os.File); ok1 && fIn != nil {
		if fOut, ok2 := rt.stdout.(*os.File); ok2 && fOut != nil && rt.isTTY(rt.stdout) && term.IsTerminal(fIn.Fd()) && term.IsTerminal(fOut.Fd()) {
			darkBg = lipgloss.HasDarkBackground(fIn, fOut)
		}
	}
	rt.darkBgCached = true
	rt.darkBgVal = darkBg
	return darkBg
}

func parseColorFGBGDark(val string) (bool, bool) {
	val = strings.TrimSpace(val)
	if val == "" {
		return true, false
	}
	idx := strings.LastIndexByte(val, ';')
	if idx < 0 || idx+1 >= len(val) {
		return true, false
	}
	bg, err := strconv.Atoi(strings.TrimSpace(val[idx+1:]))
	if err != nil || bg < 0 {
		return true, false
	}
	if bg == 7 || bg == 15 || bg == 230 || bg == 231 || (bg >= 250 && bg <= 255) {
		return false, true
	}
	return true, true
}

func (rt *cliRuntime) effectiveConfigPath() (string, error) {
	if strings.TrimSpace(rt.configPath) != "" {
		return strings.TrimSpace(rt.configPath), nil
	}
	return config.DefaultPathFromEnv(rt.env)
}

type stdinResolvedAuth struct {
	password    string
	passwordSet bool
	apiKey      string
	apiKeySet   bool
	bearer      string
	bearerSet   bool
}

func (rt *cliRuntime) activeStdinSecretFlag() string {
	switch {
	case rt.passwordStdin:
		return "password-stdin"
	case rt.apiKeyStdin:
		return "api-key-stdin"
	case rt.bearerStdin:
		return "bearer-stdin"
	default:
		return ""
	}
}

func (rt *cliRuntime) checkStdinCollision(cmd *cobra.Command) error {
	secretFlag := rt.activeStdinSecretFlag()
	if secretFlag == "" || cmd == nil {
		return nil
	}
	flags := cmd.Flags()
	for _, name := range []string{"data", "esql", "ppl"} {
		if f := flags.Lookup(name); f != nil {
			v := strings.TrimSpace(f.Value.String())
			if v == "-" || v == "@-" {
				return exitcode.New(
					exitcode.BadRequest,
					fmt.Sprintf("cannot combine --%s with stdin query/body ('-')", secretFlag),
					nil,
				)
			}
		}
	}
	return nil
}

func (rt *cliRuntime) resolveAuthWithStdin(cmd *cobra.Command) (stdinResolvedAuth, error) {
	flags := cmd.Flags()
	out := stdinResolvedAuth{
		password:    rt.password,
		passwordSet: flags.Changed("password"),
		apiKey:      rt.apiKey,
		apiKeySet:   flags.Changed("api-key"),
		bearer:      rt.bearer,
		bearerSet:   flags.Changed("bearer"),
	}

	if rt.stdinSecretFlagCount() == 0 {
		return out, nil
	}
	if rt.stdinSecretFlagCount() > 1 {
		return stdinResolvedAuth{}, exitcode.New(exitcode.BadRequest, "specify at most one of --password-stdin, --api-key-stdin, or --bearer-stdin", nil)
	}
	if err := rt.checkStdinCollision(cmd); err != nil {
		return stdinResolvedAuth{}, err
	}

	in := cmd.InOrStdin()
	switch {
	case rt.passwordStdin:
		if out.passwordSet {
			return stdinResolvedAuth{}, exitcode.New(exitcode.BadRequest, "cannot combine --password and --password-stdin", nil)
		}
		sec, err := config.ReadStdinSecret(in, "password-stdin", false)
		if err != nil {
			return stdinResolvedAuth{}, err
		}
		out.password = sec
		out.passwordSet = true
	case rt.apiKeyStdin:
		if out.apiKeySet {
			return stdinResolvedAuth{}, exitcode.New(exitcode.BadRequest, "cannot combine --api-key and --api-key-stdin", nil)
		}
		sec, err := config.ReadStdinSecret(in, "api-key-stdin", true)
		if err != nil {
			return stdinResolvedAuth{}, err
		}
		out.apiKey = sec
		out.apiKeySet = true
	case rt.bearerStdin:
		if out.bearerSet {
			return stdinResolvedAuth{}, exitcode.New(exitcode.BadRequest, "cannot combine --bearer and --bearer-stdin", nil)
		}
		sec, err := config.ReadStdinSecret(in, "bearer-stdin", true)
		if err != nil {
			return stdinResolvedAuth{}, err
		}
		out.bearer = sec
		out.bearerSet = true
	}
	return out, nil
}

func (rt *cliRuntime) globalOverrides(cmd *cobra.Command, authVals stdinResolvedAuth) config.Overrides {
	flags := cmd.Flags()
	return config.Overrides{
		Profile:       rt.profile,
		URL:           rt.url,
		CloudID:       rt.cloudID,
		User:          rt.user,
		UserSet:       flags.Changed("user"),
		Password:      authVals.password,
		PasswordSet:   authVals.passwordSet,
		APIKey:        authVals.apiKey,
		APIKeySet:     authVals.apiKeySet,
		Bearer:        authVals.bearer,
		BearerSet:     authVals.bearerSet,
		AWSSigV4:      rt.awsSigV4,
		AWSSigV4Set:   flags.Changed("aws-sigv4"),
		AWSRegion:     rt.awsRegion,
		AWSService:    rt.awsService,
		AWSProfile:    rt.awsProfile,
		CACert:        rt.cacert,
		Cert:          rt.cert,
		Key:           rt.key,
		Headers:       rt.headers,
		Insecure:      rt.insecure,
		InsecureSet:   flags.Changed("insecure"),
		Timeout:       rt.timeout,
		AllowWrite:    rt.allowWrite,
		AllowWriteSet: flags.Changed("allow-write"),
	}
}

func (rt *cliRuntime) buildClient(cmd *cobra.Command) (*client.Client, config.Resolved, error) {
	cfgPath, err := rt.effectiveConfigPath()
	if err != nil {
		return nil, config.Resolved{}, exitcode.New(exitcode.BadRequest, "resolve config path", err)
	}
	file, err := config.Load(cfgPath)
	if err != nil {
		return nil, config.Resolved{}, err
	}

	authVals, err := rt.resolveAuthWithStdin(cmd)
	if err != nil {
		return nil, config.Resolved{}, err
	}

	resolved, err := config.Resolve(file, rt.env, rt.globalOverrides(cmd, authVals))
	if err != nil {
		return nil, config.Resolved{}, err
	}

	c, err := client.NewWithEnv(resolved, rt.env)
	if err != nil {
		return nil, config.Resolved{}, err
	}
	return c, resolved, nil
}

func resolveTargetFlagOrArg(cmd *cobra.Command, args []string, flagName, flagVal string) (string, error) {
	if len(args) == 0 {
		return strings.TrimSpace(flagVal), nil
	}
	if cmd.Flags().Changed(flagName) {
		return "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("specify either a positional argument or --%s, not both", flagName), nil)
	}
	return strings.TrimSpace(args[0]), nil
}

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
}

func readDataOrFile(stdin io.Reader, raw string) ([]byte, error) {
	if raw == "" {
		return nil, nil
	}
	if raw == "-" || raw == "@-" {
		if stdin == nil {
			return nil, exitcode.New(exitcode.BadRequest, "cannot read body from stdin: input is nil", nil)
		}
		b, err := io.ReadAll(io.LimitReader(stdin, maxStdinBodyBytes+1))
		if err != nil {
			return nil, exitcode.New(exitcode.BadRequest, "read body from stdin", err)
		}
		if len(b) > maxStdinBodyBytes {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("stdin request body exceeded %d MiB limit", maxStdinBodyBytes>>20), nil)
		}
		return stripUTF8BOM(b), nil
	}
	if strings.HasPrefix(raw, "@") {
		path := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if path == "" {
			return nil, exitcode.New(exitcode.BadRequest, "empty @file path", nil)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read body file %s", path), err)
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(io.LimitReader(f, maxStdinBodyBytes+1))
		if err != nil {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read body file %s", path), err)
		}
		if len(b) > maxStdinBodyBytes {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("body file %s exceeded %d MiB limit", path, maxStdinBodyBytes>>20), nil)
		}
		return stripUTF8BOM(b), nil
	}
	return stripUTF8BOM([]byte(raw)), nil
}

const powershellQuoteHint = "(hint: Windows PowerShell 5.1 strips double quotes inside -d '{...}'; pipe JSON via stdin with '-d -' or pass '-d @file.json')"

func looksLikeQuoteStrippedJSON(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || json.Valid(trimmed) {
		return false
	}
	rest := bytes.TrimSpace(trimmed[1:])
	if len(rest) == 0 {
		return false
	}
	c := rest[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func appendPowerShellJSONHint(err error, body []byte) error {
	if err == nil || !looksLikeQuoteStrippedJSON(body) {
		return err
	}
	if strings.Contains(err.Error(), powershellQuoteHint) {
		return err
	}
	return exitcode.New(exitcode.CodeOf(err), err.Error()+" "+powershellQuoteHint, nil)
}

const (
	authErrorHint    = "(hint: pass -u/--user and -p/--password, set ES_API_KEY / ES_PASSWORD, or select a configured --profile)"
	clientNoAuthHint = " (hint: pass -u/-p, --api-key, --bearer, --aws-sigv4, or -P <profile>)"
)

func appendAuthErrorHint(err error) error {
	if err == nil || exitcode.CodeOf(err) != exitcode.Auth {
		return err
	}
	msg := err.Error()
	if msg == "" || strings.Contains(msg, authErrorHint) {
		return err
	}
	if strings.Contains(msg, clientNoAuthHint) {
		return exitcode.New(exitcode.Auth, strings.Replace(msg, clientNoAuthHint, " "+authErrorHint, 1), nil)
	}
	if strings.Contains(msg, "(hint:") {
		return err
	}
	return exitcode.New(exitcode.Auth, msg+" "+authErrorHint, nil)
}
