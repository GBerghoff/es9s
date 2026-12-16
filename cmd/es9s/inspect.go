package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newInspectCmd(rt *cliRuntime) *cobra.Command {
	var (
		showMappings bool
		showSettings bool
		sampleCount  int
	)

	cmd := &cobra.Command{
		Use:   "inspect <index>",
		Short: "Inspect flattened mappings, settings, and sample documents for an index",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index := args[0]
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			sampleChanged := cmd.Flags().Changed("sample")
			if sampleCount < 0 {
				return exitcode.New(exitcode.BadRequest, "--sample must be >= 0", nil)
			}
			explicitSection := showMappings || showSettings || sampleChanged
			wantSummary := !explicitSection
			wantMappings := showMappings || !explicitSection
			wantSettings := showSettings || !explicitSection
			wantSample := 0
			if sampleChanged {
				wantSample = sampleCount
			} else if !explicitSection {
				wantSample = 3
			}

			res := &render.InspectResult{Index: index}

			if wantSummary {
				indices, err := c.CatIndices(ctx, index)
				if err == nil {
					for i := range indices {
						if indices[i].Index == index {
							res.Summary = &indices[i]
							break
						}
					}
					if res.Summary == nil && len(indices) == 1 {
						res.Summary = &indices[0]
					}
				}
			}

			if wantMappings {
				mp, err := c.IndexMappings(ctx, index)
				if err != nil {
					return err
				}
				res.Mappings = render.FlattenMappings(mp)
			}

			if wantSettings {
				st, err := c.IndexSettings(ctx, index)
				if err != nil {
					return err
				}
				res.Settings = st
			}

			if wantSample > 0 {
				sr, err := c.Search(ctx, index, "", nil, wantSample, "", nil)
				if err != nil {
					return err
				}
				res.SampleDocs = sr.Hits
				res.TotalHits = sr.TotalHits
			}

			if rt.useJSON() {
				return render.WriteJSON(rt.stdout, res)
			}
			_, werr := cmd.OutOrStdout().Write([]byte(render.InspectText(res, rt.styles())))
			return werr
		},
	}

	cmd.Flags().BoolVar(&showMappings, "mappings", false, "Show flattened field mappings")
	cmd.Flags().BoolVar(&showSettings, "settings", false, "Show index settings")
	cmd.Flags().IntVar(&sampleCount, "sample", 3, "Number of sample documents to fetch")
	return cmd
}
