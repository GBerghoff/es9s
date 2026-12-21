package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/tui"
)

var version = "dev"

func resolveVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

type countingWriter struct {
	w io.Writer
	n int
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n += n
	return n, err
}

func newRootCmd(rt *cliRuntime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "es9s",
		Short: "Terminal UI and diagnostic CLI for Elasticsearch and OpenSearch",
		Long: `es9s is a terminal UI and read-safe diagnostic CLI for Elasticsearch (7/8/9)
and OpenSearch (2/3). Run 'es9s' in a terminal for the interactive UI, or run
subcommands such as 'es9s doctor --short' and 'es9s doctor --json' for diagnostics.

When stdout is piped or non-interactive, subcommands automatically emit JSON unless
--text or --short is passed. Keep JSON stdout separate from stderr (avoid 2>&1).`,
		Example: `  es9s
  es9s doctor --short --no-color
  es9s doctor --url http://localhost:9200 --json
  es9s -P prod indices --unhealthy --sort size
  es9s inspect "payments*" --mappings
  es9s query "logs-*" -q "status:500" --size 10
  es9s query --esql "FROM logs-* | STATS errors = COUNT(*) BY service | LIMIT 10"
  es9s diff staging:payments-write prod:payments-write --short
  es9s req POST /_query -d @query.json`,
		Version:       resolveVersion(),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := rt.validateOutputFlags(); err != nil {
				return err
			}
			return rt.checkStdinCollision(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rt.jsonFlag || rt.shortFlag || rt.textFlag || rt.compactFlag {
				return exitcode.New(
					exitcode.BadRequest,
					"--json, --compact, --short, and --text require a subcommand (e.g. 'es9s doctor --short')",
					nil,
				)
			}
			if !rt.isTTY(rt.stdin) || !rt.isTTY(rt.stdout) {
				return exitcode.New(
					exitcode.BadRequest,
					"interactive TUI requires a terminal; run a subcommand such as 'es9s doctor --json' or 'es9s --help'",
					nil,
				)
			}
			if strings.EqualFold(strings.TrimSpace(rt.env("TERM")), "dumb") {
				return exitcode.New(
					exitcode.BadRequest,
					"interactive TUI cannot run on TERM=dumb; run a subcommand such as 'es9s doctor --short' or 'es9s --help'",
					nil,
				)
			}
			c, resolved, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()
			cfgPath, _ := rt.effectiveConfigPath()
			st := rt.styles()
			var progOpts []tea.ProgramOption
			if !st.Color {
				progOpts = append(progOpts, tea.WithColorProfile(colorprofile.Ascii))
			}
			prog := tea.NewProgram(tui.NewModel(c, st, tui.Options{
				ConfigPath:  cfgPath,
				ProfileName: resolved.ProfileName,
			}), progOpts...)
			_, err = prog.Run()
			return err
		},
	}

	cmd.CompletionOptions.DisableDefaultCmd = true

	cmd.SetOut(rt.output())
	cmd.SetErr(rt.stderr)
	cmd.SetIn(rt.stdin)

	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitcode.New(exitcode.BadRequest, err.Error(), nil)
	})

	rt.registerFlags(cmd)
	cmd.AddCommand(newDoctorCmd(rt))
	cmd.AddCommand(newIndicesCmd(rt))
	cmd.AddCommand(newShardsCmd(rt))
	cmd.AddCommand(newAliasesCmd(rt))
	cmd.AddCommand(newNodesCmd(rt))
	cmd.AddCommand(newTasksCmd(rt))
	cmd.AddCommand(newExplainCmd(rt))
	cmd.AddCommand(newInspectCmd(rt))
	cmd.AddCommand(newQueryCmd(rt))
	cmd.AddCommand(newReqCmd(rt))
	cmd.AddCommand(newSnapshotsCmd(rt))
	cmd.AddCommand(newDiffCmd(rt))
	cmd.AddCommand(newProfileCmd(rt))
	cmd.AddCommand(newCompletionCmd(rt))
	registerCompletions(cmd, rt)

	cmd.InitDefaultHelpCmd()
	for _, sub := range cmd.Commands() {
		if sub.Name() == "help" {
			sub.Hidden = true
		}
	}

	return cmd
}

func executeCLI(rt *cliRuntime, args []string) error {
	cw := &countingWriter{w: rt.stdout}
	rt.out = cw
	defer func() { rt.out = nil }()

	cmd := newRootCmd(rt)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err == nil {
		return nil
	}

	var ce *exitcode.CodedError
	if !errors.As(err, &ce) {
		err = exitcode.New(exitcode.BadRequest, err.Error(), nil)
	}
	err = appendAuthErrorHint(err)

	if rt.useJSON() && cw.n == 0 && err.Error() != "" {
		_ = rt.writeJSON(map[string]any{
			"error":     true,
			"exit_code": exitcode.CodeOf(err),
			"message":   redact.SanitizeInline(err.Error()),
		})
	}
	return err
}

func main() {
	rt := defaultRuntime()
	if err := executeCLI(rt, os.Args[1:]); err != nil {
		if msg := err.Error(); msg != "" {
			_, _ = fmt.Fprintln(rt.stderr, redact.SanitizeInline(msg))
		}
		os.Exit(exitcode.CodeOf(err))
	}
}
