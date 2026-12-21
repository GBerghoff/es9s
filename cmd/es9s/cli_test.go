package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

type mockCLIServerOpts struct {
	flavor     string
	status     string
	requireKey string
}

func newCLIMockServer(opts mockCLIServerOpts) *httptest.Server {
	if opts.flavor == "" {
		opts.flavor = "elasticsearch"
	}
	if opts.status == "" {
		opts.status = "green"
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.requireKey != "" && r.Header.Get("Authorization") != opts.requireKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"unauthorized\u001b]52;c;evil\u0007"}}`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/":
			if opts.flavor == "opensearch" {
				_, _ = w.Write([]byte(`{"name":"os1","cluster_name":"os-cli","version":{"distribution":"opensearch","number":"2.17.1"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"es-cli","version":{"number":"8.17.0"}}`))
		case r.Method == "GET" && r.URL.Path == "/_cluster/health":
			unass := 0
			switch opts.status {
			case "yellow":
				unass = 1
			case "red":
				unass = 2
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cluster_name":          "cli-cluster",
				"status":                opts.status,
				"number_of_nodes":       1,
				"number_of_data_nodes":  1,
				"active_primary_shards": 1,
				"active_shards":         1,
				"unassigned_shards":     unass,
			})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/nodes"):
			disk := "40.0"
			if opts.status == "red" {
				disk = "96.5"
			}
			_, _ = w.Write([]byte(`[{"name":"n1","ip":"127.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"10","load_1m":"0.3","heap.percent":"45","ram.percent":"60","disk.used_percent":"` + disk + `","disk.avail":"100","disk.total":"1000"}]`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			if opts.status == "green" {
				_, _ = w.Write([]byte(`[{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"5","store":"4096","node":"n1","unassigned.reason":null}]`))
				return
			}
			if opts.status == "red" {
				_, _ = w.Write([]byte(`[{"index":"app-logs","shard":"0","prirep":"p","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"ALLOCATION_FAILED"}]`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"5","store":"4096","node":"n1","unassigned.reason":null},
				{"index":"app-logs","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"},
				{"index":".internal","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"}
			]`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"` + opts.status + `","status":"open","index":"app-logs","pri":"1","rep":"1","docs.count":"5","docs.deleted":"0","store.size":"4096"},
				{"health":"green","status":"open","index":".ds-logs-app-000001","pri":"1","rep":"0","docs.count":"3","docs.deleted":"0","store.size":"1024"},
				{"health":"","status":"close","index":"archived-closed","pri":"1","rep":"0","docs.count":"0","docs.deleted":"0","store.size":"0"},
				{"health":"green","status":"open","index":".internal","pri":"1","rep":"0","docs.count":"1","docs.deleted":"0","store.size":"512"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[
				{"alias":"logs-write","index":"app-logs","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"},
				{"alias":"logs-read","index":"app-logs","filter":"*","routing.index":"-","routing.search":"-","is_write_index":"false"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[
				{"action":"indices:data/read/search","task_id":"n1:10","parent_task_id":"","type":"transport","running_time":"1.5s","node":"n1","description":"search app-logs"},
				{"action":"indices:data/write/reindex","task_id":"n1:11","parent_task_id":"","type":"transport","running_time":"50ms","node":"n1","description":"reindex"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[
				{"node_name":"n1","name":"search","active":"2","queue":"4","rejected":"1","completed":"100","size":"8"},
				{"node_name":"n1","name":"flush","active":"0","queue":"0","rejected":"0","completed":"50","size":"4"}
			]`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/hot_threads"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {n1}{id1}{127.0.0.1}\n   55.0% cpu usage by thread 'search[T#1]'\n"))
		case r.URL.Path == "/_cluster/allocation/explain":
			if opts.status == "green" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"type":"illegal_argument_exception","reason":"unable to find any unassigned shards to explain"}}`))
				return
			}
			if opts.status == "red" {
				_, _ = w.Write([]byte(`{"index":"app-logs","shard":0,"primary":true,"current_state":"unassigned","can_allocate":"no","allocate_explanation":"disk flood stage","unassigned_info":{"reason":"ALLOCATION_FAILED"},"node_allocation_decisions":[{"node_name":"n1","node_decision":"no","deciders":[{"decider":"disk_threshold","decision":"NO","explanation":"above flood stage watermark [95%]"}]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"index":"app-logs","shard":0,"primary":false,"current_state":"unassigned","can_allocate":"no","allocate_explanation":"same shard","unassigned_info":{"reason":"INDEX_CREATED"},"node_allocation_decisions":[{"node_name":"n1","node_decision":"no","deciders":[{"decider":"disk_threshold","decision":"YES","explanation":"enough disk"},{"decider":"same_shard","decision":"NO","explanation":"a copy is already on this node"}]},{"node_name":"n2","node_decision":"yes","deciders":[{"decider":"same_shard","decision":"YES","explanation":"ok"}]}]}`))
		case r.URL.Path == "/archived-closed/_mapping":
			_, _ = w.Write([]byte(`{"archived-closed":{"mappings":{"properties":{"actor":{"type":"keyword"}}}}}`))
		case r.URL.Path == "/archived-closed/_settings":
			_, _ = w.Write([]byte(`{"archived-closed":{"settings":{"index":{"number_of_shards":"1","number_of_replicas":"0"}}}}`))
		case r.URL.Path == "/archived-closed/_search":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"index_closed_exception","reason":"closed"}}`))
		case r.URL.Path == "/app-logs/_mapping":
			_, _ = w.Write([]byte(`{"app-logs":{"mappings":{"properties":{"status":{"type":"integer"},"message":{"type":"text"}}}}}`))
		case r.URL.Path == "/app-logs/_settings":
			_, _ = w.Write([]byte(`{"app-logs":{"settings":{"index":{"number_of_shards":"1","number_of_replicas":"1"}}}}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			vec := make([]string, 64)
			for i := range vec {
				vec[i] = fmt.Sprintf("0.%02d", i+1)
			}
			_, _ = w.Write([]byte(`{"took":3,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"app-logs","_id":"1","_source":{"status":500,"message":"err","embedding":[` + strings.Join(vec, ",") + `]}}]}}`))
		case r.Method == "POST" && r.URL.Path == "/_query":
			_, _ = w.Write([]byte(`{"columns":[{"name":"status","type":"integer"}],"values":[[500]]}`))
		case r.Method == "DELETE" && r.URL.Path == "/app-logs":
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index"}}`))
		}
	}))
}

func runTestCLIWithStdin(cfgPath, stdinData string, tty bool, args ...string) (stdout string, stderr string, code int) {
	var outBuf, errBuf bytes.Buffer
	rt := &cliRuntime{
		stdin:  strings.NewReader(stdinData),
		stdout: &outBuf,
		stderr: &errBuf,
		env:    func(string) string { return "" },
		isTTY:  func(any) bool { return tty },
	}
	fullArgs := append([]string{"--config", cfgPath}, args...)
	err := executeCLI(rt, fullArgs)
	if err != nil && err.Error() != "" {
		_, _ = fmt.Fprintln(&errBuf, redact.SanitizeInline(err.Error()))
	}
	return outBuf.String(), errBuf.String(), exitcode.CodeOf(err)
}

func runTestCLI(cfgPath string, tty bool, args ...string) (stdout string, stderr string, code int) {
	return runTestCLIWithStdin(cfgPath, "", tty, args...)
}

func TestCLIDoctorExitCodesAndFlavors(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "missing.yaml")

	t.Run("green ES exits 0", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "green"})
		defer srv.Close()

		out, errOut, code := runTestCLI(cfgPath, false, "doctor", "--url", srv.URL)
		if code != exitcode.OK || errOut != "" {
			t.Fatalf("expected exit 0 with empty stderr, got code=%d stderr=%q (out=%s)", code, errOut, out)
		}
		var rep map[string]any
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("auto-JSON failed when piped: %v\n%s", err, out)
		}
		if rep["flavor"] != "elasticsearch" || rep["status"] != "green" {
			t.Fatalf("unexpected report: %+v", rep)
		}
	})

	t.Run("yellow OpenSearch exits 1 and supports --short", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{flavor: "opensearch", status: "yellow"})
		defer srv.Close()

		out, _, code := runTestCLI(cfgPath, true, "doctor", "--url", srv.URL, "--json")
		if code != exitcode.Warning {
			t.Fatalf("expected exit 1, got %d", code)
		}
		var rep map[string]any
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatal(err)
		}
		if rep["flavor"] != "opensearch" || rep["status"] != "yellow" {
			t.Fatalf("unexpected report: %+v", rep)
		}

		shortOut, _, code := runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "--short", "--no-color")
		if code != exitcode.Warning || !strings.Contains(shortOut, "cluster: cli-cluster") || !strings.Contains(shortOut, "SINGLE_NODE_REPLICA") {
			t.Fatalf("unexpected doctor --short output (code=%d):\n%s", code, shortOut)
		}
	})

	t.Run("red ES exits 2", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "red"})
		defer srv.Close()

		_, _, code := runTestCLI(cfgPath, true, "doctor", "--url", srv.URL, "--text")
		if code != exitcode.Critical {
			t.Fatalf("expected exit 2, got %d", code)
		}
	})

	t.Run("connection error exits 3 with JSON error envelope", func(t *testing.T) {
		out, errOut, code := runTestCLI(cfgPath, false, "doctor", "--url", "http://127.0.0.1:1", "--json")
		if code != exitcode.Connection || errOut == "" {
			t.Fatalf("expected exit 3 and stderr, got code=%d stderr=%q", code, errOut)
		}
		var errEnv map[string]any
		if err := json.Unmarshal([]byte(out), &errEnv); err != nil || errEnv["error"] != true {
			t.Fatalf("expected JSON error envelope on stdout, got %q (err=%v)", out, err)
		}
	})

	t.Run("auth 401 exits 4 and sanitizes terminal escapes", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{requireKey: "Bearer expected"})
		defer srv.Close()

		out, errOut, code := runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "--json")
		if code != exitcode.Auth {
			t.Fatalf("expected exit 4, got %d", code)
		}
		if strings.Contains(errOut, "\x1b") || strings.Contains(out, "\x1b") {
			t.Fatalf("escape sequence leaked in auth error: out=%q err=%q", out, errOut)
		}
		if !strings.Contains(errOut, "unauthorized") {
			t.Fatalf("expected error reason on stderr, got %q", errOut)
		}
	})
}

func TestCLIReadCommands(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "yellow"})
	defer srv.Close()

	// Bare invocation without TTY exits 5 cleanly with JSON error when piped.
	out, errOut, code := runTestCLI(cfgPath, false)
	if code != exitcode.BadRequest || !strings.Contains(out, `"exit_code": 5`) || !strings.Contains(errOut, "requires a terminal") {
		t.Fatalf("bare non-TTY invocation got code=%d out=%q err=%q", code, out, errOut)
	}

	// Conflicting output flags rejected with exit 5.
	_, errOut, code = runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "--json", "--short")
	if code != exitcode.BadRequest || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("expected flag conflict exit 5, got code=%d err=%q", code, errOut)
	}

	// Indices: .ds-* visible by default, .internal hidden, closed excluded from --unhealthy.
	out, _, code = runTestCLI(cfgPath, false, "indices", "--url", srv.URL)
	if code != 0 || !strings.Contains(out, ".ds-logs-app-000001") || strings.Contains(out, ".internal") {
		t.Fatalf("unexpected indices output (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "indices", "--url", srv.URL, "--unhealthy")
	if code != 0 || !strings.Contains(out, "app-logs") || strings.Contains(out, "archived-closed") {
		t.Fatalf("unexpected indices --unhealthy output (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "indices", "--url", srv.URL, "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "indices:") {
		t.Fatalf("unexpected indices --short output (code=%d):\n%s", code, out)
	}

	// Shards command: --unassigned filters to UNASSIGNED and hides .internal.
	out, _, code = runTestCLI(cfgPath, false, "shards", "--url", srv.URL, "--unassigned")
	if code != 0 || !strings.Contains(out, "app-logs") || strings.Contains(out, ".internal") || strings.Contains(out, "STARTED") {
		t.Fatalf("unexpected shards --unassigned output (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "shards", "--url", srv.URL, "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "shards:") {
		t.Fatalf("unexpected shards --short output (code=%d):\n%s", code, out)
	}

	// Tasks command: --action filter and --short.
	out, _, code = runTestCLI(cfgPath, false, "tasks", "--url", srv.URL, "--action", "search")
	if code != 0 || !strings.Contains(out, "n1:10") || strings.Contains(out, "reindex") {
		t.Fatalf("unexpected tasks --action output (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "tasks", "--url", srv.URL, "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "tasks:") {
		t.Fatalf("unexpected tasks --short output (code=%d):\n%s", code, out)
	}

	// Explain prunes YES deciders by default and keeps them under --raw.
	out, _, code = runTestCLI(cfgPath, false, "explain", "--url", srv.URL, "--index", "app-logs")
	if code != 0 || !strings.Contains(out, "SINGLE_NODE_REPLICA") || strings.Contains(out, "enough disk") {
		t.Fatalf("explain failed or kept YES deciders (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "explain", "--url", srv.URL, "--index", "app-logs", "--raw")
	if code != 0 || !strings.Contains(out, "enough disk") {
		t.Fatalf("explain --raw missing full deciders (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "explain", "--url", srv.URL, "--index", "app-logs", "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "SINGLE_NODE_REPLICA") {
		t.Fatalf("explain --short failed (code=%d):\n%s", code, out)
	}

	// Inspect summarizes large numeric vector arrays unless --raw is set.
	out, _, code = runTestCLI(cfgPath, false, "inspect", "app-logs", "--url", srv.URL, "--mappings", "--sample", "1")
	if code != 0 || !strings.Contains(out, "status") || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("inspect failed vector compaction (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "inspect", "app-logs", "--url", srv.URL, "--raw", "--sample", "1", "--short", "--no-color")
	if code != 0 || strings.Contains(out, "[<numeric_array len=64>]") || !strings.Contains(out, "0.01") {
		t.Fatalf("inspect --raw --short failed to preserve raw vector (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "inspect", "app-logs", "--url", srv.URL, "--settings", "--short", "--no-color")
	if code != 0 || strings.Contains(out, "fields:") || !strings.Contains(out, "settings: 1 index") {
		t.Fatalf("inspect --settings --short should omit fields: (code=%d):\n%s", code, out)
	}

	// Query compacts large vectors by default and keeps them with --raw (including --raw --short).
	out, _, code = runTestCLI(cfgPath, false, "query", "app-logs", "--url", srv.URL, "-q", "status:500")
	if code != 0 || !strings.Contains(out, `"status": 500`) || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("query failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "query", "app-logs", "--url", srv.URL, "-q", "status:500", "--raw")
	if code != 0 || !strings.Contains(out, "0.64") {
		t.Fatalf("query --raw missing raw vector elements (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "query", "app-logs", "--url", srv.URL, "-q", "status:500", "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "hits:") || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("query --short failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "query", "app-logs", "--url", srv.URL, "-q", "status:500", "--raw", "--short", "--no-color")
	if code != 0 || strings.Contains(out, "[<numeric_array len=64>]") || !strings.Contains(out, "0.01") {
		t.Fatalf("query --raw --short failed to preserve raw vector (code=%d):\n%s", code, out)
	}
}

func TestCLIReqProfilesAliasesAndNodes(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "yellow"})
	defer srv.Close()

	// Req write-guard blocks DELETE and /<index>/_doc/_search, allows ES|QL POST /_query, and allows DELETE with --allow-write.
	out, errOut, code := runTestCLI(cfgPath, false, "req", "DELETE", "/app-logs", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(out, `"error": true`) || !strings.Contains(errOut, "read-only mode blocked") {
		t.Fatalf("expected exit 5 when write guard blocks DELETE, got code=%d out=%q err=%q", code, out, errOut)
	}
	_, errOut, code = runTestCLI(cfgPath, false, "req", "POST", "/app-logs/_doc/_search", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "read-only mode blocked") {
		t.Fatalf("expected exit 5 on /_doc/_search write bypass, got code=%d err=%q", code, errOut)
	}
	out, _, code = runTestCLI(cfgPath, false, "req", "POST", "/_query", "--url", srv.URL, "-d", `{"query":"FROM app-logs"}`)
	if code != 0 || !strings.Contains(out, "500") {
		t.Fatalf("expected ES|QL POST /_query allowed in RO mode, code=%d out=%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "req", "DELETE", "/app-logs", "--url", srv.URL, "--allow-write")
	if code != exitcode.OK || !strings.Contains(out, `"acknowledged":true`) || strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("expected piped req DELETE success with single-line compact JSON, code=%d out=%s", code, out)
	}
	prettyReqOut, _, code := runTestCLI(cfgPath, false, "req", "DELETE", "/app-logs", "--url", srv.URL, "--allow-write", "--json")
	if code != exitcode.OK || !strings.Contains(prettyReqOut, `"acknowledged": true`) {
		t.Fatalf("expected req --json DELETE success with pretty-printed JSON, code=%d out=%s", code, prettyReqOut)
	}

	// Profile add/list/show/use/rm using root connection flags and redaction.
	_, _, code = runTestCLI(cfgPath, false, "profile", "add", "dev", "--url", srv.URL, "--user", "elastic", "--password", "supersecret", "--use")
	if code != 0 {
		t.Fatalf("profile add failed: code=%d", code)
	}
	out, _, code = runTestCLI(cfgPath, true, "profile", "show", "dev")
	if code != 0 || strings.Contains(out, "supersecret") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("profile show leaked or missed redaction (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "profile", "rm", "dev")
	if code != 0 || !strings.Contains(out, `"removed": "dev"`) {
		t.Fatalf("profile rm failed (code=%d):\n%s", code, out)
	}

	// Aliases command (--json and --write-only).
	out, _, code = runTestCLI(cfgPath, false, "aliases", "--url", srv.URL, "--write-only")
	if code != 0 {
		t.Fatalf("aliases --write-only exit = %d", code)
	}
	var aliasList []map[string]any
	if err := json.Unmarshal([]byte(out), &aliasList); err != nil || len(aliasList) != 1 || aliasList[0]["alias"] != "logs-write" {
		t.Fatalf("unexpected aliases output: %s (err=%v)", out, err)
	}

	// Nodes command (default, --thread-pools, --hot-threads without duplicate "raw").
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", srv.URL)
	if code != 0 || !strings.Contains(out, `"name": "n1"`) {
		t.Fatalf("nodes failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", srv.URL, "--thread-pools")
	if code != 0 || !strings.Contains(out, `"rejected": 1`) {
		t.Fatalf("nodes --thread-pools failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--url", srv.URL, "--hot-threads")
	if code != 0 || !strings.Contains(out, "55.0% cpu usage") || strings.Contains(out, `"raw":`) {
		t.Fatalf("nodes --hot-threads failed or serialized duplicate raw field (code=%d):\n%s", code, out)
	}
}

func TestCLIErgonomicsAndResilience(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "yellow"})
	defer srv.Close()

	// Positional target aliases work consistently across indices, shards, aliases, and explain.
	for _, args := range [][]string{
		{"indices", "app*", "--url", srv.URL},
		{"shards", "app*", "--url", srv.URL},
		{"aliases", "logs*", "--url", srv.URL},
		{"explain", "app-logs", "--url", srv.URL},
	} {
		out, errOut, code := runTestCLI(cfgPath, false, args...)
		if code != 0 || out == "" {
			t.Fatalf("positional command %v failed: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}

	// Conflicting positional arg and flag rejected cleanly.
	if _, errOut, code := runTestCLI(cfgPath, false, "explain", "app-logs", "--index", "app-logs", "--url", srv.URL); code != exitcode.BadRequest || !strings.Contains(errOut, "not both") {
		t.Fatalf("expected conflict on positional + --index, got code=%d err=%q", code, errOut)
	}

	// inspect closed index succeeds cleanly with mappings/settings and sample_warning.
	out, _, code := runTestCLI(cfgPath, false, "inspect", "archived-closed", "--url", srv.URL, "--json")
	if code != 0 || !strings.Contains(out, "actor") || !strings.Contains(out, "sample_warning") {
		t.Fatalf("expected graceful closed-index inspect, got code=%d\n%s", code, out)
	}
	// inspect --sample 1 retains mappings & settings.
	out, _, code = runTestCLI(cfgPath, false, "inspect", "app-logs", "--url", srv.URL, "--sample", "1", "--json")
	if code != 0 || !strings.Contains(out, `"mappings"`) || !strings.Contains(out, `"settings"`) || !strings.Contains(out, `"sample_docs"`) {
		t.Fatalf("expected inspect --sample 1 to keep mappings and settings, got code=%d\n%s", code, out)
	}

	// query rejects -q + -d combined and accepts stdin via -d -.
	if _, errOut, code := runTestCLI(cfgPath, false, "query", "app-logs", "-q", "status:500", "-d", `{}`, "--url", srv.URL); code != exitcode.BadRequest || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("expected -q + -d conflict exit 5, got code=%d err=%q", code, errOut)
	}
	out, _, code = runTestCLIWithStdin(cfgPath, `{"query":"FROM app-logs"}`, false, "req", "POST", "/_query", "-d", "-", "--url", srv.URL)
	if code != 0 || !strings.Contains(out, "500") {
		t.Fatalf("expected -d - stdin body to succeed, got code=%d\n%s", code, out)
	}

	// nodes --thread-pools --active excludes idle 0/0/0 pools, and --active without --thread-pools fails exit 5.
	out, _, code = runTestCLI(cfgPath, false, "nodes", "--thread-pools", "--active", "--url", srv.URL)
	if code != 0 || !strings.Contains(out, "search") || strings.Contains(out, "flush") {
		t.Fatalf("expected --active to filter idle flush pool, got code=%d\n%s", code, out)
	}
	if _, _, code = runTestCLI(cfgPath, false, "nodes", "--active", "--url", srv.URL); code != exitcode.BadRequest {
		t.Fatalf("expected nodes --active without --thread-pools to exit 5, got %d", code)
	}

	// es9s help works, bare es9s --json exits 5, inspect "" exits 5, BOM stdin works, and query --size 0 works.
	out, _, code = runTestCLI(cfgPath, true, "help", "query")
	if code != 0 || !strings.Contains(out, "--size") {
		t.Fatalf("expected 'es9s help query' to succeed, got code=%d out=%q", code, out)
	}
	if _, _, code = runTestCLI(cfgPath, true, "--json"); code != exitcode.BadRequest {
		t.Fatalf("expected bare 'es9s --json' in TTY to exit 5, got %d", code)
	}
	if _, _, code = runTestCLI(cfgPath, false, "inspect", "   ", "--url", srv.URL); code != exitcode.BadRequest {
		t.Fatalf("expected whitespace inspect target to exit 5, got %d", code)
	}
	out, _, code = runTestCLIWithStdin(cfgPath, "\xef\xbb\xbf"+`{"query":{"match_all":{}}}`, false, "query", "app-logs", "--size", "0", "-d", "-", "--url", srv.URL)
	if code != 0 || !strings.Contains(out, `"total_hits"`) {
		t.Fatalf("expected UTF-8 BOM stdin with --size 0 to succeed, got code=%d out=%q", code, out)
	}
	if _, _, code = runTestCLIWithStdin(cfgPath, "   ", false, "query", "app-logs", "-d", "-", "--url", srv.URL); code != exitcode.BadRequest {
		t.Fatalf("expected empty -d - stdin to exit 5 rather than running match_all, got %d", code)
	}
}

func runTestCLIComplete(args ...string) (stdout string, code int) {
	var outBuf, errBuf bytes.Buffer
	rt := &cliRuntime{
		stdin:  strings.NewReader(""),
		stdout: &outBuf,
		stderr: &errBuf,
		env:    func(string) string { return "" },
		isTTY:  func(any) bool { return false },
	}
	err := executeCLI(rt, args)
	return outBuf.String(), exitcode.CodeOf(err)
}

func TestCLIQueryESQLModesAndValidation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	vec := make([]string, 64)
	for i := range vec {
		vec[i] = fmt.Sprintf("0.%02d", i+1)
	}
	var lastQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/_query" || r.URL.RawQuery != "format=json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(body, &req)
		lastQuery = req.Query
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"took": 4,
			"columns": [
				{"name": "service", "type": "keyword"},
				{"name": "errors", "type": "long"},
				{"name": "trace_id", "type": "long"},
				{"name": "embedding", "type": "double"}
			],
			"values": [
				["checkout", 12, 9007199254740993, [` + strings.Join(vec, ",") + `]],
				["billing", 3, 9007199254740995, null]
			]
		}`))
	}))
	defer srv.Close()

	// --json output with vector compaction and 64-bit integer precision.
	out, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--esql", "FROM logs-* | LIMIT 2")
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("esql --json failed: code=%d err=%q out=%q", code, errOut, out)
	}
	if lastQuery != "FROM logs-* | LIMIT 2" {
		t.Fatalf("unexpected query body sent: %q", lastQuery)
	}
	for _, want := range []string{`"dialect": "esql"`, `"took": 4`, `"row_count": 2`, "9007199254740993", "[<numeric_array len=64>]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("esql JSON missing %q:\n%s", want, out)
		}
	}

	// --raw keeps full vector array; --size 1 truncates emitted rows.
	rawOut, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--esql", "FROM logs-*", "--raw", "--size", "1")
	if code != exitcode.OK || !strings.Contains(rawOut, "0.64") || !strings.Contains(rawOut, `"truncated": true`) || !strings.Contains(rawOut, `"total_rows": 2`) {
		t.Fatalf("esql --raw --size 1 unexpected output (code=%d):\n%s", code, rawOut)
	}

	// --text and --short modes.
	textOut, _, code := runTestCLI(cfgPath, true, "query", "--url", srv.URL, "--esql", "FROM logs-*", "--text", "--no-color")
	if code != exitcode.OK || !strings.Contains(textOut, "esql · 2 rows (took 4ms)") || !strings.Contains(textOut, "SERVICE") || !strings.Contains(textOut, "ERRORS") {
		t.Fatalf("esql --text unexpected output (code=%d):\n%s", code, textOut)
	}
	shortOut, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--esql", "FROM logs-*", "--short", "--no-color")
	if code != exitcode.OK || !strings.Contains(shortOut, "esql: 2 rows cols=[service, errors, trace_id, embedding] took=4ms") {
		t.Fatalf("esql --short unexpected output (code=%d):\n%s", code, shortOut)
	}

	// Redundant matching index argument is accepted on --esql.
	matchOut, errOut, code := runTestCLI(cfgPath, false, "query", "logs-*", "--url", srv.URL, "--esql", `FROM "logs-*" | LIMIT 2`)
	if code != exitcode.OK || errOut != "" || !strings.Contains(matchOut, `"row_count": 2`) {
		t.Fatalf("expected matching positional index with --esql to succeed: code=%d err=%q out=%q", code, errOut, matchOut)
	}

	// @file and - stdin with UTF-8 BOM.
	esqlFile := filepath.Join(t.TempDir(), "q.esql")
	if err := os.WriteFile(esqlFile, []byte("\xef\xbb\xbfFROM logs-* | STATS COUNT(*)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code = runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--esql", "@"+esqlFile); code != exitcode.OK || lastQuery != "FROM logs-* | STATS COUNT(*)" {
		t.Fatalf("esql @file failed: code=%d lastQuery=%q", code, lastQuery)
	}
	if _, _, code = runTestCLIWithStdin(cfgPath, "\xef\xbb\xbfFROM stdin-logs | LIMIT 5", false, "query", "--url", srv.URL, "--esql", "-"); code != exitcode.OK || lastQuery != "FROM stdin-logs | LIMIT 5" {
		t.Fatalf("esql stdin BOM failed: code=%d lastQuery=%q", code, lastQuery)
	}
}

func TestCLIQueryMutualExclusivityErrors(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	badCases := []struct {
		args []string
		want string
	}{
		{[]string{"query", "--esql", "FROM a", "--ppl", "source=a"}, "cannot be combined"},
		{[]string{"query", "--esql", "FROM a", "-q", "status:500"}, "cannot be combined"},
		{[]string{"query", "--esql", "FROM a", "-d", `{}`}, "cannot be combined"},
		{[]string{"query", "--ppl", "source=a", "-q", "*"}, "cannot be combined"},
		{[]string{"query", "other-logs", "--esql", "FROM app-logs"}, "conflicts with source"},
		{[]string{"query", "--index", "other-logs", "--ppl", "source=app-logs"}, "conflicts with source"},
		{[]string{"query", "app-logs", "--esql", "ROW x = 1"}, "does not match --esql query source"},
		{[]string{"query", "-q", "status:500"}, "index name or pattern is required"},
		{[]string{"query", "--esql", "FROM app-logs", "--sort", "ts:desc"}, "cannot be combined with --esql/--ppl"},
		{[]string{"query", "--esql", "   "}, "cannot be empty"},
	}

	for _, tc := range badCases {
		_, errOut, code := runTestCLI(cfgPath, false, tc.args...)
		if code != exitcode.BadRequest || !strings.Contains(errOut, tc.want) {
			t.Fatalf("args=%v: expected exit 5 containing %q, got code=%d err=%q", tc.args, tc.want, code, errOut)
		}
	}
}

func TestCLIQueryPPLAndEndpointFallbacks(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	pplResp := `{"schema":[{"name":"service","type":"string"},{"name":"errors","type":"bigint"}],"datarows":[["checkout",9],["search",2]],"total":2,"size":2}`

	t.Run("primary _plugins/_ppl endpoint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && r.URL.Path == "/_plugins/_ppl" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(pplResp))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		out, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-* | stats count() as errors by service")
		if code != exitcode.OK || !strings.Contains(out, `"dialect": "ppl"`) || !strings.Contains(out, `"row_count": 2`) || strings.Contains(out, `"took"`) {
			t.Fatalf("unexpected PPL JSON output (code=%d):\n%s", code, out)
		}
		shortOut, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-*", "--short", "--no-color")
		if code != exitcode.OK || !strings.Contains(shortOut, "ppl: 2 rows cols=[service, errors]") {
			t.Fatalf("unexpected PPL --short output (code=%d):\n%s", code, shortOut)
		}
		matchPPLOut, errOut, code := runTestCLI(cfgPath, false, "query", "logs-*", "--url", srv.URL, "--ppl", "search source = `logs-*` | head 2", "--short", "--no-color")
		if code != exitcode.OK || errOut != "" || !strings.Contains(matchPPLOut, "ppl: 2 rows") {
			t.Fatalf("expected matching positional index with --ppl to succeed: code=%d err=%q out=%q", code, errOut, matchPPLOut)
		}
	})

	t.Run("fallback on 400 no handler found to _opendistro/_ppl", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_plugins/_ppl" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"no handler found for uri [/_plugins/_ppl] and method [POST]"}`))
				return
			}
			if r.URL.Path == "/_opendistro/_ppl" {
				_, _ = w.Write([]byte(pplResp))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		out, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-*")
		if code != exitcode.OK || calls != 2 || !strings.Contains(out, `"checkout"`) {
			t.Fatalf("expected fallback to _opendistro/_ppl in 2 calls, got code=%d calls=%d out=%s", code, calls, out)
		}
	})

	t.Run("fallback on 404 to _ppl and no fallback on syntax 400", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_ppl" {
				_, _ = w.Write([]byte(pplResp))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index"}}`))
		}))
		defer srv.Close()

		out, _, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-*")
		if code != exitcode.OK || !strings.Contains(out, `"dialect": "ppl"`) {
			t.Fatalf("expected fallback to /_ppl, got code=%d out=%s", code, out)
		}

		syntaxCalls := 0
		syntaxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			syntaxCalls++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"SyntaxCheckException","reason":"Invalid Query","details":"offending symbol"}}`))
		}))
		defer syntaxSrv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", syntaxSrv.URL, "--ppl", "source=")
		if code != exitcode.BadRequest || syntaxCalls != 1 || !strings.Contains(errOut, "Invalid Query") {
			t.Fatalf("expected syntax 400 to stop immediately (calls=%d code=%d err=%q)", syntaxCalls, code, errOut)
		}
	})
}

func TestCLIReqCompact(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	vec := make([]string, 64)
	for i := range vec {
		vec[i] = fmt.Sprintf("0.%03d", i+1)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_nodes/hot_threads" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {n1}\n  42% cpu\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"took":2,"hits":{"hits":[{"_id":"1","seq_no":9007199254740993,"_explanation":{"value":1.5},"_source":{"title":"vec-doc","embedding":[` + strings.Join(vec, ",") + `]}}]}}`))
	}))
	defer srv.Close()

	out, errOut, code := runTestCLI(cfgPath, false, "req", "POST", "/vectors/_search", "--url", srv.URL, "--compact")
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("req --compact failed: code=%d err=%q", code, errOut)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("req --compact emitted invalid JSON:\n%s", out)
	}
	if !strings.Contains(out, "[<numeric_array len=64>]") || strings.Contains(out, "0.064") {
		t.Fatalf("req --compact did not collapse 64-float vector:\n%s", out)
	}
	if !strings.Contains(out, "9007199254740993") || !strings.Contains(out, `"_explanation"`) {
		t.Fatalf("req --compact lost 64-bit int precision or JSON keys:\n%s", out)
	}

	// Short flag -c works on interactive terminals without --json, and rejects --short / --text.
	ttyCompactOut, _, code := runTestCLI(cfgPath, true, "req", "POST", "/vectors/_search", "--url", srv.URL, "-c")
	if code != exitcode.OK || !json.Valid([]byte(ttyCompactOut)) || strings.Count(strings.TrimSpace(ttyCompactOut), "\n") != 0 || !strings.Contains(ttyCompactOut, "[<numeric_array len=64>]") {
		t.Fatalf("req -c on TTY failed (code=%d):\n%s", code, ttyCompactOut)
	}
	if _, errOut, badCode := runTestCLI(cfgPath, true, "req", "GET", "/_nodes/hot_threads", "--url", srv.URL, "-c", "--text"); badCode != exitcode.BadRequest || !strings.Contains(errOut, "--compact cannot be combined with --short or --text") {
		t.Fatalf("expected -c --text conflict exit 5, got code=%d err=%q", badCode, errOut)
	}
	if _, errOut, badCode := runTestCLI(cfgPath, true, "req", "GET", "/_nodes/hot_threads", "--url", srv.URL, "--compact", "--short"); badCode != exitcode.BadRequest || !strings.Contains(errOut, "--compact cannot be combined with --short or --text") {
		t.Fatalf("expected --compact --short conflict exit 5, got code=%d err=%q", badCode, errOut)
	}

	// Explicit --compact or --json on plain-text endpoints emits valid JSON envelope; implicit piped stdout emits sanitized plain text.
	compactPlainOut, _, code := runTestCLI(cfgPath, true, "req", "GET", "/_nodes/hot_threads", "--url", srv.URL, "--compact")
	if code != exitcode.OK || !json.Valid([]byte(compactPlainOut)) || !strings.Contains(compactPlainOut, "42% cpu") {
		t.Fatalf("req --compact on plain text failed (code=%d):\n%s", code, compactPlainOut)
	}
	pipedPlainOut, _, code := runTestCLI(cfgPath, false, "req", "GET", "/_nodes/hot_threads", "--url", srv.URL)
	if code != exitcode.OK || strings.Contains(pipedPlainOut, `"status_code"`) || !strings.Contains(pipedPlainOut, "::: {n1}\n  42% cpu\n") {
		t.Fatalf("piped req without --json/-c should emit plain text directly (code=%d):\n%q", code, pipedPlainOut)
	}
}

func TestCLIShellCompletionsAndDynamicProfiles(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		out, errOut, code := runTestCLI(cfgPath, false, "completion", sh)
		if code != exitcode.OK || errOut != "" || !strings.Contains(out, "es9s") {
			t.Fatalf("completion %s failed: code=%d err=%q len(out)=%d", sh, code, errOut, len(out))
		}
	}

	if _, errOut, code := runTestCLI(cfgPath, false, "completion", "tcsh"); code != exitcode.BadRequest || !strings.Contains(errOut, "unsupported shell") {
		t.Fatalf("expected exit 5 for unsupported shell, got code=%d err=%q", code, errOut)
	}

	// Reject inline credentials in --url on profile add so cleartext URL passwords are never written to config.yaml.
	if _, errOut, code := runTestCLI(cfgPath, false, "profile", "add", "prod", "--url", "https://admin:topsecret@es-prod.internal:9200"); code != exitcode.BadRequest || !strings.Contains(errOut, "refusing to save inline credentials in --url") {
		t.Fatalf("expected profile add to reject inline user:pass@ URL, got code=%d err=%q", code, errOut)
	}
	if _, errOut, code := runTestCLI(cfgPath, false, "profile", "add", "prod", "--url", "http://admin@es-prod.internal:9200"); code != exitcode.BadRequest || !strings.Contains(errOut, "refusing to save inline credentials in --url") {
		t.Fatalf("expected profile add to reject inline user@ URL, got code=%d err=%q", code, errOut)
	}

	// Save two profiles using clean --user + --password-env / --password flags and verify offline dynamic completion + redaction.
	if _, _, code := runTestCLI(cfgPath, false, "profile", "add", "prod", "--url", "https://es-prod.internal:9200", "--user", "admin", "--password-env", "ES_PROD_PASS"); code != exitcode.OK {
		t.Fatalf("profile add prod failed: code=%d", code)
	}
	if _, _, code := runTestCLI(cfgPath, false, "profile", "add", "staging", "--url", "http://es-staging.internal:9200", "--user", "admin", "--password", "topsecret"); code != exitcode.OK {
		t.Fatalf("profile add staging failed: code=%d", code)
	}

	compOut, code := runTestCLIComplete("__complete", "--config", cfgPath, "--profile", "")
	if code != exitcode.OK {
		t.Fatalf("__complete --profile failed with code=%d out=%q", code, compOut)
	}
	if !strings.Contains(compOut, "prod\t") || !strings.Contains(compOut, "staging\t") {
		t.Fatalf("expected prod and staging in __complete output:\n%s", compOut)
	}
	if strings.Contains(compOut, "topsecret") {
		t.Fatalf("profile URL credentials leaked in shell completion output:\n%s", compOut)
	}

	filteredOut, code := runTestCLIComplete("__complete", "--config", cfgPath, "-P", "pr")
	if code != exitcode.OK || !strings.Contains(filteredOut, "prod") || strings.Contains(filteredOut, "staging") {
		t.Fatalf("unexpected prefix-filtered completion output (code=%d):\n%s", code, filteredOut)
	}

	subCompOut, code := runTestCLIComplete("__complete", "--config", cfgPath, "profile", "use", "")
	if code != exitcode.OK || !strings.Contains(subCompOut, "prod") || !strings.Contains(subCompOut, "staging") {
		t.Fatalf("unexpected 'profile use' arg completion output (code=%d):\n%s", code, subCompOut)
	}
}

func TestCLIStdinCollisionsAndPowerShellHints(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "green"})
	defer srv.Close()

	// Stdin secret flags combined with '-', '@-' on --esql, --ppl, or -d fail immediately without draining stdin.
	collisionCases := []struct {
		args []string
		want string
	}{
		{[]string{"query", "--esql", "-", "--api-key-stdin", "--url", srv.URL}, "cannot combine --api-key-stdin with stdin query/body ('-')"},
		{[]string{"query", "--esql", "@-", "--api-key-stdin", "--url", srv.URL}, "cannot combine --api-key-stdin with stdin query/body ('-')"},
		{[]string{"query", "--ppl", "-", "--bearer-stdin", "--url", srv.URL}, "cannot combine --bearer-stdin with stdin query/body ('-')"},
		{[]string{"query", "app-logs", "-d", "-", "--password-stdin", "--url", srv.URL}, "cannot combine --password-stdin with stdin query/body ('-')"},
		{[]string{"req", "POST", "/_query", "-d", "@-", "--api-key-stdin", "--url", srv.URL}, "cannot combine --api-key-stdin with stdin query/body ('-')"},
	}
	for _, tc := range collisionCases {
		inReader := strings.NewReader("FROM logs-* | LIMIT 5\n")
		var outBuf, errBuf bytes.Buffer
		rt := &cliRuntime{
			stdin:  inReader,
			stdout: &outBuf,
			stderr: &errBuf,
			env:    func(string) string { return "" },
			isTTY:  func(any) bool { return false },
		}
		err := executeCLI(rt, append([]string{"--config", cfgPath}, tc.args...))
		if exitcode.CodeOf(err) != exitcode.BadRequest || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("args=%v: expected exit 5 containing %q, got err=%v", tc.args, tc.want, err)
		}
		if inReader.Len() != len("FROM logs-* | LIMIT 5\n") {
			t.Fatalf("args=%v: stdin was drained before collision check (%d bytes remaining)", tc.args, inReader.Len())
		}
	}

	// Windows PowerShell 5.1 quote-stripped -d hint on both query and req.
	_, errOut, code := runTestCLI(cfgPath, false, "query", "app-logs", "-d", "{query:{match_all:{}}}", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "Windows PowerShell 5.1 strips double quotes") {
		t.Fatalf("expected PowerShell quote hint on query -d, got code=%d err=%q", code, errOut)
	}
	_, errOut, code = runTestCLI(cfgPath, false, "req", "POST", "/_query", "-d", "{query:FROM app-logs}", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "Windows PowerShell 5.1 strips double quotes") {
		t.Fatalf("expected PowerShell quote hint on req -d, got code=%d err=%q", code, errOut)
	}
	// Read-only guard takes precedence over quote-stripped body on disallowed DELETE, while quote-stripped SQL POST surfaces the PowerShell JSON hint and valid mutating SQL POST surfaces the read-only guard block.
	_, errOut, code = runTestCLI(cfgPath, false, "req", "DELETE", "/app-logs", "-d", "{query:1}", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "read-only mode blocked") {
		t.Fatalf("expected read-only guard error on DELETE, got code=%d err=%q", code, errOut)
	}
	_, errOut, code = runTestCLI(cfgPath, false, "req", "POST", "/_plugins/_sql", "-d", "{query:DELETE FROM app-logs}", "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "Windows PowerShell 5.1 strips double quotes") {
		t.Fatalf("expected PowerShell quote hint on quote-stripped SQL POST, got code=%d err=%q", code, errOut)
	}
	_, errOut, code = runTestCLI(cfgPath, false, "req", "POST", "/_plugins/_sql", "-d", `{"query":"DELETE FROM app-logs"}`, "--url", srv.URL)
	if code != exitcode.BadRequest || !strings.Contains(errOut, "read-only mode blocked") {
		t.Fatalf("expected read-only guard error on mutating SQL POST, got code=%d err=%q", code, errOut)
	}
}

func TestCLIESQLVersionHintAndPPLEmbeddedStatus(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	t.Run("ESQL unsupported cluster appends version hint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_index_name_exception","reason":"Invalid index name [_query], must not start with '_'"}}`))
		}))
		defer srv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--esql", "FROM logs-* | LIMIT 5")
		if code != exitcode.BadRequest || !strings.Contains(errOut, "ES|QL requires Elasticsearch 8.11+; on OpenSearch use --ppl") {
			t.Fatalf("expected ES|QL version hint, got code=%d err=%q", code, errOut)
		}
	})

	t.Run("PPL embedded 500 exits 2 with query failed prefix", func(t *testing.T) {
		statusToSend := 500
		reasonToSend := "There was internal problem at backend"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"type":   "RuntimeException",
					"reason": reasonToSend,
				},
				"status": statusToSend,
			})
		}))
		defer srv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-*")
		if code != exitcode.Critical || !strings.Contains(errOut, "ppl query failed (HTTP 500):") || strings.Contains(errOut, "ppl query failed: ppl query failed") || !strings.Contains(errOut, reasonToSend) {
			t.Fatalf("expected exit 2 with single 'ppl query failed (HTTP 500):', got code=%d err=%q", code, errOut)
		}

		statusToSend = 400
		reasonToSend = "field [foo] not found"
		_, errOut, code = runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-* | fields foo")
		if code != exitcode.BadRequest || !strings.Contains(errOut, "ppl query failed (HTTP 400):") || strings.Contains(errOut, "ppl query failed: ppl query failed") || !strings.Contains(errOut, reasonToSend) {
			t.Fatalf("expected exit 5 with single 'ppl query failed (HTTP 400):', got code=%d err=%q", code, errOut)
		}
	})
}

func TestCLIServerlessUnhealthyAndMultiIndexInspect(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/_cat/indices/payments-*"):
			_, _ = w.Write([]byte(`[
				{"health":"green","status":"open","index":"payments-2025","pri":"1","rep":"1","docs.count":"100","docs.deleted":"2","store.size":"4096","pri.store.size":"2048"},
				{"health":"yellow","status":"open","index":"payments-2026","pri":"2","rep":"1","docs.count":"250","docs.deleted":"5","store.size":"8192","pri.store.size":"4096"}
			]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"","status":"open","index":"serverless-events","pri":"1","rep":"0","docs.count":"42","docs.deleted":"0","store.size":"2048"},
				{"health":"","status":"open","index":".serverless-system","pri":"1","rep":"0","docs.count":"5","docs.deleted":"0","store.size":"512"},
				{"health":"green","status":"open","index":"healthy-idx","pri":"1","rep":"0","docs.count":"10","docs.deleted":"0","store.size":"1024"},
				{"health":"","status":"close","index":"closed-idx","pri":"1","rep":"0","docs.count":"0","docs.deleted":"0","store.size":"0"}
			]`))
		case r.URL.Path == "/payments-*/_mapping":
			_, _ = w.Write([]byte(`{
				"payments-2025":{"mappings":{"properties":{"items":{"type":"nested","properties":{"sku":{"type":"keyword"}}}}}},
				"payments-2026":{"mappings":{"properties":{"items":{"type":"nested","properties":{"sku":{"type":"keyword"}}}}}}
			}`))
		case r.URL.Path == "/payments-*/_settings":
			_, _ = w.Write([]byte(`{
				"payments-2025":{"settings":{"index":{"number_of_shards":"1"}}},
				"payments-2026":{"settings":{"index":{"number_of_shards":"2"}}}
			}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			_, _ = w.Write([]byte(`{"took":1,"hits":{"total":{"value":350,"relation":"eq"},"hits":[{"_index":"payments-2026","_id":"1","_source":{"items":[{"sku":"ABC"}]}}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Serverless indices with empty health are NOT treated as unhealthy, nor trigger hidden .system warnings.
	out, errOut, code := runTestCLI(cfgPath, false, "indices", "--unhealthy", "--url", srv.URL)
	if code != exitcode.OK || errOut != "" || strings.TrimSpace(out) != "[]" {
		t.Fatalf("expected 0 unhealthy indices and empty stderr on Serverless indices, got code=%d out=%q err=%q", code, out, errOut)
	}

	// Multi-index inspect aggregates summary across matched backing indices and keeps warnings empty on clean nested schema.
	inspOut, _, code := runTestCLI(cfgPath, false, "inspect", "payments-*", "--sample", "1", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("multi-index inspect failed: code=%d out=%s", code, inspOut)
	}
	var parsed struct {
		MatchedIndices int `json:"matched_indices"`
		Summary        *struct {
			Index         string `json:"index"`
			Health        string `json:"health"`
			Status        string `json:"status"`
			Pri           int    `json:"pri"`
			Rep           int    `json:"rep"`
			DocsCount     int64  `json:"docs_count"`
			DocsDeleted   int64  `json:"docs_deleted"`
			StoreBytes    int64  `json:"store_bytes"`
			PriStoreBytes int64  `json:"pri_store_bytes"`
		} `json:"summary"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(inspOut), &parsed); err != nil {
		t.Fatalf("unmarshal multi-index inspect JSON: %v\n%s", err, inspOut)
	}
	if parsed.MatchedIndices != 2 ||
		parsed.Summary == nil ||
		parsed.Summary.Index != "payments-*" ||
		parsed.Summary.Health != "yellow" ||
		parsed.Summary.Status != "open" ||
		parsed.Summary.Pri != 3 ||
		parsed.Summary.Rep != 2 ||
		parsed.Summary.DocsCount != 350 ||
		parsed.Summary.DocsDeleted != 7 ||
		parsed.Summary.StoreBytes != 12288 ||
		parsed.Summary.PriStoreBytes != 6144 {
		t.Fatalf("unexpected aggregated summary (matched=%d): %+v", parsed.MatchedIndices, parsed.Summary)
	}
	if len(parsed.Warnings) != 0 {
		t.Fatalf("expected 0 warnings on clean nested schema, got %+v", parsed.Warnings)
	}

	shortInsp, _, code := runTestCLI(cfgPath, true, "inspect", "payments-*", "--sample", "0", "--short", "--no-color", "--url", srv.URL)
	if code != exitcode.OK || !strings.Contains(shortInsp, "index:   payments-* (2 indices)") {
		t.Fatalf("expected multi-index count in inspect --short, got code=%d:\n%s", code, shortInsp)
	}
	textInsp, _, code := runTestCLI(cfgPath, true, "inspect", "payments-*", "--sample", "0", "--text", "--no-color", "--url", srv.URL)
	if code != exitcode.OK || !strings.Contains(textInsp, "payments-* (2 indices)") {
		t.Fatalf("expected multi-index count in inspect --text, got code=%d:\n%s", code, textInsp)
	}
}

func TestNormalizeReqPathMSYSGitBashAndWriteGuard(t *testing.T) {
	msysEnv := func(k string) string {
		if k == "EXEPATH" {
			return `C:\Program Files\Git\bin`
		}
		return ""
	}
	if got := msysRootFromExePath(`C:\Program Files\Git\usr\bin`); got != "C:/Program Files/Git" {
		t.Fatalf("msysRootFromExePath(/usr/bin) = %q", got)
	}
	cases := []struct {
		in   string
		want string
	}{
		{"C:/Program Files/Git/_ingest/pipeline", "/_ingest/pipeline"},
		{"c:/program files/git/telemetry-2026.12/_mapping", "/telemetry-2026.12/_mapping"},
		{`C:\Program Files\Git`, "/"},
		{"/_cluster/health", "/_cluster/health"},
		{"telemetry-2026.12/_mapping", "telemetry-2026.12/_mapping"},
	}
	for _, tc := range cases {
		if got := normalizeReqPath(tc.in, msysEnv); got != tc.want {
			t.Fatalf("normalizeReqPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	rt := &cliRuntime{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		env:    msysEnv,
		isTTY:  func(any) bool { return false },
	}
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	err := executeCLI(rt, []string{"--config", cfgPath, "--url", srv.URL, "req", "GET", "C:/Program Files/Git/_cluster/settings"})
	if err != nil || gotPath != "/_cluster/settings" {
		t.Fatalf("expected MSYS-mangled GET path to resolve to /_cluster/settings, got path=%q err=%v", gotPath, err)
	}

	stdout.Reset()
	stderr.Reset()
	rt2 := &cliRuntime{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		env:    msysEnv,
		isTTY:  func(any) bool { return false },
	}
	err = executeCLI(rt2, []string{"--config", cfgPath, "--url", srv.URL, "req", "POST", "C:/Program Files/Git/logs/_flush"})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected MSYS-mangled mutating path to remain blocked by write guard, got err=%v", err)
	}
}

func TestCLIReqDefaultVectorCompactionAndRaw(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	vec := make([]string, 64)
	for i := range vec {
		vec[i] = fmt.Sprintf("0.%03d", i+1)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_nodes/hot_threads" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {n1}\n  42% cpu\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"took":2,"hits":{"hits":[{"_id":"1","seq_no":9007199254740993,"_source":{"title":"vec-doc","embedding":[` + strings.Join(vec, ",") + `]}}]}}`))
	}))
	defer srv.Close()

	// Default piped req compacts vectors and emits single-line JSON.
	pipedOut, errOut, code := runTestCLI(cfgPath, false, "req", "POST", "/vectors/_search", "--url", srv.URL)
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(pipedOut)) {
		t.Fatalf("default piped req failed: code=%d err=%q out=%q", code, errOut, pipedOut)
	}
	if strings.Count(strings.TrimSpace(pipedOut), "\n") != 0 || !strings.Contains(pipedOut, "[<numeric_array len=64>]") || strings.Contains(pipedOut, "0.064") || !strings.Contains(pipedOut, "9007199254740993") {
		t.Fatalf("default piped req did not compact vectors on one line:\n%s", pipedOut)
	}

	// Pretty --json req compacts vectors by default.
	prettyOut, errOut, code := runTestCLI(cfgPath, false, "req", "POST", "/vectors/_search", "--url", srv.URL, "--json")
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(prettyOut)) {
		t.Fatalf("req --json failed: code=%d err=%q out=%q", code, errOut, prettyOut)
	}
	if !strings.Contains(prettyOut, `"took": 2`) || !strings.Contains(prettyOut, "[<numeric_array len=64>]") || strings.Contains(prettyOut, "0.064") {
		t.Fatalf("req --json did not compact vectors:\n%s", prettyOut)
	}

	// Interactive --text req compacts vectors by default.
	textOut, errOut, code := runTestCLI(cfgPath, true, "req", "POST", "/vectors/_search", "--url", srv.URL, "--text", "--no-color")
	if code != exitcode.OK || errOut != "" || !strings.Contains(textOut, "[<numeric_array len=64>]") || strings.Contains(textOut, "0.064") {
		t.Fatalf("req --text did not compact vectors (code=%d err=%q):\n%s", code, errOut, textOut)
	}

	// --raw preserves full vectors across piped default, --json, -c, and --text.
	rawPiped, errOut, code := runTestCLI(cfgPath, false, "req", "POST", "/vectors/_search", "--url", srv.URL, "--raw")
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(rawPiped)) || strings.Contains(rawPiped, "[<numeric_array len=64>]") || !strings.Contains(rawPiped, "0.064") || strings.Count(strings.TrimSpace(rawPiped), "\n") != 0 {
		t.Fatalf("req --raw piped failed (code=%d err=%q):\n%s", code, errOut, rawPiped)
	}
	rawPretty, errOut, code := runTestCLI(cfgPath, false, "req", "POST", "/vectors/_search", "--url", srv.URL, "--json", "--raw")
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(rawPretty)) || strings.Contains(rawPretty, "[<numeric_array len=64>]") || !strings.Contains(rawPretty, "0.064") || !strings.Contains(rawPretty, `"took": 2`) {
		t.Fatalf("req --json --raw failed (code=%d err=%q):\n%s", code, errOut, rawPretty)
	}
	rawCompact, errOut, code := runTestCLI(cfgPath, true, "req", "POST", "/vectors/_search", "--url", srv.URL, "-c", "--raw")
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(rawCompact)) || strings.Contains(rawCompact, "[<numeric_array len=64>]") || !strings.Contains(rawCompact, "0.064") || strings.Count(strings.TrimSpace(rawCompact), "\n") != 0 {
		t.Fatalf("req -c --raw failed (code=%d err=%q):\n%s", code, errOut, rawCompact)
	}
	rawText, errOut, code := runTestCLI(cfgPath, true, "req", "POST", "/vectors/_search", "--url", srv.URL, "--text", "--raw", "--no-color")
	if code != exitcode.OK || errOut != "" || strings.Contains(rawText, "[<numeric_array len=64>]") || !strings.Contains(rawText, "0.064") {
		t.Fatalf("req --text --raw failed (code=%d err=%q):\n%s", code, errOut, rawText)
	}

	// Plain-text endpoint with --raw --json still wraps cleanly in JSON envelope.
	plainRawJSON, errOut, code := runTestCLI(cfgPath, true, "req", "GET", "/_nodes/hot_threads", "--url", srv.URL, "--json", "--raw")
	if code != exitcode.OK || errOut != "" || !json.Valid([]byte(plainRawJSON)) || !strings.Contains(plainRawJSON, "42% cpu") {
		t.Fatalf("req --json --raw on plain text failed (code=%d err=%q):\n%s", code, errOut, plainRawJSON)
	}
}

func TestCLIDoctorExitZero(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "missing.yaml")

	t.Run("yellow cluster exits 0 with --exit-zero", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{flavor: "opensearch", status: "yellow"})
		defer srv.Close()

		out, errOut, code := runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "--exit-zero", "--short", "--no-color")
		if code != exitcode.OK || errOut != "" || !strings.Contains(out, "SINGLE_NODE_REPLICA") {
			t.Fatalf("expected exit 0 with yellow findings, got code=%d err=%q out=%s", code, errOut, out)
		}
	})

	t.Run("red cluster exits 0 with --exit-zero", func(t *testing.T) {
		srv := newCLIMockServer(mockCLIServerOpts{flavor: "elasticsearch", status: "red"})
		defer srv.Close()

		out, errOut, code := runTestCLI(cfgPath, true, "doctor", "--url", srv.URL, "--exit-zero", "--text", "--no-color")
		if code != exitcode.OK || errOut != "" || !strings.Contains(out, "[CRIT]") {
			t.Fatalf("expected exit 0 with critical findings, got code=%d err=%q out=%s", code, errOut, out)
		}
	})

	t.Run("connection and auth errors still exit non-zero with --exit-zero", func(t *testing.T) {
		_, _, connCode := runTestCLI(cfgPath, false, "doctor", "--url", "http://127.0.0.1:1", "--exit-zero", "--json")
		if connCode != exitcode.Connection {
			t.Fatalf("expected connection error exit 3 with --exit-zero, got %d", connCode)
		}

		authSrv := newCLIMockServer(mockCLIServerOpts{requireKey: "Bearer expected"})
		defer authSrv.Close()
		_, _, authCode := runTestCLI(cfgPath, false, "doctor", "--url", authSrv.URL, "--exit-zero", "--json")
		if authCode != exitcode.Auth {
			t.Fatalf("expected auth error exit 4 with --exit-zero, got %d", authCode)
		}
	})
}

func TestCLIPPLHintAndAuthErrorHints(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	t.Run("PPL on Elasticsearch appends ES|QL hint across missing endpoints", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			if r.URL.Path == "/_ppl" {
				_, _ = w.Write([]byte(`{"error":{"type":"invalid_index_name_exception","reason":"Invalid index name [_ppl], must not start with '_'"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no handler found for uri [" + r.URL.Path + "] and method [POST]"})
		}))
		defer srv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-* | head 5")
		if code != exitcode.BadRequest || !strings.Contains(errOut, pplOpenSearchHint) {
			t.Fatalf("expected exit 5 with PPL OpenSearch hint, got code=%d err=%q", code, errOut)
		}
	})

	t.Run("PPL 405 across all endpoints appends ES|QL hint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}))
		defer srv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=logs-* | head 5")
		if code != exitcode.BadRequest || !strings.Contains(errOut, pplOpenSearchHint) {
			t.Fatalf("expected exit 5 with PPL OpenSearch hint on 405, got code=%d err=%q", code, errOut)
		}
	})

	t.Run("PPL specific index 404 does not append OpenSearch hint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			if r.URL.Path == "/_plugins/_ppl" {
				_, _ = w.Write([]byte(`{"error":{"type":"IndexNotFoundException","reason":"no such index [missing-idx]"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no handler found for uri [" + r.URL.Path + "]"})
		}))
		defer srv.Close()

		_, errOut, code := runTestCLI(cfgPath, false, "query", "--url", srv.URL, "--ppl", "source=missing-idx")
		if code != exitcode.BadRequest || strings.Contains(errOut, pplOpenSearchHint) || !strings.Contains(errOut, "missing-idx") {
			t.Fatalf("expected index 404 without OpenSearch hint, got code=%d err=%q", code, errOut)
		}
	})

	t.Run("HTTP 401 and 403 surface actionable auth hint", func(t *testing.T) {
		statusToReturn := http.StatusUnauthorized
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(statusToReturn)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"access denied"}}`))
		}))
		defer srv.Close()

		// 401 without credentials.
		out, errOut, code := runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "--json")
		if code != exitcode.Auth || !strings.Contains(errOut, authErrorHint) || !strings.Contains(out, authErrorHint) || strings.Count(errOut, "(hint:") != 1 {
			t.Fatalf("expected single auth hint on 401 without creds, got code=%d err=%q out=%q", code, errOut, out)
		}

		// 401 with invalid credentials supplied.
		_, errOut, code = runTestCLI(cfgPath, false, "doctor", "--url", srv.URL, "-u", "elastic", "-p", "wrong")
		if code != exitcode.Auth || !strings.Contains(errOut, authErrorHint) || strings.Count(errOut, "(hint:") != 1 {
			t.Fatalf("expected auth hint on 401 with wrong creds, got code=%d err=%q", code, errOut)
		}

		// 403 Forbidden.
		statusToReturn = http.StatusForbidden
		_, errOut, code = runTestCLI(cfgPath, false, "indices", "--url", srv.URL, "-u", "readonly", "-p", "pass")
		if code != exitcode.Auth || !strings.Contains(errOut, authErrorHint) || strings.Count(errOut, "(hint:") != 1 {
			t.Fatalf("expected auth hint on 403, got code=%d err=%q", code, errOut)
		}
	})
}

func TestCLIProfileAddPlaintextPasswordWarning(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	out, errOut, code := runTestCLI(cfgPath, false, "profile", "add", "plain", "--url", "https://es.internal:9200", "-u", "elastic", "-p", "mysecret")
	if code != exitcode.OK || !json.Valid([]byte(out)) {
		t.Fatalf("profile add with -p failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(errOut, "--password-env") || !strings.Contains(errOut, "--api-key-env") {
		t.Fatalf("expected plaintext password warning on stderr, got %q", errOut)
	}

	_, errOut, code = runTestCLI(cfgPath, false, "profile", "add", "envprof", "--url", "https://es.internal:9200", "-u", "elastic", "--password-env", "ES_PASS")
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("expected no warning for --password-env, got code=%d err=%q", code, errOut)
	}

	_, errOut, code = runTestCLIWithStdin(cfgPath, "stdinsecret\n", false, "profile", "add", "stdinprof", "--url", "https://es.internal:9200", "-u", "elastic", "--password-stdin")
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("expected no warning for --password-stdin, got code=%d err=%q", code, errOut)
	}
}
