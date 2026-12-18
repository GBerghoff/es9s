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

	// 1. Parent breaker >= 92% and tripped > 0 -> SeverityCritical; fielddata tripped -> SeverityWarning;
	// in_flight_requests tripped at < 75% -> ignored.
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
	if rep.ExitCode != exitcode.Critical || len(rep.Findings) != 2 {
		t.Fatalf("expected 2 breaker findings (parent critical + fielddata warning), got exit=%d findings=%+v", rep.ExitCode, rep.Findings)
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
