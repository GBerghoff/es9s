package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func newReqCmd(rt *cliRuntime) *cobra.Command {
	var bodyRaw string

	cmd := &cobra.Command{
		Use:   "req <METHOD> <PATH>",
		Short: "Send a raw REST request (mutating methods require --allow-write)",
		Example: `  es9s req GET /_cluster/settings
  es9s req GET /_nodes/stats --compact --json
  es9s req POST /_query -d @esql.json
  es9s req POST /vectors/_search --compact -d '{"size":5}'
  echo '{"query":{"match_all":{}}}' | es9s req POST /logs-checkout/_search -d -
  echo '{"index":{"number_of_replicas":0}}' | es9s req PUT /billing-ledger/_settings --allow-write -d -`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			method := strings.ToUpper(strings.TrimSpace(args[0]))
			path := strings.TrimSpace(args[1])

			bodyBytes, err := readDataOrFile(rt.stdin, bodyRaw)
			if err != nil {
				return err
			}

			c, cfg, err := rt.buildClient(cmd)
			if err != nil {
				return err
			}
			defer c.Close()

			if err := validateReqBodyJSON(method, path, cfg.AllowWrite, bodyBytes); err != nil {
				return err
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			resp, reqErr := c.RawRequest(ctx, method, path, bodyBytes)
			reqErr = appendPowerShellJSONHint(reqErr, bodyBytes)
			return writeReqResult(rt, resp, reqErr, rt.compactFlag)
		},
	}

	cmd.Flags().StringVarP(&bodyRaw, "data", "d", "", "JSON request body, @file path, or - for stdin")
	return cmd
}

func validateReqBodyJSON(method, path string, allowWrite bool, body []byte) error {
	if !looksLikeQuoteStrippedJSON(body) {
		return nil
	}
	if err := client.CheckWriteGuard(method, path, allowWrite); err != nil {
		return err
	}
	var raw json.RawMessage
	err := json.Unmarshal(bytes.TrimSpace(body), &raw)
	if err == nil {
		return nil
	}
	return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid JSON request body: %v %s", err, powershellQuoteHint), nil)
}

func writeReqResult(rt *cliRuntime, resp *client.RawResponse, reqErr error, compact bool) error {
	if resp != nil && len(bytes.TrimSpace(resp.Body)) > 0 {
		if compact {
			if trimmedBody := bytes.TrimSpace(resp.Body); json.Valid(trimmedBody) {
				resp.Body = render.CompactJSONBytes(trimmedBody)
			}
		}
		werr := writeNonEmptyRawResponse(rt, resp)
		if reqErr == nil {
			return werr
		}
	}
	if reqErr != nil {
		return reqErr
	}
	if resp != nil && len(bytes.TrimSpace(resp.Body)) == 0 {
		return writeEmptyRawResponse(rt, resp)
	}
	return nil
}

func writeNonEmptyRawResponse(rt *cliRuntime, resp *client.RawResponse) error {
	if rt.useJSON() {
		trimmed := bytes.TrimSpace(resp.Body)
		if json.Valid(trimmed) {
			var outBuf bytes.Buffer
			if rt.compactFlag {
				if cerr := json.Compact(&outBuf, trimmed); cerr == nil {
					outBuf.WriteByte('\n')
					_, werr := rt.output().Write(redact.EscapeJSONControls(outBuf.Bytes()))
					return werr
				}
			}
			if ierr := json.Indent(&outBuf, trimmed, "", "  "); ierr == nil {
				outBuf.WriteByte('\n')
				_, werr := rt.output().Write(redact.EscapeJSONControls(outBuf.Bytes()))
				return werr
			}
			return nil
		}
		return rt.writeJSON(map[string]any{
			"status_code": resp.StatusCode,
			"body":        string(trimmed),
		})
	}
	if rt.shortFlag {
		_, werr := rt.output().Write([]byte(render.RawShort(resp, rt.styles())))
		return werr
	}
	_, werr := rt.output().Write([]byte(render.RawText(resp, rt.styles())))
	return werr
}

func writeEmptyRawResponse(rt *cliRuntime, resp *client.RawResponse) error {
	if rt.useJSON() {
		return rt.writeJSON(resp)
	}
	if rt.shortFlag {
		_, werr := rt.output().Write([]byte(render.RawShort(resp, rt.styles())))
		return werr
	}
	_, werr := rt.output().Write([]byte(render.RawText(resp, rt.styles())))
	return werr
}
