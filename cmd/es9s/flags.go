package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/ui"
)

type cliRuntime struct {
	stdin  io.Reader
	stdout io.Writer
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
	allowWrite bool
	readWrite  bool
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
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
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
	pf.StringVar(&rt.configPath, "config", "", "Path to config file (default ~/.config/es9s/config.yaml)")
	pf.BoolVar(&rt.jsonFlag, "json", false, "Emit machine-readable JSON output")
	pf.BoolVar(&rt.textFlag, "text", false, "Force human-readable text output even when piped")
	pf.BoolVar(&rt.allowWrite, "allow-write", false, "Allow mutating PUT/POST/DELETE/PATCH requests")
	pf.BoolVar(&rt.readWrite, "read-write", false, "Alias for --allow-write")
	pf.BoolVar(&rt.noColor, "no-color", false, "Disable ANSI terminal colors")
}

func (rt *cliRuntime) useJSON() bool {
	if rt.jsonFlag {
		return true
	}
	if rt.textFlag {
		return false
	}
	return !rt.isTTY(rt.stdout)
}

func (rt *cliRuntime) styles() ui.Styles {
	color := !rt.noColor && rt.env("NO_COLOR") == "" && rt.isTTY(rt.stdout) && !rt.useJSON()
	return ui.NewStyles(color)
}

func (rt *cliRuntime) effectiveConfigPath() (string, error) {
	if strings.TrimSpace(rt.configPath) != "" {
		return strings.TrimSpace(rt.configPath), nil
	}
	return config.DefaultPath()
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
	allowWrite := rt.allowWrite || rt.readWrite
	allowWriteSet := flags.Changed("allow-write") || flags.Changed("read-write")

	resolved, err := config.Resolve(file, rt.env, config.Overrides{
		Profile:       rt.profile,
		URL:           rt.url,
		User:          rt.user,
		Password:      rt.password,
		APIKey:        rt.apiKey,
		Bearer:        rt.bearer,
		CACert:        rt.cacert,
		Insecure:      rt.insecure,
		InsecureSet:   flags.Changed("insecure"),
		Timeout:       rt.timeout,
		AllowWrite:    allowWrite,
		AllowWriteSet: allowWriteSet,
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

func readDataOrFile(raw string) ([]byte, error) {
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "@") {
		path := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if path == "" {
			return nil, exitcode.New(exitcode.BadRequest, "empty @file path", nil)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, exitcode.New(exitcode.BadRequest, fmt.Sprintf("read body file %s", path), err)
		}
		return b, nil
	}
	return []byte(raw), nil
}
