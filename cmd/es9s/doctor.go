package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newDoctorCmd(rt *cliRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose cluster health, unassigned shards, node thresholds, ILM/ISM errors, and circuit breakers",
		Long:  "Queries cluster health, node stats, shards, allocation explain, ILM/ISM lifecycle errors, and JVM circuit breakers to report root causes and fixes.\nExit codes: 0=green, 1=yellow/warning, 2=red/critical.",
		Example: `  es9s doctor --short --no-color
  es9s doctor --json
  es9s -P prod doctor --text`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout*2)
			defer cancel()

			rep, err := doctor.Diagnose(ctx, c)
			if err != nil {
				return err
			}

			if rt.useJSON() {
				if err := render.WriteJSON(rt.output(), rep); err != nil {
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
				return exitcode.New(rep.ExitCode, "", nil)
			}
			return nil
		},
	}
}
