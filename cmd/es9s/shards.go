package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/render"
)

func newShardsCmd(rt *cliRuntime) *cobra.Command {
	var (
		index         string
		unassigned    bool
		includeSystem bool
	)

	cmd := &cobra.Command{
		Use:   "shards [index]",
		Short: "List shard states, locations, and unassigned reasons",
		Example: `  es9s shards --unassigned
  es9s shards "payments*"
  es9s shards --index logs-checkout --text`,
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
			defer c.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			var shards []client.ShardInfo
			if unassigned {
				shards, err = c.CatShardsRouting(ctx, targetIndex)
			} else {
				shards, err = c.CatShards(ctx, targetIndex)
			}
			if err != nil {
				return err
			}

			explicitDotPattern := strings.HasPrefix(targetIndex, ".")
			filtered := make([]client.ShardInfo, 0, len(shards))
			hiddenSystemUnassigned := 0
			for _, sh := range shards {
				if unassigned && sh.State != "UNASSIGNED" {
					continue
				}
				if !includeSystem && !explicitDotPattern && client.IsSystemIndex(sh.Index) {
					if sh.State == "UNASSIGNED" {
						hiddenSystemUnassigned++
					}
					continue
				}
				filtered = append(filtered, sh)
			}
			if unassigned && len(filtered) == 0 && hiddenSystemUnassigned > 0 && rt.stderr != nil {
				_, _ = fmt.Fprintf(rt.stderr, "note: %d unassigned shard(s) in .system indices hidden; pass --include-system to view\n", hiddenSystemUnassigned)
			}

			if rt.useJSON() {
				return rt.writeJSON(filtered)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.ShardsShort(filtered, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.ShardsText(filtered, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&index, "index", "", "Optional index name or glob pattern")
	cmd.Flags().BoolVar(&unassigned, "unassigned", false, "Show only unassigned shards")
	cmd.Flags().BoolVar(&includeSystem, "include-system", false, "Include dot-prefixed system indices")
	return cmd
}
