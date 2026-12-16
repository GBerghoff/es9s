package main

import (
	"errors"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/tui"
)

var version = "dev"

func newRootCmd(rt *cliRuntime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "es9s",
		Short: "Terminal UI and diagnostic CLI for Elasticsearch and OpenSearch",
		Long: `es9s is a k9s-style terminal UI and read-safe CLI for Elasticsearch (7/8/9)
and OpenSearch (2/3). Run 'es9s' in a terminal for the interactive UI, or run
subcommands such as 'es9s doctor --json' for deterministic diagnostics.`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !rt.isTTY(rt.stdin) || !rt.isTTY(rt.stdout) {
				return exitcode.New(
					exitcode.BadRequest,
					"interactive TUI requires a terminal; run a subcommand such as 'es9s doctor --json' or 'es9s --help'",
					nil,
				)
			}
			c, resolved, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			cfgPath, _ := rt.effectiveConfigPath()
			prog := tea.NewProgram(tui.NewModelWithOptions(c, rt.styles(), tui.Options{
				ConfigPath:  cfgPath,
				ProfileName: resolved.ProfileName,
			}))
			_, err = prog.Run()
			return err
		},
	}

	cmd.SetOut(rt.stdout)
	cmd.SetErr(rt.stderr)
	cmd.SetIn(rt.stdin)

	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitcode.New(exitcode.BadRequest, err.Error(), nil)
	})

	rt.registerFlags(cmd)
	cmd.AddCommand(newDoctorCmd(rt))
	cmd.AddCommand(newIndicesCmd(rt))
	cmd.AddCommand(newAliasesCmd(rt))
	cmd.AddCommand(newNodesCmd(rt))
	cmd.AddCommand(newExplainCmd(rt))
	cmd.AddCommand(newInspectCmd(rt))
	cmd.AddCommand(newQueryCmd(rt))
	cmd.AddCommand(newReqCmd(rt))
	cmd.AddCommand(newProfileCmd(rt))
	cmd.AddCommand(newDemoCmd(rt))

	return cmd
}

func executeCLI(rt *cliRuntime, args []string) error {
	cmd := newRootCmd(rt)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err == nil {
		return nil
	}
	var ce *exitcode.CodedError
	if !errors.As(err, &ce) {
		return exitcode.New(exitcode.BadRequest, err.Error(), nil)
	}
	return err
}

func main() {
	rt := defaultRuntime()
	if err := executeCLI(rt, os.Args[1:]); err != nil {
		if msg := err.Error(); msg != "" {
			_, _ = fmt.Fprintln(rt.stderr, msg)
		}
		os.Exit(exitcode.CodeOf(err))
	}
}
