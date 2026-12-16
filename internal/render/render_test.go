package render

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GBerghoff/es9s/internal/client"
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
}
