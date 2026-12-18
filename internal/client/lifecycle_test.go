package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
)

func TestLifecycleErrorsElasticsearchILM(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_ilm/explain" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"indices": {
				"logs-app-000002": {
					"index": "logs-app-000002",
					"managed": true,
					"policy": "logs-hot-warm",
					"phase": "hot",
					"action": "rollover",
					"step": "ERROR",
					"failed_step": "check-rollover-ready",
					"step_info": {
						"type": "illegal_argument_exception",
						"reason": "index.lifecycle.rollover_alias [logs-write] does not point to index [logs-app-000002]\u001b]52;c;evil\u0007"
					}
				},
				"logs-app-000001": {
					"index": "logs-app-000001",
					"managed": true,
					"policy": "logs-hot-warm",
					"phase": "warm",
					"action": "shrink",
					"step": "ERROR",
					"step_info": {
						"type": "illegal_state_exception",
						"reason": "primary shards must be on one node",
						"caused_by": {
							"type": "illegal_argument_exception",
							"reason": "found 2 nodes"
						}
					}
				},
				"healthy-managed": {
					"index": "healthy-managed",
					"managed": true,
					"policy": "logs-hot-warm",
					"phase": "hot",
					"action": "rollover",
					"step": "check-rollover-ready"
				},
				"unmanaged-idx": {
					"index": "unmanaged-idx",
					"managed": false
				}
			}
		}`))
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	errs, err := c.LifecycleErrors(context.Background())
	if err != nil {
		t.Fatalf("LifecycleErrors failed: %v", err)
	}
	if gotQuery != "only_errors=true" {
		t.Fatalf("expected query only_errors=true, got %q", gotQuery)
	}
	if len(errs) != 2 {
		t.Fatalf("expected 2 lifecycle errors, got %+v", errs)
	}
	if errs[0].Index != "logs-app-000001" || errs[0].Action != "shrink" || !strings.Contains(errs[0].Reason, "caused_by: found 2 nodes") {
		t.Fatalf("unexpected first ILM error: %+v", errs[0])
	}
	if errs[1].Index != "logs-app-000002" || errs[1].Policy != "logs-hot-warm" || errs[1].ErrorType != "illegal_argument_exception" {
		t.Fatalf("unexpected second ILM error: %+v", errs[1])
	}
	if strings.Contains(errs[1].Reason, "\x1b") {
		t.Fatalf("expected OSC escape sanitized from reason: %q", errs[1].Reason)
	}
}

func TestLifecycleErrorsOpenSearchISMFallbacks(t *testing.T) {
	var ilmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_ilm/explain":
			ilmCalls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_index_name_exception","reason":"Invalid index name [_ilm]"}}`))
		case "/_plugins/_ism/explain":
			w.WriteHeader(http.StatusNotFound)
		case "/_opendistro/_ism/explain":
			_, _ = w.Write([]byte(`{
				"orders-000005": {
					"index.opendistro.index_state_management.policy_id": "orders-ism",
					"state": {"name": "hot"},
					"action": {"name": "rollover", "failed": true},
					"step": {"name": "attempt_rollover", "step_status": "failed"},
					"retry_info": {"failed": true, "consumed_retries": 3},
					"info": {
						"failed": false,
						"message": "Failed to rollover index [index=orders-000005]",
						"cause": "Missing alias or not the write index"
					}
				},
				"orders-healthy": {
					"policy_id": "orders-ism",
					"state": {"name": "hot"},
					"action": {"name": "rollover", "failed": false},
					"retry_info": {"failed": false},
					"info": {"failed": false, "message": "ok"}
				},
				"total_managed_indices": 2
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// FlavorUnknown falls back _ilm/explain -> _plugins/_ism/explain -> _opendistro/_ism/explain.
	errs, err := c.LifecycleErrors(context.Background())
	if err != nil {
		t.Fatalf("LifecycleErrors ISM fallback failed: %v", err)
	}
	if len(errs) != 1 {
		t.Fatalf("expected 1 ISM error, got %+v", errs)
	}
	if errs[0].Index != "orders-000005" || errs[0].Policy != "orders-ism" || errs[0].Phase != "hot" || errs[0].Action != "rollover" || errs[0].Source != "ism" {
		t.Fatalf("unexpected ISM error fields: %+v", errs[0])
	}
	if !strings.Contains(errs[0].Reason, "Missing alias or not the write index") {
		t.Fatalf("expected combined message+cause, got %q", errs[0].Reason)
	}

	// FlavorOpenSearch skips /_ilm/explain directly.
	beforeILM := ilmCalls.Load()
	errsOS, err := c.LifecycleErrorsForFlavor(context.Background(), FlavorOpenSearch)
	if err != nil || len(errsOS) != 1 {
		t.Fatalf("LifecycleErrorsForFlavor(OpenSearch) failed: err=%v errs=%+v", err, errsOS)
	}
	if ilmCalls.Load() != beforeILM {
		t.Fatalf("expected FlavorOpenSearch to skip /_ilm/explain")
	}
}

func TestNodeBreakers(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_nodes/stats/breaker" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"nodes": {
				"id-2": {
					"name": "es-data-02",
					"breakers": {
						"parent": {"limit_size_in_bytes": 2000000000, "estimated_size_in_bytes": 1900000000, "overhead": 1.0, "tripped": 4},
						"fielddata": {"limit_size_in_bytes": 1000000000, "estimated_size_in_bytes": 820000000, "overhead": 1.03, "tripped": 9},
						"request": {"limit_size_in_bytes": 600000000, "estimated_size_in_bytes": 0, "overhead": 1.0, "tripped": 0},
						"in_flight_requests": {"limit_size_in_bytes": 2000000000, "estimated_size_in_bytes": 4096, "overhead": 2.0, "tripped": 1},
						"accounting": {"limit_size_in_bytes": 2000000000, "estimated_size_in_bytes": 1048576, "overhead": 1.0, "tripped": 0}
					}
				},
				"id-1": {
					"name": "es-data-01",
					"breakers": {
						"parent": {"limit_size_in_bytes": "2000000000", "estimated_size_in_bytes": "500000000", "overhead": "1.0", "tripped": "0"}
					}
				}
			}
		}`))
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	stats, err := c.NodeBreakers(context.Background())
	if err != nil {
		t.Fatalf("NodeBreakers failed: %v", err)
	}
	if gotQuery != "filter_path=nodes.*.name,nodes.*.breakers" {
		t.Fatalf("unexpected query string: %q", gotQuery)
	}
	if len(stats) != 6 {
		t.Fatalf("expected 6 breaker stats across 2 nodes, got %d: %+v", len(stats), stats)
	}
	if stats[0].NodeName != "es-data-01" || stats[0].Name != "parent" || stats[0].LimitBytes != 2000000000 {
		t.Fatalf("expected sorted es-data-01 first, got %+v", stats[0])
	}
	if stats[1].NodeName != "es-data-02" || stats[1].Name != "parent" || stats[1].Tripped != 4 || stats[2].Name != "fielddata" || stats[2].Overhead != 1.03 {
		t.Fatalf("unexpected es-data-02 breaker stats: %+v", stats[1:3])
	}
}

func TestSnapshotsReposAndSLM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_snapshot":
			_, _ = w.Write([]byte(`{
				"s3-prod": {
					"type": "s3",
					"settings": {
						"bucket": "corp-es-backups",
						"base_path": "/clusters/prod/",
						"secret_key": "SUPER_SECRET_AWS_KEY",
						"compress": true,
						"nested": {"client": "default"}
					}
				},
				"remote-url": {
					"type": "url",
					"settings": {
						"location": "https://backupuser:TopSecretPass@snaps.example.com/repo?sas_token=s3cr3tSas&token=tok123",
						"sas_token": "s3cr3tSas"
					}
				}
			}`))
		case "/_cat/snapshots/s3-prod":
			_, _ = w.Write([]byte(`[
				{"id":"snap-2026-01","status":"SUCCESS","start_epoch":"1700000100","start_time":"01:00:00","end_time":"01:02:10","duration":"2.1m","indices":"12","successful_shards":"24","failed_shards":"0","total_shards":"24"},
				{"id":"snap-2026-03","status":"FAILED","start_epoch":"1700000900","start_time":"03:00:00","end_time":"03:00:15","duration":"15s","indices":"12","successful_shards":"20","failed_shards":"4","total_shards":"24"}
			]`))
		case "/_cat/snapshots/remote-url":
			_, _ = w.Write([]byte(`[
				{"id":"snap-2026-02","status":"IN_PROGRESS","start_epoch":"1700000500","start_time":"02:00:00","end_time":"-","duration":"45s","indices":"5","successful_shards":"2","failed_shards":"0","total_shards":"10"}
			]`))
		case "/_cat/snapshots/missing-repo":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"repository_missing_exception","reason":"[missing-repo] missing"}}`))
		case "/_slm/status":
			_, _ = w.Write([]byte(`{"operation_mode":"RUNNING"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	repos, err := c.SnapshotRepos(context.Background())
	if err != nil {
		t.Fatalf("SnapshotRepos failed: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %+v", repos)
	}
	if repos[0].Name != "remote-url" || strings.Contains(repos[0].Location, "TopSecretPass") || strings.Contains(repos[0].Location, "s3cr3tSas") || strings.Contains(repos[0].Location, "tok123") {
		t.Fatalf("expected secrets scrubbed from remote-url location, got %+v", repos[0])
	}
	if repos[1].Name != "s3-prod" || repos[1].Location != "corp-es-backups/clusters/prod" {
		t.Fatalf("unexpected s3-prod repo: %+v", repos[1])
	}

	// Empty repo queries all configured repos and sorts newest-first (StartEpoch descending).
	allSnaps, err := c.Snapshots(context.Background(), "")
	if err != nil {
		t.Fatalf("Snapshots('') failed: %v", err)
	}
	if len(allSnaps) != 3 {
		t.Fatalf("expected 3 merged snapshots, got %+v", allSnaps)
	}
	if allSnaps[0].ID != "snap-2026-03" || allSnaps[0].Repository != "s3-prod" || allSnaps[0].FailedShards != 4 {
		t.Fatalf("expected newest snap-2026-03 first, got %+v", allSnaps[0])
	}
	if allSnaps[1].ID != "snap-2026-02" || allSnaps[1].Repository != "remote-url" || allSnaps[1].EndTime != "" {
		t.Fatalf("expected snap-2026-02 second with normalized empty EndTime, got %+v", allSnaps[1])
	}
	if allSnaps[2].ID != "snap-2026-01" || allSnaps[2].SuccessfulShards != 24 {
		t.Fatalf("expected snap-2026-01 third, got %+v", allSnaps[2])
	}

	// 404 missing repo returns clean empty slice.
	missing, err := c.Snapshots(context.Background(), "missing-repo")
	if err != nil || missing == nil || len(missing) != 0 {
		t.Fatalf("expected empty non-nil slice on 404 repo, got err=%v snaps=%v", err, missing)
	}

	slm, err := c.SLMStatus(context.Background())
	if err != nil || slm == nil || slm.OperationMode != "RUNNING" {
		t.Fatalf("expected SLM RUNNING, got err=%v slm=%+v", err, slm)
	}
}
