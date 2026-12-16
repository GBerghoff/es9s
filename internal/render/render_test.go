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
}
