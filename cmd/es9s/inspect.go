package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/diff"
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
		Long: `Inspect index summary metadata, deduplicated dot-flattened field mappings (including
vector dimensions and cross-index type conflict warnings), index settings, and sample
documents. Targets may be a single index, alias, or wildcard pattern; multi-index targets
aggregate shard, doc, and store totals across matched backing indices.`,
		Example: `  es9s inspect logs-checkout
  es9s inspect payments-read --mappings --json
  es9s inspect "payments-*" --settings --sample 3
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

	needSummary := !explicitSection
	needMappings := opts.showMappings || !explicitSection
	needSettings := opts.showSettings || !explicitSection

	var (
		summary        *client.IndexInfo
		matchedIndices int
		allClosed      bool
		aliases        []client.AliasInfo
		mp             map[string]any
		mappingsErr    error
		st             map[string]any
		settingsErr    error
		wg             sync.WaitGroup
	)
	if needSummary {
		wg.Add(2)
		go func() {
			defer wg.Done()
			summary, matchedIndices, allClosed = lookupIndexSummary(ctx, c, index)
		}()
		go func() {
			defer wg.Done()
			aliases = lookupInspectAliases(ctx, c, index)
		}()
	}
	if needMappings {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mp, mappingsErr = c.IndexMappings(ctx, index)
		}()
	}
	if needSettings {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, settingsErr = c.IndexSettings(ctx, index)
		}()
	}
	wg.Wait()

	res := &render.InspectResult{
		Index:          index,
		MatchedIndices: matchedIndices,
		Summary:        summary,
		Aliases:        aliases,
	}
	if needMappings {
		if err := populateInspectMappings(res, mp, mappingsErr); err != nil {
			return nil, err
		}
	}
	if needSettings {
		if settingsErr != nil {
			return nil, settingsErr
		}
		if res.MatchedIndices == 0 && len(st) > 0 {
			res.MatchedIndices = len(st)
		}
		res.Settings = st
	}
	if wantSample > 0 {
		if err := populateInspectSampleDocs(ctx, c, index, opts, explicitSection, allClosed, wantSample, res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func lookupInspectAliases(ctx context.Context, c *client.Client, index string) []client.AliasInfo {
	if scoped, aerr := c.IndexAliases(ctx, index); aerr == nil {
		return scoped
	}
	all, aerr := c.CatAliases(ctx, "")
	if aerr != nil {
		return nil
	}
	var aliases []client.AliasInfo
	for _, al := range all {
		if strings.EqualFold(al.Index, index) || strings.EqualFold(al.Alias, index) {
			aliases = append(aliases, al)
		}
	}
	return aliases
}

func populateInspectMappings(res *render.InspectResult, mp map[string]any, mappingsErr error) error {
	if mappingsErr != nil {
		return mappingsErr
	}
	if res.MatchedIndices == 0 && len(mp) > 0 {
		res.MatchedIndices = len(mp)
	}
	res.MappingRoot = diff.DescribeRootMappingOptions(mp)
	res.Mappings = render.FlattenMappings(mp)
	if res.Mappings == nil {
		res.Mappings = []render.FieldMapping{}
	}
	for _, m := range res.Mappings {
		if strings.Contains(m.Type, "|") {
			res.Warnings = append(res.Warnings, fmt.Sprintf("mapping conflict on field %q across indices: %s", m.Path, m.Type))
		}
	}
	return nil
}

func populateInspectSampleDocs(
	ctx context.Context,
	c *client.Client,
	index string,
	opts inspectOptions,
	explicitSection bool,
	allClosed bool,
	wantSample int,
	res *render.InspectResult,
) error {
	if !opts.sampleSet && allClosed {
		res.SampleWarning = "skipped sample_docs: index is closed"
		return nil
	}
	sr, err := c.Search(ctx, index, "", nil, wantSample, "", nil)
	if err != nil {
		code := exitcode.CodeOf(err)
		if !opts.sampleSet && !explicitSection && (code == exitcode.BadRequest || code == exitcode.Critical) {
			res.SampleWarning = "sample_docs unavailable: " + redact.SanitizeInline(err.Error())
			return nil
		}
		return err
	}
	if opts.rawOut {
		res.SampleDocs = sr.Hits
	} else {
		res.SampleDocs = render.CompactSearchHits(sr.Hits)
	}
	res.TotalHits = sr.TotalHits
	return nil
}

func lookupIndexSummary(ctx context.Context, c *client.Client, index string) (*client.IndexInfo, int, bool) {
	indices, err := c.CatIndices(ctx, index)
	if err != nil || len(indices) == 0 {
		return nil, 0, false
	}
	allClosed := true
	for i := range indices {
		if !strings.EqualFold(strings.TrimSpace(indices[i].Status), "close") {
			allClosed = false
			break
		}
	}
	for i := range indices {
		if indices[i].Index == index {
			isClosed := strings.EqualFold(strings.TrimSpace(indices[i].Status), "close")
			return &indices[i], 1, isClosed
		}
	}
	if len(indices) == 1 {
		return &indices[0], 1, allClosed
	}
	return aggregateIndexSummary(index, indices, allClosed), len(indices), allClosed
}

func aggregateIndexSummary(target string, indices []client.IndexInfo, allClosed bool) *client.IndexInfo {
	status := "open"
	if allClosed {
		status = "close"
	}
	agg := &client.IndexInfo{
		Index:  target,
		Status: status,
	}
	bestRank := 0
	for _, idx := range indices {
		agg.Primary += idx.Primary
		agg.Replica += idx.Replica
		agg.DocsCount += idx.DocsCount
		agg.DocsDeleted += idx.DocsDeleted
		agg.StoreBytes += idx.StoreBytes
		agg.PriStoreBytes += idx.PriStoreBytes
		if r := healthSeverityRank(idx.Health); r > bestRank {
			bestRank = r
			agg.Health = strings.ToLower(strings.TrimSpace(idx.Health))
		}
	}
	return agg
}

func healthSeverityRank(h string) int {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "red":
		return 3
	case "yellow":
		return 2
	case "green":
		return 1
	default:
		return 0
	}
}

func writeInspectResult(rt *cliRuntime, res *render.InspectResult) error {
	if rt.useJSON() {
		return rt.writeJSON(res)
	}
	if rt.shortFlag {
		_, err := rt.output().Write([]byte(render.InspectShort(res, rt.styles())))
		return err
	}
	_, err := rt.output().Write([]byte(render.InspectText(res, rt.styles())))
	return err
}
