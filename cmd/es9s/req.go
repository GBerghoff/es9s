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
	var rawOut bool

	cmd := &cobra.Command{
		Use:   "req <METHOD> <PATH>",
		Short: "Send a raw REST request (mutating methods require --allow-write)",
		Example: `  es9s req GET /_cluster/settings
  es9s req GET /_nodes/stats --compact --json
  es9s req POST /_query -d @esql.json
  es9s req POST /vectors/_search --raw -d '{"size":5}'
  echo '{"query":{"match_all":{}}}' | es9s req POST /logs-checkout/_search -d -
  echo '{"index":{"number_of_replicas":0}}' | es9s req PUT /billing-ledger/_settings --allow-write -d -`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			method := strings.ToUpper(strings.TrimSpace(args[0]))
			path := normalizeReqPath(strings.TrimSpace(args[1]), rt.env)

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
			return writeReqResult(rt, resp, reqErr, rawOut)
		},
	}

	cmd.Flags().StringVarP(&bodyRaw, "data", "d", "", "JSON request body, @file path, or - for stdin")
	cmd.Flags().BoolVar(&rawOut, "raw", false, "Keep full numeric vector arrays in output")
	return cmd
}

// normalizeReqPath reverses MSYS2 / Git Bash automatic POSIX-to-Windows path
// conversion when a leading-slash REST endpoint (e.g. "/_ingest/pipeline") is
// rewritten to "<EXEPATH>/_ingest/pipeline" (e.g. "C:/Program Files/Git/_ingest/pipeline").
func normalizeReqPath(rawPath string, getenv func(string) string) string {
	if rawPath == "" || getenv == nil {
		return rawPath
	}
	exePath := strings.TrimSpace(getenv("EXEPATH"))
	if exePath == "" {
		return rawPath
	}
	prefix := msysRootFromExePath(exePath)
	if len(prefix) < 2 || prefix[1] != ':' {
		return rawPath
	}
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	if strings.EqualFold(normalized, prefix) {
		return "/"
	}
	if len(normalized) > len(prefix) &&
		strings.EqualFold(normalized[:len(prefix)], prefix) &&
		normalized[len(prefix)] == '/' {
		return normalized[len(prefix):]
	}
	return rawPath
}

func msysRootFromExePath(exePath string) string {
	p := strings.TrimRight(strings.ReplaceAll(exePath, "\\", "/"), "/")
	lower := strings.ToLower(p)
	for _, suffix := range []string{"/usr/bin", "/bin"} {
		if strings.HasSuffix(lower, suffix) && len(p) > len(suffix)+2 {
			return p[:len(p)-len(suffix)]
		}
	}
	return p
}

func validateReqBodyJSON(method, path string, allowWrite bool, body []byte) error {
	if !looksLikeQuoteStrippedJSON(body) {
		return nil
	}
	if err := client.CheckWriteGuardWithBody(method, path, body, allowWrite); err != nil {
		return appendPowerShellJSONHint(err, body)
	}
	var raw json.RawMessage
	err := json.Unmarshal(bytes.TrimSpace(body), &raw)
	if err == nil {
		return nil
	}
	return exitcode.New(exitcode.BadRequest, fmt.Sprintf("invalid JSON request body: %v %s", err, powershellQuoteHint), nil)
}

func writeReqResult(rt *cliRuntime, resp *client.RawResponse, reqErr error, rawOut bool) error {
	if resp != nil && len(bytes.TrimSpace(resp.Body)) > 0 {
		werr := writeNonEmptyRawResponse(rt, resp, rawOut)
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

func writeNonEmptyRawResponse(rt *cliRuntime, resp *client.RawResponse, rawOut bool) error {
	if rt.useJSON() {
		trimmed := bytes.TrimSpace(resp.Body)
		minified := rt.compactFlag || !rt.jsonFlag
		if formatted, ok := formatRawJSONBody(trimmed, minified, rawOut); ok {
			_, werr := rt.output().Write(formatted)
			return werr
		}
		if !rt.jsonFlag && !rt.compactFlag {
			clean := redact.SanitizeTerminal(string(resp.Body))
			if !strings.HasSuffix(clean, "\n") {
				clean += "\n"
			}
			_, werr := rt.output().Write([]byte(clean))
			return werr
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
	displayResp := resp
	if !rawOut {
		if compacted := render.CompactJSONBytes(bytes.TrimSpace(resp.Body)); len(compacted) > 0 {
			cp := *resp
			cp.Body = compacted
			displayResp = &cp
		}
	}
	_, werr := rt.output().Write([]byte(render.RawText(displayResp, rt.styles())))
	return werr
}

func formatRawJSONBody(trimmed []byte, minified, rawOut bool) ([]byte, bool) {
	if len(trimmed) == 0 {
		return nil, false
	}
	if rawOut {
		var outBuf bytes.Buffer
		var err error
		if minified {
			err = json.Compact(&outBuf, trimmed)
		} else {
			err = json.Indent(&outBuf, trimmed, "", "  ")
		}
		if err != nil {
			return nil, false
		}
		outBuf.WriteByte('\n')
		return redact.EscapeJSONControls(outBuf.Bytes()), true
	}

	var compacted []byte
	if minified {
		compacted = render.CompactJSONBytesMinified(trimmed)
	} else {
		compacted = render.CompactJSONBytes(trimmed)
	}
	if len(compacted) == 0 {
		return nil, false
	}
	// render.CompactJSONBytes* returns the original slice unchanged when input is not valid JSON
	// (or on a zero-copy fast path when input is already canonical JSON without vectors).
	sameSlice := len(compacted) == len(trimmed) && &compacted[0] == &trimmed[0]
	if sameSlice {
		if !startsWithJSONValueByte(trimmed[0]) || !json.Valid(trimmed) {
			return nil, false
		}
		compacted = redact.EscapeJSONControls(compacted)
	}
	out := make([]byte, len(compacted)+1)
	copy(out, compacted)
	out[len(compacted)] = '\n'
	return out, true
}

func startsWithJSONValueByte(b byte) bool {
	switch b {
	case '{', '[', '"', 't', 'f', 'n', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	default:
		return false
	}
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
