package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/render"
)

var pplEndpoints = []string{
	"/_plugins/_ppl",
	"/_opendistro/_ppl",
	"/_ppl",
}

type queryModeFlags struct {
	indexFlag   string
	luceneQuery string
	dslRaw      string
	esqlRaw     string
	pplRaw      string
	size        int
	sortExpr    string
	fieldsCSV   string
	rawOut      bool
}

func newQueryCmd(rt *cliRuntime) *cobra.Command {
	var opts queryModeFlags

	cmd := &cobra.Command{
		Use:   "query [index]",
		Short: "Execute a read-only search, ES|QL, or PPL query",
		Example: `  es9s query logs-checkout -q "status:502" --size 10
  es9s query "payments*" -q "*" --fields @timestamp,status,trace_id --json
  es9s query payments-read -d @query.json
  echo '{"query":{"match_all":{}}}' | es9s query logs-checkout -d -
  es9s query --esql "FROM logs-* | WHERE status >= 500 | STATS errors = COUNT(*) BY service | LIMIT 10"
  es9s query --ppl "source=logs-* | where status >= 500 | stats count() as errors by service"`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dialect, pipeRaw, err := validateQueryFlags(cmd, args, opts)
			if err != nil {
				return err
			}
			if dialect != "" {
				return runTabularQuery(cmd, rt, dialect, pipeRaw, opts.size, opts.rawOut)
			}
			return runSearchQuery(cmd, rt, args, opts)
		},
	}

	cmd.Flags().StringVar(&opts.indexFlag, "index", "", "Optional index name or glob pattern (defaults to _all)")
	cmd.Flags().StringVarP(&opts.luceneQuery, "query", "q", "", "Lucene query string (e.g. 'status:500')")
	cmd.Flags().StringVarP(&opts.dslRaw, "data", "d", "", "JSON Query DSL body, @file path, or - for stdin")
	cmd.Flags().StringVar(&opts.esqlRaw, "esql", "", "ES|QL pipe query string, @file path, or - for stdin")
	cmd.Flags().StringVar(&opts.pplRaw, "ppl", "", "OpenSearch PPL pipe query string, @file path, or - for stdin")
	cmd.Flags().IntVar(&opts.size, "size", 10, "Maximum search hits to return (default 10; 0 for counts/aggs, max 10000; caps --esql/--ppl rows when explicitly set)")
	cmd.Flags().StringVar(&opts.sortExpr, "sort", "", "Sort expression (e.g. timestamp:desc)")
	cmd.Flags().StringVar(&opts.fieldsCSV, "fields", "", "Comma-separated _source fields to include")
	cmd.Flags().BoolVar(&opts.rawOut, "raw", false, "Keep full numeric vector arrays in output")
	return cmd
}

func validateQueryFlags(cmd *cobra.Command, args []string, opts queryModeFlags) (string, string, error) {
	if opts.size < 0 || opts.size > 10000 {
		return "", "", exitcode.New(exitcode.BadRequest, "--size must be between 0 and 10000", nil)
	}

	flags := cmd.Flags()
	hasQ := flags.Changed("query") || strings.TrimSpace(opts.luceneQuery) != ""
	hasD := flags.Changed("data") || strings.TrimSpace(opts.dslRaw) != ""
	hasESQL := flags.Changed("esql") || strings.TrimSpace(opts.esqlRaw) != ""
	hasPPL := flags.Changed("ppl") || strings.TrimSpace(opts.pplRaw) != ""

	activeModes := 0
	for _, active := range []bool{hasQ, hasD, hasESQL, hasPPL} {
		if active {
			activeModes++
		}
	}
	if activeModes > 1 {
		if hasQ && hasD && !hasESQL && !hasPPL {
			return "", "", exitcode.New(exitcode.BadRequest, "--query and --data cannot be combined", nil)
		}
		return "", "", exitcode.New(exitcode.BadRequest, "--esql, --ppl, --query, and --data are mutually exclusive and cannot be combined", nil)
	}

	if !hasESQL && !hasPPL {
		return "", "", nil
	}

	if len(args) > 0 || flags.Changed("index") || strings.TrimSpace(opts.indexFlag) != "" {
		return "", "", exitcode.New(
			exitcode.BadRequest,
			`index argument is not used with --esql/--ppl; specify the source inside the query (e.g. "FROM index | LIMIT 10")`,
			nil,
		)
	}
	if flags.Changed("sort") || flags.Changed("fields") {
		return "", "", exitcode.New(
			exitcode.BadRequest,
			"--sort and --fields cannot be combined with --esql/--ppl; filter and sort inside the pipe query",
			nil,
		)
	}

	if hasESQL {
		return "esql", opts.esqlRaw, nil
	}
	return "ppl", opts.pplRaw, nil
}

func runSearchQuery(cmd *cobra.Command, rt *cliRuntime, args []string, opts queryModeFlags) error {
	targetIdx, err := resolveTargetFlagOrArg(cmd, args, "index", opts.indexFlag)
	if err != nil {
		return err
	}
	if targetIdx == "" {
		targetIdx = "_all"
	}

	hasD := cmd.Flags().Changed("data") || strings.TrimSpace(opts.dslRaw) != ""
	dslBytes, err := readDataOrFile(rt.stdin, opts.dslRaw)
	if err != nil {
		return err
	}
	if hasD && len(bytes.TrimSpace(dslBytes)) == 0 {
		return exitcode.New(exitcode.BadRequest, "--data query body cannot be empty", nil)
	}

	var fields []string
	if strings.TrimSpace(opts.fieldsCSV) != "" {
		parts := strings.Split(opts.fieldsCSV, ",")
		fields = make([]string, 0, len(parts))
		for _, f := range parts {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				fields = append(fields, trimmed)
			}
		}
	}

	c, cfg, err := rt.buildClient(cmd)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
	defer cancel()

	sr, err := c.SearchWithOptions(ctx, client.SearchOptions{
		Index:        targetIdx,
		Query:        opts.luceneQuery,
		DSL:          dslBytes,
		Size:         opts.size,
		SizeExplicit: cmd.Flags().Changed("size"),
		Sort:         opts.sortExpr,
		Fields:       fields,
	})
	if err != nil {
		return appendPowerShellJSONHint(err, dslBytes)
	}
	if !opts.rawOut {
		sr.Hits = render.CompactSearchHits(sr.Hits)
	}

	if rt.useJSON() {
		return rt.writeJSON(sr)
	}
	if rt.shortFlag {
		_, werr := rt.output().Write([]byte(render.SearchShort(sr, rt.styles())))
		return werr
	}
	_, werr := rt.output().Write([]byte(render.SearchText(sr, rt.styles())))
	return werr
}

func runTabularQuery(cmd *cobra.Command, rt *cliRuntime, dialect, rawArg string, size int, rawOut bool) error {
	queryBytes, err := readDataOrFile(rt.stdin, rawArg)
	if err != nil {
		return err
	}
	queryText := strings.TrimSpace(string(queryBytes))
	if queryText == "" {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("--%s query cannot be empty", dialect), nil)
	}

	reqBody, err := json.Marshal(struct {
		Query string `json:"query"`
	}{Query: queryText})
	if err != nil {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("encode --%s request body", dialect), err)
	}

	c, cfg, err := rt.buildClient(cmd)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
	defer cancel()

	var respBytes []byte
	if dialect == "esql" {
		var status int
		status, respBytes, err = c.Do(ctx, "POST", "/_query?format=json", reqBody)
		if err != nil {
			err = maybeAppendESQLVersionHint(status, respBytes, err)
		}
	} else {
		respBytes, err = executePPLQuery(ctx, c, reqBody)
	}
	if err != nil {
		return err
	}

	maxRows := 0
	if cmd.Flags().Changed("size") && size > 0 {
		maxRows = size
	}
	tab, err := render.ParseTabularResult(dialect, respBytes, !rawOut, maxRows)
	if err != nil {
		var ce *exitcode.CodedError
		if errors.As(err, &ce) {
			return err
		}
		return exitcode.New(tabularErrorExitCode(respBytes), fmt.Sprintf("%s query failed", dialect), err)
	}

	if rt.useJSON() {
		return rt.writeJSON(tab)
	}
	if rt.shortFlag {
		_, werr := rt.output().Write([]byte(render.TabularShort(tab, rt.styles())))
		return werr
	}
	_, werr := rt.output().Write([]byte(render.TabularText(tab, rt.styles())))
	return werr
}

func executePPLQuery(ctx context.Context, c *client.Client, reqBody []byte) ([]byte, error) {
	var firstErr error
	var specific404Err error
	for _, ep := range pplEndpoints {
		status, respBytes, err := c.Do(ctx, "POST", ep, reqBody)
		if err == nil {
			return respBytes, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		missing := isPPLHandlerMissing(status, respBytes, ep)
		if !missing && status != http.StatusNotFound {
			return nil, err
		}
		if !missing && specific404Err == nil {
			specific404Err = err
		}
	}
	if specific404Err != nil {
		return nil, specific404Err
	}
	return nil, firstErr
}

func isPPLHandlerMissing(status int, body []byte, endpoint string) bool {
	if status != http.StatusNotFound && status != http.StatusBadRequest && status != http.StatusMethodNotAllowed {
		return false
	}
	lower := strings.ToLower(string(body))
	for _, marker := range []string{
		"no handler found",
		"incorrect http method",
		"invalid_index_name_exception",
		"unrecognized",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if status == http.StatusNotFound {
		trimmed := strings.TrimSpace(lower)
		if trimmed == "" ||
			strings.Contains(lower, `"no such index"}`) ||
			strings.Contains(lower, "_plugins") ||
			strings.Contains(lower, "_opendistro") ||
			strings.Contains(lower, strings.ToLower(endpoint)) {
			return true
		}
	}
	return false
}

const esqlVersionHint = "(hint: ES|QL requires Elasticsearch 8.11+; on OpenSearch use --ppl)"

func maybeAppendESQLVersionHint(status int, body []byte, err error) error {
	if err == nil {
		return nil
	}
	if status != http.StatusBadRequest && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		return err
	}
	if status == http.StatusMethodNotAllowed {
		return exitcode.New(exitcode.CodeOf(err), err.Error()+" "+esqlVersionHint, nil)
	}
	combined := strings.ToLower(string(body) + " " + err.Error())
	for _, marker := range []string{
		"invalid_index_name_exception",
		"must not start with '_'",
		"no handler found",
		"incorrect http method",
	} {
		if strings.Contains(combined, marker) {
			return exitcode.New(exitcode.CodeOf(err), err.Error()+" "+esqlVersionHint, nil)
		}
	}
	return err
}

func tabularErrorExitCode(raw []byte) int {
	var env struct {
		Status client.FlexString `json:"status"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &env) == nil {
		if st, err := strconv.Atoi(strings.TrimSpace(string(env.Status))); err == nil {
			switch {
			case st == http.StatusUnauthorized || st == http.StatusForbidden:
				return exitcode.Auth
			case st >= 500:
				return exitcode.Critical
			}
		}
	}
	return exitcode.BadRequest
}
