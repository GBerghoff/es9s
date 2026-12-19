package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func runSnapshotsCLI(cfgPath string, tty bool, args ...string) (stdout string, stderr string, code int) {
	var outBuf, errBuf bytes.Buffer
	rt := &cliRuntime{
		stdin:  strings.NewReader(""),
		stdout: &outBuf,
		stderr: &errBuf,
		env:    func(string) string { return "" },
		isTTY:  func(any) bool { return tty },
	}
	cw := &countingWriter{w: rt.stdout}
	rt.out = cw
	defer func() { rt.out = nil }()

	root := newRootCmd(rt)
	root.AddCommand(newSnapshotsCmd(rt))
	root.SetArgs(append([]string{"--config", cfgPath}, args...))

	err := root.Execute()
	if err != nil {
		var ce *exitcode.CodedError
		if !errors.As(err, &ce) {
			err = exitcode.New(exitcode.BadRequest, err.Error(), nil)
		}
		if rt.useJSON() && cw.n == 0 && err.Error() != "" {
			_ = render.WriteJSON(cw, map[string]any{
				"error":     true,
				"exit_code": exitcode.CodeOf(err),
				"message":   redact.SanitizeInline(err.Error()),
			})
		}
		if msg := err.Error(); msg != "" {
			_, _ = errBuf.WriteString(redact.SanitizeInline(msg) + "\n")
		}
		return outBuf.String(), errBuf.String(), exitcode.CodeOf(err)
	}
	return outBuf.String(), errBuf.String(), exitcode.OK
}

func TestCLISnapshotsJSONTextShortAndFilters(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_snapshot":
			_, _ = w.Write([]byte(`{
				"s3-prod": {
					"type": "s3",
					"settings": {"bucket": "prod-es-bkt", "base_path": "daily", "secret_key": "AWS_SECRET_VAL"}
				},
				"fs-archive": {
					"type": "fs",
					"settings": {"location": "/mnt/archive"}
				}
			}`))
		case "/_cat/snapshots/s3-prod":
			_, _ = w.Write([]byte(`[
				{"id":"snap-old","status":"SUCCESS","start_epoch":"1700000100","start_time":"01:00:00","duration":"1.2m","indices":"10","successful_shards":"20","failed_shards":"0","total_shards":"20"},
				{"id":"snap-partial","status":"PARTIAL","start_epoch":"1700000500","start_time":"02:00:00","duration":"2.0m","indices":"10","successful_shards":"18","failed_shards":"2","total_shards":"20"},
				{"id":"snap-new","status":"IN_PROGRESS","start_epoch":"1700000900","start_time":"03:00:00","duration":"30s","indices":"10","successful_shards":"5","failed_shards":"0","total_shards":"20"}
			]`))
		case "/_cat/snapshots/fs-archive":
			_, _ = w.Write([]byte(`[
				{"id":"snap-fail","status":"FAILED","start_epoch":"1700000700","start_time":"02:30:00","duration":"10s","indices":"4","successful_shards":"0","failed_shards":"8","total_shards":"8"}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Default JSON output (piped) sorted newest-first across all repos.
	jsonOut, errOut, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--url", srv.URL)
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("snapshots --json failed: code=%d err=%q out=%q", code, errOut, jsonOut)
	}
	if strings.Contains(jsonOut, "AWS_SECRET_VAL") {
		t.Fatalf("snapshot secret leaked into output:\n%s", jsonOut)
	}
	var parsed render.SnapshotsResult
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("unmarshal snapshots JSON: %v\n%s", err, jsonOut)
	}
	if len(parsed.Repositories) != 2 || len(parsed.Snapshots) != 4 {
		t.Fatalf("expected 2 repos and 4 snapshots, got %+v", parsed)
	}
	if parsed.Snapshots[0].ID != "snap-new" || parsed.Snapshots[1].ID != "snap-fail" || parsed.Snapshots[2].ID != "snap-partial" || parsed.Snapshots[3].ID != "snap-old" {
		t.Fatalf("expected StartEpoch descending order, got %+v", parsed.Snapshots)
	}

	// 2. --failed + --limit 1 returns only the newest failed/partial/incompatible snapshot.
	failedOut, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--url", srv.URL, "--failed", "--limit", "1")
	if code != exitcode.OK {
		t.Fatalf("snapshots --failed --limit 1 failed: code=%d", code)
	}
	var failedParsed render.SnapshotsResult
	if err := json.Unmarshal([]byte(failedOut), &failedParsed); err != nil {
		t.Fatal(err)
	}
	if len(failedParsed.Snapshots) != 1 || failedParsed.Snapshots[0].ID != "snap-fail" {
		t.Fatalf("expected only newest failed snapshot snap-fail, got %+v", failedParsed.Snapshots)
	}

	// 3. Positional [repository] in --text mode & --repo in --short mode.
	textOut, _, code := runSnapshotsCLI(cfgPath, true, "snapshots", "s3-prod", "--url", srv.URL, "--text", "--no-color")
	if code != exitcode.OK || !strings.Contains(textOut, "SHARDS (ok/fail)") || !strings.Contains(textOut, "snap-partial") || strings.Contains(textOut, "fs-archive") {
		t.Fatalf("unexpected snapshots --text scoped output (code=%d):\n%s", code, textOut)
	}

	shortOut, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--repo", "s3-prod", "--url", srv.URL, "--short", "--no-color")
	if code != exitcode.OK || !strings.Contains(shortOut, "repos: 1  snapshots: 3 (ok=1 in_progress=1 failed=1)") {
		t.Fatalf("unexpected snapshots --short output (code=%d):\n%s", code, shortOut)
	}

	// 4. Error handling: both positional and --repo, negative --limit, or explicit nonexistent repo.
	if _, _, code = runSnapshotsCLI(cfgPath, true, "snapshots", "s3-prod", "--repo", "s3-prod", "--url", srv.URL); code != exitcode.BadRequest {
		t.Fatalf("expected exit 5 when combining positional repo and --repo, got %d", code)
	}
	if _, _, code = runSnapshotsCLI(cfgPath, true, "snapshots", "--limit", "-1", "--url", srv.URL); code != exitcode.BadRequest {
		t.Fatalf("expected exit 5 for negative --limit, got %d", code)
	}
	if _, errOut, code = runSnapshotsCLI(cfgPath, false, "snapshots", "--repo", "missing-repo", "--url", srv.URL); code != exitcode.BadRequest || !strings.Contains(errOut, `snapshot repository "missing-repo" not found`) {
		t.Fatalf("expected exit 5 for nonexistent --repo, got code=%d err=%q", code, errOut)
	}
	if _, errOut, code = runSnapshotsCLI(cfgPath, true, "snapshots", "missing-repo", "--url", srv.URL); code != exitcode.BadRequest || !strings.Contains(errOut, `snapshot repository "missing-repo" not found`) {
		t.Fatalf("expected exit 5 for nonexistent positional repo, got code=%d err=%q", code, errOut)
	}

	// 5. Wildcard and comma-list patterns populate Repository on every snapshot; unmatched wildcard exits 0.
	wildOut, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "s3-*,fs-*", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("wildcard snapshots failed: code=%d", code)
	}
	var wildParsed render.SnapshotsResult
	if err := json.Unmarshal([]byte(wildOut), &wildParsed); err != nil {
		t.Fatal(err)
	}
	if len(wildParsed.Snapshots) != 4 {
		t.Fatalf("expected 4 snapshots across wildcard repos, got %d", len(wildParsed.Snapshots))
	}
	for _, s := range wildParsed.Snapshots {
		if s.Repository == "" {
			t.Fatalf("expected Repository populated on every snapshot, got %+v", s)
		}
	}

	emptyWildOut, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "staging-*", "--url", srv.URL)
	if code != exitcode.OK || !strings.Contains(emptyWildOut, `"repositories": []`) || !strings.Contains(emptyWildOut, `"snapshots": []`) {
		t.Fatalf("expected unmatched wildcard repo pattern to exit 0 with empty arrays, got code=%d out=%s", code, emptyWildOut)
	}
}

func TestCLISnapshotsEmptyClusterEmitsEmptyArrays(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	out, errOut, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--url", srv.URL)
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("empty snapshots failed: code=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "null") || !strings.Contains(out, `"repositories": []`) || !strings.Contains(out, `"snapshots": []`) {
		t.Fatalf("expected empty JSON slices (never null), got:\n%s", out)
	}

	if _, errOut, code = runSnapshotsCLI(cfgPath, false, "snapshots", "nonexistent", "--url", srv.URL); code != exitcode.BadRequest || !strings.Contains(errOut, `snapshot repository "nonexistent" not found`) {
		t.Fatalf("expected exit 5 for explicit repo on empty cluster, got code=%d err=%q", code, errOut)
	}
}

func TestCLISnapshotsEnrichedDetailSLMUncoveredAndCompactJSON(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	var catIndicesCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_snapshot":
			_, _ = w.Write([]byte(`{"dr-repo":{"type":"fs","settings":{"location":"/tmp/repo"}}}`))
		case "/_cat/snapshots/dr-repo":
			_, _ = w.Write([]byte(`[{"id":"snap-1","status":"PARTIAL","start_epoch":"1700000000","start_time":"01:00:00","duration":"200ms","indices":"2","successful_shards":"1","failed_shards":"1","total_shards":"2"}]`))
		case "/_snapshot/dr-repo/_all":
			_, _ = w.Write([]byte(`{"snapshots":[{"snapshot":"snap-1","indices":["orders","analytics"],"include_global_state":false,"failures":[{"index":"analytics","shard_id":0,"reason":"primary shard is not allocated","status":"INTERNAL_SERVER_ERROR"}]}]}`))
		case "/_slm/status":
			_, _ = w.Write([]byte(`{"operation_mode":"RUNNING"}`))
		case "/_slm/policy":
			_, _ = w.Write([]byte(`{}`))
		case "/_cat/indices":
			catIndicesCalls.Add(1)
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"orders","pri":"1","rep":"0"},{"health":"green","status":"open","index":"billing","pri":"1","rep":"0"},{"health":"red","status":"open","index":"analytics","pri":"1","rep":"0"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	// Scoped repo or --failed must skip /_cat/indices completely.
	if _, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "dr-repo", "--url", srv.URL); code != exitcode.OK {
		t.Fatalf("snapshots dr-repo failed: code=%d", code)
	}
	if _, _, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--failed", "--url", srv.URL); code != exitcode.OK {
		t.Fatalf("snapshots --failed failed: code=%d", code)
	}
	if got := catIndicesCalls.Load(); got != 0 {
		t.Fatalf("expected 0 /_cat/indices calls for scoped repo or --failed, got %d", got)
	}

	compactOut, errOut, code := runSnapshotsCLI(cfgPath, false, "snapshots", "--url", srv.URL, "--json", "-c")
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("snapshots --json -c failed: code=%d err=%q", code, errOut)
	}
	if strings.Count(strings.TrimSpace(compactOut), "\n") != 0 {
		t.Fatalf("expected single-line compact JSON with -c, got:\n%s", compactOut)
	}
	var res render.SnapshotsResult
	if err := json.Unmarshal([]byte(compactOut), &res); err != nil {
		t.Fatalf("invalid compact JSON: %v\n%s", err, compactOut)
	}
	if res.SLM == nil || res.SLM.OperationMode != "RUNNING" || res.SLM.PolicyCount == nil || *res.SLM.PolicyCount != 0 {
		t.Fatalf("expected SLM RUNNING with 0 policies, got %+v", res.SLM)
	}
	if strings.Join(res.UncoveredIndices, ",") != "analytics,billing" {
		t.Fatalf("expected analytics (failed shard) and billing (omitted) in uncovered_indices, got %+v", res.UncoveredIndices)
	}
	if len(res.Snapshots) != 1 || len(res.Snapshots[0].Failures) != 1 || res.Snapshots[0].Failures[0].Reason != "primary shard is not allocated" {
		t.Fatalf("expected enriched snapshot failures, got %+v", res.Snapshots)
	}

	txtOut, _, code := runSnapshotsCLI(cfgPath, true, "snapshots", "--url", srv.URL, "--text", "--no-color")
	if code != exitcode.OK || !strings.Contains(txtOut, "SLM: RUNNING (0 policies)") || !strings.Contains(txtOut, "UNCOVERED USER INDICES: analytics, billing") || !strings.Contains(txtOut, "primary shard is not allocated") {
		t.Fatalf("unexpected enriched snapshots --text output:\n%s", txtOut)
	}
}
