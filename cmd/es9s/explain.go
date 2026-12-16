package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newExplainCmd(rt *cliRuntime) *cobra.Command {
	var (
		index   string
		shard   int
		primary bool
	)

	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Explain why an unassigned shard cannot be allocated",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			info, ierr := c.Info(ctx)
			if ierr != nil {
				return ierr
			}
			health, herr := c.Health(ctx)
			if herr != nil {
				return herr
			}

			var req *client.ExplainRequest
			if index != "" {
				if !cmd.Flags().Changed("shard") {
					shards, serr := c.CatShards(ctx, index)
					if serr != nil {
						return serr
					}
					found := false
					for _, sh := range shards {
						if sh.State == "UNASSIGNED" {
							req = &client.ExplainRequest{
								Index:   sh.Index,
								Shard:   sh.Shard,
								Primary: sh.Primary,
							}
							found = true
							break
						}
					}
					if !found {
						out := &render.ExplainResult{Flavor: info.Flavor}
						if rt.useJSON() {
							return render.WriteJSON(rt.stdout, out)
						}
						_, werr := cmd.OutOrStdout().Write([]byte(fmt.Sprintf("No unassigned shards found for index %s.\n", index)))
						return werr
					}
				} else {
					if shard < 0 {
						return exitcode.New(exitcode.BadRequest, "--shard must be >= 0", nil)
					}
					req = &client.ExplainRequest{
						Index:   index,
						Shard:   shard,
						Primary: primary,
					}
				}
			}

			exp, err := c.AllocationExplain(ctx, req)
			if err != nil {
				if errors.Is(err, client.ErrNoUnassignedShards) {
					out := &render.ExplainResult{Flavor: info.Flavor}
					if rt.useJSON() {
						return render.WriteJSON(rt.stdout, out)
					}
					_, werr := cmd.OutOrStdout().Write([]byte("No unassigned shards found.\n"))
					return werr
				}
				return err
			}

			finding := doctor.TranslateExplain(exp, health.NumberOfDataNodes, 1, []string{exp.Index})
			res := &render.ExplainResult{
				Flavor:    info.Flavor,
				Raw:       exp,
				Diagnosis: &finding,
			}

			if rt.useJSON() {
				return render.WriteJSON(rt.stdout, res)
			}
			_, werr := cmd.OutOrStdout().Write([]byte(render.ExplainText(res, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&index, "index", "", "Index name to inspect")
	cmd.Flags().IntVar(&shard, "shard", 0, "Shard number (auto-detects first unassigned shard if omitted)")
	cmd.Flags().BoolVar(&primary, "primary", false, "Explain primary shard instead of replica when --shard is set")
	return cmd
}
