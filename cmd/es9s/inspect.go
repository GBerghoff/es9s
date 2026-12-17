package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

type inspectOptions struct {
	showMappings bool
	showSettings bool
	sampleCount  int
	sampleSet    bool
	rawOut       bool
}

func newInspectCmd(rt *cliRuntime) *cobra.Command {
	var (
		opts      inspectOptions
		indexFlag string
	)

	cmd := &cobra.Command{
		Use:   "inspect <index>",
		Short: "Inspect flattened mappings, settings, and sample documents for an index",
		Example: `  es9s inspect logs-checkout
  es9s inspect payments-read --mappings --json
  es9s inspect payments-2026 --settings --sample 3
  es9s inspect audit-2024-closed --sample 0`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			targetIndex, err := resolveTargetFlagOrArg(cmd, args, "index", indexFlag)
			if err != nil {
				return err
			}
			if targetIndex == "" {
				return exitcode.New(exitcode.BadRequest, "index name or pattern is required", nil)
			}
			opts.sampleSet = cmd.Flags().Changed("sample")
			if opts.sampleCount < 0 || opts.sampleCount > 10000 {
				return exitcode.New(exitcode.BadRequest, "--sample must be between 0 and 10000", nil)
			}
			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			res, err := buildInspectResult(ctx, c, targetIndex, opts)
			if err != nil {
				return err
			}
			return writeInspectResult(rt, res)
		},
	}

	cmd.Flags().StringVar(&indexFlag, "index", "", "Index name or glob pattern")
	cmd.Flags().BoolVar(&opts.showMappings, "mappings", false, "Show flattened field mappings")
	cmd.Flags().BoolVar(&opts.showSettings, "settings", false, "Show index settings")
	cmd.Flags().IntVar(&opts.sampleCount, "sample", 3, "Number of sample documents to fetch")
	cmd.Flags().BoolVar(&opts.rawOut, "raw", false, "Keep full numeric vector arrays in sample documents")
	return cmd
}

func buildInspectResult(ctx context.Context, c *client.Client, index string, opts inspectOptions) (*render.InspectResult, error) {
	explicitSection := opts.showMappings || opts.showSettings
	wantSample := 0
	if opts.sampleSet {
		wantSample = opts.sampleCount
	} else if !explicitSection {
		wantSample = 3
	}

	res := &render.InspectResult{Index: index}
	if !explicitSection {
		res.Summary = lookupIndexSummary(ctx, c, index)
	}
	if opts.showMappings || !explicitSection {
		mp, err := c.IndexMappings(ctx, index)
		if err != nil {
			return nil, err
		}
		res.Mappings = render.FlattenMappings(mp)
		for _, m := range res.Mappings {
			if strings.Contains(m.Type, "|") {
				res.Warnings = append(res.Warnings, fmt.Sprintf("mapping conflict on field %q across indices: %s", m.Path, m.Type))
			}
		}
	}
	if opts.showSettings || !explicitSection {
		st, err := c.IndexSettings(ctx, index)
		if err != nil {
			return nil, err
		}
		res.Settings = st
	}
	if wantSample > 0 {
		if !opts.sampleSet && res.Summary != nil && strings.EqualFold(strings.TrimSpace(res.Summary.Status), "close") {
			res.SampleWarning = "skipped sample_docs: index is closed"
			return res, nil
		}
		sr, err := c.Search(ctx, index, "", nil, wantSample, "", nil)
		if err != nil {
			code := exitcode.CodeOf(err)
			if !opts.sampleSet && !explicitSection && (code == exitcode.BadRequest || code == exitcode.Critical) {
				res.SampleWarning = "sample_docs unavailable: " + redact.SanitizeInline(err.Error())
				return res, nil
			}
			return nil, err
		}
		if opts.rawOut {
			res.SampleDocs = sr.Hits
		} else {
			res.SampleDocs = render.CompactSearchHits(sr.Hits)
		}
		res.TotalHits = sr.TotalHits
	}
	return res, nil
}

func lookupIndexSummary(ctx context.Context, c *client.Client, index string) *client.IndexInfo {
	indices, err := c.CatIndices(ctx, index)
	if err != nil {
		return nil
	}
	for i := range indices {
		if indices[i].Index == index {
			return &indices[i]
		}
	}
	if len(indices) == 1 {
		return &indices[0]
	}
	return nil
}

func writeInspectResult(rt *cliRuntime, res *render.InspectResult) error {
	if rt.useJSON() {
		return render.WriteJSON(rt.output(), res)
	}
	if rt.shortFlag {
		_, err := rt.output().Write([]byte(render.InspectShort(res, rt.styles())))
		return err
	}
	_, err := rt.output().Write([]byte(render.InspectText(res, rt.styles())))
	return err
}
