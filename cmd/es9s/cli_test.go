package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

	// Query compacts large vectors by default and keeps them with --raw.
	out, _, code = runTestCLI(cfgPath, false, "query", "app-logs", "--url", srv.URL, "-q", "status:500")
	if code != 0 || !strings.Contains(out, `"status": 500`) || !strings.Contains(out, "[<numeric_array len=64>]") {
		t.Fatalf("query failed (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, false, "query", "app-logs", "--url", srv.URL, "-q", "status:500", "--raw")
	if code != 0 || !strings.Contains(out, "0.64") {
		t.Fatalf("query --raw missing raw vector elements (code=%d):\n%s", code, out)
	}
	out, _, code = runTestCLI(cfgPath, true, "query", "app-logs", "--url", srv.URL, "-q", "status:500", "--short", "--no-color")
	if code != 0 || !strings.Contains(out, "hits:") {
		t.Fatalf("query --short failed (code=%d):\n%s", code, out)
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
	if code != exitcode.OK || !strings.Contains(out, `"acknowledged": true`) {
		t.Fatalf("expected DELETE success with --allow-write, code=%d out=%s", code, out)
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
