package main

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

func newQueryCmd(rt *cliRuntime) *cobra.Command {
	var (
		luceneQuery string
		dslRaw      string
		size        int
		sortExpr    string
		fieldsCSV   string
		rawOut      bool
	)

	cmd := &cobra.Command{
		Use:   "query [index]",
		Short: "Execute a read-only search query against an index or pattern",
		Example: `  es9s query logs-checkout -q "status:502" --size 10
  es9s query "payments*" -q "*" --fields @timestamp,status,trace_id --json
  es9s query payments-read -d @query.json
  echo '{"query":{"match_all":{}}}' | es9s query logs-checkout -d -`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index := "_all"
			if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
				index = strings.TrimSpace(args[0])
			}
			if size <= 0 {
				return exitcode.New(exitcode.BadRequest, "--size must be > 0", nil)
			}
			if strings.TrimSpace(luceneQuery) != "" && strings.TrimSpace(dslRaw) != "" {
				return exitcode.New(exitcode.BadRequest, "--query and --data cannot be combined", nil)
			}

			dslBytes, err := readDataOrFile(rt.stdin, dslRaw)
			if err != nil {
				return err
			}

			var fields []string
			if strings.TrimSpace(fieldsCSV) != "" {
				for _, f := range strings.Split(fieldsCSV, ",") {
					trimmed := strings.TrimSpace(f)
					if trimmed != "" {
						fields = append(fields, trimmed)
					}
				}
			}

			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			sr, err := c.Search(ctx, index, luceneQuery, dslBytes, size, sortExpr, fields)
			if err != nil {
				return err
			}
			if !rawOut {
				sr.Hits = render.CompactSearchHits(sr.Hits)
			}

			if rt.useJSON() {
				return render.WriteJSON(rt.output(), sr)
			}
			if rt.shortFlag {
				_, werr := rt.output().Write([]byte(render.SearchShort(sr, rt.styles())))
				return werr
			}
			_, werr := rt.output().Write([]byte(render.SearchText(sr, rt.styles())))
			return werr
		},
	}

	cmd.Flags().StringVarP(&luceneQuery, "query", "q", "", "Lucene query string (e.g. 'status:500')")
	cmd.Flags().StringVarP(&dslRaw, "data", "d", "", "JSON Query DSL body, @file path, or - for stdin")
	cmd.Flags().IntVar(&size, "size", 10, "Maximum number of hits to return")
	cmd.Flags().StringVar(&sortExpr, "sort", "", "Sort expression (e.g. timestamp:desc)")
	cmd.Flags().StringVar(&fieldsCSV, "fields", "", "Comma-separated _source fields to include")
	cmd.Flags().BoolVar(&rawOut, "raw", false, "Keep full numeric vector arrays in _source")
	return cmd
}
