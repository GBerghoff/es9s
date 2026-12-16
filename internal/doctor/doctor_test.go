package doctor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestDiagnoseScenarios(t *testing.T) {
	ctx := context.Background()

	t.Run("green healthy cluster", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"prod-es","version":{"number":"8.17.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"prod-es","status":"green","number_of_nodes":3,"number_of_data_nodes":3,"active_primary_shards":10,"active_shards":20,"unassigned_shards":0}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"n1","ip":"10.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"15","load_1m":"0.5","heap.percent":"55","ram.percent":"70","disk.used_percent":"40.0","disk.avail":"1000","disk.total":"2000"}]`))
			case "/_cat/shards":
				_, _ = w.Write([]byte(`[{"index":"logs","shard":"0","prirep":"p","state":"STARTED","docs":"100","store":"4096","node":"n1","unassigned.reason":null}]`))
			}
		}))
		defer srv.Close()

		c, _ := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		rep, err := Diagnose(ctx, c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if rep.ExitCode != exitcode.OK || len(rep.Findings) != 0 {
			t.Fatalf("expected OK with 0 findings, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
	})

	t.Run("yellow single node unassigned replica on OpenSearch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"os1","cluster_name":"local-os","version":{"distribution":"opensearch","number":"2.17.1"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"local-os","status":"yellow","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":1}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"os1","ip":"127.0.0.1","node.role":"dimr","master":"*","cpu":"10","load_1m":"0.2","heap.percent":"40","ram.percent":"50","disk.used_percent":"30.0","disk.avail":"1000","disk.total":"2000"}]`))
			case "/_cat/shards":
				_, _ = w.Write([]byte(`[
					{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"5","store":"1000","node":"os1","unassigned.reason":null},
					{"index":"app-logs","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"}
				]`))
			case "/_cluster/allocation/explain":
				_, _ = w.Write([]byte(`{
					"index":"app-logs","shard":0,"primary":false,"current_state":"unassigned","can_allocate":"no",
					"allocate_explanation":"cannot allocate because allocation is not permitted to any of the nodes",
					"unassigned_info":{"reason":"INDEX_CREATED"},
					"node_allocation_decisions":[{"node_name":"os1","node_decision":"no","deciders":[{"decider":"same_shard","decision":"NO","explanation":"a copy of this shard is already allocated to this node"}]}]
				}`))
			}
		}))
		defer srv.Close()

		c, _ := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		rep, err := Diagnose(ctx, c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if rep.Flavor != client.FlavorOpenSearch {
			t.Fatalf("expected OpenSearch flavor, got %q", rep.Flavor)
		}
		if rep.ExitCode != exitcode.Warning {
			t.Fatalf("expected Warning (1), got %d", rep.ExitCode)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "SINGLE_NODE_REPLICA" {
			t.Fatalf("expected SINGLE_NODE_REPLICA finding, got %+v", rep.Findings)
		}
		if !strings.Contains(rep.Findings[0].Fix, "number_of_replicas") {
			t.Fatalf("expected replica fix, got %q", rep.Findings[0].Fix)
		}
	})

	t.Run("red disk flood watermark failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"prod-es","version":{"number":"8.17.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"prod-es","status":"red","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":1,"active_shards":1,"unassigned_shards":1}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"es1","ip":"10.0.0.1","node.role":"d","master":"*","cpu":"20","load_1m":"1.0","heap.percent":"60","ram.percent":"80","disk.used_percent":"96.2","disk.avail":"100","disk.total":"5000"}]`))
			case "/_cat/shards":
				_, _ = w.Write([]byte(`[{"index":"orders","shard":"0","prirep":"p","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"ALLOCATION_FAILED"}]`))
			case "/_cluster/allocation/explain":
				_, _ = w.Write([]byte(`{
					"index":"orders","shard":0,"primary":true,"current_state":"unassigned","can_allocate":"no",
					"allocate_explanation":"cannot allocate because all nodes exceed disk flood stage",
					"unassigned_info":{"reason":"ALLOCATION_FAILED"},
					"node_allocation_decisions":[{"node_name":"es1","node_decision":"no","deciders":[{"decider":"disk_threshold","decision":"NO","explanation":"the node is above the flood stage disk watermark [95%]"}]}]
				}`))
			}
		}))
		defer srv.Close()

		c, _ := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		rep, err := Diagnose(ctx, c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if rep.ExitCode != exitcode.Critical {
			t.Fatalf("expected Critical (2), got %d", rep.ExitCode)
		}
		codes := map[string]bool{}
		for _, f := range rep.Findings {
			codes[f.Code] = true
		}
		if !codes["DISK_FLOOD_WATERMARK"] || !codes["DISK_WATERMARK_ALLOCATION"] {
			t.Fatalf("expected disk flood + watermark allocation findings, got %+v", rep.Findings)
		}
	})

	t.Run("green cluster with high JVM heap warning", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"prod-es","version":{"number":"9.0.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"prod-es","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"es1","ip":"10.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"80","load_1m":"2.0","heap.percent":"88","ram.percent":"90","disk.used_percent":"40.0","disk.avail":"1000","disk.total":"2000"}]`))
			case "/_cat/shards":
				_, _ = w.Write([]byte(`[]`))
			}
		}))
		defer srv.Close()

		c, _ := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		rep, err := Diagnose(ctx, c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 1 || rep.Findings[0].Code != "JVM_HEAP_HIGH" {
			t.Fatalf("expected JVM_HEAP_HIGH warning (exit 1), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
	})
}

func TestTranslateExplainVariants(t *testing.T) {
	tests := []struct {
		name     string
		decider  string
		primary  bool
		nodes    int
		reason   string
		expl     string
		wantCode string
		wantSev  Severity
	}{
		{
			name:     "max_retry primary",
			decider:  "max_retry",
			primary:  true,
			nodes:    3,
			expl:     "exceeded max retries",
			wantCode: "MAX_ALLOCATION_RETRIES",
			wantSev:  SeverityCritical,
		},
		{
			name:     "tier mismatch replica",
			decider:  "data_tier",
			primary:  false,
			nodes:    3,
			expl:     "index has a preference for tiers [data_warm] and node does not meet the required [data_warm] tier",
			wantCode: "ROUTING_OR_TIER_MISMATCH",
			wantSev:  SeverityWarning,
		},
		{
			name:     "node_version",
			decider:  "node_version",
			primary:  true,
			nodes:    2,
			expl:     "cannot allocate shard from version 8.17.0 to node on 8.15.0",
			wantCode: "NODE_VERSION_MISMATCH",
			wantSev:  SeverityCritical,
		},
		{
			name:     "shards_limit",
			decider:  "shards_limit",
			primary:  false,
			nodes:    2,
			expl:     "too many shards",
			wantCode: "MAX_SHARDS_PER_NODE",
			wantSev:  SeverityWarning,
		},
		{
			name:     "delayed node_left",
			decider:  "delayed_allocation",
			primary:  false,
			nodes:    2,
			reason:   "NODE_LEFT",
			expl:     "allocation is delayed by [59.8s]",
			wantCode: "DELAYED_NODE_LEFT",
			wantSev:  SeverityWarning,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(client.AllocationExplain{
				Index:   "events",
				Shard:   0,
				Primary: tc.primary,
				UnassignedInfo: &client.UnassignedInfo{
					Reason: tc.reason,
				},
				AllocateExplanation: tc.expl,
				NodeAllocationDecisions: []client.NodeAllocationDecision{
					{
						NodeName:     "node-a",
						NodeDecision: "no",
						Deciders: []client.ExplainDecider{
							{Decider: tc.decider, Decision: "NO", Explanation: tc.expl},
						},
					},
				},
			})
			var exp client.AllocationExplain
			_ = json.Unmarshal(raw, &exp)

			f := TranslateExplain(&exp, tc.nodes, 2, []string{"events"})
			if f.Code != tc.wantCode || f.Severity != tc.wantSev {
				t.Fatalf("got (%s, %s), want (%s, %s)", f.Code, f.Severity, tc.wantCode, tc.wantSev)
			}
		})
	}
}
