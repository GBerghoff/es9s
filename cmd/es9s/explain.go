package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func newExplainCmd(rt *cliRuntime) *cobra.Command {
	var (
		index   string
		shard   int
		primary bool
		rawOut  bool
	)

	cmd := &cobra.Command{
		Use:   "explain [index]",
		Short: "Explain why an unassigned shard cannot be allocated",
		Example: `  es9s explain
  es9s explain fulfillment-events
  es9s explain --index payments-2026 --shard 0 --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			targetIndex, err := resolveTargetFlagOrArg(cmd, args, "index", index)
			if err != nil {
				return err
			}
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			info, ierr := c.Info(ctx)
			if ierr != nil {
				if exitcode.CodeOf(ierr) == exitcode.Auth {
					info = &client.ClusterInfo{Flavor: client.FlavorUnknown}
				} else {
					return ierr
				}
			}
			dataNodes := 1
			health, herr := c.Health(ctx)
			if herr != nil {
				if exitcode.CodeOf(herr) != exitcode.Auth {
					return herr
				}
			} else if health != nil {
				dataNodes = health.NumberOfDataNodes
			}

			req, handled, ferr := resolveExplainTarget(ctx, c, cmd, targetIndex, shard, primary)
			if ferr != nil {
				return ferr
			}
			if !handled {
				out := &render.ExplainResult{Flavor: info.Flavor}
				return writeExplainEmpty(rt, out, fmt.Sprintf("No unassigned shards found for index %s.\n", redact.SanitizeInline(targetIndex)))
			}

			exp, err := c.AllocationExplain(ctx, req)
			if err != nil {
				if errors.Is(err, client.ErrNoUnassignedShards) {
					return writeExplainEmpty(rt, &render.ExplainResult{Flavor: info.Flavor}, "No unassigned shards found.\n")
				}
				return err
			}

			finding := doctor.TranslateExplain(exp, dataNodes, 1, []string{exp.Index})
			rawPayload := exp
			if !rawOut {
				rawPayload = render.PruneExplain(exp)
			}
			res := &render.ExplainResult{
				Flavor:    info.Flavor,
				Raw:       rawPayload,
				Diagnosis: &finding,
			}

			if rt.useJSON() {
				return render.WriteJSON(rt.output(), res)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.ExplainShort(res, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.ExplainText(res, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&index, "index", "", "Index name to inspect")
	cmd.Flags().IntVar(&shard, "shard", 0, "Shard number (auto-detects first unassigned shard if omitted)")
	cmd.Flags().BoolVar(&primary, "primary", false, "Explain primary shard instead of replica when --shard is set")
	cmd.Flags().BoolVar(&rawOut, "raw", false, "Include all node YES allocation deciders in output")
	return cmd
}

func resolveExplainTarget(ctx context.Context, c *client.Client, cmd *cobra.Command, index string, shard int, primary bool) (*client.ExplainRequest, bool, error) {
	if index == "" {
		return nil, true, nil
	}
	if cmd.Flags().Changed("shard") {
		if shard < 0 {
			return nil, false, exitcode.New(exitcode.BadRequest, "--shard must be >= 0", nil)
		}
		return &client.ExplainRequest{
			Index:   index,
			Shard:   shard,
			Primary: primary,
		}, true, nil
	}

	shards, err := c.CatShards(ctx, index)
	if err != nil {
		return nil, false, err
	}
	for _, sh := range shards {
		if sh.State == "UNASSIGNED" {
			return &client.ExplainRequest{
				Index:   sh.Index,
				Shard:   sh.Shard,
				Primary: sh.Primary,
			}, true, nil
		}
	}
	return nil, false, nil
}

func writeExplainEmpty(rt *cliRuntime, out *render.ExplainResult, plainMsg string) error {
	if rt.useJSON() {
		return render.WriteJSON(rt.output(), out)
	}
	if rt.shortFlag {
		_, err := rt.output().Write([]byte(render.ExplainShort(out, rt.styles())))
		return err
	}
	_, err := fmt.Fprint(rt.output(), plainMsg)
	return err
}
