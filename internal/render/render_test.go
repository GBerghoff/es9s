package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestFormatBytesAndTruncate(t *testing.T) {
	if got := FormatBytes(0); got != "0 B" {
		t.Fatalf("FormatBytes(0) = %q", got)
	}
	if got := FormatBytes(1536); got != "1.5 KB" {
		t.Fatalf("FormatBytes(1536) = %q", got)
	}
	if got := FormatBytes(2 * 1024 * 1024 * 1024); got != "2.0 GB" {
		t.Fatalf("FormatBytes(2GiB) = %q", got)
	}
	if got := Truncate("abcdefghij", 6); got != "abc..." {
		t.Fatalf("Truncate = %q", got)
	}
	if got := Truncate("日本語テスト", 6); got != "日..." || lipgloss.Width(got) > 6 {
		t.Fatalf("CJK Truncate(6) = %q (width=%d)", got, lipgloss.Width(got))
	}
	if got := Truncate("日本語テスト", 7); got != "日本..." || lipgloss.Width(got) != 7 {
		t.Fatalf("CJK Truncate(7) = %q (width=%d)", got, lipgloss.Width(got))
	}
	if got := Truncate("🚀🔥✨🎉", 5); got != "🚀..." || lipgloss.Width(got) > 5 {
		t.Fatalf("emoji Truncate(5) = %q (width=%d)", got, lipgloss.Width(got))
	}
	if got := Truncate("日本語", 3); got != "日" || lipgloss.Width(got) > 3 {
		t.Fatalf("CJK Truncate(3) = %q (width=%d)", got, lipgloss.Width(got))
	}
	if got := Truncate("日本語", 1); got != "" {
		t.Fatalf("CJK Truncate(1) = %q, want empty", got)
	}
	if got := Truncate("abc", 0); got != "" {
		t.Fatalf("Truncate(0) = %q, want empty", got)
	}
	if got := PadRight("日本", 6); lipgloss.Width(got) != 6 || got != "日本  " {
		t.Fatalf("PadRight CJK = %q (width=%d)", got, lipgloss.Width(got))
	}
	if got := PadLeft("日本", 6); lipgloss.Width(got) != 6 || got != "  日本" {
		t.Fatalf("PadLeft CJK = %q (width=%d)", got, lipgloss.Width(got))
	}
}

func TestFlattenMappings(t *testing.T) {
	raw := map[string]any{
		"app-logs": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"timestamp": map[string]any{"type": "date"},
					"message": map[string]any{
						"type": "text",
						"fields": map[string]any{
							"keyword": map[string]any{"type": "keyword"},
						},
					},
					"http": map[string]any{
						"properties": map[string]any{
							"status": map[string]any{"type": "integer"},
						},
					},
				},
			},
		},
	}

	got := FlattenMappings(raw)
	if len(got) != 4 {
		t.Fatalf("expected 4 flattened fields, got %+v", got)
	}
	if got[0].Path != "http" || got[1].Path != "http.status" || got[2].Path != "message" || got[3].Path != "timestamp" {
		t.Fatalf("unexpected field order: %+v", got)
	}
	if len(got[2].Subfields) != 1 || got[2].Subfields[0] != "keyword:keyword" {
		t.Fatalf("unexpected subfields on message: %+v", got[2].Subfields)
	}
}

func TestFlattenMappingsMultiIndexDedup(t *testing.T) {
	raw := map[string]any{
		"logs-2026-01": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"status": map[string]any{"type": "integer"},
					"message": map[string]any{
						"type": "text",
						"fields": map[string]any{
							"keyword": map[string]any{"type": "keyword"},
						},
					},
				},
			},
		},
		"logs-2026-02": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"status": map[string]any{"type": "keyword"},
					"message": map[string]any{
						"type": "text",
						"fields": map[string]any{
							"keyword": map[string]any{"type": "keyword"},
							"raw":     map[string]any{"type": "keyword"},
						},
					},
					"service": map[string]any{"type": "keyword"},
				},
			},
		},
	}

	got := FlattenMappings(raw)
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated fields, got %+v", got)
	}
	if got[0].Path != "message" || got[0].Type != "text" {
		t.Fatalf("unexpected message mapping: %+v", got[0])
	}
	if len(got[0].Subfields) != 2 || got[0].Subfields[0] != "keyword:keyword" || got[0].Subfields[1] != "raw:keyword" {
		t.Fatalf("unexpected merged subfields: %+v", got[0].Subfields)
	}
	if got[1].Path != "service" || got[1].Type != "keyword" {
		t.Fatalf("unexpected service mapping: %+v", got[1])
	}
	if got[2].Path != "status" || got[2].Type != "integer|keyword" {
		t.Fatalf("expected status type integer|keyword, got %+v", got[2])
	}
}

func TestPruneExplain(t *testing.T) {
	if PruneExplain(nil) != nil {
		t.Fatal("expected nil for nil input")
	}

	orig := &client.AllocationExplain{
		Index:   "orders",
		Shard:   0,
		Primary: false,
		NodeAllocationDecisions: []client.NodeAllocationDecision{
			{
				NodeName:     "node-yes",
				NodeDecision: "yes",
				Deciders: []client.ExplainDecider{
					{Decider: "filter", Decision: "YES"},
					{Decider: "disk_threshold", Decision: "YES"},
				},
			},
			{
				NodeName:     "node-throttled-yes",
				NodeDecision: "yes",
				Deciders: []client.ExplainDecider{
					{Decider: "filter", Decision: "YES"},
					{Decider: "throttling", Decision: "THROTTLED", Explanation: "recovery throttled"},
				},
			},
			{
				NodeName:     "node-no",
				NodeDecision: "no",
				Deciders: []client.ExplainDecider{
					{Decider: "filter", Decision: "YES"},
					{Decider: "same_shard", Decision: "NO", Explanation: "already allocated"},
				},
			},
		},
	}

	pruned := PruneExplain(orig)
	if len(pruned.NodeAllocationDecisions) != 2 {
		t.Fatalf("expected 2 nodes after pruning, got %+v", pruned.NodeAllocationDecisions)
	}
	if pruned.NodeAllocationDecisions[0].NodeName != "node-throttled-yes" || len(pruned.NodeAllocationDecisions[0].Deciders) != 1 {
		t.Fatalf("unexpected first pruned node: %+v", pruned.NodeAllocationDecisions[0])
	}
	if pruned.NodeAllocationDecisions[1].NodeName != "node-no" || len(pruned.NodeAllocationDecisions[1].Deciders) != 1 || pruned.NodeAllocationDecisions[1].Deciders[0].Decider != "same_shard" {
		t.Fatalf("unexpected second pruned node: %+v", pruned.NodeAllocationDecisions[1])
	}
	// Original slices must remain untouched.
	if len(orig.NodeAllocationDecisions) != 3 || len(orig.NodeAllocationDecisions[2].Deciders) != 2 {
		t.Fatalf("PruneExplain mutated original explain struct: %+v", orig)
	}
}

func TestCompactSearchHits(t *testing.T) {
	if CompactSearchHits(nil) != nil {
		t.Fatal("expected nil for nil hits")
	}

	smallVec := make([]any, 32)
	for i := range smallVec {
		smallVec[i] = float64(i) * 0.1
	}
	largeFloatVec := make([]any, 64)
	for i := range largeFloatVec {
		largeFloatVec[i] = float64(i) * 0.01
	}
	largeNumVec := make([]any, 40)
	for i := range largeNumVec {
		largeNumVec[i] = json.Number("1.25")
	}
	largeMixed := make([]any, 40)
	for i := range largeMixed {
		largeMixed[i] = float64(i)
	}
	largeMixed[5] = "label"

	hits := []client.SearchHit{
		{
			Index: "vectors",
			ID:    "1",
			Source: map[string]any{
				"title":     "doc1",
				"small_vec": smallVec,
				"nested": map[string]any{
					"embedding": largeFloatVec,
				},
				"mixed": largeMixed,
			},
			Fields: map[string]any{
				"num_vec": largeNumVec,
			},
		},
	}

	compacted := CompactSearchHits(hits)
	if len(compacted) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(compacted))
	}

	gotSmall, ok := compacted[0].Source["small_vec"].([]any)
	if !ok || len(gotSmall) != 32 {
		t.Fatalf("expected 32-elem numeric slice to stay intact, got %T %v", compacted[0].Source["small_vec"], compacted[0].Source["small_vec"])
	}
	gotMixed, ok := compacted[0].Source["mixed"].([]any)
	if !ok || len(gotMixed) != 40 {
		t.Fatalf("expected mixed non-numeric slice to stay intact, got %T", compacted[0].Source["mixed"])
	}
	nested := compacted[0].Source["nested"].(map[string]any)
	if nested["embedding"] != "[<numeric_array len=64>]" {
		t.Fatalf("expected compacted nested embedding, got %v", nested["embedding"])
	}
	if compacted[0].Fields["num_vec"] != "[<numeric_array len=40>]" {
		t.Fatalf("expected compacted Fields num_vec, got %v", compacted[0].Fields["num_vec"])
	}

	// Verify original maps were not mutated.
	origNested := hits[0].Source["nested"].(map[string]any)
	if _, stillSlice := origNested["embedding"].([]any); !stillSlice {
		t.Fatalf("CompactSearchHits mutated original Source map: %v", origNested["embedding"])
	}
	if _, stillSlice := hits[0].Fields["num_vec"].([]any); !stillSlice {
		t.Fatalf("CompactSearchHits mutated original Fields map: %v", hits[0].Fields["num_vec"])
	}
}

func TestRenderFormatsAndSanitization(t *testing.T) {
	plain := ui.NewStyles(false)

	rep := &doctor.Report{
		ClusterName: "prod\x1b[31m-es",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.0",
		Status:      "yellow",
		ExitCode:    exitcode.Warning,
		Summary: doctor.ClusterSummary{
			Nodes:            1,
			DataNodes:        1,
			UnassignedShards: 1,
		},
		Findings: []doctor.Finding{
			{
				Code:        "SINGLE_NODE_REPLICA",
				Severity:    doctor.SeverityWarning,
				Title:       "Replica unassigned",
				Explanation: "1 data node",
				Fix:         "set replicas to 0",
				Indices:     []string{"app-logs"},
				ShardCount:  1,
			},
		},
	}
	docOut := DoctorText(rep, plain)
	if strings.Contains(docOut, "\x1b") {
		t.Fatalf("terminal escape leaked into DoctorText: %q", docOut)
	}
	if !strings.Contains(docOut, "prod-es") || !strings.Contains(docOut, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected DoctorText output:\n%s", docOut)
	}

	pretty := FormatJSON([]byte(`{"a":1,"b":"ok","c":true,"d":null}`), plain)
	if !json.Valid([]byte(pretty)) {
		t.Fatalf("FormatJSON produced invalid JSON: %q", pretty)
	}

	colored := FormatJSON([]byte(`{"a":1,"b":"ok"}`), ui.NewStyles(true))
	if !strings.Contains(colored, "\"a\"") || !strings.Contains(colored, "\"ok\"") {
		t.Fatalf("unexpected colored JSON output: %q", colored)
	}

	idxOut := IndicesText([]client.IndexInfo{
		{Health: "yellow", Status: "open", Index: "app-logs", Primary: 1, Replica: 1, DocsCount: 5, StoreBytes: 2048},
	}, plain)
	if !strings.Contains(idxOut, "app-logs") || !strings.Contains(idxOut, "2.0 KB") {
		t.Fatalf("unexpected IndicesText:\n%s", idxOut)
	}

	aliasOut := AliasesText([]client.AliasInfo{
		{Alias: "payments-write", Index: "payments-2026", IsWriteIndex: true, HasFilter: false},
	}, plain)
	if !strings.Contains(aliasOut, "payments-write") || !strings.Contains(aliasOut, "yes") {
		t.Fatalf("unexpected AliasesText:\n%s", aliasOut)
	}

	nodesOut := NodesText([]client.NodeInfo{
		{Name: "es-01\x1b[31m", IP: "10.0.0.1", Role: "dm", Master: true, CPUPercent: 45, Load1m: 1.2, HeapPercent: 88, RAMPercent: 75, DiskUsedPercent: 87.2, ShardCount: 12},
	}, plain)
	if strings.Contains(nodesOut, "\x1b") || !strings.Contains(nodesOut, "es-01") || !strings.Contains(nodesOut, "87.2%") {
		t.Fatalf("unexpected NodesText:\n%s", nodesOut)
	}

	tpOut := ThreadPoolsText([]client.ThreadPoolInfo{
		{NodeName: "es-01", Name: "search", Active: 3, Queue: 10, Rejected: 2, Completed: 99, Size: 8},
	}, plain)
	if !strings.Contains(tpOut, "search") || !strings.Contains(tpOut, "10") || !strings.Contains(tpOut, "2") {
		t.Fatalf("unexpected ThreadPoolsText:\n%s", tpOut)
	}

	htOut := HotThreadsText(&client.HotThreadsResult{
		Raw: "::: {es-01}\n  80% cpu",
		Sections: []client.HotThreadSection{
			{Node: "es-01", Header: "::: {es-01}", Body: "80% cpu"},
		},
	}, plain)
	if !strings.Contains(htOut, "es-01") || !strings.Contains(htOut, "80% cpu") {
		t.Fatalf("unexpected HotThreadsText:\n%s", htOut)
	}

	shardsOut := ShardsText([]client.ShardInfo{
		{Index: "app-logs\x1b[31m\nfake", Shard: 0, Primary: true, PriRep: "p", State: "STARTED", Docs: 10, StoreBytes: 4096, Node: "es-01"},
		{Index: "app-logs", Shard: 0, Primary: false, PriRep: "r", State: "UNASSIGNED", UnassignedReason: "INDEX_CREATED"},
	}, plain)
	if strings.Contains(shardsOut, "\x1b") || strings.Contains(shardsOut, "app-logs\nfake") {
		t.Fatalf("sanitization failed in ShardsText:\n%q", shardsOut)
	}
	if !strings.Contains(shardsOut, "STARTED") || !strings.Contains(shardsOut, "INDEX_CREATED") {
		t.Fatalf("unexpected ShardsText:\n%s", shardsOut)
	}

	tasksOut := TasksText([]client.TaskInfo{
		{Node: "es-01", Action: "indices:data/read/search\x1b[31m", Type: "transport", RunningTime: "1.5s", TaskID: "es-01:42", Description: "indices[logs]\tquery"},
	}, plain)
	if strings.Contains(tasksOut, "\x1b") || strings.Contains(tasksOut, "\t") || !strings.Contains(tasksOut, "es-01:42") {
		t.Fatalf("unexpected TasksText:\n%q", tasksOut)
	}
}

func TestShortRenderers(t *testing.T) {
	plain := ui.NewStyles(false)

	rep := &doctor.Report{
		ClusterName: "prod\x1b[31m-es\nline",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.0",
		Status:      "yellow",
		ExitCode:    exitcode.Warning,
		Summary:     doctor.ClusterSummary{Nodes: 3, DataNodes: 2, ActiveShards: 10, ActivePrimaryShards: 5, UnassignedShards: 1, MaxHeapPercent: 62, MaxDiskUsedPercent: 71.4},
		Findings: []doctor.Finding{
			{Code: "SINGLE_NODE_REPLICA", Severity: doctor.SeverityWarning, Title: "Replica unassigned", Fix: "es9s req PUT /idx/_settings"},
		},
	}
	docShort := DoctorShort(rep, plain)
	if strings.Contains(docShort, "\x1b") || strings.Contains(docShort, "-es\nline") || !strings.Contains(docShort, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected DoctorShort:\n%s", docShort)
	}

	expShort := ExplainShort(&ExplainResult{
		Flavor: client.FlavorElasticsearch,
		Raw: &client.AllocationExplain{
			Index: "orders", Shard: 0, Primary: false, CurrentState: "unassigned", CanAllocate: "no",
			UnassignedInfo: &client.UnassignedInfo{Reason: "INDEX_CREATED"},
			NodeAllocationDecisions: []client.NodeAllocationDecision{
				{NodeName: "n1", NodeDecision: "no"},
			},
		},
		Diagnosis: &doctor.Finding{Code: "SINGLE_NODE_REPLICA", Title: "Replica unassigned", Fix: "set replicas to 0"},
	}, plain)
	if !strings.Contains(expShort, "orders[0]") || !strings.Contains(expShort, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected ExplainShort:\n%s", expShort)
	}
	if !strings.Contains(ExplainShort(nil, plain), "no unassigned shards") {
		t.Fatal("expected nil ExplainShort to note no unassigned shards")
	}

	inspShort := InspectShort(&InspectResult{
		Index:      "logs",
		Summary:    &client.IndexInfo{Health: "green", Status: "open", Primary: 1, Replica: 1, DocsCount: 42, StoreBytes: 2048},
		Mappings:   []FieldMapping{{Path: "status", Type: "integer"}},
		Settings:   map[string]any{"logs": map[string]any{}},
		SampleDocs: []client.SearchHit{{ID: "1"}},
		TotalHits:  42,
	}, plain)
	if !strings.Contains(inspShort, "logs") || !strings.Contains(inspShort, "status:integer") {
		t.Fatalf("unexpected InspectShort:\n%s", inspShort)
	}

	vec := make([]any, 64)
	for i := range vec {
		vec[i] = float64(i)
	}
	rawHits := []client.SearchHit{
		{Index: "vectors", ID: "d1", Source: map[string]any{"msg": "hello\x1b[31m", "emb": vec}},
	}
	srShort := SearchShort(&client.SearchResponse{
		TotalHits: 1,
		TotalRel:  "eq",
		Took:      5,
		Hits:      CompactSearchHits(rawHits),
	}, plain)
	if strings.Contains(srShort, "\x1b") || !strings.Contains(srShort, "[<numeric_array len=64>]") {
		t.Fatalf("unexpected SearchShort:\n%s", srShort)
	}
	srRawShort := SearchShort(&client.SearchResponse{
		TotalHits: 1,
		TotalRel:  "eq",
		Took:      5,
		Hits:      rawHits,
	}, plain)
	if strings.Contains(srRawShort, "[<numeric_array len=64>]") || !strings.Contains(srRawShort, `"emb":[0,1,2`) {
		t.Fatalf("expected SearchShort to preserve uncompacted raw hits, got:\n%s", srRawShort)
	}

	if out := IndicesShort([]client.IndexInfo{{Health: "yellow", Index: "idx-1", Primary: 1, Replica: 1, DocsCount: 10, StoreBytes: 1024}}, plain); !strings.Contains(out, "yellow=1") {
		t.Fatalf("unexpected IndicesShort:\n%s", out)
	}
	if out := ShardsShort([]client.ShardInfo{{Index: "idx-1", Shard: 0, Primary: true, State: "UNASSIGNED", UnassignedReason: "INDEX_CREATED"}}, plain); !strings.Contains(out, "unassigned=1") {
		t.Fatalf("unexpected ShardsShort:\n%s", out)
	}
	if out := NodesShort([]client.NodeInfo{{Name: "n1", Role: "dm", Master: true, HeapPercent: 50, DiskUsedPercent: 40.5, ShardCount: 3}}, plain); !strings.Contains(out, "max_heap=50%") {
		t.Fatalf("unexpected NodesShort:\n%s", out)
	}
	if out := ThreadPoolsShort([]client.ThreadPoolInfo{{NodeName: "n1", Name: "search", Active: 1, Queue: 2, Rejected: 3, Size: 8}}, plain); !strings.Contains(out, "rejected=3") {
		t.Fatalf("unexpected ThreadPoolsShort:\n%s", out)
	}
	if out := HotThreadsShort(&client.HotThreadsResult{Raw: "::: {n1}\n 50% cpu", Sections: []client.HotThreadSection{{Node: "n1", Header: "::: {n1}", Body: "50% cpu"}}}, plain); !strings.Contains(out, "n1") {
		t.Fatalf("unexpected HotThreadsShort:\n%s", out)
	}
	if out := AliasesShort([]client.AliasInfo{{Alias: "logs-w", Index: "logs-1", IsWriteIndex: true}}, plain); !strings.Contains(out, "1 write-index") {
		t.Fatalf("unexpected AliasesShort:\n%s", out)
	}
	if out := TasksShort([]client.TaskInfo{{Node: "n1", Action: "search", RunningTime: "2s", TaskID: "n1:5"}}, plain); !strings.Contains(out, "n1:5") {
		t.Fatalf("unexpected TasksShort:\n%s", out)
	}
	if out := RawShort(&client.RawResponse{Method: "GET", Path: "/_cluster/health", StatusCode: http.StatusOK, DurationMs: 7, Body: []byte(`{"status":"green"}`)}, plain); !strings.Contains(out, "HTTP 200") || !strings.Contains(out, `{"status":"green"}`) {
		t.Fatalf("unexpected RawShort:\n%s", out)
	}

	// Regression checks for UX fixes: untruncated fixes, task units, alias priority, shard warnings.
	multiRep := &doctor.Report{
		ClusterName: "es-local",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.0",
		Status:      "red",
		ExitCode:    exitcode.Critical,
		Findings: []doctor.Finding{
			{Code: "ROUTING_OR_TIER_MISMATCH", Severity: doctor.SeverityCritical, Title: "Routing mismatch", Fix: `es9s req PUT /fulfillment-events/_settings --allow-write -d '{"index":{"routing":{"allocation":{"require":{"rack":null}}}}}'`},
			{Code: "SINGLE_NODE_REPLICA", Severity: doctor.SeverityWarning, Title: "Replica unassigned", Fix: `es9s req PUT /catalog-v1,catalog-v2/_settings --allow-write -d '{"index":{"number_of_replicas":0}}'`},
		},
	}
	multiShort := DoctorShort(multiRep, plain)
	if !strings.Contains(multiShort, "--allow-write -d '{\"index\":{\"number_of_replicas\":0}}'") || !strings.Contains(multiShort, `"rack":null`) {
		t.Fatalf("expected untruncated multi-finding fixes in DoctorShort:\n%s", multiShort)
	}

	microTasks := []client.TaskInfo{{Node: "n1", Action: "cluster:monitor/tasks/lists", Type: "transport", RunningTime: "174.8micros", TaskID: "1FB7OpUHQfyLYdCe61oD6g:123"}}
	if out := TasksText(microTasks, plain); !strings.Contains(out, "174.8micros") {
		t.Fatalf("TasksText truncated RunningTime unit:\n%s", out)
	}
	if out := TasksShort(microTasks, plain); !strings.Contains(out, "174.8micros") {
		t.Fatalf("TasksShort truncated RunningTime unit:\n%s", out)
	}

	aliasList := []client.AliasInfo{
		{Alias: "a1", Index: "idx1"},
		{Alias: "a2", Index: "idx2"},
		{Alias: "a3", Index: "idx3"},
		{Alias: "a4", Index: "idx4"},
		{Alias: "payments-write", Index: "payments-2", IsWriteIndex: true, HasFilter: true},
	}
	if out := AliasesShort(aliasList, plain); !strings.Contains(out, "payments-write") || !strings.Contains(out, "[filter]") {
		t.Fatalf("AliasesShort buried write-index alias:\n%s", out)
	}

	partialSearch := SearchText(&client.SearchResponse{
		TotalHits: 1, TotalRel: "eq", Took: 2,
		ShardTotal: 5, ShardFailed: 1,
		Shards:       &client.SearchShards{Total: 5, Successful: 4, Failed: 1, Failures: []client.SearchShardFailure{{Index: "fulfillment-events", Shard: 0, Reason: "no_shard_available"}}},
		Aggregations: map[string]any{"buckets": []any{1}},
	}, plain)
	if !strings.Contains(partialSearch, "partial results: 1 of 5 shard(s) failed") || !strings.Contains(partialSearch, "AGGREGATIONS") {
		t.Fatalf("expected shard failure warning and AGGREGATIONS in SearchText:\n%s", partialSearch)
	}
}

func TestTabularResultESQLAndPPL(t *testing.T) {
	plain := ui.NewStyles(false)

	vec := make([]string, 64)
	for i := range vec {
		vec[i] = fmt.Sprintf("0.%02d", i+1)
	}
	esqlPayload := []byte(`{
		"took": 4,
		"columns": [
			{"name": "service", "type": "keyword"},
			{"name": "errors", "type": "long"},
			{"name": "trace_id", "type": "long"},
			{"name": "embedding", "type": "double"}
		],
		"values": [
			["checkout\u001b[31m", 42, 9007199254740993, [` + strings.Join(vec, ",") + `]],
			["billing service", 7, 9007199254740995, null]
		]
	}`)

	res, err := ParseTabularResult("esql", esqlPayload, true, 0)
	if err != nil {
		t.Fatalf("ParseTabularResult(esql) error: %v", err)
	}
	if res.Dialect != "esql" || res.Took == nil || *res.Took != 4 || res.RowCount != 2 || res.Truncated {
		t.Fatalf("unexpected TabularResult metadata: %+v", res)
	}
	if res.Rows[0][3] != "[<numeric_array len=64>]" {
		t.Fatalf("expected vector cell compaction, got %v", res.Rows[0][3])
	}

	var jsonBuf bytes.Buffer
	if err := WriteJSON(&jsonBuf, res); err != nil {
		t.Fatalf("WriteJSON(TabularResult) error: %v", err)
	}
	jsonOut := jsonBuf.String()
	if !strings.Contains(jsonOut, "9007199254740993") || !strings.Contains(jsonOut, "[<numeric_array len=64>]") {
		t.Fatalf("expected 64-bit integer precision and compacted vector in JSON:\n%s", jsonOut)
	}

	rawRes, err := ParseTabularResult("esql", esqlPayload, false, 1)
	if err != nil {
		t.Fatalf("ParseTabularResult(raw, maxRows=1) error: %v", err)
	}
	if rawRes.RowCount != 1 || !rawRes.Truncated || rawRes.TotalRows != 2 {
		t.Fatalf("expected maxRows=1 truncation metadata, got %+v", rawRes)
	}
	if arr, ok := rawRes.Rows[0][3].([]any); !ok || len(arr) != 64 {
		t.Fatalf("expected raw 64-elem vector slice, got %T", rawRes.Rows[0][3])
	}

	textOut := TabularText(res, plain)
	if strings.Contains(textOut, "\x1b") {
		t.Fatalf("terminal escape leaked into TabularText:\n%q", textOut)
	}
	for _, want := range []string{"esql · 2 rows (took 4ms)", "SERVICE", "ERRORS", "keyword", "long", "9007199254740993", "[<numeric_array len=64>]"} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("TabularText missing %q:\n%s", want, textOut)
		}
	}

	shortOut := TabularShort(res, plain)
	if strings.Contains(shortOut, "\x1b") {
		t.Fatalf("terminal escape leaked into TabularShort:\n%q", shortOut)
	}
	for _, want := range []string{"esql: 2 rows cols=[service, errors, trace_id, embedding] took=4ms", `service="billing service"`, "9007199254740993"} {
		if !strings.Contains(shortOut, want) {
			t.Fatalf("TabularShort missing %q:\n%s", want, shortOut)
		}
	}

	// OpenSearch PPL schema + datarows with >10 rows exercises +N more row(s) in TabularShort.
	var datarows []string
	for i := 1; i <= 12; i++ {
		datarows = append(datarows, fmt.Sprintf(`["svc-%d", %d]`, i, i*10))
	}
	pplPayload := []byte(`{"schema":[{"name":"service","type":"string"},{"name":"cnt","type":"bigint"}],"datarows":[` + strings.Join(datarows, ",") + `],"total":12,"size":12}`)
	pplRes, err := ParseTabularResult("ppl", pplPayload, true, 0)
	if err != nil {
		t.Fatalf("ParseTabularResult(ppl) error: %v", err)
	}
	if pplRes.Took != nil || pplRes.RowCount != 12 {
		t.Fatalf("unexpected PPL result: %+v", pplRes)
	}
	pplShort := TabularShort(pplRes, plain)
	if !strings.Contains(pplShort, "ppl: 12 rows cols=[service, cnt]") || !strings.Contains(pplShort, "+2 more row(s)") {
		t.Fatalf("unexpected PPL TabularShort:\n%s", pplShort)
	}

	if _, err := ParseTabularResult("ppl", []byte(`{"error":{"reason":"Invalid PPL query","details":"syntax error"}}`), true, 0); err == nil || !strings.Contains(err.Error(), "Invalid PPL query") {
		t.Fatalf("expected inline error extraction, got %v", err)
	}
}

func TestCompactJSONBytesInt64AndVectorCompaction(t *testing.T) {
	vec := make([]string, 64)
	for i := range vec {
		vec[i] = fmt.Sprintf("0.%03d", i+1)
	}
	raw := []byte(`{"id":9007199254740993,"nested":{"vec":[` + strings.Join(vec, ",") + `],"keep":[1,2,3]}}`)
	compacted := CompactJSONBytes(raw)
	if !json.Valid(compacted) {
		t.Fatalf("CompactJSONBytes emitted invalid JSON:\n%s", string(compacted))
	}
	got := string(compacted)
	if !strings.Contains(got, "\n  ") || !strings.Contains(got, "9007199254740993") || !strings.Contains(got, `"[<numeric_array len=64>]"`) || strings.Contains(got, "0.064") {
		t.Fatalf("unexpected CompactJSONBytes output:\n%s", got)
	}

	minified := CompactJSONBytesMinified(raw)
	if !json.Valid(minified) {
		t.Fatalf("CompactJSONBytesMinified emitted invalid JSON:\n%s", string(minified))
	}
	minStr := string(minified)
	if strings.Contains(minStr, "\n") || !strings.Contains(minStr, "9007199254740993") || !strings.Contains(minStr, `"[<numeric_array len=64>]"`) || strings.Contains(minStr, "0.064") {
		t.Fatalf("unexpected CompactJSONBytesMinified output:\n%s", minStr)
	}

	nonJSON := []byte("123 plain text response")
	if out := CompactJSONBytes(nonJSON); string(out) != string(nonJSON) {
		t.Fatalf("expected non-JSON bytes unchanged, got %q", string(out))
	}
	if out := CompactJSONBytesMinified(nonJSON); string(out) != string(nonJSON) {
		t.Fatalf("expected non-JSON bytes unchanged in minified helper, got %q", string(out))
	}
}

func TestFlattenMappingsSanitizationVectorMetaAndParity(t *testing.T) {
	raw := map[string]any{
		"es7-and-modern": map[string]any{
			"mappings": map[string]any{
				"_doc": map[string]any{
					"runtime": map[string]any{
						"rt_field\x1b]52;c;pwn\x07": map[string]any{"type": "keyword\x1b[31m"},
					},
					"properties": map[string]any{
						"sem": map[string]any{
							"type":         "semantic_text",
							"inference_id": ".elser-2\x1b]0;title\x07",
						},
						"const_env": map[string]any{
							"type":  "constant_keyword",
							"value": "prod\x1b[32m",
						},
						"dvec": map[string]any{
							"type":          "dense_vector",
							"dims":          768,
							"element_type":  "byte",
							"index":         false,
							"similarity":    "cosine",
							"index_options": map[string]any{"type": "int8_hnsw"},
						},
						"kvec": map[string]any{
							"type":              "knn_vector",
							"dims":              512,
							"data_type":         "float",
							"compression_level": "16x",
							"mode":              "on_disk",
							"method": map[string]any{
								"engine":     "faiss",
								"name":       "hnsw",
								"space_type": "l2",
							},
						},
						"alias_f": map[string]any{
							"type": "alias",
							"path": "sem\x1b[1m",
						},
					},
				},
			},
		},
	}

	rFlat := FlattenMappings(raw)
	dFlat := diff.FlattenMappings(raw)
	if len(rFlat) != 6 || len(dFlat) != 6 {
		t.Fatalf("expected 6 fields in both render and diff, got render=%d diff=%d", len(rFlat), len(dFlat))
	}
	for i := range rFlat {
		for _, s := range append([]string{rFlat[i].Path, rFlat[i].Type, rFlat[i].NestedParent, rFlat[i].Meta}, rFlat[i].Subfields...) {
			if strings.ContainsAny(s, "\x1b\x07") {
				t.Fatalf("terminal escape leaked in render.FieldMapping: %+v", rFlat[i])
			}
		}
		if rFlat[i].Path != dFlat[i].Path || rFlat[i].Type != dFlat[i].Type || rFlat[i].Meta != dFlat[i].Meta || rFlat[i].NestedParent != dFlat[i].NestedParent {
			t.Fatalf("render vs diff parity mismatch at %d: render=%+v diff=%+v", i, rFlat[i], dFlat[i])
		}
	}
}

func TestNodesTextAndShortDataRoleDiskFiltering(t *testing.T) {
	colored := ui.NewStyles(true)
	plain := ui.NewStyles(false)

	nodes := []client.NodeInfo{
		{Name: "coord-01", IP: "10.0.0.1", Role: "-", HeapPercent: 50, DiskUsedPercent: 96.5, ShardCount: 0},
		{Name: "master-01", IP: "10.0.0.2", Role: "master", Master: true, HeapPercent: 45, DiskUsedPercent: 92.0, ShardCount: 0},
		{Name: "data-01", IP: "10.0.0.3", Role: "data_hot", HeapPercent: 60, DiskUsedPercent: 44.5, ShardCount: 18},
	}

	txt := NodesText(nodes, colored)
	for _, line := range strings.Split(txt, "\n") {
		if strings.Contains(line, "coord-01") && strings.Contains(line, "\x1b[") {
			t.Fatalf("coordinating-only node '-' should not have colored disk alert: %q", line)
		}
		if strings.Contains(line, "master-01") && strings.Contains(line, "\x1b[") {
			t.Fatalf("dedicated master node should not have colored disk alert: %q", line)
		}
	}

	shortOut := NodesShort(nodes, plain)
	if !strings.Contains(shortOut, "max_disk=44.5%") {
		t.Fatalf("expected NodesShort max_disk to reflect data node (44.5%%), got:\n%s", shortOut)
	}

	onlyNonData := NodesShort(nodes[:2], plain)
	if !strings.Contains(onlyNonData, "max_disk=96.5%") {
		t.Fatalf("expected fallback max_disk when 0 data nodes exist, got:\n%s", onlyNonData)
	}
}

func TestTabularEmbeddedErrorsAndPartialResults(t *testing.T) {
	plain := ui.NewStyles(false)

	// HTTP 200 OpenSearch PPL embedded status >= 400 or error object must fail with preserved status & exitcode.
	_, err404 := ParseTabularResult("ppl", []byte(`{"status":404,"schema":[],"error":{"type":"IndexNotFoundException","reason":"no such index [logs]"}}`), true, 0)
	if err404 == nil || exitcode.CodeOf(err404) != exitcode.BadRequest || !strings.Contains(err404.Error(), "404") || !strings.Contains(err404.Error(), "no such index") {
		t.Fatalf("expected BadRequest preserving 404 status, got code=%d err=%v", exitcode.CodeOf(err404), err404)
	}

	_, err403 := ParseTabularResult("ppl", []byte(`{"status":403,"error":{"reason":"unauthorized"}}`), true, 0)
	if err403 == nil || exitcode.CodeOf(err403) != exitcode.Auth || !strings.Contains(err403.Error(), "403") {
		t.Fatalf("expected Auth exitcode preserving 403 status, got code=%d err=%v", exitcode.CodeOf(err403), err403)
	}

	_, err503 := ParseTabularResult("ppl", []byte(`{"status":503}`), true, 0)
	if err503 == nil || exitcode.CodeOf(err503) != exitcode.Critical || !strings.Contains(err503.Error(), "503") {
		t.Fatalf("expected Critical exitcode preserving 503 status, got code=%d err=%v", exitcode.CodeOf(err503), err503)
	}

	// ES|QL is_partial: true and _shards.failed > 0 must set IsPartial and surface [PARTIAL].
	for _, raw := range [][]byte{
		[]byte(`{"took":3,"is_partial":true,"columns":[{"name":"svc","type":"keyword"}],"values":[["api"]]}`),
		[]byte(`{"took":3,"_shards":{"total":5,"failed":1},"columns":[{"name":"svc","type":"keyword"}],"values":[["api"]]}`),
	} {
		res, err := ParseTabularResult("esql", raw, true, 0)
		if err != nil {
			t.Fatalf("ParseTabularResult partial failed: %v", err)
		}
		if !res.IsPartial {
			t.Fatalf("expected IsPartial=true for %s", string(raw))
		}
		var jb bytes.Buffer
		if err := WriteJSON(&jb, res); err != nil || !strings.Contains(jb.String(), `"is_partial": true`) {
			t.Fatalf("expected is_partial in JSON output: %s", jb.String())
		}
		if txt := TabularText(res, plain); !strings.Contains(txt, "[PARTIAL]") {
			t.Fatalf("TabularText missing [PARTIAL]:\n%s", txt)
		}
		if sh := TabularShort(res, plain); !strings.Contains(sh, "[PARTIAL]") {
			t.Fatalf("TabularShort missing [PARTIAL]:\n%s", sh)
		}
	}
}

func TestInspectShortFieldPriorityAndSampleDocPreviews(t *testing.T) {
	plain := ui.NewStyles(false)

	mappings := []FieldMapping{
		{Path: "citations", Type: "nested"},
		{Path: "citations.a", Type: "keyword"},
		{Path: "citations.b", Type: "keyword"},
		{Path: "citations.c", Type: "keyword"},
		{Path: "citations.d", Type: "keyword"},
		{Path: "embedding", Type: "dense_vector[768]"},
		{Path: "service", Type: "keyword"},
		{Path: "status", Type: "integer"},
	}

	docs := make([]client.SearchHit, 0, 6)
	for i := 1; i <= 6; i++ {
		docs = append(docs, client.SearchHit{
			Index:  "rag-docs",
			ID:     fmt.Sprintf("doc-%d", i),
			Source: map[string]any{"service": "checkout", "seq": i},
		})
	}

	out := InspectShort(&InspectResult{
		Index:      "rag-docs",
		Mappings:   mappings,
		SampleDocs: docs,
		TotalHits:  100,
	}, plain)

	for _, want := range []string{
		"fields:  8 (embedding:dense_vector[768], service:keyword, status:integer, citations:nested, +4 more)",
		"samples: 6 of 100 hit(s)",
		`  [1] doc-1 {"seq":1,"service":"checkout"}`,
		`  [5] doc-5 {"seq":5,"service":"checkout"}`,
		"more:    +1 more sample(s)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("InspectShort missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[6] doc-6") {
		t.Fatalf("expected InspectShort sample previews capped at 5, got:\n%s", out)
	}
}

func TestUXPolishRenderers(t *testing.T) {
	plain := ui.NewStyles(false)
	colored := ui.NewStyles(true)

	// 1. InspectText never truncates deep ECS/Kubernetes field paths and displays MatchedIndices > 1.
	deepPath := "kubernetes.pod.annotations.sidecar_istio_io/proxyCPU_limits_override_value"
	inspRes := &InspectResult{
		Index:          "logs-*",
		MatchedIndices: 4,
		Mappings: []FieldMapping{
			{Path: "status", Type: "integer"},
			{Path: deepPath, Type: "keyword"},
		},
	}
	inspTxt := InspectText(inspRes, plain)
	if !strings.Contains(inspTxt, "logs-* (4 indices)") {
		t.Fatalf("InspectText missing matched indices count:\n%s", inspTxt)
	}
	if !strings.Contains(inspTxt, deepPath+"  keyword") {
		t.Fatalf("InspectText truncated or misaligned deep field path:\n%s", inspTxt)
	}

	inspShort := InspectShort(inspRes, plain)
	if !strings.Contains(inspShort, "index:   logs-* (4 indices)") {
		t.Fatalf("InspectShort missing matched indices count:\n%s", inspShort)
	}

	// 2. InspectShort omits fields: when mappings were not fetched, and prints fields: 0 when fetched empty.
	settingsOnlyShort := InspectShort(&InspectResult{
		Index:    "logs-app",
		Settings: map[string]any{"logs-app": map[string]any{}},
	}, plain)
	if strings.Contains(settingsOnlyShort, "fields:") {
		t.Fatalf("expected settings-only InspectShort to omit fields:, got:\n%s", settingsOnlyShort)
	}
	emptyMappingsShort := InspectShort(&InspectResult{
		Index:    "empty-idx",
		Mappings: []FieldMapping{},
	}, plain)
	if !strings.Contains(emptyMappingsShort, "fields:  0") {
		t.Fatalf("expected empty mappings InspectShort to show fields:  0, got:\n%s", emptyMappingsShort)
	}

	// 3. IndicesText and ShardsText use TruncateMiddle to preserve rollover suffixes.
	longRolloverIdx := "logs-kubernetes-container-production-us-east-1-cluster-alpha-000142"
	idxTxt := IndicesText([]client.IndexInfo{{Health: "green", Status: "open", Index: longRolloverIdx, Primary: 1}}, plain)
	if !strings.Contains(idxTxt, "000142") {
		t.Fatalf("IndicesText lost rollover suffix -000142:\n%s", idxTxt)
	}

	longReason := "NODE_LEFT [node-data-hot-us-east-1a-04 disconnected after transport timeout]"
	shardsPlain := ShardsText([]client.ShardInfo{{Index: longRolloverIdx, Shard: 0, State: "UNASSIGNED", UnassignedReason: longReason}}, plain)
	if !strings.Contains(shardsPlain, "000142") || !strings.Contains(shardsPlain, longReason) {
		t.Fatalf("ShardsText plain should preserve rollover suffix and full reason:\n%s", shardsPlain)
	}
	shardsColored := ShardsText([]client.ShardInfo{{Index: "idx", Shard: 0, State: "UNASSIGNED", UnassignedReason: longReason}}, colored)
	if strings.Contains(shardsColored, "transport timeout]") {
		t.Fatalf("ShardsText colored should truncate overlong reason:\n%s", shardsColored)
	}

	// 4. TasksText preserves full Description when !st.Color.
	longDesc := "indices[logs-2026-01,logs-2026-02], types[], search_type[QUERY_THEN_FETCH], source[{\"size\":100}]"
	tasksPlain := TasksText([]client.TaskInfo{{Node: "n1", Action: "search", Type: "transport", RunningTime: "2s", TaskID: "n1:1", Description: longDesc}}, plain)
	if !strings.Contains(tasksPlain, longDesc) {
		t.Fatalf("TasksText plain should not truncate Description:\n%s", tasksPlain)
	}

	// 5. NodesText widens IP column dynamically for IPv6 addresses.
	ipv6 := "2001:0db8:85a3:0000:0000:8a2e:0370:7334"
	nodesTxt := NodesText([]client.NodeInfo{{Name: "es-v6", IP: ipv6, Role: "d", HeapPercent: 50, DiskUsedPercent: 40}}, plain)
	if !strings.Contains(nodesTxt, ipv6) {
		t.Fatalf("NodesText truncated IPv6 address:\n%s", nodesTxt)
	}

	// 6. DoctorText distinguishes diagnostic warnings with 0 findings from clean green report.
	warnOnlyDoc := DoctorText(&doctor.Report{
		ClusterName: "rbac-es",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.0",
		Status:      "green",
		Warnings:    []string{"GET /_ilm/explain: HTTP 403", "GET /_cat/shards: HTTP 403"},
	}, plain)
	if !strings.Contains(warnOnlyDoc, "No findings (2 diagnostic warning(s)).") || strings.Contains(warnOnlyDoc, "No issues found.") {
		t.Fatalf("unexpected DoctorText with warnings and 0 findings:\n%s", warnOnlyDoc)
	}

	// 7. SearchText prints score=%.3f when Score != nil, and SearchShort summarizes aggregations.
	score := 1.4286
	searchTxt := SearchText(&client.SearchResponse{
		TotalHits: 1,
		TotalRel:  "eq",
		Took:      3,
		Hits:      []client.SearchHit{{Index: "docs", ID: "42", Score: &score, Source: map[string]any{"ok": true}}},
	}, plain)
	if !strings.Contains(searchTxt, "[1] docs / 42  score=1.429") {
		t.Fatalf("SearchText missing formatted hit score:\n%s", searchTxt)
	}

	aggShort := SearchShort(&client.SearchResponse{
		TotalHits: 64,
		TotalRel:  "eq",
		Took:      4,
		Aggregations: map[string]any{
			"avg_latency": map[string]any{"value": 18.5},
			"by_service": map[string]any{
				"buckets": []any{
					map[string]any{"key": "checkout", "doc_count": 42, "p95": map[string]any{"value": 91.2}},
					map[string]any{"key": "billing", "doc_count": 22},
				},
			},
			"p_lat": map[string]any{
				"values": map[string]any{"95.0": 88.1, "50.0": 12.3},
			},
		},
	}, plain)
	for _, want := range []string{
		"aggs:    3 aggregation(s)",
		"  avg_latency: 18.5",
		"  by_service: checkout=42(p95=91.2), billing=22",
		"  p_lat: 50.0=12.3, 95.0=88.1",
	} {
		if !strings.Contains(aggShort, want) {
			t.Fatalf("SearchShort agg summary missing %q:\n%s", want, aggShort)
		}
	}
}

func TestStreamingVectorCompactionEdgeCases(t *testing.T) {
	vec32 := make([]string, 32)
	for i := range vec32 {
		vec32[i] = fmt.Sprintf("%d", i)
	}
	vec33 := make([]string, 33)
	for i := range vec33 {
		vec33[i] = fmt.Sprintf("-1.%03de+2", i)
	}
	mixed35 := make([]string, 35)
	for i := range mixed35 {
		mixed35[i] = fmt.Sprintf("%d", i)
	}
	mixed35[34] = `"tail"`

	raw := []byte(`{
		"exact_32": [` + strings.Join(vec32, ",") + `],
		"compact_33": [` + strings.Join(vec33, ",") + `],
		"mixed_35": [` + strings.Join(mixed35, ",") + `],
		"nested_vecs": [[` + strings.Join(vec33, ",") + `], []],
		"empty_obj": {},
		"flags": [true, false, null],
		"bidi": "safe\u202e` + "\x7f" + `"
	}`)

	pretty := CompactJSONBytes(raw)
	if !json.Valid(pretty) {
		t.Fatalf("CompactJSONBytes emitted invalid JSON:\n%s", string(pretty))
	}
	s := string(pretty)
	if !strings.Contains(s, `"[<numeric_array len=33>]"`) {
		t.Fatalf("expected 33-element numeric array compacted:\n%s", s)
	}
	if !strings.Contains(s, `"tail"`) || strings.Contains(s, `len=35`) {
		t.Fatalf("expected mixed 35-element array preserved intact:\n%s", s)
	}
	if strings.Contains(s, `len=32`) {
		t.Fatalf("expected 32-element numeric array preserved intact:\n%s", s)
	}
	if strings.ContainsRune(s, '\x7f') {
		t.Fatalf("expected DEL control character escaped:\n%q", s)
	}

	minified := CompactJSONBytesMinified(raw)
	if !json.Valid(minified) || strings.Contains(string(minified), "\n") || !strings.Contains(string(minified), `"[<numeric_array len=33>]"`) {
		t.Fatalf("unexpected minified streaming output:\n%s", string(minified))
	}

	// Trailing garbage or broken syntax inside long array must fall back to raw unchanged.
	for _, invalid := range [][]byte{
		[]byte(`{"v":[` + strings.Join(vec33, ",") + `]} trailing`),
		[]byte(`{"v":[` + strings.Join(vec33, ",") + `, 1.2.3]}`),
		[]byte(`{"v":[` + strings.Join(vec33, ",") + `, 01]}`),
	} {
		if got := CompactJSONBytes(invalid); !bytes.Equal(got, invalid) {
			t.Fatalf("expected invalid JSON fallback to raw, got %q", string(got))
		}
	}

	// Verify NO_COLOR DoctorText / DoctorShort contain zero Unicode status glyphs.
	plain := ui.NewStyles(false)
	for _, status := range []string{"green", "yellow", "red"} {
		rep := &doctor.Report{ClusterName: "es", Flavor: client.FlavorElasticsearch, Version: "8.17.0", Status: status}
		if strings.ContainsAny(DoctorText(rep, plain), "●▲✖✓") {
			t.Fatalf("NO_COLOR DoctorText(%s) leaked Unicode status glyph", status)
		}
		if strings.ContainsAny(DoctorShort(rep, plain), "●▲✖✓") {
			t.Fatalf("NO_COLOR DoctorShort(%s) leaked Unicode status glyph", status)
		}
	}
}

func buildMultiMBVectorSearchPayload(numHits, dims int) []byte {
	var b bytes.Buffer
	b.Grow(numHits * dims * 9)
	b.WriteString(`{"took":12,"hits":{"total":{"value":`)
	fmt.Fprintf(&b, "%d", numHits)
	b.WriteString(`,"relation":"eq"},"hits":[`)
	for h := 0; h < numHits; h++ {
		if h > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"_index":"rag-docs","_id":"doc-%04d","_score":9.875,"_source":{"title":"doc %d","embedding":[`, h, h)
		for d := 0; d < dims; d++ {
			if d > 0 {
				b.WriteByte(',')
			}
			b.WriteString("0.123456")
		}
		b.WriteString(`]}}`)
	}
	b.WriteString(`]}}`)
	return b.Bytes()
}

func BenchmarkCompactJSONBytesMultiMBVectors(b *testing.B) {
	payload := buildMultiMBVectorSearchPayload(150, 1536) // ~2.1 MiB vector JSON
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := CompactJSONBytes(payload)
		if len(out) == 0 {
			b.Fatal("empty compacted output")
		}
	}
}
