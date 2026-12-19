package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/render"
)

func newAliasesCmd(rt *cliRuntime) *cobra.Command {
	var (
		pattern   string
		writeOnly bool
	)

	cmd := &cobra.Command{
		Use:   "aliases [pattern]",
		Short: "List alias-to-index mappings and write-index flags",
		Example: `  es9s aliases
  es9s aliases "payments*"
  es9s aliases --write-only --json`,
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

			aliases, err := c.CatAliases(ctx, targetPattern)
			if err != nil {
				return err
			}

			if writeOnly {
				filtered := make([]client.AliasInfo, 0, len(aliases))
				for _, a := range aliases {
					if a.IsWriteIndex {
						filtered = append(filtered, a)
					}
				}
				aliases = filtered
			}

			if rt.useJSON() {
				return rt.writeJSON(aliases)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.AliasesShort(aliases, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.AliasesText(aliases, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&pattern, "pattern", "", "Filter by alias or target index (glob or substring)")
	cmd.Flags().BoolVar(&writeOnly, "write-only", false, "Show only aliases marked is_write_index=true")
	return cmd
}
