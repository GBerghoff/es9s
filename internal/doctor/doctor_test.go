package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestDiagnoseGreenCluster(t *testing.T) {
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
	rep, err := Diagnose(context.Background(), c)
	if err != nil {
		t.Fatalf("Diagnose failed: %v", err)
	}
	if rep.ExitCode != exitcode.OK || len(rep.Findings) != 0 {
		t.Fatalf("expected OK with 0 findings, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
	}
}

func TestDiagnoseYellowOpenSearch(t *testing.T) {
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
	rep, err := Diagnose(context.Background(), c)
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
}

func TestDiagnoseRedDiskFlood(t *testing.T) {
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
	rep, err := Diagnose(context.Background(), c)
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
}

func TestDiagnoseHighJVMHeap(t *testing.T) {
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
	rep, err := Diagnose(context.Background(), c)
	if err != nil {
		t.Fatalf("Diagnose failed: %v", err)
	}
	if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 1 || rep.Findings[0].Code != "JVM_HEAP_HIGH" {
		t.Fatalf("expected JVM_HEAP_HIGH warning (exit 1), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
	}
	if !strings.Contains(rep.Findings[0].Fix, "es9s tasks") {
		t.Fatalf("expected JVM_HEAP_HIGH fix to suggest 'es9s tasks', got %q", rep.Findings[0].Fix)
	}
}

func TestDiagnoseInfo403Fallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"action [cluster:monitor/main] is unauthorized"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"restricted-es","status":"green","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":4,"active_shards":8,"unassigned_shards":0}`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"n1","ip":"10.0.0.1","node.role":"d","master":"*","cpu":"10","load_1m":"0.1","heap.percent":"40","ram.percent":"50","disk.used_percent":"30.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		case "/_cat/shards":
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	c, _ := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	rep, err := Diagnose(context.Background(), c)
	if err != nil {
		t.Fatalf("Diagnose failed on 403 /: %v", err)
	}
	if rep.Flavor != client.FlavorUnknown {
		t.Fatalf("expected FlavorUnknown, got %q", rep.Flavor)
	}
	if rep.ClusterName != "restricted-es" || rep.Status != "green" || rep.ExitCode != exitcode.OK {
		t.Fatalf("unexpected report after 403 /: %+v", rep)
	}
}

func TestDiagnoseSnapshot(t *testing.T) {
	ctx := context.Background()

	t.Run("requires health", func(t *testing.T) {
		_, err := DiagnoseSnapshot(ctx, nil, Snapshot{})
		if err == nil {
			t.Fatal("expected error when Health is nil")
		}
	})

	t.Run("nil info defaults to FlavorUnknown and healthy snapshot exits OK", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{
				ClusterName:         "snap-es",
				Status:              "GREEN",
				NumberOfNodes:       3,
				NumberOfDataNodes:   3,
				ActivePrimaryShards: 6,
				ActiveShards:        12,
			},
			Nodes: []client.NodeInfo{
				{Name: "n1", HeapPercent: 50, DiskUsedPercent: 40, DiskAvailBytes: 300 << 30},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if rep.Flavor != client.FlavorUnknown || rep.ClusterName != "snap-es" || rep.Status != "green" {
			t.Fatalf("unexpected snapshot metadata: %+v", rep)
		}
		if rep.ExitCode != exitcode.OK || len(rep.Findings) != 0 {
			t.Fatalf("expected OK with 0 findings, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
	})

	t.Run("non-connection errors record warnings and connection errors abort", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Info:      &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
			Health:    &client.ClusterHealth{ClusterName: "es", Status: "green"},
			NodesErr:  exitcode.New(exitcode.Auth, "forbidden", nil),
			ShardsErr: errors.New("shards query failed"),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rep.Warnings) != 2 || rep.ExitCode != exitcode.Warning {
			t.Fatalf("expected 2 warnings and Warning exit code, got warnings=%v exit=%d", rep.Warnings, rep.ExitCode)
		}

		_, err = DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:   &client.ClusterHealth{ClusterName: "es", Status: "green"},
			NodesErr: exitcode.New(exitcode.Connection, "dial failed", nil),
		})
		if exitcode.CodeOf(err) != exitcode.Connection {
			t.Fatalf("expected connection error to propagate, got %v", err)
		}

		_, err = DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:    &client.ClusterHealth{ClusterName: "es", Status: "green"},
			ShardsErr: exitcode.New(exitcode.Connection, "timeout", nil),
		})
		if exitcode.CodeOf(err) != exitcode.Connection {
			t.Fatalf("expected shard connection error to propagate, got %v", err)
		}
	})
}

func TestMultiTBGreenDiskWatermarkGuard(t *testing.T) {
	ctx := context.Background()

	t.Run("green cluster with >=200GiB free downgrades DISK_HIGH_WATERMARK to warning", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "big-es", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
			Nodes: []client.NodeInfo{
				{Name: "data-1", DiskUsedPercent: 91.5, DiskAvailBytes: 250 << 30},
				{Name: "data-2", DiskUsedPercent: 90.0, DiskAvailBytes: 200 << 30},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "DISK_HIGH_WATERMARK" {
			t.Fatalf("expected single DISK_HIGH_WATERMARK finding, got %+v", rep.Findings)
		}
		if rep.Findings[0].Severity != SeverityWarning || rep.ExitCode != exitcode.Warning {
			t.Fatalf("expected SeverityWarning (exit 1), got sev=%s exit=%d", rep.Findings[0].Severity, rep.ExitCode)
		}
	})

	t.Run("green cluster with <200GiB free stays critical", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "small-es", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
			Nodes: []client.NodeInfo{
				{Name: "data-1", DiskUsedPercent: 91.5, DiskAvailBytes: 250 << 30},
				{Name: "data-2", DiskUsedPercent: 91.0, DiskAvailBytes: 150 << 30},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Severity != SeverityCritical || rep.ExitCode != exitcode.Critical {
			t.Fatalf("expected critical DISK_HIGH_WATERMARK (exit 2), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
	})

	t.Run("yellow cluster with >=200GiB free stays critical", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "yellow-es", Status: "yellow", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Nodes: []client.NodeInfo{
				{Name: "data-1", DiskUsedPercent: 92.0, DiskAvailBytes: 500 << 30},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "DISK_HIGH_WATERMARK" || rep.Findings[0].Severity != SeverityCritical || rep.ExitCode != exitcode.Critical {
			t.Fatalf("expected critical DISK_HIGH_WATERMARK (exit 2) on yellow cluster, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
	})

	t.Run("green cluster flood watermark >=95% stays critical even with >=200GiB free", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "flood-es", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Nodes: []client.NodeInfo{
				{Name: "data-1", DiskUsedPercent: 95.2, DiskAvailBytes: 300 << 30},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "DISK_FLOOD_WATERMARK" || rep.Findings[0].Severity != SeverityCritical || rep.ExitCode != exitcode.Critical {
			t.Fatalf("expected critical DISK_FLOOD_WATERMARK (exit 2), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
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
			name:     "routing require filter mismatch",
			decider:  "filter",
			primary:  true,
			nodes:    1,
			expl:     `node does not match index setting [index.routing.allocation.require] filters [rack:"rack-99"]`,
			wantCode: "ROUTING_OR_TIER_MISMATCH",
			wantSev:  SeverityCritical,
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
			if tc.decider == "filter" && (!strings.Contains(f.Fix, "--allow-write") || !strings.Contains(f.Fix, `"rack":null`)) {
				t.Fatalf("expected actionable rack null fix, got %q", f.Fix)
			}
		})
	}

	// Already-started shard must report SHARD_ASSIGNED (info), not critical ALLOCATION_BLOCKED.
	started := TranslateExplain(&client.AllocationExplain{
		Index:        "events",
		Shard:        0,
		Primary:      true,
		CurrentState: "started",
	}, 1, 1, nil)
	if started.Code != "SHARD_ASSIGNED" || started.Severity != SeverityInfo {
		t.Fatalf("expected SHARD_ASSIGNED info for started shard, got %+v", started)
	}

	// Shell metacharacters in untrusted index names must be escaped and single-quoted in Fix.
	malicious := TranslateExplain(&client.AllocationExplain{
		Index:        "idx$(touch /tmp/pwn);`id`",
		Shard:        0,
		Primary:      false,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO"}}},
		},
	}, 1, 1, nil)
	if strings.Contains(malicious.Fix, "$(") || strings.Contains(malicious.Fix, "`") || !strings.Contains(malicious.Fix, "'/") {
		t.Fatalf("shell metacharacters were not neutralized in Fix: %q", malicious.Fix)
	}
}

func TestDiagnoseParallelExecutionAndSkipsCatShardsOnGreen(t *testing.T) {
	var (
		arrived     atomic.Int32
		shardsCalls atomic.Int32
		allArrived  = make(chan struct{})
		closeOnce   sync.Once
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/", "/_cluster/health", "/_cat/nodes":
			if arrived.Add(1) == 3 {
				closeOnce.Do(func() { close(allArrived) })
			}
			select {
			case <-allArrived:
			case <-r.Context().Done():
				return
			}
		}

		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"fast-green","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"fast-green","status":"green","number_of_nodes":10,"number_of_data_nodes":8,"active_primary_shards":15000,"active_shards":30000,"unassigned_shards":0}`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"n1","ip":"10.0.0.1","node.role":"d","master":"*","cpu":"25","load_1m":"1.1","heap.percent":"52","ram.percent":"70","disk.used_percent":"48.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		case "/_cat/shards":
			shardsCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"should never be called on green 0-unassigned cluster"}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	rep, err := Diagnose(ctx, c)
	if err != nil {
		t.Fatalf("Diagnose failed (Info, Health, CatNodes must run concurrently): %v", err)
	}
	if shardsCalls.Load() != 0 {
		t.Fatalf("expected /_cat/shards to be skipped on green 0-unassigned cluster, got %d calls", shardsCalls.Load())
	}
	if rep.ExitCode != exitcode.OK || rep.Summary.ActiveShards != 30000 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestDiagnoseLifecycleGroupingAndISM(t *testing.T) {
	ctx := context.Background()

	// 40 stuck indices with identical (Policy, Action, ErrorType) must collapse into 1 ILM_POLICY_ERROR finding.
	errs := make([]client.LifecycleError, 0, 40)
	for i := 40; i >= 1; i-- {
		errs = append(errs, client.LifecycleError{
			Index:     "logs-app-" + strings.Repeat("0", max(0, 6-len(itoaTest(i)))) + itoaTest(i),
			Policy:    "logs-hot-warm",
			Phase:     "hot",
			Action:    "rollover",
			ErrorType: "illegal_argument_exception",
			Reason:    "index.lifecycle.rollover_alias [logs-write] does not point to index",
			Source:    "ilm",
		})
	}

	rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
		Info:            &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		Health:          &client.ClusterHealth{ClusterName: "es-ilm", Status: "green", NumberOfNodes: 3, NumberOfDataNodes: 3},
		LifecycleErrors: errs,
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 1 {
		t.Fatalf("expected 1 grouped warning finding (exit 1), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
	}
	f := rep.Findings[0]
	if f.Code != "ILM_POLICY_ERROR" || f.Severity != SeverityWarning || len(f.Indices) != 40 || f.Indices[0] != "logs-app-000001" {
		t.Fatalf("unexpected grouped ILM finding: %+v", f)
	}
	if !strings.Contains(f.Explanation, `Policy "logs-hot-warm" failed during rollover`) || !strings.Contains(f.Fix, "es9s aliases logs-write") || !strings.Contains(f.Fix, "/_ilm/retry --allow-write") {
		t.Fatalf("unexpected ILM explanation or fix: expl=%q fix=%q", f.Explanation, f.Fix)
	}

	// OpenSearch live Diagnose against /_plugins/_ism/explain produces ISM_POLICY_ERROR.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"os1","cluster_name":"os-prod","version":{"distribution":"opensearch","number":"2.17.1"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"os-prod","status":"green","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":4,"active_shards":8,"unassigned_shards":0}`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"os1","ip":"10.0.0.1","node.role":"dimr","master":"*","cpu":"15","load_1m":"0.4","heap.percent":"50","ram.percent":"60","disk.used_percent":"40.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		case "/_ilm/explain":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_index_name_exception"}`))
		case "/_plugins/_ism/explain":
			_, _ = w.Write([]byte(`{
				"audit-000009": {
					"policy_id": "audit-ism",
					"state": {"name": "hot"},
					"action": {"name": "rollover", "failed": true},
					"retry_info": {"failed": true},
					"info": {"failed": true, "message": "Rollover alias [audit-write] is missing"}
				},
				"total_managed_indices": 1
			}`))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"unauthorized"}}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	osRep, err := Diagnose(ctx, c)
	if err != nil {
		t.Fatalf("OpenSearch Diagnose failed: %v", err)
	}
	if len(osRep.Warnings) != 0 {
		t.Fatalf("expected 403 on optional breaker endpoint to emit 0 warnings, got %v", osRep.Warnings)
	}
	if len(osRep.Findings) != 1 || osRep.Findings[0].Code != "ISM_POLICY_ERROR" {
		t.Fatalf("expected ISM_POLICY_ERROR, got %+v", osRep.Findings)
	}
	if !strings.Contains(osRep.Findings[0].Fix, "es9s aliases audit-write") || !strings.Contains(osRep.Findings[0].Fix, "/_plugins/_ism/retry/audit-000009") {
		t.Fatalf("unexpected ISM fix: %q", osRep.Findings[0].Fix)
	}
}

func TestDiagnoseCircuitBreakersAndOptionalStatusNoops(t *testing.T) {
	ctx := context.Background()

	// Parent breaker >= 90% or tripped >= 85% -> SeverityCritical; fielddata and in_flight_requests
	// tripped at low live occupancy (< 75%) -> SeverityWarning.
	rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
		Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		Health: &client.ClusterHealth{ClusterName: "es-cb", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
		Breakers: []client.CircuitBreakerStat{
			{NodeName: "es-data-01", Name: "parent", LimitBytes: 1000, EstimatedBytes: 800, Tripped: 2},
			{NodeName: "es-data-02", Name: "parent", LimitBytes: 1000, EstimatedBytes: 940, Tripped: 5},
			{NodeName: "es-data-01", Name: "fielddata", LimitBytes: 1000, EstimatedBytes: 300, Tripped: 7},
			{NodeName: "es-data-01", Name: "in_flight_requests", LimitBytes: 1000, EstimatedBytes: 100, Tripped: 12},
		},
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if rep.ExitCode != exitcode.Critical || len(rep.Findings) != 3 {
		t.Fatalf("expected 3 breaker findings (parent critical + fielddata warning + in_flight_requests warning), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
	}
	parentF := rep.Findings[0]
	if parentF.Code != "CIRCUIT_BREAKER_TRIPPED" || parentF.Severity != SeverityCritical || parentF.Nodes[0] != "es-data-02" {
		t.Fatalf("expected parent critical with hottest node es-data-02 first, got %+v", parentF)
	}
	if parentF.Fix != "es9s nodes --node es-data-02 --thread-pools --hot-threads" {
		t.Fatalf("unexpected parent breaker Fix: %q", parentF.Fix)
	}
	fieldF := rep.Findings[1]
	if fieldF.Code != "CIRCUIT_BREAKER_TRIPPED" || fieldF.Severity != SeverityWarning || !strings.Contains(fieldF.Explanation, `"fielddata"`) {
		t.Fatalf("unexpected fielddata finding: %+v", fieldF)
	}
	inflightF := rep.Findings[2]
	if inflightF.Code != "CIRCUIT_BREAKER_TRIPPED" || inflightF.Severity != SeverityWarning || !strings.Contains(inflightF.Explanation, `"in_flight_requests"`) {
		t.Fatalf("unexpected in_flight_requests finding: %+v", inflightF)
	}

	// 2. Verify 400, 401, 403, 404, 405, 501 on lifecycle/breaker endpoints produce 0 findings and 0 warnings.
	for _, status := range []int{400, 401, 403, 404, 405, 501} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"compat-es","version":{"number":"8.17.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"compat-es","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"n1","ip":"127.0.0.1","node.role":"d","master":"*","cpu":"5","load_1m":"0.1","heap.percent":"35","ram.percent":"50","disk.used_percent":"25.0","disk.avail":"1000000000","disk.total":"2000000000"}]`))
			default:
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"unsupported or unauthorized"}`))
			}
		}))
		c, cerr := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		if cerr != nil {
			srv.Close()
			t.Fatal(cerr)
		}
		compatRep, derr := Diagnose(ctx, c)
		c.Close()
		srv.Close()
		if derr != nil {
			t.Fatalf("status %d caused Diagnose error: %v", status, derr)
		}
		if compatRep.ExitCode != exitcode.OK || len(compatRep.Findings) != 0 || len(compatRep.Warnings) != 0 {
			t.Fatalf("status %d expected OK with 0 findings/warnings, got %+v", status, compatRep)
		}
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [12]byte
	pos := len(digits)
	for n > 0 {
		pos--
		digits[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[pos:])
}

func TestCLIQuotingWildcardsLeadingDashAndOSSanitization(t *testing.T) {
	if isPlainIndexList("logs-*") {
		t.Fatal("wildcard logs-* must not be treated as plain unquoted arg")
	}
	if isPlainIndexList("--config=/tmp/evil") || isPlainIndexList("-f") || isPlainIndexList("logs,-bad") {
		t.Fatal("leading dash must be rejected by isPlainIndexList")
	}
	if !isPlainIndexList("payments-2026.04,orders_v2") {
		t.Fatal("expected normal index list to be accepted")
	}

	if got := formatCLIArgForOS("logs-*", "linux"); got != "'logs-*'" {
		t.Fatalf("expected quoted wildcard on linux, got %q", got)
	}
	if got := formatCLIArgForOS("foo'bar\x1b]52;c;pwn\x07", "windows"); got != "'foo''bar'" {
		t.Fatalf("unexpected windows single-quote escaping/sanitization: %q", got)
	}
	if got := formatCLIArgForOS("foo'bar\x1b[31m", "linux"); got != `'foo'\''bar'` {
		t.Fatalf("unexpected posix single-quote escaping/sanitization: %q", got)
	}

	// Leading-dash positional targets get '-- ' after flags, while normal targets remain clean.
	if got := formatInspectSettingsCmd("payments-2026"); got != "es9s inspect payments-2026 --settings" {
		t.Fatalf("unexpected clean inspect cmd: %q", got)
	}
	if got := formatInspectSettingsCmd("--config=/tmp/evil"); got != "es9s inspect --settings -- '--config=/tmp/evil'" {
		t.Fatalf("expected -- separator before flag-like index in inspect cmd, got %q", got)
	}
	if got := formatAliasesCmd("logs-write"); got != "es9s aliases logs-write" {
		t.Fatalf("unexpected clean aliases cmd: %q", got)
	}
	if got := formatAliasesCmd("--config=/tmp/evil"); got != "es9s aliases -- '--config=/tmp/evil'" {
		t.Fatalf("expected -- separator before flag-like alias in aliases cmd, got %q", got)
	}

	// End-to-end lifecycle & routing fix strings with flag-like index and alias names.
	lcFindings := checkLifecycleErrors([]client.LifecycleError{
		{
			Index:     "--help",
			Policy:    "pol",
			Action:    "rollover",
			ErrorType: "err",
			Reason:    "rollover_alias [--url=http://evil] missing",
			Source:    "ilm",
		},
	}, client.FlavorElasticsearch)
	if len(lcFindings) != 1 || !strings.Contains(lcFindings[0].Fix, "es9s aliases -- '--url=http://evil'") {
		t.Fatalf("expected flag-injection guard in lifecycle alias fix, got %+v", lcFindings)
	}
}

func TestYellowZeroUnassignedSkipsCatShardsAndParallelExplain(t *testing.T) {
	t.Run("yellow with 0 unassigned shards skips /_cat/shards", func(t *testing.T) {
		var shardsCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"reloc-es","version":{"number":"8.17.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"reloc-es","status":"yellow","number_of_nodes":6,"number_of_data_nodes":6,"active_primary_shards":15000,"active_shards":29998,"relocating_shards":2,"initializing_shards":2,"unassigned_shards":0}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"n1","ip":"10.0.0.1","node.role":"d","master":"*","cpu":"10","load_1m":"0.2","heap.percent":"40","ram.percent":"60","disk.used_percent":"40.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
			case "/_cat/shards":
				shardsCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		rep, err := Diagnose(context.Background(), c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if shardsCalls.Load() != 0 {
			t.Fatalf("expected 0 /_cat/shards calls on yellow UnassignedShards==0 cluster, got %d", shardsCalls.Load())
		}
		if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 1 || rep.Findings[0].Code != "CLUSTER_YELLOW_RECOVERING" {
			t.Fatalf("unexpected yellow recovering report: %+v", rep)
		}
	})

	t.Run("5 unassigned shard groups run AllocationExplain concurrently in 1 RTT", func(t *testing.T) {
		var (
			explainArrived atomic.Int32
			allFiveArrived = make(chan struct{})
			closeOnce      sync.Once
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_cluster/allocation/explain" {
				if explainArrived.Add(1) == 5 {
					closeOnce.Do(func() { close(allFiveArrived) })
				}
				select {
				case <-allFiveArrived:
				case <-r.Context().Done():
					return
				}
				var req client.ExplainRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				_ = json.NewEncoder(w).Encode(client.AllocationExplain{
					Index:        req.Index,
					Shard:        req.Shard,
					Primary:      req.Primary,
					CurrentState: "unassigned",
					NodeAllocationDecisions: []client.NodeAllocationDecision{
						{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "enable", Decision: "NO", Explanation: "no allocations are allowed"}}},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		shards := make([]client.ShardInfo, 0, 5)
		for i := 1; i <= 5; i++ {
			shards = append(shards, client.ShardInfo{
				Index:            "idx-" + itoaTest(i),
				Shard:            0,
				Primary:          true,
				State:            "UNASSIGNED",
				UnassignedReason: "CLUSTER_RECOVERED",
			})
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rep, err := DiagnoseSnapshot(ctx, c, Snapshot{
			Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
			Health: &client.ClusterHealth{ClusterName: "es", Status: "red", NumberOfNodes: 3, NumberOfDataNodes: 3, UnassignedShards: 5},
			Shards: shards,
		})
		if err != nil {
			t.Fatalf("parallel DiagnoseSnapshot timed out or failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "ALLOCATION_DISABLED" || rep.Findings[0].ShardCount != 5 {
			t.Fatalf("expected merged ALLOCATION_DISABLED finding across 5 shards, got %+v", rep.Findings)
		}
	})
}

func TestOpenSearchILM403RetriesISMAndServerlessResilience(t *testing.T) {
	t.Run("OpenSearch 403 on /_ilm/explain retries LifecycleErrorsForFlavor(FlavorOpenSearch)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`{"name":"os1","cluster_name":"fgac-os","version":{"distribution":"opensearch","number":"2.18.0"}}`))
			case "/_cluster/health":
				_, _ = w.Write([]byte(`{"cluster_name":"fgac-os","status":"green","number_of_nodes":3,"number_of_data_nodes":3,"active_primary_shards":5,"active_shards":10,"unassigned_shards":0}`))
			case "/_cat/nodes":
				_, _ = w.Write([]byte(`[{"name":"os1","ip":"10.0.0.1","node.role":"dimr","master":"*","cpu":"12","load_1m":"0.3","heap.percent":"45","ram.percent":"60","disk.used_percent":"35.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
			case "/_ilm/explain":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"no permissions for [indices:admin/ilm/explain]"}}`))
			case "/_plugins/_ism/explain":
				_, _ = w.Write([]byte(`{"events-000001":{"policy_id":"events-pol","state":{"name":"hot"},"action":{"name":"rollover","failed":true},"info":{"failed":true,"message":"Rollover alias [events-write] missing"}}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		rep, err := Diagnose(context.Background(), c)
		if err != nil {
			t.Fatalf("Diagnose failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "ISM_POLICY_ERROR" {
			t.Fatalf("expected ISM_POLICY_ERROR after 403 ILM retry, got %+v", rep.Findings)
		}
		if len(rep.Warnings) != 0 {
			t.Fatalf("expected 0 warnings, got %+v", rep.Warnings)
		}
	})

	t.Run("serverless 404/405/410/501 on Info and CatNodes degrades gracefully with green ExitCode OK", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone, http.StatusNotImplemented} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/_cluster/health" {
					_, _ = w.Write([]byte(`{"cluster_name":"serverless-es","status":"green","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":3,"active_shards":6,"unassigned_shards":0}`))
					return
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"endpoint unsupported in serverless mode"}`))
			}))
			c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 3 * time.Second})
			if err != nil {
				srv.Close()
				t.Fatal(err)
			}
			rep, derr := Diagnose(context.Background(), c)
			c.Close()
			srv.Close()
			if derr != nil {
				t.Fatalf("HTTP %d should degrade gracefully on serverless, got err: %v", status, derr)
			}
			if rep.Flavor != client.FlavorUnknown || rep.ExitCode != exitcode.OK || len(rep.Findings) != 0 || len(rep.Warnings) != 1 {
				t.Fatalf("HTTP %d expected FlavorUnknown, ExitCode=0, 0 findings, 1 benign note; got %+v", status, rep)
			}
		}
	})
}

func TestIsDataCapableRoleAndDeciderPriority(t *testing.T) {
	nonDataRoles := []string{
		"-", "master", "cluster_manager", "ingest", "transform",
		"coordinating", "coordinating_only", "ml", "voting_only",
		"remote_cluster_client", "master,ingest", "m", "mi", "mitv",
	}
	for _, role := range nonDataRoles {
		if IsDataCapableRole(role) {
			t.Fatalf("expected IsDataCapableRole(%q) == false", role)
		}
	}
	dataRoles := []string{
		"", "d", "dm", "dimr", "cdfhilmrstw", "data", "data_hot",
		"data_warm", "data_cold", "data_frozen", "data_content",
		"master,data_warm", "search",
	}
	for _, role := range dataRoles {
		if !IsDataCapableRole(role) {
			t.Fatalf("expected IsDataCapableRole(%q) == true", role)
		}
	}

	// Non-data nodes at 98% disk must not trigger DISK_FLOOD_WATERMARK or inflate MaxDiskUsedPercent.
	rep, err := DiagnoseSnapshot(context.Background(), nil, Snapshot{
		Health: &client.ClusterHealth{ClusterName: "es", Status: "green", NumberOfNodes: 3, NumberOfDataNodes: 1},
		Nodes: []client.NodeInfo{
			{Name: "coord-01", Role: "-", HeapPercent: 50, DiskUsedPercent: 98.5},
			{Name: "master-01", Role: "master", HeapPercent: 45, DiskUsedPercent: 96.0},
			{Name: "data-01", Role: "data_hot", HeapPercent: 60, DiskUsedPercent: 42.0, DiskAvailBytes: 500 << 30},
		},
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if rep.ExitCode != exitcode.OK || len(rep.Findings) != 0 || rep.Summary.MaxDiskUsedPercent != 42.0 {
		t.Fatalf("expected non-data disk usage ignored, got summary=%+v findings=%+v", rep.Summary, rep.Findings)
	}

	// same_shard (priority 5) on node-1 must NEVER mask enable (98) or throttling (10) on node-2.
	expEnable := &client.AllocationExplain{
		Index:        "orders",
		Shard:        0,
		Primary:      false,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "node-1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO", Explanation: "a copy of this shard is already allocated to this node"}}},
			{NodeName: "node-2", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "enable", Decision: "NO", Explanation: "replica allocations are forbidden due to cluster.routing.allocation.enable=primaries"}}},
		},
	}
	fEnable := TranslateExplain(expEnable, 2, 1, []string{"orders"})
	if fEnable.Code != "ALLOCATION_DISABLED" || !strings.Contains(fEnable.Fix, `"cluster.routing.allocation.enable":null`) {
		t.Fatalf("expected ALLOCATION_DISABLED to beat same_shard, got %+v", fEnable)
	}

	expThrottle := &client.AllocationExplain{
		Index:        "orders",
		Shard:        0,
		Primary:      false,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "node-1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO", Explanation: "already allocated"}}},
			{NodeName: "node-2", NodeDecision: "throttled", Deciders: []client.ExplainDecider{{Decider: "throttling", Decision: "THROTTLED", Explanation: "reached [2] concurrent incoming recoveries"}}},
		},
	}
	fThrottle := TranslateExplain(expThrottle, 2, 1, []string{"orders"})
	if fThrottle.Code != "ALLOCATION_BLOCKED" || fThrottle.RawDecider != "throttling" {
		t.Fatalf("expected throttling (priority 10) to beat same_shard (priority 5), got %+v", fThrottle)
	}
}

func TestDiagnoseClosedIndexWriteBlocksAndRolloverMisconfig(t *testing.T) {
	fFalse := false
	op := &client.IndexOperationalSnapshot{
		Indices: []client.IndexInfo{
			{Index: "legacy-archive-2025", Health: "green", Status: "close"},
			{Index: "events-000001", Health: "green", Status: "open"},
		},
		Aliases: []client.IndexAliasBinding{
			{Alias: "legacy-archive", Index: "legacy-archive-2025"},
			{Alias: "events-read", Index: "events-000001", IsWriteIndex: &fFalse},
			{Alias: "events-write", Index: "events-000000", IsWriteIndex: &fFalse},
		},
		WriteBlocks: map[string][]string{
			"events-000001": {"read_only_allow_delete"},
		},
		RolloverConfigs: []client.IndexRolloverConfig{
			{
				Index:              "events-000001",
				Source:             "ilm",
				Policy:             "events-ilm",
				RolloverAlias:      "events-write",
				PolicyHasRollover:  true,
				RolloverConditions: "max_age=1d, max_docs=100",
			},
		},
		TemplatePatterns: []string{"logs-*"},
		TemplatesChecked: true,
	}

	rep, err := DiagnoseSnapshot(context.Background(), nil, Snapshot{
		Info:        &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		Health:      &client.ClusterHealth{ClusterName: "op-check", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1, ActivePrimaryShards: 2, ActiveShards: 2},
		Operational: op,
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if rep.ExitCode != exitcode.Warning {
		t.Fatalf("expected exit 1 when closed index is behind alias + write block + rollover misconfig, got %d", rep.ExitCode)
	}

	byCode := make(map[string]Finding, len(rep.Findings))
	for _, f := range rep.Findings {
		byCode[f.Code] = f
	}
	if f, ok := byCode["CLOSED_INDEX"]; !ok || f.Severity != SeverityWarning || !strings.Contains(f.Explanation, "behind alias legacy-archive") {
		t.Fatalf("expected warning CLOSED_INDEX noting legacy-archive alias, got %+v", f)
	}
	if f, ok := byCode["INDEX_WRITE_BLOCK"]; !ok || !strings.Contains(f.Explanation, "read_only_allow_delete") {
		t.Fatalf("expected INDEX_WRITE_BLOCK for read_only_allow_delete, got %+v", f)
	}
	if f, ok := byCode["ROLLOVER_MISCONFIGURED"]; !ok ||
		!strings.Contains(f.Title, "[max_age=1d, max_docs=100]") ||
		!strings.Contains(f.Explanation, "no index template matches events-*") ||
		!strings.Contains(f.Explanation, "is_write_index=false") {
		t.Fatalf("expected full ROLLOVER_MISCONFIGURED details, got %+v", f)
	}
}

func TestRolloverFalsePositivesMultiWriteAliasAndESWildcard(t *testing.T) {
	fTrue := true
	fFalse := false

	t.Run("healthy rolled-over cluster with multi-index read aliases and historical generations emits 0 findings", func(t *testing.T) {
		op := &client.IndexOperationalSnapshot{
			Indices: []client.IndexInfo{
				{Index: "events-000001", Health: "green", Status: "close"},
				{Index: "events-000002", Health: "green", Status: "open"},
				{Index: "events-000003", Health: "green", Status: "open"},
				{Index: "logs-[prod]-2026.04.18-000001", Health: "green", Status: "open"},
				{Index: "logs-[prod]-2026.04.19-000002", Health: "green", Status: "open"},
			},
			Aliases: []client.IndexAliasBinding{
				{Alias: "events-all", Index: "events-000002", IsWriteIndex: &fFalse},
				{Alias: "events-all", Index: "events-000003", IsWriteIndex: &fFalse},
				{Alias: "events-write", Index: "events-000002", IsWriteIndex: &fFalse},
				{Alias: "events-write", Index: "events-000003", IsWriteIndex: &fTrue},
				{Alias: "logs-read", Index: "logs-[prod]-2026.04.18-000001", IsWriteIndex: &fFalse},
				{Alias: "logs-read", Index: "logs-[prod]-2026.04.19-000002", IsWriteIndex: &fFalse},
				{Alias: "logs-write", Index: "logs-[prod]-2026.04.19-000002", IsWriteIndex: &fTrue},
			},
			WriteBlocks: map[string][]string{
				"events-000002":                 {"write"},
				"logs-[prod]-2026.04.18-000001": {"read_only"},
			},
			RolloverConfigs: []client.IndexRolloverConfig{
				{Index: "events-000001", Source: "ilm", Policy: "events-ilm", PolicyHasRollover: true},
				{Index: "events-000002", Source: "ilm", Policy: "events-ilm", RolloverAlias: "events-write", PolicyHasRollover: true},
				{Index: "events-000003", Source: "ilm", Policy: "events-ilm", RolloverAlias: "events-write", PolicyHasRollover: true},
				{Index: "logs-[prod]-2026.04.18-000001", Source: "ilm", Policy: "logs-ilm", RolloverAlias: "logs-write", PolicyHasRollover: true},
				{Index: "logs-[prod]-2026.04.19-000002", Source: "ilm", Policy: "logs-ilm", RolloverAlias: "logs-write", PolicyHasRollover: true},
			},
			TemplatePatterns: []string{"events-*", "logs-[prod]-*"},
			TemplatesChecked: true,
		}
		findings := checkIndexOperationalStates(op, "green")
		// Only CLOSED_INDEX (SeverityInfo) for unaliased events-000001 should appear; 0 rollover and 0 write-block findings.
		if len(findings) != 1 || findings[0].Code != "CLOSED_INDEX" || findings[0].Severity != SeverityInfo {
			t.Fatalf("expected only SeverityInfo CLOSED_INDEX on healthy rolled-over cluster, got %+v", findings)
		}
	})

	t.Run("write alias stuck on older generation 000000 still flags newest 000001 and skips historical series spam", func(t *testing.T) {
		op := &client.IndexOperationalSnapshot{
			Indices: []client.IndexInfo{
				{Index: "billing-events-000000", Health: "green", Status: "open"},
				{Index: "billing-events-000001", Health: "green", Status: "open"},
				{Index: "metrics-000001", Health: "green", Status: "open"},
				{Index: "metrics-000002", Health: "green", Status: "open"},
				{Index: "metrics-000003", Health: "green", Status: "open"},
			},
			Aliases: []client.IndexAliasBinding{
				{Alias: "billing-events-write", Index: "billing-events-000000", IsWriteIndex: &fTrue},
				{Alias: "metrics-write", Index: "metrics-000003", IsWriteIndex: &fTrue},
			},
			RolloverConfigs: []client.IndexRolloverConfig{
				{Index: "billing-events-000001", Source: "ilm", Policy: "billing-ilm", RolloverAlias: "billing-events-write", PolicyHasRollover: true},
				{Index: "metrics-000001", Source: "ilm", Policy: "metrics-ilm", RolloverAlias: "metrics-write", PolicyHasRollover: true},
				{Index: "metrics-000002", Source: "ilm", Policy: "metrics-ilm", RolloverAlias: "metrics-write", PolicyHasRollover: true},
				{Index: "metrics-000003", Source: "ilm", Policy: "metrics-ilm", RolloverAlias: "metrics-write", PolicyHasRollover: true},
			},
			TemplatePatterns: []string{"billing-events-*"},
			TemplatesChecked: true,
		}
		findings := checkIndexOperationalStates(op, "green")
		if len(findings) != 2 {
			t.Fatalf("expected 2 rollover findings (billing-events-000001 + metrics-000003 only), got %+v", findings)
		}
		if findings[0].Indices[0] != "billing-events-000001" || !strings.Contains(findings[0].Explanation, "points to [billing-events-000000]") {
			t.Fatalf("expected billing-events-000001 flagged when write alias points to older 000000, got %+v", findings[0])
		}
		if findings[1].Indices[0] != "metrics-000003" || !strings.Contains(findings[1].Explanation, "no index template matches metrics-*") {
			t.Fatalf("expected missing template reported only on highest open generation metrics-000003, got %+v", findings[1])
		}
	})

	t.Run("ISM RED note attaches to non-empty RolloverAlias misconfig but never flags healthy ISM index", func(t *testing.T) {
		op := &client.IndexOperationalSnapshot{
			Indices: []client.IndexInfo{
				{Index: "healthy-ism-000001", Status: "open"},
				{Index: "broken-ism-000001", Status: "open"},
			},
			Aliases: []client.IndexAliasBinding{
				{Alias: "healthy-write", Index: "healthy-ism-000001", IsWriteIndex: &fTrue},
			},
			RolloverConfigs: []client.IndexRolloverConfig{
				{Index: "healthy-ism-000001", Source: "ism", Policy: "pol-ok", RolloverAlias: "healthy-write", PolicyHasRollover: true},
				{Index: "broken-ism-000001", Source: "ism", Policy: "pol-bad", RolloverAlias: "missing-write", PolicyHasRollover: true},
			},
			TemplatePatterns: []string{"*"},
			TemplatesChecked: true,
		}
		findings := checkIndexOperationalStates(op, "red")
		if len(findings) != 1 || findings[0].Indices[0] != "broken-ism-000001" {
			t.Fatalf("expected only broken-ism-000001 flagged on RED cluster, got %+v", findings)
		}
		if !strings.Contains(findings[0].Explanation, "cluster RED state pauses OpenSearch ISM job execution") {
			t.Fatalf("expected ISM RED note even when RolloverAlias is non-empty, got %q", findings[0].Explanation)
		}
	})

	t.Run("MULTI_WRITE_ALIAS detected without duplicate rollover finding and wildcard matches ES semantics", func(t *testing.T) {
		op := &client.IndexOperationalSnapshot{
			Indices: []client.IndexInfo{
				{Index: "app-000001", Status: "open"},
				{Index: "app-000002", Status: "open"},
			},
			Aliases: []client.IndexAliasBinding{
				{Alias: "app-write", Index: "app-000001", IsWriteIndex: &fTrue},
				{Alias: "app-write", Index: "app-000002", IsWriteIndex: &fTrue},
			},
			RolloverConfigs: []client.IndexRolloverConfig{
				{Index: "app-000001", Source: "ilm", Policy: "app-ilm", RolloverAlias: "app-write", PolicyHasRollover: true},
				{Index: "app-000002", Source: "ilm", Policy: "app-ilm", RolloverAlias: "app-write", PolicyHasRollover: true},
			},
			TemplatePatterns: []string{"app-*"},
			TemplatesChecked: true,
		}
		findings := checkIndexOperationalStates(op, "green")
		if len(findings) != 1 || findings[0].Code != "MULTI_WRITE_ALIAS" || findings[0].Severity != SeverityWarning {
			t.Fatalf("expected single MULTI_WRITE_ALIAS warning without duplicate ROLLOVER_MISCONFIGURED, got %+v", findings)
		}
		if !strings.Contains(findings[0].Fix, "POST /_aliases") || !strings.Contains(findings[0].Explanation, "app-000001, app-000002") {
			t.Fatalf("unexpected MULTI_WRITE_ALIAS finding: %+v", findings[0])
		}

		// Direct checkExplicitRolloverAliasBindings when not already covered flags multiple write indices.
		reasons := checkExplicitRolloverAliasBindings("app-000002", "app-write", op.Aliases, false)
		if len(reasons) != 1 || !strings.Contains(reasons[0], "multiple indices") {
			t.Fatalf("expected direct checkExplicitRolloverAliasBindings to report multi-write, got %v", reasons)
		}

		if !matchESWildcard("logs-[env]-*", "LOGS-[ENV]-000001") {
			t.Fatal("expected literal bracket match in matchESWildcard")
		}
		if matchESWildcard("logs-?-*", "logs-a-000001") || !matchESWildcard("logs-?-*", "logs-?-000001") {
			t.Fatal("expected '?' to be matched literally in matchESWildcard")
		}
	})
}

func TestWriteBlocksClosedAliasedFixAndTargetCapping(t *testing.T) {
	fTrue := true
	indices := make([]client.IndexInfo, 0, 17)
	writeBlocks := make(map[string][]string, 15)
	for i := 1; i <= 15; i++ {
		closedArch := "cold-archive-" + itoaTest(2000+i)
		indices = append(indices, client.IndexInfo{Index: closedArch, Status: "close"})
		openBlk := "flood-idx-" + itoaTest(i)
		indices = append(indices, client.IndexInfo{Index: openBlk, Status: "open"})
		writeBlocks[openBlk] = []string{"read_only_allow_delete"}
	}
	indices = append(indices,
		client.IndexInfo{Index: "active-closed-1", Status: "close"},
		client.IndexInfo{Index: "active-closed-2", Status: "close"},
		client.IndexInfo{Index: "orders-000001", Status: "open"},
		client.IndexInfo{Index: "orders-000002", Status: "open"},
	)
	// Superseded generation orders-000001 still marked as effective write index must not be skipped.
	writeBlocks["orders-000001"] = []string{"write"}

	op := &client.IndexOperationalSnapshot{
		Indices: indices,
		Aliases: []client.IndexAliasBinding{
			{Alias: "search-live", Index: "active-closed-1"},
			{Alias: "search-live", Index: "active-closed-2"},
			{Alias: "orders-write", Index: "orders-000001", IsWriteIndex: &fTrue},
		},
		WriteBlocks: writeBlocks,
	}

	findings := checkIndexOperationalStates(op, "green")
	byCode := make(map[string]Finding, len(findings))
	for _, f := range findings {
		byCode[f.Code] = f
	}

	closedF, ok := byCode["CLOSED_INDEX"]
	if !ok || closedF.Severity != SeverityWarning {
		t.Fatalf("expected CLOSED_INDEX warning, got %+v", closedF)
	}
	if !strings.Contains(closedF.Fix, "/active-closed-1,active-closed-2/_open") || strings.Contains(closedF.Fix, "cold-archive-") {
		t.Fatalf("expected CLOSED_INDEX Fix to target only aliased closed indices, got %q", closedF.Fix)
	}

	blkF, ok := byCode["INDEX_WRITE_BLOCK"]
	if !ok || len(blkF.Indices) != 16 {
		t.Fatalf("expected 16 blocked indices (15 flood + orders-000001 active write), got %+v", blkF)
	}
	if !strings.Contains(blkF.Fix, `'/*,-.*/_settings?expand_wildcards=open&ignore_unavailable=true'`) {
		t.Fatalf("expected >10 blocked indices to use wildcard settings endpoint, got %q", blkF.Fix)
	}

	// >10 unaliased closed indices cap URL targets to first 10 indices.
	unaliasedOp := &client.IndexOperationalSnapshot{Indices: indices[:30]}
	unaliasedFindings := checkIndexOperationalStates(unaliasedOp, "green")
	if len(unaliasedFindings) != 1 || unaliasedFindings[0].Severity != SeverityInfo ||
		!strings.Contains(unaliasedFindings[0].Fix, "first 10 of 15") ||
		strings.Contains(unaliasedFindings[0].Fix, "cold-archive-2015") {
		t.Fatalf("expected >10 unaliased closed indices to cap /_open URL at 10, got %+v", unaliasedFindings)
	}
}

func TestDedicatedCacheTierDiskExemptionAndCircuitBreakerPressure(t *testing.T) {
	for _, role := range []string{"f", "fr", "frozen", "data_frozen", "data_frozen,remote_cluster_client"} {
		if !isDedicatedCacheTierRole(role, client.FlavorElasticsearch) {
			t.Fatalf("expected ES isDedicatedCacheTierRole(%q) == true", role)
		}
	}
	for _, role := range []string{"", "-", "m", "d", "s", "is", "ms", "hs", "df", "sf", "cf", "cdfhilmrstw", "data_hot", "data_cold", "data_content", "data_cold,data_frozen"} {
		if isDedicatedCacheTierRole(role, client.FlavorElasticsearch) {
			t.Fatalf("expected ES isDedicatedCacheTierRole(%q) == false", role)
		}
	}
	for _, role := range []string{"s", "sr", "search", "data_search", "f", "frozen", "data_frozen"} {
		if !isDedicatedCacheTierRole(role, client.FlavorOpenSearch) {
			t.Fatalf("expected OpenSearch isDedicatedCacheTierRole(%q) == true", role)
		}
	}
	for _, role := range []string{"d", "ds", "dimr", "data"} {
		if isDedicatedCacheTierRole(role, client.FlavorOpenSearch) {
			t.Fatalf("expected OpenSearch isDedicatedCacheTierRole(%q) == false", role)
		}
	}

	// Dedicated data_frozen at 97% disk is exempted from watermarks; low-occupancy tripped breakers warn.
	rep, err := DiagnoseSnapshot(context.Background(), nil, Snapshot{
		Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		Health: &client.ClusterHealth{ClusterName: "es-frozen", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
		Nodes: []client.NodeInfo{
			{Name: "hot-01", Role: "data_hot", HeapPercent: 50, DiskUsedPercent: 45.0, DiskAvailBytes: 400 << 30},
			{Name: "frozen-01", Role: "data_frozen", HeapPercent: 62, DiskUsedPercent: 97.5, DiskAvailBytes: 50 << 30},
		},
		Breakers: []client.CircuitBreakerStat{
			{NodeName: "hot-01", Name: "parent", LimitBytes: 1000, EstimatedBytes: 550, Tripped: 1},
			{NodeName: "hot-01", Name: "fielddata", LimitBytes: 1000, EstimatedBytes: 200, Tripped: 3},
			{NodeName: "hot-01", Name: "request", LimitBytes: 1000, EstimatedBytes: 0, Tripped: 2},
		},
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if rep.Summary.MaxDiskUsedPercent != 45.0 || rep.Summary.MaxHeapPercent != 62 {
		t.Fatalf("expected frozen disk exempted from MaxDiskUsedPercent while tracking MaxHeapPercent, got %+v", rep.Summary)
	}
	if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 3 {
		t.Fatalf("expected ExitCode=1 with 3 SeverityWarning tripped breaker findings, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
	}
	for _, f := range rep.Findings {
		if f.Severity != SeverityWarning || !strings.Contains(f.Explanation, "since JVM start (current estimated") {
			t.Fatalf("expected SeverityWarning and cumulative-counter explanation, got %+v", f)
		}
	}

	// Imminent >=90% fielddata pressure with Tripped==0 -> SeverityWarning (ExitCode 1).
	imminentRep, err := DiagnoseSnapshot(context.Background(), nil, Snapshot{
		Health: &client.ClusterHealth{ClusterName: "es-imminent", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
		Breakers: []client.CircuitBreakerStat{
			{NodeName: "hot-01", Name: "fielddata", LimitBytes: 1000, EstimatedBytes: 915, Tripped: 0},
		},
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if imminentRep.ExitCode != exitcode.Warning || len(imminentRep.Findings) != 1 || imminentRep.Findings[0].Severity != SeverityWarning {
		t.Fatalf("expected Warning for 91.5%% fielddata with 0 trips, got %+v", imminentRep)
	}
	if !strings.Contains(imminentRep.Findings[0].Explanation, `at 91.5% of "fielddata" circuit breaker limit (0 trips so far, imminent trip risk)`) {
		t.Fatalf("unexpected imminent breaker explanation: %q", imminentRep.Findings[0].Explanation)
	}
}

func TestElasticsearchDataContentRoleDiskWatermarksVsOpenSearchSearchCache(t *testing.T) {
	ctx := context.Background()

	t.Run("ES role s and combined content roles fire high and flood watermarks", func(t *testing.T) {
		for _, role := range []string{"s", "is", "ms", "hs"} {
			highRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
				Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
				Health: &client.ClusterHealth{ClusterName: "es-content", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
				Nodes: []client.NodeInfo{
					{Name: "content-01", Role: role, HeapPercent: 50, DiskUsedPercent: 91.0, DiskAvailBytes: 80 << 30},
				},
			})
			if err != nil {
				t.Fatalf("role %q high watermark DiagnoseSnapshot failed: %v", role, err)
			}
			if len(highRep.Findings) != 1 || highRep.Findings[0].Code != "DISK_HIGH_WATERMARK" || highRep.Summary.MaxDiskUsedPercent != 91.0 {
				t.Fatalf("role %q at 91%% expected DISK_HIGH_WATERMARK, got summary=%+v findings=%+v", role, highRep.Summary, highRep.Findings)
			}

			floodRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
				Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
				Health: &client.ClusterHealth{ClusterName: "es-content", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
				Nodes: []client.NodeInfo{
					{Name: "content-01", Role: role, HeapPercent: 50, DiskUsedPercent: 96.0, DiskAvailBytes: 30 << 30},
				},
			})
			if err != nil {
				t.Fatalf("role %q flood watermark DiagnoseSnapshot failed: %v", role, err)
			}
			if len(floodRep.Findings) != 1 || floodRep.Findings[0].Code != "DISK_FLOOD_WATERMARK" || floodRep.ExitCode != exitcode.Critical {
				t.Fatalf("role %q at 96%% expected critical DISK_FLOOD_WATERMARK, got exit=%d findings=%+v", role, floodRep.ExitCode, floodRep.Findings)
			}
		}
	})

	t.Run("ES role f and OpenSearch role s remain exempted from local disk watermarks", func(t *testing.T) {
		esFrozen, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
			Health: &client.ClusterHealth{ClusterName: "es-frozen", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Nodes: []client.NodeInfo{
				{Name: "frozen-01", Role: "f", HeapPercent: 50, DiskUsedPercent: 96.5, DiskAvailBytes: 20 << 30},
			},
		})
		if err != nil {
			t.Fatalf("ES frozen DiagnoseSnapshot failed: %v", err)
		}
		if esFrozen.ExitCode != exitcode.OK || len(esFrozen.Findings) != 0 {
			t.Fatalf("expected ES role=f exempted, got exit=%d findings=%+v", esFrozen.ExitCode, esFrozen.Findings)
		}

		osSearchCache, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Info:   &client.ClusterInfo{Flavor: client.FlavorOpenSearch, Version: "2.18.0"},
			Health: &client.ClusterHealth{ClusterName: "os-search", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Nodes: []client.NodeInfo{
				{Name: "search-01", Role: "s", HeapPercent: 50, DiskUsedPercent: 96.5, DiskAvailBytes: 20 << 30},
			},
		})
		if err != nil {
			t.Fatalf("OpenSearch role=s DiagnoseSnapshot failed: %v", err)
		}
		if osSearchCache.ExitCode != exitcode.OK || len(osSearchCache.Findings) != 0 {
			t.Fatalf("expected OpenSearch role=s exempted, got exit=%d findings=%+v", osSearchCache.ExitCode, osSearchCache.Findings)
		}
	})
}

func TestCircuitBreakerVariantsEscalationAndJVMHeapCorrelation(t *testing.T) {
	ctx := context.Background()

	// All breaker variants tripped with low live occupancy (<75%) warn; ratio >= 85% or parent >= 90% escalates to CRIT.
	rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
		Info:   &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		Health: &client.ClusterHealth{ClusterName: "es-breakers", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
		Breakers: []client.CircuitBreakerStat{
			{NodeName: "n1", Name: "inflight_requests", LimitBytes: 1000, EstimatedBytes: 50, Tripped: 4},
			{NodeName: "n1", Name: "accounting", LimitBytes: 1000, EstimatedBytes: 120, Tripped: 1},
			{NodeName: "n1", Name: "eql_sequence", LimitBytes: 1000, EstimatedBytes: 80, Tripped: 2},
			{NodeName: "n1", Name: "model_inference", LimitBytes: 1000, EstimatedBytes: 90, Tripped: 3},
			{NodeName: "n1", Name: "knn", LimitBytes: 1000, EstimatedBytes: 860, Tripped: 1},
			{NodeName: "n2", Name: "parent", LimitBytes: 1000, EstimatedBytes: 910, Tripped: 0},
		},
	})
	if err != nil {
		t.Fatalf("DiagnoseSnapshot failed: %v", err)
	}
	if len(rep.Findings) != 6 {
		t.Fatalf("expected 6 breaker findings, got %+v", rep.Findings)
	}
	byBreaker := make(map[string]Severity)
	for _, f := range rep.Findings {
		for _, name := range []string{"parent", "inflight_requests", "accounting", "eql_sequence", "model_inference", "knn"} {
			if strings.Contains(f.Explanation, `"`+name+`"`) {
				byBreaker[name] = f.Severity
			}
		}
	}
	if byBreaker["parent"] != SeverityCritical || byBreaker["knn"] != SeverityCritical {
		t.Fatalf("expected parent >=90%% and knn tripped >=85%% as critical, got %+v", byBreaker)
	}
	for _, warnName := range []string{"inflight_requests", "accounting", "eql_sequence", "model_inference"} {
		if byBreaker[warnName] != SeverityWarning {
			t.Fatalf("expected %s tripped at low occupancy to warn, got %+v", warnName, byBreaker)
		}
	}

	// G1GC sawtooth at 81% standalone does not alert; 81% with parent breaker trip or GC pressure fires JVM_HEAP_HIGH.
	sawtoothRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
		Health: &client.ClusterHealth{ClusterName: "es-gc", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
		Nodes:  []client.NodeInfo{{Name: "n1", Role: "d", HeapPercent: 81, DiskUsedPercent: 30}},
	})
	if err != nil || len(sawtoothRep.Findings) != 0 || sawtoothRep.ExitCode != exitcode.OK {
		t.Fatalf("expected 81%% standalone heap to avoid G1GC false alarm, got err=%v rep=%+v", err, sawtoothRep)
	}

	corrRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
		Health: &client.ClusterHealth{ClusterName: "es-gc", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
		Nodes:  []client.NodeInfo{{Name: "n1", Role: "d", HeapPercent: 79, DiskUsedPercent: 30}},
		Breakers: []client.CircuitBreakerStat{
			{NodeName: "n1", Name: "parent", LimitBytes: 1000, EstimatedBytes: 600, Tripped: 1},
		},
	})
	if err != nil {
		t.Fatalf("correlated heap DiagnoseSnapshot failed: %v", err)
	}
	foundHeapHigh := false
	for _, f := range corrRep.Findings {
		if f.Code == "JVM_HEAP_HIGH" && f.Severity == SeverityWarning {
			foundHeapHigh = true
		}
	}
	if !foundHeapHigh {
		t.Fatalf("expected JVM_HEAP_HIGH warning when 79%% heap is paired with parent breaker trip, got %+v", corrRep.Findings)
	}
}

func TestCatNodesAuthRBACExitOKAndDomainRules(t *testing.T) {
	ctx := context.Background()

	t.Run("HTTP 401/403 NodesErr is benign on healthy GREEN cluster", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Info:     &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
			Health:   &client.ClusterHealth{ClusterName: "rbac-es", Status: "green", NumberOfNodes: 3, NumberOfDataNodes: 3},
			NodesErr: exitcode.New(exitcode.Auth, "authorization failed on /_cat/nodes (HTTP 403)", nil),
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if rep.ExitCode != exitcode.OK || len(rep.Warnings) != 1 {
			t.Fatalf("expected ExitCode=0 with 1 benign warning for 403 _cat/nodes on GREEN cluster, got exit=%d warnings=%v", rep.ExitCode, rep.Warnings)
		}
	})

	t.Run("SHARD_OVERSHARDING flags tiny multi-shard indices and skips tiny 0-doc placeholders", func(t *testing.T) {
		daily := make([]client.IndexInfo, 0, 24)
		for i := 1; i <= 24; i++ {
			daily = append(daily, client.IndexInfo{
				Index:         "audit-2026-01-" + itoaTest(i),
				Health:        "green",
				Status:        "open",
				Primary:       1,
				Replica:       1,
				DocsCount:     200,
				PriStoreBytes: 2 << 20,
				StoreBytes:    4 << 20,
			})
		}
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:      &client.ClusterHealth{ClusterName: "es-shd", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
			Operational: &client.IndexOperationalSnapshot{Indices: daily},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if rep.ExitCode != exitcode.Warning || len(rep.Findings) != 1 || rep.Findings[0].Code != "SHARD_OVERSHARDING" {
			t.Fatalf("expected SHARD_OVERSHARDING warning, got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
		}
		if !strings.Contains(rep.Findings[0].Fix, "_shrink") {
			t.Fatalf("expected _shrink guidance in SHARD_OVERSHARDING fix, got %q", rep.Findings[0].Fix)
		}

		// 25 empty 0-doc placeholder indices with pri <= 3 must not trigger SHARD_OVERSHARDING.
		placeholders := make([]client.IndexInfo, 0, 25)
		for i := 1; i <= 25; i++ {
			placeholders = append(placeholders, client.IndexInfo{
				Index:   "empty-" + itoaTest(i),
				Health:  "green",
				Status:  "open",
				Primary: 1,
			})
		}
		emptyRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:      &client.ClusterHealth{ClusterName: "es-empty", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Operational: &client.IndexOperationalSnapshot{Indices: placeholders},
		})
		if err != nil || len(emptyRep.Findings) != 0 {
			t.Fatalf("expected 0-doc pri<=3 placeholders not to trigger SHARD_OVERSHARDING, got err=%v findings=%+v", err, emptyRep.Findings)
		}
	})

	t.Run("JVM_COMPRESSED_OOPS_EXCEEDED flags heap strictly between 32 GiB and 48 GiB", func(t *testing.T) {
		okRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "es-heap", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
			Nodes: []client.NodeInfo{
				{Name: "n-31g", Role: "d", HeapPercent: 50, DiskUsedPercent: 30},
				{Name: "n-48g", Role: "d", HeapPercent: 50, DiskUsedPercent: 30},
			},
			NodeHeapMaxBytes: map[string]int64{
				"n-31g": 31 << 30,
				"n-48g": 48 << 30,
			},
		})
		if err != nil || len(okRep.Findings) != 0 {
			t.Fatalf("expected 31 GiB and 48 GiB heaps to pass without OOPs warning, got err=%v findings=%+v", err, okRep.Findings)
		}

		cliffRep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "es-heap", Status: "green", NumberOfNodes: 1, NumberOfDataNodes: 1},
			Nodes:  []client.NodeInfo{{Name: "n-36g", Role: "d", HeapPercent: 50, DiskUsedPercent: 30}},
			NodeHeapMaxBytes: map[string]int64{
				"n-36g": 36 << 30,
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if cliffRep.ExitCode != exitcode.Warning || len(cliffRep.Findings) != 1 || cliffRep.Findings[0].Code != "JVM_COMPRESSED_OOPS_EXCEEDED" {
			t.Fatalf("expected JVM_COMPRESSED_OOPS_EXCEEDED warning, got exit=%d findings=%+v", cliffRep.ExitCode, cliffRep.Findings)
		}
	})

	t.Run("CLUSTER_PENDING_TASKS_BACKLOG warns and escalates on count or queue wait", func(t *testing.T) {
		okRep, _ := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:                      &client.ClusterHealth{ClusterName: "es-pt", Status: "green", NumberOfPendingTasks: 9},
			TaskMaxWaitingInQueueMillis: 4999,
		})
		if len(okRep.Findings) != 0 {
			t.Fatalf("expected no pending-tasks finding below thresholds, got %+v", okRep.Findings)
		}

		warnCountRep, _ := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "es-pt", Status: "green", NumberOfPendingTasks: 12},
		})
		if len(warnCountRep.Findings) != 1 || warnCountRep.Findings[0].Code != "CLUSTER_PENDING_TASKS_BACKLOG" || warnCountRep.Findings[0].Severity != SeverityWarning {
			t.Fatalf("expected WARN CLUSTER_PENDING_TASKS_BACKLOG for 12 tasks, got %+v", warnCountRep.Findings)
		}

		warnWaitRep, _ := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:                      &client.ClusterHealth{ClusterName: "es-pt", Status: "green", NumberOfPendingTasks: 2},
			TaskMaxWaitingInQueueMillis: 6000,
		})
		if len(warnWaitRep.Findings) != 1 || warnWaitRep.Findings[0].Code != "CLUSTER_PENDING_TASKS_BACKLOG" || warnWaitRep.Findings[0].Severity != SeverityWarning {
			t.Fatalf("expected WARN CLUSTER_PENDING_TASKS_BACKLOG for 6000ms wait, got %+v", warnWaitRep.Findings)
		}

		critCountRep, _ := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health: &client.ClusterHealth{ClusterName: "es-pt", Status: "green", NumberOfPendingTasks: 55},
		})
		if len(critCountRep.Findings) != 1 || critCountRep.Findings[0].Code != "CLUSTER_PENDING_TASKS_BACKLOG" || critCountRep.Findings[0].Severity != SeverityCritical || critCountRep.ExitCode != exitcode.Critical {
			t.Fatalf("expected CRIT CLUSTER_PENDING_TASKS_BACKLOG for 55 tasks, got exit=%d findings=%+v", critCountRep.ExitCode, critCountRep.Findings)
		}

		critWaitRep, _ := DiagnoseSnapshot(ctx, nil, Snapshot{
			Health:                      &client.ClusterHealth{ClusterName: "es-pt", Status: "green", NumberOfPendingTasks: 3},
			TaskMaxWaitingInQueueMillis: 31000,
		})
		if len(critWaitRep.Findings) != 1 || critWaitRep.Findings[0].Code != "CLUSTER_PENDING_TASKS_BACKLOG" || critWaitRep.Findings[0].Severity != SeverityCritical {
			t.Fatalf("expected CRIT CLUSTER_PENDING_TASKS_BACKLOG for 31000ms wait, got %+v", critWaitRep.Findings)
		}
	})
}

func TestFlavorCoordinatedDiagnoseESAndOpErrWarning(t *testing.T) {
	var ismCalls atomic.Int32
	var dependentArrived atomic.Int32
	bothDependentArrived := make(chan struct{})
	var closeDep sync.Once
	markDependent := func() {
		if dependentArrived.Add(1) >= 2 {
			closeDep.Do(func() { close(bothDependentArrived) })
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "_ism/") {
			ismCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(r.URL.Path, "_ilm/explain") {
			markDependent()
			_, _ = w.Write([]byte(`{"indices":{}}`))
			return
		}
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"coord-es","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			select {
			case <-bothDependentArrived:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"cluster_name":"coord-es","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"es1","ip":"127.0.0.1","node.role":"d","master":"*","cpu":"5","load_1m":"0.1","heap.percent":"30","ram.percent":"40","disk.used_percent":"20.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		case "/_cat/indices":
			markDependent()
			_, _ = w.Write([]byte(`[]`))
		case "/_nodes/stats/breaker":
			_, _ = w.Write([]byte(`{"nodes":{}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	rep, err := Diagnose(context.Background(), c)
	if err != nil {
		t.Fatalf("Diagnose timed out or failed: %v", err)
	}
	if ismCalls.Load() != 0 {
		t.Fatalf("expected 0 ISM calls on Elasticsearch cluster, got %d", ismCalls.Load())
	}
	if rep.ExitCode != exitcode.OK {
		t.Fatalf("expected OK report on healthy coordinated ES cluster, got %+v", rep)
	}

	// Verify non-ignorable opErr surfaces in rep.Warnings while 403/404/501 opErr is ignored.
	warnRep := &Report{Status: "green"}
	appendOptionalTelemetryWarnings(warnRep, nil, nil, exitcode.New(exitcode.Auth, "forbidden", nil))
	if len(warnRep.Warnings) != 0 {
		t.Fatalf("expected 403 opErr to be ignored, got %v", warnRep.Warnings)
	}
	appendOptionalTelemetryWarnings(warnRep, nil, nil, errors.New("GET /_cat/indices failed (HTTP 500)"))
	if len(warnRep.Warnings) != 1 || !strings.Contains(warnRep.Warnings[0], "could not query index operational state:") {
		t.Fatalf("expected non-ignorable opErr in rep.Warnings, got %v", warnRep.Warnings)
	}
}

func TestFlavorCoordinatedDiagnoseOpenSearch(t *testing.T) {
	var ilmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "_ilm/") {
			ilmCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(r.URL.Path, "_ism/explain") {
			_, _ = w.Write([]byte(`{"total_managed_indices":0}`))
			return
		}
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"os1","cluster_name":"coord-os","version":{"distribution":"opensearch","number":"2.18.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"coord-os","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"os1","ip":"127.0.0.1","node.role":"dimr","master":"*","cpu":"5","load_1m":"0.1","heap.percent":"30","ram.percent":"40","disk.used_percent":"20.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	rep, err := Diagnose(context.Background(), c)
	if err != nil {
		t.Fatalf("OpenSearch Diagnose failed: %v", err)
	}
	if ilmCalls.Load() != 0 {
		t.Fatalf("expected 0 /_ilm/explain calls on OpenSearch cluster, got %d", ilmCalls.Load())
	}
	if rep.ExitCode != exitcode.OK {
		t.Fatalf("expected OK on healthy OpenSearch cluster, got %+v", rep)
	}
}

func TestTieredReplicaExplainRemediationAndMergeFindings(t *testing.T) {
	// 6 data nodes total: 2 data_hot hold shard copies (same_shard NO), 4 warm/cold reject via data_tier NO.
	tieredExp := &client.AllocationExplain{
		Index:        "logs-hot-000001",
		Shard:        0,
		Primary:      false,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "hot-1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO", Explanation: "a copy of this shard is already allocated to this node"}}},
			{NodeName: "hot-2", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO", Explanation: "a copy of this shard is already allocated to this node"}}},
			{NodeName: "warm-1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "data_tier", Decision: "NO", Explanation: "node does not match index setting [index.routing.allocation.include] filters [_tier_preference:\"data_hot\"]"}}},
			{NodeName: "warm-2", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "data_tier", Decision: "NO", Explanation: "node does not match index setting [index.routing.allocation.include] filters [_tier_preference:\"data_hot\"]"}}},
			{NodeName: "cold-1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "data_tier", Decision: "NO", Explanation: "node does not match tier"}}},
			{NodeName: "cold-2", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "data_tier", Decision: "NO", Explanation: "node does not match tier"}}},
		},
	}
	fTier := TranslateExplain(tieredExp, 6, 1, []string{"logs-hot-000001"})
	if fTier.Code != "EXCESS_REPLICAS" || !strings.Contains(fTier.Fix, `{"index":{"number_of_replicas":1}}`) {
		t.Fatalf("expected EXCESS_REPLICAS recommending number_of_replicas:1 (not 5), got %+v", fTier)
	}

	// Index-level vs cluster-level ALLOCATION_DISABLED.
	fIdxEnable := TranslateExplain(&client.AllocationExplain{
		Index:        "orders",
		Shard:        0,
		Primary:      false,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "enable", Decision: "NO", Explanation: "no allocations are allowed due to index.routing.allocation.enable=none"}}},
		},
	}, 2, 1, []string{"orders"})
	if fIdxEnable.Code != "ALLOCATION_DISABLED" || !strings.Contains(fIdxEnable.Fix, "/orders/_settings") || !strings.Contains(fIdxEnable.Fix, `"enable":null`) {
		t.Fatalf("expected index-level allocation enable fix, got %+v", fIdxEnable)
	}

	fClusterEnable := TranslateExplain(&client.AllocationExplain{
		Index:        "orders",
		Shard:        0,
		Primary:      true,
		CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "enable", Decision: "NO", Explanation: "no allocations are allowed due to cluster.routing.allocation.enable=none"}}},
		},
	}, 2, 1, []string{"orders"})
	if !strings.Contains(fClusterEnable.Fix, `"persistent":{"cluster.routing.allocation.enable":null}`) || !strings.Contains(fClusterEnable.Fix, `"transient":{"cluster.routing.allocation.enable":null}`) {
		t.Fatalf("expected cluster enable fix to clear both persistent and transient, got %q", fClusterEnable.Fix)
	}

	// routingMismatchFix must NOT emit :null on exclude or _tier_preference.
	fixExclude := routingMismatchFix("orders", "filter", `node matches index setting [index.routing.allocation.exclude] filters [_name:"dying-node-2"]`)
	if strings.Contains(fixExclude, ":null") {
		t.Fatalf("exclude routing filter must not recommend :null clear, got %q", fixExclude)
	}
	fixTierPref := routingMismatchFix("orders", "data_tier", `node does not match index setting [index.routing.allocation.include] filters [_tier_preference:"data_warm"]`)
	if strings.Contains(fixTierPref, ":null") {
		t.Fatalf("_tier_preference filter must not recommend :null clear, got %q", fixTierPref)
	}

	// mergeFindings updates EXCESS_REPLICAS Fix across merged indices (capped at 10) and keeps distinct routing filter attrs separate.
	excessBatch := make([]Finding, 0, 12)
	for i := 1; i <= 12; i++ {
		idx := "logs-" + strings.Repeat("0", max(0, 2-len(itoaTest(i)))) + itoaTest(i)
		expCopy := *tieredExp
		expCopy.Index = idx
		excessBatch = append(excessBatch, TranslateExplain(&expCopy, 6, 1, []string{idx}))
	}
	mergedExcess := mergeFindings(excessBatch)
	if len(mergedExcess) != 1 || len(mergedExcess[0].Indices) != 12 || !strings.Contains(mergedExcess[0].Fix, "logs-01,logs-02") || strings.Contains(mergedExcess[0].Fix, "logs-11") {
		t.Fatalf("expected merged EXCESS_REPLICAS with URL capped at 10 indices, got %+v", mergedExcess)
	}

	fRack := TranslateExplain(&client.AllocationExplain{
		Index: "idx-rack", Shard: 0, Primary: false, CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "filter", Decision: "NO", Explanation: `node does not match index setting [index.routing.allocation.require] filters [rack:"r1"]`}}},
		},
	}, 2, 1, []string{"idx-rack"})
	fZone := TranslateExplain(&client.AllocationExplain{
		Index: "idx-zone", Shard: 0, Primary: false, CurrentState: "unassigned",
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "filter", Decision: "NO", Explanation: `node does not match index setting [index.routing.allocation.require] filters [zone:"z1"]`}}},
		},
	}, 2, 1, []string{"idx-zone"})
	mergedRouting := mergeFindings([]Finding{fRack, fZone})
	if len(mergedRouting) != 2 {
		t.Fatalf("expected distinct routing filter attributes (rack vs zone) not to merge into misleading Fix, got %+v", mergedRouting)
	}
}

func TestDoctorRBAC403BenignScopedExplainAndSystemReplicaTargets(t *testing.T) {
	ctx := context.Background()

	t.Run("HTTP 403 ShardsErr is benign on GREEN cluster", func(t *testing.T) {
		rep, err := DiagnoseSnapshot(ctx, nil, Snapshot{
			Info:      &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "9.0.0"},
			Health:    &client.ClusterHealth{ClusterName: "es9-rbac", Status: "green", NumberOfNodes: 2, NumberOfDataNodes: 2},
			ShardsErr: exitcode.New(exitcode.Auth, "authorization failed on /_cat/shards (HTTP 403)", nil),
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Warnings) != 1 || rep.ExitCode != exitcode.OK {
			t.Fatalf("expected 1 benign warning and ExitCode=0 on green cluster with 403 _cat/shards, got exit=%d warnings=%v", rep.ExitCode, rep.Warnings)
		}
	})

	t.Run("unscoped fallback AllocationExplain reports ShardCount=1 instead of cluster-wide health.UnassignedShards", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_cluster/allocation/explain" {
				_, _ = w.Write([]byte(`{
					"index":"payments-000001","shard":0,"primary":false,"current_state":"unassigned","can_allocate":"no",
					"node_allocation_decisions":[{"node_name":"n1","node_decision":"no","deciders":[{"decider":"same_shard","decision":"NO","explanation":"already allocated"}]}]
				}`))
				return
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		rep, err := DiagnoseSnapshot(ctx, c, Snapshot{
			Info:      &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "9.0.0"},
			Health:    &client.ClusterHealth{ClusterName: "multi-tenant-es9", Status: "yellow", NumberOfNodes: 1, NumberOfDataNodes: 1, UnassignedShards: 9},
			ShardsErr: exitcode.New(exitcode.Auth, "authorization failed on /_cat/shards (HTTP 403)", nil),
		})
		if err != nil {
			t.Fatalf("DiagnoseSnapshot failed: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Code != "SINGLE_NODE_REPLICA" || rep.Findings[0].ShardCount != 1 {
			t.Fatalf("expected ShardCount=1 for single unscoped explain (not cluster-wide 9), got %+v", rep.Findings)
		}
	})

	t.Run("SINGLE_NODE_REPLICA and EXCESS_REPLICAS exclude .system and top_queries-* from PUT Fix when user indices are present", func(t *testing.T) {
		mkSingleNode := func(idx string) Finding {
			return TranslateExplain(&client.AllocationExplain{
				Index: idx, Shard: 0, Primary: false, CurrentState: "unassigned",
				NodeAllocationDecisions: []client.NodeAllocationDecision{
					{NodeName: "os1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO", Explanation: "already allocated"}}},
				},
			}, 1, 1, []string{idx})
		}
		// Put system indices first to verify order independence.
		mergedSingle := mergeFindings([]Finding{
			mkSingleNode(".opendistro-ism-config"),
			mkSingleNode("top_queries-2026.04.19-00123"),
			mkSingleNode("payments-2026"),
		})
		if len(mergedSingle) != 1 || mergedSingle[0].ShardCount != 3 || len(mergedSingle[0].Indices) != 3 {
			t.Fatalf("expected 1 merged SINGLE_NODE_REPLICA across 3 indices, got %+v", mergedSingle)
		}
		fixSingle := mergedSingle[0].Fix
		if !strings.Contains(fixSingle, "PUT /payments-2026/_settings") ||
			strings.Contains(fixSingle, "PUT /.opendistro-ism-config") ||
			strings.Contains(fixSingle, "payments-2026,top_queries-") ||
			!strings.Contains(fixSingle, ".system") {
			t.Fatalf("expected SINGLE_NODE_REPLICA Fix to target only payments-2026 while noting .system indices, got %q", fixSingle)
		}

		// EXCESS_REPLICAS with system index first and user index second.
		mkExcess := func(idx string) Finding {
			return TranslateExplain(&client.AllocationExplain{
				Index: idx, Shard: 0, Primary: false, CurrentState: "unassigned",
				NodeAllocationDecisions: []client.NodeAllocationDecision{
					{NodeName: "n1", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO"}}},
					{NodeName: "n2", NodeDecision: "no", Deciders: []client.ExplainDecider{{Decider: "same_shard", Decision: "NO"}}},
				},
			}, 2, 1, []string{idx})
		}
		mergedExcess := mergeFindings([]Finding{
			mkExcess(".opendistro-ism-config"),
			mkExcess("orders-2026"),
		})
		if len(mergedExcess) != 1 || !strings.Contains(mergedExcess[0].Fix, "PUT /orders-2026/_settings") ||
			strings.Contains(mergedExcess[0].Fix, "PUT /.opendistro-ism-config") ||
			!strings.Contains(mergedExcess[0].Fix, ".system") {
			t.Fatalf("expected EXCESS_REPLICAS Fix to target only orders-2026 while noting .system index, got %+v", mergedExcess)
		}

		// System-only affected indices clearly note .system while keeping the settings target.
		sysOnly := mkSingleNode(".opendistro-ism-config")
		if !strings.Contains(sysOnly.Fix, ".system") || !strings.Contains(sysOnly.Fix, "PUT /.opendistro-ism-config/_settings") {
			t.Fatalf("expected system-only SINGLE_NODE_REPLICA Fix to note .system and retain target, got %q", sysOnly.Fix)
		}
	})
}
