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
			if targetIndex == "" && (cmd.Flags().Changed("shard") || cmd.Flags().Changed("primary")) {
				return exitcode.New(exitcode.BadRequest, "--shard and --primary require an index (pass <index> or --index)", nil)
			}
			if cmd.Flags().Changed("shard") && shard < 0 {
				return exitcode.New(exitcode.BadRequest, "--shard must be >= 0", nil)
			}

			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			info, ierr := c.Info(ctx)
			if ierr != nil {
				if client.IsHTTPForbidden(ierr) {
					info = &client.ClusterInfo{Flavor: client.FlavorUnknown}
				} else {
					return ierr
				}
			}
			dataNodes := 0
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
				return writeExplainEmpty(rt, out, fmt.Sprintf("No matching unassigned shards found for index %s.\n", redact.SanitizeInline(targetIndex)))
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
	cmd.Flags().BoolVar(&primary, "primary", false, "Force explaining the primary shard copy (auto-detected when omitted; pass --primary=false for replica)")
	cmd.Flags().BoolVar(&rawOut, "raw", false, "Include all node YES allocation deciders in output")
	return cmd
}

func resolveExplainTarget(ctx context.Context, c *client.Client, cmd *cobra.Command, index string, shard int, primary bool) (*client.ExplainRequest, bool, error) {
	if index == "" {
		return nil, true, nil
	}
	shardChanged := cmd.Flags().Changed("shard")
	primaryChanged := cmd.Flags().Changed("primary")

	if shardChanged && primaryChanged {
		return &client.ExplainRequest{
			Index:   index,
			Shard:   shard,
			Primary: primary,
		}, true, nil
	}

	shards, err := c.CatShards(ctx, index)
	if err != nil {
		if shardChanged {
			// Fall back to explicit request if _cat/shards is forbidden under partial RBAC.
			return &client.ExplainRequest{
				Index:   index,
				Shard:   shard,
				Primary: primary,
			}, true, nil
		}
		return nil, false, err
	}

	if shardChanged {
		detectedPrimary, found := pickShardCopyPrimary(shards, shard)
		if !found {
			detectedPrimary = false
		}
		return &client.ExplainRequest{
			Index:   index,
			Shard:   shard,
			Primary: detectedPrimary,
		}, true, nil
	}

	// Prefer unassigned primary shards over unassigned replica shards when --primary is not set.
	for _, wantPrimary := range []bool{true, false} {
		if primaryChanged && wantPrimary != primary {
			continue
		}
		for _, sh := range shards {
			if sh.State == "UNASSIGNED" && sh.Primary == wantPrimary {
				return &client.ExplainRequest{
					Index:   sh.Index,
					Shard:   sh.Shard,
					Primary: sh.Primary,
				}, true, nil
			}
		}
	}
	return nil, false, nil
}

func pickShardCopyPrimary(shards []client.ShardInfo, shardNum int) (primary bool, found bool) {
	// 1. Unassigned primary, 2. Unassigned replica, 3. Any primary, 4. Any replica.
	for _, unassignedOnly := range []bool{true, false} {
		for _, wantPrimary := range []bool{true, false} {
			for _, sh := range shards {
				if sh.Shard != shardNum || sh.Primary != wantPrimary {
					continue
				}
				if unassignedOnly && sh.State != "UNASSIGNED" {
					continue
				}
				return sh.Primary, true
			}
		}
	}
	return false, false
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
