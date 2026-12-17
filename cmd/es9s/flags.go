package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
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

	url        string
	user       string
	password   string
	apiKey     string
	bearer     string
	cacert     string
	insecure   bool
	timeout    string
	profile    string
	configPath string
	jsonFlag   bool
	textFlag   bool
	shortFlag  bool
	allowWrite bool
	noColor    bool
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
	pf.StringVar(&rt.url, "url", "", "Cluster base URL (overrides ES_URL/ELASTICSEARCH_URL/OPENSEARCH_URL)")
	pf.StringVarP(&rt.user, "user", "u", "", "Basic auth username")
	pf.StringVarP(&rt.password, "password", "p", "", "Basic auth password")
	pf.StringVar(&rt.apiKey, "api-key", "", "API key (id:api_key or base64)")
	pf.StringVar(&rt.bearer, "bearer", "", "Bearer token")
	pf.StringVar(&rt.cacert, "cacert", "", "Path to CA certificate PEM file")
	pf.BoolVarP(&rt.insecure, "insecure", "k", false, "Skip TLS certificate verification")
	pf.StringVar(&rt.timeout, "timeout", "", "HTTP request timeout (e.g. 15s)")
	pf.StringVarP(&rt.profile, "profile", "P", "", "Profile name from config file")
	pf.StringVar(&rt.configPath, "config", "", "Path to config file (defaults to ~/.config/es9s/config.yaml)")
	pf.BoolVar(&rt.jsonFlag, "json", false, "Emit machine-readable JSON output (default when piped)")
	pf.BoolVar(&rt.textFlag, "text", false, "Force human-readable text output even when piped")
	pf.BoolVarP(&rt.shortFlag, "short", "s", false, "Print a compact summary (overrides piped JSON auto-switch)")
	pf.BoolVar(&rt.allowWrite, "allow-write", false, "Allow mutating PUT/POST/DELETE/PATCH requests")
	pf.BoolVar(&rt.noColor, "no-color", false, "Disable ANSI terminal colors")
}

func (rt *cliRuntime) validateOutputFlags() error {
	if rt.jsonFlag && (rt.shortFlag || rt.textFlag) {
		return exitcode.New(exitcode.BadRequest, "--json cannot be combined with --short or --text", nil)
	}
	if rt.shortFlag && rt.textFlag {
		return exitcode.New(exitcode.BadRequest, "--short cannot be combined with --text", nil)
	}
	return nil
}

func (rt *cliRuntime) useJSON() bool {
	if rt.jsonFlag {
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

func (rt *cliRuntime) styles() ui.Styles {
	color := !rt.noColor && rt.env("NO_COLOR") == "" && rt.env("TERM") != "dumb" && rt.isTTY(rt.stdout) && !rt.useJSON()
	return ui.NewStyles(color)
}

func (rt *cliRuntime) effectiveConfigPath() (string, error) {
	if strings.TrimSpace(rt.configPath) != "" {
		return strings.TrimSpace(rt.configPath), nil
	}
	return config.DefaultPathFromEnv(rt.env)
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

	flags := cmd.Flags()
	resolved, err := config.Resolve(file, rt.env, config.Overrides{
		Profile:       rt.profile,
		URL:           rt.url,
		User:          rt.user,
		UserSet:       flags.Changed("user"),
		Password:      rt.password,
		PasswordSet:   flags.Changed("password"),
		APIKey:        rt.apiKey,
		APIKeySet:     flags.Changed("api-key"),
		Bearer:        rt.bearer,
		BearerSet:     flags.Changed("bearer"),
		CACert:        rt.cacert,
		Insecure:      rt.insecure,
		InsecureSet:   flags.Changed("insecure"),
		Timeout:       rt.timeout,
		AllowWrite:    rt.allowWrite,
		AllowWriteSet: flags.Changed("allow-write"),
	})
	if err != nil {
		return nil, config.Resolved{}, err
	}

	c, err := client.New(resolved)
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
