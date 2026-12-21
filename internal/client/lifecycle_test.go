package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestLifecycleErrorsElasticsearchILM(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ilm/explain" {
			// Real Elasticsearch 8.17 returns 405 Method Not Allowed when <target> is omitted.
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = w.Write([]byte(`{"error":"Incorrect HTTP method for uri [/_ilm/explain?only_errors=true] and method [GET], allowed: [POST]"}`))
			return
		}
		if r.URL.Path != "/_all/_ilm/explain" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotPath = r.URL.Path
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
	if gotPath != "/_all/_ilm/explain" || gotQuery != "only_errors=true" {
		t.Fatalf("expected GET /_all/_ilm/explain?only_errors=true, got path=%q query=%q", gotPath, gotQuery)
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

	// _all, *, glob patterns, and comma-lists populate Repository even when _cat/snapshots omits "repository".
	for _, target := range []string{"_all", "*", "s3-*", "s3-prod,remote-url"} {
		snaps, serr := c.Snapshots(context.Background(), target)
		if serr != nil {
			t.Fatalf("Snapshots(%q) failed: %v", target, serr)
		}
		if target == "s3-*" && len(snaps) != 2 {
			t.Fatalf("Snapshots(%q) expected 2 s3-prod snapshots, got %+v", target, snaps)
		}
		if target != "s3-*" && len(snaps) != 3 {
			t.Fatalf("Snapshots(%q) expected 3 snapshots, got %+v", target, snaps)
		}
		for _, s := range snaps {
			if s.Repository == "" {
				t.Fatalf("Snapshots(%q) returned empty Repository on %+v", target, s)
			}
		}
	}
}

func TestLifecycleILMLegacy404FallbackAndOpenSearch212Variants(t *testing.T) {
	ctx := context.Background()

	// 1. Legacy mock server returning 404 on /_all/_ilm/explain falls back cleanly to /_ilm/explain?only_errors=true.
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ilm/explain" && r.URL.RawQuery == "only_errors=true" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"indices":{"idx-1":{"managed":true,"policy":"p1","phase":"hot","action":"rollover","step":"ERROR","step_info":{"type":"illegal_state_exception","reason":"boom"}}}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer legacySrv.Close()

	cLegacy, err := New(config.Resolved{URL: legacySrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cLegacy.Close()
	legacyErrs, err := cLegacy.LifecycleErrors(ctx)
	if err != nil || len(legacyErrs) != 1 || legacyErrs[0].Index != "idx-1" {
		t.Fatalf("expected legacy /_ilm/explain 404 fallback to succeed, got errs=%+v err=%v", legacyErrs, err)
	}

	// 2. OpenSearch Security 403 on /_all/_ilm/explain + OpenSearch 2.12+ POST /_plugins/_ism/explain {"filter":{"failed":true}}
	// + ISM JSON schema variants (step.status="failed" and enabled=false with cause/fail/missing).
	var postISMCalls, getISMCalls atomic.Int32
	var gotPostBody string
	os212Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_all/_ilm/explain":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"no permissions for [indices:data/read/ilm/explain]"}}`))
		case r.URL.Path == "/_plugins/_ism/explain" && r.Method == http.MethodPost:
			postISMCalls.Add(1)
			b, _ := io.ReadAll(r.Body)
			gotPostBody = string(b)
			_, _ = w.Write([]byte(`{
				"logs-step-status": {
					"policy_id": "ism-logs",
					"state": {"name": "warm"},
					"action": {"name": "replica_count"},
					"step": {"name": "attempt_set_replicas", "status": "failed"},
					"info": {"message": "Failed to set number_of_replicas"}
				},
				"logs-disabled-cause": {
					"index.plugins.index_state_management.policy_id": "ism-logs",
					"enabled": false,
					"state": {"name": "delete"},
					"info": {"message": "Job disabled", "cause": "Snapshot in progress"}
				},
				"logs-disabled-missing": {
					"policy_id": "ism-missing",
					"enabled": false,
					"info": {"message": "Policy [ism-missing] is missing"}
				},
				"logs-disabled-completed": {
					"policy_id": "ism-done",
					"enabled": false,
					"info": {"message": "Successfully completed policy execution"}
				},
				"total_managed_indices": 4
			}`))
		case r.URL.Path == "/_plugins/_ism/explain" && r.Method == http.MethodGet:
			getISMCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer os212Srv.Close()

	cOS212, err := New(config.Resolved{URL: os212Srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cOS212.Close()

	osErrs, err := cOS212.LifecycleErrors(ctx)
	if err != nil {
		t.Fatalf("expected OpenSearch Security 403 on ILM to fall through to POST ISM explain, got err=%v", err)
	}
	if postISMCalls.Load() != 1 || getISMCalls.Load() != 0 || gotPostBody != `{"filter":{"failed":true}}` {
		t.Fatalf("expected 1 POST /_plugins/_ism/explain with filter body and 0 GETs, post=%d get=%d body=%q",
			postISMCalls.Load(), getISMCalls.Load(), gotPostBody)
	}
	if len(osErrs) != 3 {
		t.Fatalf("expected 3 failed ISM entries (excluding completed disabled index), got %d: %+v", len(osErrs), osErrs)
	}
	if osErrs[0].Index != "logs-disabled-cause" || !strings.Contains(osErrs[0].Reason, "Snapshot in progress") {
		t.Fatalf("unexpected disabled-cause entry: %+v", osErrs[0])
	}
	if osErrs[1].Index != "logs-disabled-missing" || !strings.Contains(osErrs[1].Reason, "missing") {
		t.Fatalf("unexpected disabled-missing entry: %+v", osErrs[1])
	}
	if osErrs[2].Index != "logs-step-status" || osErrs[2].Action != "replica_count" {
		t.Fatalf("unexpected step.status=failed entry: %+v", osErrs[2])
	}

	// 3. OpenSearch < 2.12 rejecting POST /_plugins/_ism/explain with 405 falls back to GET /_plugins/_ism/explain.
	osLegacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/_plugins/_ism/explain" {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte(`{"idx-get":{"policy_id":"p-get","info":{"failed":true,"message":"failed via GET"}}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer osLegacySrv.Close()

	cOSLegacy, err := New(config.Resolved{URL: osLegacySrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cOSLegacy.Close()
	getFallbackErrs, err := cOSLegacy.LifecycleErrorsForFlavor(ctx, FlavorOpenSearch)
	if err != nil || len(getFallbackErrs) != 1 || getFallbackErrs[0].Index != "idx-get" {
		t.Fatalf("expected 405 on POST ISM to fall back to GET ISM, got errs=%+v err=%v", getFallbackErrs, err)
	}

	// 4. OpenSearch Serverless HTTP 410 Gone treated as unsupported; real ES 403 preserved when ISM absent; 0-repo Snapshots("_all") skips _cat/snapshots/_all.
	var catSnapAllCalls atomic.Int32
	aossSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_snapshot":
			_, _ = w.Write([]byte(`{}`))
		case "/_cat/snapshots/_all":
			catSnapAllCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusGone)
		}
	}))
	defer aossSrv.Close()

	cAOSS, err := New(config.Resolved{URL: aossSrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cAOSS.Close()

	if goneErrs, gerr := cAOSS.LifecycleErrors(ctx); gerr != nil || len(goneErrs) != 0 {
		t.Fatalf("expected HTTP 410 Gone to return empty errors, got errs=%+v err=%v", goneErrs, gerr)
	}
	if slmGone, serr := cAOSS.SLMStatus(ctx); serr != nil || slmGone != nil {
		t.Fatalf("expected HTTP 410 Gone on SLMStatus to return (nil, nil), got slm=%+v err=%v", slmGone, serr)
	}
	if emptySnaps, serr := cAOSS.Snapshots(ctx, "_all"); serr != nil || emptySnaps == nil || len(emptySnaps) != 0 || catSnapAllCalls.Load() != 0 {
		t.Fatalf("expected 0-repo Snapshots(_all) to return [] without calling /_cat/snapshots/_all, calls=%d snaps=%v err=%v",
			catSnapAllCalls.Load(), emptySnaps, serr)
	}

	// Real ES returning 403 on /_all/_ilm/explain and 404 on ISM preserves exitcode.Auth (403).
	es403Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_all/_ilm/explain" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"forbidden"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer es403Srv.Close()
	cES403, _ := New(config.Resolved{URL: es403Srv.URL, Timeout: 5 * time.Second})
	defer cES403.Close()
	if _, ferr := cES403.LifecycleErrors(ctx); exitcode.CodeOf(ferr) != exitcode.Auth || !IsHTTPForbidden(ferr) {
		t.Fatalf("expected ES 403 to be preserved when ISM endpoints do not exist, got %v", ferr)
	}
}

func TestSnapshotEnrichmentScaleAndParallelRepos(t *testing.T) {
	ctx := context.Background()
	var sawAllOnLargeRepo atomic.Bool
	var seenLargeDetailPath, seenLargeDetailQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_cat/snapshots/s3-large":
			var sb strings.Builder
			sb.WriteByte('[')
			for i := 1; i <= 40; i++ {
				if i > 1 {
					sb.WriteByte(',')
				}
				status := "SUCCESS"
				failed := 0
				if i == 3 || i == 7 {
					status = "FAILED"
					failed = 12
				}
				fmt.Fprintf(&sb, `{"id":"snap-%02d","status":%q,"start_epoch":"%d","indices":"2","successful_shards":"2","failed_shards":"%d","total_shards":"%d"}`,
					i, status, 1700000000+i*60, failed, 2+failed)
			}
			sb.WriteByte(']')
			_, _ = w.Write([]byte(sb.String()))
		case strings.HasPrefix(r.URL.Path, "/_snapshot/s3-large/"):
			if r.URL.Path == "/_snapshot/s3-large/_all" {
				sawAllOnLargeRepo.Store(true)
			}
			seenLargeDetailPath = r.URL.Path
			seenLargeDetailQuery = r.URL.RawQuery

			var failSB strings.Builder
			failSB.WriteByte('[')
			for i := 0; i < 12; i++ {
				if i > 0 {
					failSB.WriteByte(',')
				}
				fmt.Fprintf(&failSB, `{"index":"failed-idx-%02d","shard_id":%d,"reason":"corrupt","status":"INTERNAL_SERVER_ERROR"}`, i, i)
			}
			failSB.WriteByte(']')
			_, _ = w.Write([]byte(`{"snapshots":[` +
				`{"snapshot":"snap-40","indices":["orders-1"],"data_streams":["logs-prod","metrics-prod"],"include_global_state":true,"failures":[]},` +
				`{"snapshot":"snap-07","indices":["orders-1"],"failures":` + failSB.String() + `}` +
				`]}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/snapshots/repo-"):
			repoName := strings.TrimPrefix(r.URL.Path, "/_cat/snapshots/")
			_ = json.NewEncoder(w).Encode([]map[string]string{{
				"id":                repoName + "-s1",
				"status":            "SUCCESS",
				"start_epoch":       "1700000100",
				"indices":           "1",
				"successful_shards": "1",
				"failed_shards":     "0",
				"total_shards":      "1",
			}})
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

	snaps, err := c.Snapshots(ctx, "s3-large")
	if err != nil {
		t.Fatalf("Snapshots(s3-large) failed: %v", err)
	}
	if len(snaps) != 40 || snaps[0].ID != "snap-40" {
		t.Fatalf("expected 40 sorted snapshots with snap-40 first, got len=%d first=%+v", len(snaps), snaps[0])
	}
	if sawAllOnLargeRepo.Load() {
		t.Fatalf("expected >25 snapshots not to query /_all, got %s", seenLargeDetailPath)
	}
	targetIDs := strings.Split(strings.TrimPrefix(seenLargeDetailPath, "/_snapshot/s3-large/"), ",")
	if len(targetIDs) != 27 {
		t.Fatalf("expected 25 newest + 2 older FAILED snapshots (27 IDs), got %d: %v", len(targetIDs), targetIDs)
	}
	if !strings.Contains(seenLargeDetailQuery, "filter_path=snapshots.snapshot,snapshots.indices,snapshots.data_streams,snapshots.include_global_state,snapshots.failures") {
		t.Fatalf("expected snapshot detail filter_path query, got %q", seenLargeDetailQuery)
	}
	if len(snaps[0].DataStreams) != 2 || snaps[0].DataStreams[0] != "logs-prod" {
		t.Fatalf("expected DataStreams enriched on snap-40, got %+v", snaps[0].DataStreams)
	}

	var failedSnap *SnapshotInfo
	for i := range snaps {
		if snaps[i].ID == "snap-07" {
			failedSnap = &snaps[i]
			break
		}
	}
	if failedSnap == nil || len(failedSnap.Failures) != 10 || len(failedSnap.FailedIndices) != 12 {
		t.Fatalf("expected snap-07 Failures truncated to 10 while FailedIndices retains all 12, got %+v", failedSnap)
	}

	// Parallel 4-worker SnapshotsForRepos across 6 repositories produces deterministic sorted output.
	repos := make([]SnapshotRepo, 6)
	for i := 0; i < 6; i++ {
		repos[i] = SnapshotRepo{Name: fmt.Sprintf("repo-%d", i+1)}
	}
	merged, err := c.SnapshotsForRepos(ctx, repos)
	if err != nil || len(merged) != 6 {
		t.Fatalf("SnapshotsForRepos failed: len=%d err=%v", len(merged), err)
	}
	for i := 1; i < len(merged); i++ {
		if merged[i-1].ID < merged[i].ID {
			t.Fatalf("SnapshotsForRepos output not deterministically sorted: %+v", merged)
		}
	}
}

func TestIndexOperationalStatesLightweightScopedAndLegacyFallbacks(t *testing.T) {
	ctx := context.Background()
	var sawLegacyWildcardRoot atomic.Bool

	// 1. Primary path: concurrent /*/_settings + /*/_alias, bulk /_ilm/policy, immutability, PolicyHasRollover fix, data_stream template exclusion.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/*":
			sawLegacyWildcardRoot.Store(true)
			w.WriteHeader(http.StatusInternalServerError)
		case "/_cat/indices":
			_, _ = w.Write([]byte(`[
				{"health":"green","status":"open","index":"logs-000001","pri":"1","rep":"1","docs.count":"100","store.size":"1024"},
				{"health":"green","status":"open","index":"logs-000002","pri":"1","rep":"1","docs.count":"10","store.size":"512"},
				{"health":"green","status":"open","index":"events-del","pri":"1","rep":"1","docs.count":"5","store.size":"256"},
				{"health":"green","status":"open","index":"orphan-alias-only","pri":"1","rep":"1","docs.count":"5","store.size":"256"},
				{"health":"green","status":"open","index":"cold-archive","pri":"1","rep":"0","docs.count":"50","store.size":"2048"},
				{"health":"green","status":"open","index":"searchable-snap","pri":"1","rep":"0","docs.count":"50","store.size":"2048"}
			]`))
		case "/*/_settings":
			_, _ = w.Write([]byte(`{
				"logs-000001": {"settings":{"index":{
					"blocks":{"read_only_allow_delete":"true"},
					"lifecycle":{"name":"logs-rollover","rollover_alias":"logs-write","indexing_complete":"true","rollover_skip":"true"},
					"routing":{"allocation":{"include":{"_tier_preference":"data_warm,data_hot"}}}
				}}},
				"logs-000002": {"settings":{"index":{
					"lifecycle":{"name":"logs-rollover","rollover_alias":"logs-write"}
				}}},
				"events-del": {"settings":{"index":{
					"lifecycle":{"name":"delete-only","rollover_alias":"events-write"}
				}}},
				"orphan-alias-only": {"settings":{"index":{
					"lifecycle":{"rollover_alias":"orphan-write"}
				}}},
				"cold-archive": {"settings":{"index":{
					"routing":{"allocation":{"include":{"_tier_preference":"data_cold,data_warm"}}}
				}}},
				"searchable-snap": {"settings":{"index":{
					"store":{"snapshot":{"snapshot_name":"snap-1"}}
				}}}
			}`))
		case "/*/_alias":
			_, _ = w.Write([]byte(`{
				"logs-000001": {"aliases":{"logs-write":{"is_write_index":false}}},
				"logs-000002": {"aliases":{"logs-write":{"is_write_index":true}}}
			}`))
		case "/_ilm/policy":
			_, _ = w.Write([]byte(`{
				"logs-rollover": {"policy":{"phases":{"hot":{"actions":{"rollover":{"max_age":"7d"}}}}}},
				"delete-only": {"policy":{"phases":{"delete":{"actions":{"delete":{}}}}}}
			}`))
		case "/_index_template":
			_, _ = w.Write([]byte(`{"index_templates":[
				{"name":"ds-tmpl","index_template":{"index_patterns":["ds-logs-*"],"data_stream":{}}},
				{"name":"idx-tmpl","index_template":{"index_patterns":["logs-*"],"data_stream":null}}
			]}`))
		case "/_template":
			_, _ = w.Write([]byte(`{}`))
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

	snap, err := c.IndexOperationalStates(ctx, FlavorElasticsearch)
	if err != nil {
		t.Fatalf("IndexOperationalStates failed: %v", err)
	}
	if sawLegacyWildcardRoot.Load() {
		t.Fatal("expected IndexOperationalStates not to call GET /* when /*/_settings and /*/_alias succeed")
	}
	if !snap.ImmutableIndices["logs-000001"] || !snap.ImmutableIndices["cold-archive"] || !snap.ImmutableIndices["searchable-snap"] {
		t.Fatalf("expected logs-000001, cold-archive, and searchable-snap marked immutable: %+v", snap.ImmutableIndices)
	}
	if snap.ImmutableIndices["logs-000002"] {
		t.Fatalf("unexpected immutable marker on active hot index logs-000002: %+v", snap.ImmutableIndices)
	}
	if len(snap.TemplatePatterns) != 1 || snap.TemplatePatterns[0] != "logs-*" {
		t.Fatalf("expected data_stream composable template excluded from TemplatePatterns, got %+v", snap.TemplatePatterns)
	}

	rcMap := make(map[string]IndexRolloverConfig, len(snap.RolloverConfigs))
	for _, rc := range snap.RolloverConfigs {
		rcMap[rc.Index] = rc
	}
	if !rcMap["logs-000001"].IndexingComplete || !rcMap["logs-000001"].RolloverSkip || !rcMap["logs-000001"].PolicyHasRollover {
		t.Fatalf("unexpected logs-000001 rollover config: %+v", rcMap["logs-000001"])
	}
	if rcMap["events-del"].PolicyHasRollover {
		t.Fatalf("expected PolicyHasRollover=false when policy confirmed without rollover action: %+v", rcMap["events-del"])
	}
	if rcMap["orphan-alias-only"].PolicyHasRollover {
		t.Fatalf("expected PolicyHasRollover=false when Policy is empty: %+v", rcMap["orphan-alias-only"])
	}

	// 2. HTTP 403 on /*/_settings and /*/_alias retries scoped to authorized non-dot catIdx names, and ISM ?size=1000 HTTP 400 fallback works.
	var mu sync.Mutex
	var seenPaths []string
	var sawSizedISMExplain atomic.Bool
	fgacSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenPaths = append(seenPaths, r.RequestURI)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":".kibana"},{"health":"green","status":"open","index":"orders-1"}]`))
		case r.URL.Path == "/*/_settings" || r.URL.Path == "/*/_alias":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"forbidden"}}`))
		case r.URL.Path == "/orders-1/_settings":
			_, _ = w.Write([]byte(`{"orders-1":{"settings":{"index":{"blocks":{"write":"true"}}}}}`))
		case r.URL.Path == "/orders-1/_alias":
			_, _ = w.Write([]byte(`{"orders-1":{"aliases":{"orders-current":{"is_write_index":true}}}}`))
		case r.URL.Path == "/_plugins/_ism/explain":
			if r.URL.Query().Get("size") == "1000" {
				sawSizedISMExplain.Store(true)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"unrecognized parameter [size]"}`))
				return
			}
			_, _ = w.Write([]byte(`{"orders-1":{"policy_id":"ism-no-roll"},"total_managed_indices":1}`))
		case r.URL.Path == "/_plugins/_ism/policies/ism-no-roll":
			_, _ = w.Write([]byte(`{"policy":{"states":[{"actions":[{"delete":{}}]}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fgacSrv.Close()

	cFGAC, err := New(config.Resolved{URL: fgacSrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cFGAC.Close()

	fgacSnap, err := cFGAC.IndexOperationalStates(ctx, FlavorOpenSearch)
	if err != nil {
		t.Fatalf("FGAC IndexOperationalStates failed: %v", err)
	}
	if !sawSizedISMExplain.Load() {
		t.Fatal("expected _ism/explain to attempt ?size=1000 before falling back")
	}
	for _, uri := range seenPaths {
		if strings.Contains(uri, ".kibana") {
			t.Fatalf("expected dot system index excluded from scoped 403 retry, saw %q", uri)
		}
	}
	if len(fgacSnap.WriteBlocks["orders-1"]) != 1 || len(fgacSnap.Aliases) != 1 || fgacSnap.Aliases[0].Alias != "orders-current" {
		t.Fatalf("expected scoped 403 retry to recover orders-1 blocks and aliases: %+v", fgacSnap)
	}
	if len(fgacSnap.RolloverConfigs) != 1 || fgacSnap.RolloverConfigs[0].PolicyHasRollover {
		t.Fatalf("expected ISM policy without rollover action to report PolicyHasRollover=false: %+v", fgacSnap.RolloverConfigs)
	}

	// 3. Synthetic mock server that only registered r.URL.Path == "/*" falls back cleanly when /*/_settings and /*/_alias both 404.
	legacyMockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_cat/indices":
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"app-1"}]`))
		case "/*":
			_, _ = w.Write([]byte(`{"app-1":{"aliases":{"app-write":{"is_write_index":true}},"settings":{"index":{"blocks":{"read_only":"true"}}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer legacyMockSrv.Close()

	cLeg, _ := New(config.Resolved{URL: legacyMockSrv.URL, Timeout: 5 * time.Second})
	defer cLeg.Close()
	legSnap, err := cLeg.IndexOperationalStates(ctx, FlavorElasticsearch)
	if err != nil || len(legSnap.Aliases) != 1 || len(legSnap.WriteBlocks["app-1"]) != 1 {
		t.Fatalf("expected legacy /* 404 fallback to succeed, got snap=%+v err=%v", legSnap, err)
	}

	// 4. ES 9 Role A: /_cat/indices returns 403, /_resolve/index/* returns open + closed authorized indices,
	// and /*/_settings returns 200 auto-scoped -> snap.Indices and WriteBlocks populate cleanly while ignoring top_queries-*.
	es9RoleASrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_cat/indices":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"action [indices:monitor/stats] is unauthorized"}}`))
		case "/_resolve/index/*":
			_, _ = w.Write([]byte(`{"indices":[
				{"name":"payments-000001","attributes":["open"]},
				{"name":"payments-archive","attributes":["closed"]},
				{"name":"top_queries-2026.04.19-00001","attributes":["open"]}
			],"aliases":[],"data_streams":[]}`))
		case "/*/_settings":
			_, _ = w.Write([]byte(`{
				"payments-000001":{"settings":{"index":{"number_of_shards":"1","number_of_replicas":"1","blocks":{"read_only_allow_delete":"true"}}}},
				"payments-archive":{"settings":{"index":{"number_of_shards":"1","number_of_replicas":"0"}}},
				"top_queries-2026.04.19-00001":{"settings":{"index":{"blocks":{"read_only_allow_delete":"true"}}}}
			}`))
		case "/*/_alias":
			_, _ = w.Write([]byte(`{"payments-archive":{"aliases":{"payments-hist":{}}}}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer es9RoleASrv.Close()

	cRoleA, err := New(config.Resolved{URL: es9RoleASrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cRoleA.Close()

	roleASnap, err := cRoleA.IndexOperationalStates(ctx, FlavorElasticsearch)
	if err != nil {
		t.Fatalf("Role A IndexOperationalStates failed: %v", err)
	}
	if len(roleASnap.Indices) != 3 {
		t.Fatalf("expected 3 resolved indices in snap.Indices, got %+v", roleASnap.Indices)
	}
	statusByName := make(map[string]string, len(roleASnap.Indices))
	for _, idx := range roleASnap.Indices {
		statusByName[idx.Index] = idx.Status
	}
	if statusByName["payments-000001"] != "open" || statusByName["payments-archive"] != "close" {
		t.Fatalf("expected open/close statuses populated via _resolve/index fallback, got %+v", statusByName)
	}
	if len(roleASnap.WriteBlocks["payments-000001"]) != 1 || len(roleASnap.WriteBlocks["top_queries-2026.04.19-00001"]) != 0 {
		t.Fatalf("expected write block recorded on payments-000001 and skipped on top_queries-*, got %+v", roleASnap.WriteBlocks)
	}
}

func TestNodeBreakersElasticsearchAndOpenSearchVariants(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"nodes": {
				"es-1": {
					"name": "es-node-1",
					"breakers": {
						"parent": {"limit_size_in_bytes": 4000000000, "estimated_size_in_bytes": 1000000000, "overhead": 1.0, "tripped": 0},
						"inflight_requests": {"limit_size_in_bytes": 2000000000, "estimated_size_in_bytes": 500000, "overhead": 2.0, "tripped": 3},
						"eql_sequence": {"limit_size_in_bytes": 500000000, "estimated_size_in_bytes": 100000, "overhead": 1.0, "tripped": 1},
						"model_inference": {"limit_size_in_bytes": 1000000000, "estimated_size_in_bytes": 250000, "overhead": 1.0, "tripped": 2},
						"custom_plugin": {"limit_size_in_bytes": 0, "estimated_size_in_bytes": 100, "overhead": 1.0, "tripped": 5},
						"unused_zero": {"limit_size_in_bytes": 0, "estimated_size_in_bytes": 0, "overhead": 1.0, "tripped": 0}
					}
				},
				"os-1": {
					"name": "os-node-1",
					"breakers": {
						"in_flight_requests": {"limit_size_in_bytes": 2000000000, "estimated_size_in_bytes": 4096, "overhead": 2.0, "tripped": 1},
						"knn": {"limit_size_in_bytes": 1500000000, "estimated_size_in_bytes": 750000000, "overhead": 1.0, "tripped": 4}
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
	got := make(map[string]CircuitBreakerStat, len(stats))
	for _, st := range stats {
		got[st.NodeName+"/"+st.Name] = st
	}
	for _, wantKey := range []string{
		"es-node-1/parent",
		"es-node-1/inflight_requests",
		"es-node-1/eql_sequence",
		"es-node-1/model_inference",
		"es-node-1/custom_plugin",
		"os-node-1/in_flight_requests",
		"os-node-1/knn",
	} {
		if _, ok := got[wantKey]; !ok {
			t.Fatalf("expected breaker %q captured, got %+v", wantKey, stats)
		}
	}
	if _, ok := got["es-node-1/unused_zero"]; ok {
		t.Fatalf("expected zero-limit untripped custom breaker skipped, got %+v", got["es-node-1/unused_zero"])
	}
	if got["es-node-1/inflight_requests"].Tripped != 3 || got["os-node-1/knn"].Tripped != 4 || got["es-node-1/custom_plugin"].Tripped != 5 {
		t.Fatalf("unexpected breaker trip counts: %+v", got)
	}
}

func TestOpenSearchSnapshotManagementPoliciesAndUncoveredIndices(t *testing.T) {
	ctx := context.Background()

	smSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_slm/status", "/_slm/policy":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no handler found"}`))
		case "/_plugins/_sm/policies":
			_, _ = w.Write([]byte(`{
				"policies": [
					{
						"_id": "daily-logs",
						"policy_id": "daily-logs",
						"sm_policy": {
							"name": "daily-logs",
							"enabled": true,
							"creation": {
								"schedule": {"cron": {"expression": "0 8 * * *", "timezone": "UTC"}},
								"latest_execution": {"status": "SUCCESS", "end_time": 1700000900000}
							},
							"snapshot_config": {
								"indices": "logs-*,-logs-debug-*",
								"repository": "s3-prod"
							}
						}
					},
					{
						"_id": "paused-orders",
						"policy_id": "paused-orders",
						"sm_policy": {
							"name": "paused-orders",
							"enabled": false,
							"creation": {
								"schedule": {"interval": {"period": 1, "unit": "DAYS"}}
							},
							"snapshot_config": {
								"indices": ["orders-*"],
								"repository": "s3-prod"
							}
						}
					}
				],
				"total_policies": 2
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer smSrv.Close()

	c, err := New(config.Resolved{URL: smSrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	info, err := c.SLMDetails(ctx)
	if err != nil || info == nil {
		t.Fatalf("SLMDetails fallback to /_plugins/_sm/policies failed: info=%+v err=%v", info, err)
	}
	if info.Source != "sm" || info.OperationMode != "RUNNING" || info.PolicyCount == nil || *info.PolicyCount != 2 {
		t.Fatalf("unexpected SM info summary: %+v", info)
	}
	if info.Policies[0].Name != "daily-logs" || info.Policies[0].Repository != "s3-prod" || info.Policies[0].Schedule != "0 8 * * * (UTC)" ||
		info.Policies[0].LastExecutionStatus != "SUCCESS" || info.Policies[0].LastExecutionTime != 1700000900000 {
		t.Fatalf("unexpected daily-logs SM policy: %+v", info.Policies[0])
	}
	if info.Policies[1].Name != "paused-orders" || info.Policies[1].Enabled == nil || *info.Policies[1].Enabled {
		t.Fatalf("unexpected paused-orders SM policy: %+v", info.Policies[1])
	}

	indices := []IndexInfo{
		{Index: "logs-app-0001"},
		{Index: "logs-debug-0001"},
		{Index: "orders-2026"},
		{Index: "billing-2026"},
		{Index: ".kibana"},
	}
	snaps := []SnapshotInfo{
		{ID: "snap-1", Status: "SUCCESS", IndexNames: []string{"billing-2026"}},
	}
	uncovered := UncoveredUserIndices(indices, snaps, info.Policies)
	wantUncovered := []string{"logs-debug-0001", "orders-2026"}
	if strings.Join(uncovered, ",") != strings.Join(wantUncovered, ",") {
		t.Fatalf("UncoveredUserIndices = %v, want %v", uncovered, wantUncovered)
	}

	// Missing plugin (404/400/405/501) returns benign (nil, nil), while 401/403 returns benign RBAC warning.
	for _, code := range []int{http.StatusNotFound, http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		missSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		cMiss, _ := New(config.Resolved{URL: missSrv.URL, Timeout: 5 * time.Second})
		gotMiss, merr := cMiss.SLMDetailsForFlavor(ctx, FlavorOpenSearch)
		cMiss.Close()
		missSrv.Close()
		if merr != nil || gotMiss != nil {
			t.Fatalf("expected HTTP %d on /_plugins/_sm/policies to return (nil, nil), got info=%+v err=%v", code, gotMiss, merr)
		}
	}

	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		rbacSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		cRBAC, _ := New(config.Resolved{URL: rbacSrv.URL, Timeout: 5 * time.Second})
		gotRBAC, rerr := cRBAC.SLMDetailsForFlavor(ctx, FlavorOpenSearch)
		cRBAC.Close()
		rbacSrv.Close()
		if rerr != nil || gotRBAC == nil || gotRBAC.Warning == "" {
			t.Fatalf("expected HTTP %d on /_plugins/_sm/policies to return benign RBAC warning, got info=%+v err=%v", code, gotRBAC, rerr)
		}
	}
}
