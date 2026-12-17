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
		Use:   "aliases",
		Short: "List alias-to-index mappings and write-index flags",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			aliases, err := c.CatAliases(ctx, pattern)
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
				return render.WriteJSON(rt.output(), aliases)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.AliasesShort(aliases, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.AliasesText(aliases, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVar(&pattern, "pattern", "", "Optional alias name or glob pattern")
	cmd.Flags().BoolVar(&writeOnly, "write-only", false, "Show only aliases marked is_write_index=true")
	return cmd
}
