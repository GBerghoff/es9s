package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newIndicesCmd(rt *cliRuntime) *cobra.Command {
	var (
		pattern       string
		unhealthy     bool
		includeSystem bool
		sortBy        string
	)

	cmd := &cobra.Command{
		Use:   "indices [pattern]",
		Short: "List cluster indices with health, doc counts, and store size",
		Example: `  es9s indices
  es9s indices "payments*"
  es9s indices --unhealthy --sort size --text`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			targetPattern, err := resolveTargetFlagOrArg(cmd, args, "pattern", pattern)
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

			indices, err := c.CatIndices(ctx, targetPattern)
			if err != nil {
				return err
			}

			filtered := make([]client.IndexInfo, 0, len(indices))
			explicitDotPattern := strings.HasPrefix(targetPattern, ".")
			hiddenSystemUnhealthy := 0
			for _, idx := range indices {
				if unhealthy && !isUnhealthyIndex(idx) {
					continue
				}
				if !includeSystem && !explicitDotPattern && client.IsSystemIndex(idx.Index) {
					if isUnhealthyIndex(idx) {
						hiddenSystemUnhealthy++
					}
					continue
				}
				filtered = append(filtered, idx)
			}
			if unhealthy && len(filtered) == 0 && hiddenSystemUnhealthy > 0 && rt.stderr != nil {
				_, _ = fmt.Fprintf(rt.stderr, "note: %d unhealthy .system index/indices hidden; pass --include-system to view\n", hiddenSystemUnhealthy)
			}

			if err := sortIndices(filtered, sortBy); err != nil {
				return err
			}

			if rt.useJSON() {
				return rt.writeJSON(filtered)
			}
			if rt.shortFlag {
				_, err = rt.output().Write([]byte(render.IndicesShort(filtered, rt.styles())))
				return err
			}
			_, err = rt.output().Write([]byte(render.IndicesText(filtered, rt.styles())))
			return err
		},
	}

	cmd.Flags().StringVar(&pattern, "pattern", "", "Optional index name or glob pattern")
	cmd.Flags().BoolVar(&unhealthy, "unhealthy", false, "Show only yellow or red indices")
	cmd.Flags().BoolVar(&includeSystem, "include-system", false, "Include dot-prefixed system indices")
	cmd.Flags().StringVar(&sortBy, "sort", "name", "Sort order: name, docs, size, health")
	return cmd
}

func isUnhealthyIndex(idx client.IndexInfo) bool {
	h := strings.ToLower(strings.TrimSpace(idx.Health))
	st := strings.ToLower(strings.TrimSpace(idx.Status))
	return st != "close" && (h == "yellow" || h == "red")
}

func sortIndices(items []client.IndexInfo, by string) error {
	switch strings.ToLower(strings.TrimSpace(by)) {
	case "", "name":
		sort.SliceStable(items, func(i, j int) bool { return items[i].Index < items[j].Index })
	case "docs":
		sort.SliceStable(items, func(i, j int) bool { return items[i].DocsCount > items[j].DocsCount })
	case "size":
		sort.SliceStable(items, func(i, j int) bool { return items[i].StoreBytes > items[j].StoreBytes })
	case "health":
		rank := func(h string) int {
			switch h {
			case "red":
				return 0
			case "yellow":
				return 1
			case "green":
				return 2
			default:
				return 3
			}
		}
		sort.SliceStable(items, func(i, j int) bool {
			ri, rj := rank(items[i].Health), rank(items[j].Health)
			if ri != rj {
				return ri < rj
			}
			return items[i].Index < items[j].Index
		})
	default:
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid --sort %q (expected name, docs, size, or health)", by), nil)
	}
	return nil
}
