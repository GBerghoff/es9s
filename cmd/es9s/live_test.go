//go:build live

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestLiveClusterCLI(t *testing.T) {
	liveURL := strings.TrimSpace(os.Getenv("ES9S_LIVE_URL"))
	if liveURL == "" {
		t.Fatal("ES9S_LIVE_URL must be set when running -tags=live")
	}
	wantFlavor := strings.TrimSpace(os.Getenv("ES9S_LIVE_FLAVOR"))
	cfgPath := filepath.Join(t.TempDir(), "missing.yaml")

	// 1. doctor --short & doctor --json (yellow due to SINGLE_NODE_REPLICA on payments-2026).
	shortOut, _, code := runTestCLI(cfgPath, true, "doctor", "--url", liveURL, "--short", "--no-color")
	if code != exitcode.Warning || !strings.Contains(shortOut, "SINGLE_NODE_REPLICA") {
		t.Fatalf("doctor --short failed (code=%d):\n%s", code, shortOut)
	}

	out, _, code := runTestCLI(cfgPath, false, "doctor", "--url", liveURL, "--json")
	if code != exitcode.Warning {
		t.Fatalf("doctor --json exit = %d, want 1\n%s", code, out)
	}
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\n%s", err, out)
	}
	if wantFlavor != "" && rep["flavor"] != wantFlavor {
		t.Fatalf("flavor = %v, want %q", rep["flavor"], wantFlavor)
	}

	// 2. indices shows both payments-2026 and .ds-logs-app data stream index without --include-system.
	out, _, code = runTestCLI(cfgPath, false, "indices", "--url", liveURL, "--json")
	if code != 0 || !strings.Contains(out, "payments-2026") || !strings.Contains(out, ".ds-logs-app") {
		t.Fatalf("indices failed (code=%d):\n%s", code, out)
	}

	// 3. shards --unassigned lists payments-2026 unassigned replica.
	out, _, code = runTestCLI(cfgPath, false, "shards", "--url", liveURL, "--unassigned", "--json")
	if code != 0 || !strings.Contains(out, "payments-2026") {
		t.Fatalf("shards --unassigned failed (code=%d):\n%s", code, out)
	}

	// 4. aliases --write-only lists payments-write.
	out, _, code = runTestCLI(cfgPath, false, "aliases", "--url", liveURL, "--write-only", "--json")
	if code != 0 || !strings.Contains(out, "payments-write") {
		t.Fatalf("aliases --write-only failed (code=%d):\n%s", code, out)
	}

	// 5. nodes, --thread-pools, --hot-threads, and tasks.
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", liveURL, "--json")
	if code != 0 || !strings.Contains(out, `"master": true`) {
		t.Fatalf("nodes failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", liveURL, "--thread-pools", "--json")
	if code != 0 || !strings.Contains(out, `"name": "search"`) {
		t.Fatalf("nodes --thread-pools failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", liveURL, "--hot-threads", "--json")
	if code != 0 || strings.Contains(out, `"raw":`) {
		t.Fatalf("nodes --hot-threads failed (code=%d):\n%s", code, out)
	}
	_, _, code = runTestCLI(cfgPath, false, "tasks", "--url", liveURL, "--json")
	if code != 0 {
		t.Fatalf("tasks failed (code=%d)", code)
	}

	// 6. explain, inspect (with 64-float vector compaction), and query.
	out, _, code = runTestCLI(cfgPath, false, "explain", "--url", liveURL, "--index", "payments-2026", "--json")
	if code != 0 || !strings.Contains(out, "SINGLE_NODE_REPLICA") {
		t.Fatalf("explain failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "inspect", "payments-2026", "--url", liveURL, "--mappings", "--sample", "1", "--json")
	if code != 0 || !strings.Contains(out, "service") || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("inspect failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "query", "payments-write", "--url", liveURL, "-q", "status:200", "--json")
	if code != 0 || !strings.Contains(out, "payments-api") || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("query failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "req", "GET", "/payments-2026/_search", "--url", liveURL, "--compact", "--json")
	if code != 0 || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("req --compact failed (code=%d):\n%s", code, out)
	}
	verifyLiveSnapshotsDiffAndPipe(t, cfgPath, liveURL, wantFlavor)

	// 7. Read-only guard blocks DELETE without --allow-write; verify write cycle on a temporary index.
	_, _, code = runTestCLI(cfgPath, false, "req", "DELETE", "/payments-2026", "--url", liveURL, "--json")
	if code != exitcode.BadRequest {
		t.Fatalf("expected RO block exit 5 on DELETE, got %d", code)
	}
	const tmpIdx = "/es9s-live-write-check"
	_, _, code = runTestCLI(cfgPath, false, "req", "PUT", tmpIdx, "--url", liveURL, "--allow-write", "-d", `{"settings":{"number_of_shards":1,"number_of_replicas":0}}`, "--json")
	if code != 0 {
		t.Fatalf("PUT temp index failed (code=%d)", code)
	}
	defer func() {
		_, _, _ = runTestCLI(cfgPath, false, "req", "DELETE", tmpIdx, "--url", liveURL, "--allow-write", "--json")
	}()

	_, _, code = runTestCLI(cfgPath, false, "req", "PUT", tmpIdx+"/_settings", "--url", liveURL, "--allow-write", "-d", `{"index":{"number_of_replicas":0}}`, "--json")
	if code != 0 {
		t.Fatalf("PUT temp index settings failed (code=%d)", code)
	}
	_, _, code = runTestCLI(cfgPath, false, "req", "DELETE", tmpIdx, "--url", liveURL, "--allow-write", "--json")
	if code != 0 {
		t.Fatalf("DELETE temp index failed (code=%d)", code)
	}
}

func verifyLiveSnapshotsDiffAndPipe(t *testing.T, cfgPath, liveURL, wantFlavor string) {
	t.Helper()
	out, _, code := runTestCLI(cfgPath, false, "snapshots", "--url", liveURL, "--json")
	if code != 0 || !strings.Contains(out, `"repositories"`) {
		t.Fatalf("snapshots failed (code=%d):\n%s", code, out)
	}
	if _, errOut, missingCode := runTestCLI(cfgPath, false, "snapshots", "nonexistent-repo", "--url", liveURL, "--json"); missingCode != exitcode.BadRequest || !strings.Contains(errOut, "not found") {
		t.Fatalf("expected exit 5 for nonexistent snapshot repo, got code=%d err=%q", missingCode, errOut)
	}
	out, _, code = runTestCLI(cfgPath, false, "diff", "payments-2026", "payments-2026", "--url", liveURL, "--json")
	if code != 0 || !strings.Contains(out, `"identical": true`) {
		t.Fatalf("diff identical failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "diff", "payments-2026", "logs-app", "--url", liveURL, "--json")
	if code != exitcode.Warning || !strings.Contains(out, `"identical": false`) {
		t.Fatalf("diff drift failed (code=%d):\n%s", code, out)
	}

	esURL := strings.TrimSpace(os.Getenv("ES9S_LIVE_ES_URL"))
	osURL := strings.TrimSpace(os.Getenv("ES9S_LIVE_OS_URL"))
	if esURL != "" && osURL != "" {
		out, _, code = runTestCLI(cfgPath, false, "diff", "payments-2026", "payments-2026", "--left-url", esURL, "--right-url", osURL, "--json")
		if code != exitcode.Warning || !strings.Contains(out, `"identical": false`) || !strings.Contains(out, "dense_vector[64]") || !strings.Contains(out, "knn_vector[64]") {
			t.Fatalf("cross-cluster ES vs OpenSearch diff failed (code=%d):\n%s", code, out)
		}
		shortDiff, _, code := runTestCLI(cfgPath, false, "diff", "payments-2026", "payments-2026", "--left-url", esURL, "--right-url", osURL, "--mappings-only", "--exit-zero", "--short", "--no-color")
		if code != exitcode.OK || !strings.Contains(shortDiff, "embedding") {
			t.Fatalf("cross-cluster diff --mappings-only --exit-zero --short failed (code=%d):\n%s", code, shortDiff)
		}
	}

	switch wantFlavor {
	case "elasticsearch":
		out, _, code = runTestCLI(cfgPath, false, "query", "--url", liveURL, "--esql", "FROM payments-2026 | STATS c = COUNT(*) BY service", "--json")
		if code != 0 || !strings.Contains(out, "payments-api") {
			t.Fatalf("query --esql failed (code=%d):\n%s", code, out)
		}
		assertLiveILMErrorDetected(t, cfgPath, liveURL)
	case "opensearch":
		out, _, code = runTestCLI(cfgPath, false, "query", "--url", liveURL, "--ppl", "source=payments-2026 | stats count() by service", "--json")
		if code != 0 || !strings.Contains(out, "payments-api") {
			t.Fatalf("query --ppl failed (code=%d):\n%s", code, out)
		}
		if _, errOut, esqlCode := runTestCLI(cfgPath, false, "query", "--url", liveURL, "--esql", "FROM payments-2026 | LIMIT 1", "--json"); esqlCode != exitcode.BadRequest || !strings.Contains(errOut, "--ppl") {
			t.Fatalf("expected OpenSearch --esql error to suggest --ppl, got code=%d err=%q", esqlCode, errOut)
		}
	}
}

func assertLiveILMErrorDetected(t *testing.T, cfgPath, liveURL string) {
	t.Helper()
	var lastOut string
	for range 8 {
		out, _, _ := runTestCLI(cfgPath, false, "doctor", "--url", liveURL, "--json")
		lastOut = out
		if strings.Contains(out, "ILM_POLICY_ERROR") && strings.Contains(out, "ilm-broken-2026") {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("expected live es9s doctor to report ILM_POLICY_ERROR on ilm-broken-2026:\n%s", lastOut)
}
