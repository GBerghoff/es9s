package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/demo"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/tui"
)

func newDemoCmd(rt *cliRuntime) *cobra.Command {
	var (
		serve  bool
		addr   string
		runDoc bool
	)

	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Launch an instant in-process simulated cluster (no Docker needed)",
		Long: `Starts an in-memory simulated Elasticsearch 8.17 cluster with realistic
indices, aliases, 67 log/order documents, disk/heap warnings, unassigned replica
shards, thread-pool rejections, and hot threads.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if serve {
				srv, err := demo.Start(addr)
				if err != nil {
					return exitcode.New(exitcode.Connection, "start demo server", err)
				}
				defer func() { _ = srv.Close() }()

				u := srv.URL()
				_, _ = fmt.Fprintf(rt.stdout, "es9s demo cluster listening at %s\n", u)
				_, _ = fmt.Fprintln(rt.stdout, "Try in another terminal:")
				_, _ = fmt.Fprintf(rt.stdout, "  es9s --url %s\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s doctor --url %s\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s indices --url %s\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s aliases --url %s\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s nodes --thread-pools --url %s\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s explain --url %s --index payments-api-2026.12.16\n", u)
				_, _ = fmt.Fprintf(rt.stdout, "  es9s query payments-write --url %s -q 'status:500'\n", u)
				_, _ = fmt.Fprintln(rt.stdout, "Press Ctrl+C to stop.")

				sigCtx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				<-sigCtx.Done()
				return nil
			}

			srv, err := demo.Start("127.0.0.1:0")
			if err != nil {
				return exitcode.New(exitcode.Connection, "start demo server", err)
			}
			defer func() { _ = srv.Close() }()

			allowWrite := rt.allowWrite || rt.readWrite
			c, err := client.New(config.Resolved{
				URL:        srv.URL(),
				Timeout:    10 * time.Second,
				AllowWrite: allowWrite,
			})
			if err != nil {
				return err
			}

			if runDoc || !rt.isTTY(rt.stdin) || !rt.isTTY(rt.stdout) {
				ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
				defer cancel()

				rep, err := doctor.Diagnose(ctx, c)
				if err != nil {
					return err
				}
				if rt.useJSON() {
					if err := render.WriteJSON(rt.stdout, rep); err != nil {
						return err
					}
				} else {
					if _, err := cmd.OutOrStdout().Write([]byte(render.DoctorText(rep, rt.styles()))); err != nil {
						return err
					}
				}
				if rep.ExitCode != exitcode.OK {
					return exitcode.New(rep.ExitCode, "", nil)
				}
				return nil
			}

			cfgPath, _ := rt.effectiveConfigPath()
			prog := tea.NewProgram(tui.NewModelWithOptions(c, rt.styles(), tui.Options{
				ConfigPath: cfgPath,
				DemoMode:   true,
			}))
			_, err = prog.Run()
			return err
		},
	}

	cmd.Flags().BoolVar(&serve, "serve", false, "Keep the simulated cluster running until Ctrl+C")
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:19200", "Listen address when --serve is set")
	cmd.Flags().BoolVar(&runDoc, "doctor", false, "Run 'doctor' against the demo cluster instead of opening the TUI")
	return cmd
}
