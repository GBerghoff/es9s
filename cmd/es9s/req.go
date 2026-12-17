package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func newReqCmd(rt *cliRuntime) *cobra.Command {
	var bodyRaw string

	cmd := &cobra.Command{
		Use:   "req <METHOD> <PATH>",
		Short: "Send a raw REST request (mutating methods require --allow-write)",
		Example: `  es9s req GET /_cluster/settings
  es9s req POST /_query -d @esql.json
  es9s req POST /_plugins/_ppl -d @ppl.json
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
			ctx, cancel := context.WithTimeout(cmd.Context(), cfg.Timeout)
			defer cancel()

			resp, reqErr := c.RawRequest(ctx, method, path, bodyBytes)
			if resp != nil && len(bytes.TrimSpace(resp.Body)) > 0 {
				if rt.useJSON() {
					trimmed := bytes.TrimSpace(resp.Body)
					if json.Valid(trimmed) {
						var indented bytes.Buffer
						if ierr := json.Indent(&indented, trimmed, "", "  "); ierr == nil {
							indented.WriteByte('\n')
							_, _ = rt.output().Write(redact.EscapeJSONControls(indented.Bytes()))
						}
					} else {
						_ = render.WriteJSON(rt.output(), map[string]any{
							"status_code": resp.StatusCode,
							"body":        string(trimmed),
						})
					}
				} else {
					var werr error
					if rt.shortFlag {
						_, werr = rt.output().Write([]byte(render.RawShort(resp, rt.styles())))
					} else {
						_, werr = rt.output().Write([]byte(render.RawText(resp, rt.styles())))
					}
					if reqErr == nil {
						return werr
					}
				}
			}

			if reqErr != nil {
				return reqErr
			}
			if resp != nil && len(bytes.TrimSpace(resp.Body)) == 0 {
				if rt.useJSON() {
					return render.WriteJSON(rt.output(), resp)
				}
				if rt.shortFlag {
					_, werr := rt.output().Write([]byte(render.RawShort(resp, rt.styles())))
					return werr
				}
				_, werr := rt.output().Write([]byte(render.RawText(resp, rt.styles())))
				return werr
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&bodyRaw, "data", "d", "", "JSON request body, @file path, or - for stdin")
	return cmd
}
