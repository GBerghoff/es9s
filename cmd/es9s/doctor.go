package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newDoctorCmd(rt *cliRuntime) *cobra.Command {
	var exitZero bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose cluster health, shards, node thresholds, write blocks, closed indices, ILM/ISM/rollover, and circuit breakers",
		Long:  "Queries cluster health, node stats, shards, allocation explain, closed indices, index write blocks, ILM/ISM lifecycle errors, rollover alias and index template checks, and JVM circuit breakers to report root causes and fixes.\nExit codes: 0=green (or --exit-zero), 1=yellow/warning, 2=red/critical.",
		Example: `  es9s doctor --short --no-color
  es9s doctor --json
  es9s doctor --exit-zero --short
  es9s -P prod doctor --text`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout*2)
			defer cancel()

			rep, err := doctor.Diagnose(ctx, c)
			if err != nil {
				return err
			}

			if rt.useJSON() {
				if err := rt.writeJSON(rep); err != nil {
					return err
				}
			} else if rt.shortFlag {
				if _, err := rt.output().Write([]byte(render.DoctorShort(rep, rt.styles()))); err != nil {
					return err
				}
			} else {
				if _, err := rt.output().Write([]byte(render.DoctorText(rep, rt.styles()))); err != nil {
					return err
				}
			}

			if rep.ExitCode != exitcode.OK {
				if !exitZero || (rep.ExitCode != exitcode.Warning && rep.ExitCode != exitcode.Critical) {
					return exitcode.New(rep.ExitCode, "", nil)
				}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&exitZero, "exit-zero", false, "Return exit code 0 even when findings are warnings (1) or critical (2); errors (3-5) still exit non-zero")
	return cmd
}
