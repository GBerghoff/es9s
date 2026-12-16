package demo

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func TestDemoClusterLifecycleAndQueries(t *testing.T) {
	srv, err := Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start demo failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx := context.Background()
	roClient, err := client.New(config.Resolved{URL: srv.URL(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	// Verify doctor initially reports YELLOW with disk/heap warnings and allocation findings.
	rep, err := doctor.Diagnose(ctx, roClient)
	if err != nil {
		t.Fatalf("Diagnose failed: %v", err)
	}
	if rep.Flavor != client.FlavorElasticsearch || rep.Status != "yellow" || rep.ExitCode != exitcode.Warning {
		t.Fatalf("unexpected initial doctor report: flavor=%s status=%s exit=%d", rep.Flavor, rep.Status, rep.ExitCode)
	}
	foundCodes := map[string]bool{}
	for _, f := range rep.Findings {
		foundCodes[f.Code] = true
	}
	for _, want := range []string{"DISK_LOW_WATERMARK", "JVM_HEAP_HIGH", "DISK_WATERMARK_ALLOCATION", "EXCESS_REPLICAS"} {
		if !foundCodes[want] {
			t.Fatalf("expected finding %s, got %+v", want, rep.Findings)
		}
	}

	// Verify 60+ documents across indices.
	indices, err := roClient.CatIndices(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var totalDocs int64
	for _, idx := range indices {
		totalDocs += idx.DocsCount
	}
	if totalDocs < 60 {
		t.Fatalf("expected >= 60 docs in demo cluster, got %d", totalDocs)
	}

	// Verify aliases, thread pools, and hot threads.
	aliases, err := roClient.CatAliases(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 5 {
		t.Fatalf("expected 5 aliases, got %d", len(aliases))
	}
	writeFound := false
	for _, a := range aliases {
		if a.Alias == "payments-write" && a.IsWriteIndex {
			writeFound = true
		}
	}
	if !writeFound {
		t.Fatalf("expected payments-write alias with IsWriteIndex=true")
	}

	pools, err := roClient.CatThreadPool(ctx, "es-data-02")
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) == 0 || pools[0].Rejected == 0 {
		t.Fatalf("expected non-zero rejected thread pool on es-data-02, got %+v", pools)
	}

	hot, err := roClient.NodeHotThreads(ctx, "es-data-02")
	if err != nil || len(hot.Sections) != 1 || !strings.Contains(hot.Raw, "84.6%") {
		t.Fatalf("unexpected hot threads: %+v err=%v", hot, err)
	}

	// Verify Lucene and DSL search including querying via alias.
	sr, err := roClient.Search(ctx, "payments-write", "status:500", nil, 10, "", nil)
	if err != nil || sr.TotalHits == 0 {
		t.Fatalf("expected status:500 hits via payments-write alias, got %+v err=%v", sr, err)
	}
	dslRes, err := roClient.Search(ctx, "payments-api-2026.12.16", "", []byte(`{"query":{"bool":{"filter":[{"term":{"level":"error"}},{"range":{"latency_ms":{"gte":1800}}}]}}}`), 10, "", nil)
	if err != nil || dslRes.TotalHits == 0 {
		t.Fatalf("expected bool/range DSL hits, got %+v err=%v", dslRes, err)
	}

	// Verify read-only write guard blocks PUT settings without --allow-write.
	if _, err := roClient.RawRequest(ctx, "PUT", "/payments-api-2026.12.16/_settings", []byte(`{"index":{"number_of_replicas":0}}`)); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected write guard exit 5, got %v", err)
	}

	// Apply fixes with allowWrite -> cluster transitions live from YELLOW to GREEN!
	rwClient, err := client.New(config.Resolved{URL: srv.URL(), Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rwClient.RawRequest(ctx, "PUT", "/payments-api-2026.12.16/_settings", []byte(`{"index":{"number_of_replicas":0}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := rwClient.RawRequest(ctx, "PUT", "/billing-dlq/_settings", []byte(`{"index":{"number_of_replicas":1}}`)); err != nil {
		t.Fatal(err)
	}

	after, err := roClient.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "green" || after.UnassignedShards != 0 {
		t.Fatalf("expected green cluster with 0 unassigned shards after replica fix, got %+v", after)
	}
	if _, err := roClient.AllocationExplain(ctx, nil); !errors.Is(err, client.ErrNoUnassignedShards) {
		t.Fatalf("expected ErrNoUnassignedShards once green, got %v", err)
	}
}
