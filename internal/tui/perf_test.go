package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestPollingMasterChokeLocalFallbackSurvivesOutage(t *testing.T) {
	var explainCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		isLocal := r.URL.Query().Get("local") == "true"

		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"es-coord-1","cluster_name":"prod-outage","version":{"number":"8.17.0"}}`))
		case r.URL.Path == "/_cluster/health":
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"master_not_discovered_exception","reason":null},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`{"cluster_name":"prod-outage","status":"red","number_of_nodes":12,"number_of_data_nodes":9,"active_primary_shards":40,"active_shards":80,"unassigned_shards":4}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"master_not_discovered_exception","reason":"master_timeout"},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`[{"health":"red","status":"open","index":"payments-2026","pri":"2","rep":"1","docs.count":"9500","docs.deleted":"120","store.size":"1048576"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"cluster_block_exception","reason":"no_master"},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"index":"payments-2026","shard":"0","prirep":"p","state":"STARTED","docs":"5000","store":"524288","node":"es-data-1","unassigned.reason":null},
				{"index":"payments-2026","shard":"1","prirep":"p","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"NODE_LEFT"}
			]`))
		case r.URL.Path == "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"es-data-1","ip":"10.0.0.1","node.role":"d","master":"-","cpu":"74","load_1m":"3.1","heap.percent":"81","ram.percent":"75","disk.used_percent":"68.0","disk.avail":"400000000000","disk.total":"1000000000000"}]`))
		case r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[{"node_name":"es-data-1","name":"search","active":"4","queue":"2","rejected":"0","completed":"1000","size":"16"}]`))
		case r.URL.Path == "/_cluster/allocation/explain":
			explainCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"type":"master_not_discovered_exception"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = next.(Model)
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))

	if m.errMsg != "" {
		t.Fatalf("expected TUI snapshot to succeed via ?local=true fallback, got errMsg=%q", m.errMsg)
	}
	if len(m.indices) != 1 || m.indices[0].Index != "payments-2026" {
		t.Fatalf("expected payments-2026 loaded from local node state, got %+v", m.indices)
	}
	if len(m.shards) != 2 {
		t.Fatalf("expected 2 shards loaded from local node state, got %+v", m.shards)
	}
	foundLocalWarn := false
	for _, w := range m.partialWarnings {
		if w == "local node state (master unreachable)" {
			foundLocalWarn = true
			break
		}
	}
	if !foundLocalWarn {
		t.Fatalf("expected 'local node state (master unreachable)' in partialWarnings, got %v", m.partialWarnings)
	}
	if explainCalls.Load() != 0 {
		t.Fatalf("expected master-bound allocation/explain to be skipped when master is unreachable, got %d calls", explainCalls.Load())
	}
	if !strings.Contains(m.View().Content, "partial!") {
		t.Fatalf("expected masthead to warn operator with 'partial!' indicator:\n%s", m.View().Content)
	}
}

func buildSyntheticVectorSearchResult(numHits, dims int) queryResultMsg {
	vec := make([]any, dims)
	for i := 0; i < dims; i++ {
		vec[i] = float64(i%100) * 0.0125
	}
	hits := make([]client.SearchHit, numHits)
	for i := 0; i < numHits; i++ {
		sc := 9.5 - float64(i)*0.02
		status := "200"
		if i%15 == 0 {
			status = "500"
		}
		hits[i] = client.SearchHit{
			Index: "vectors-prod-2026",
			ID:    fmt.Sprintf("doc-%04d", i),
			Score: &sc,
			Source: map[string]any{
				"@timestamp": "2026-12-18T19:55:00Z",
				"status":     status,
				"service":    fmt.Sprintf("svc-%03d", i%25),
				"message":    fmt.Sprintf("vector similarity candidate %d matched query token", i),
				"embedding":  vec,
			},
		}
	}
	sr := &client.SearchResponse{
		Took:       7,
		TotalHits:  int64(numHits),
		TotalRel:   "eq",
		Hits:       hits,
		ShardTotal: 5,
	}
	raw, _ := json.Marshal(map[string]any{
		"took": 7,
		"hits": map[string]any{
			"total": map[string]any{"value": numHits, "relation": "eq"},
			"hits":  hits,
		},
	})
	sr.RawResponse = raw
	return queryResultMsg{
		mode:         QueryModeDSL,
		envelope:     fmt.Sprintf("200 OK · 9ms (took 7ms) · %d hits (eq)", numHits),
		envelopeTone: TonePass,
		rawBytes:     raw,
		searchResp:   sr,
	}
}

func TestQueryHitsTableCacheZeroAllocAndFilterInvalidation(t *testing.T) {
	m := NewModel(nil, ui.NewStyles(true), Options{DisableOSClipboard: true})
	m.activeView = ViewQuery
	m.queryEditing = false
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = next.(Model)

	msg := buildSyntheticVectorSearchResult(200, 128)
	msg.profileGen = m.profileGen
	next, _ = m.Update(msg)
	m = next.(Model)

	cols, rows, orig := m.buildHitsTable()
	if len(cols) == 0 || len(rows) != 200 || len(orig) != 200 {
		t.Fatalf("expected 200 cached rows, got cols=%d rows=%d orig=%d", len(cols), len(rows), len(orig))
	}

	// Verify steady-state buildHitsTable() does ZERO heap allocations per call.
	allocs := testing.AllocsPerRun(50, func() {
		c, r, o := m.buildHitsTable()
		if len(c) == 0 || len(r) != 200 || len(o) != 200 {
			t.Fatal("unexpected slice lengths")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op on cached buildHitsTable(), got %.2f", allocs)
	}

	// Filter via '/' to "svc-017" -> cache must invalidate and filter accurately.
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("svc-017") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)

	_, filteredRows, filteredOrig := m.buildHitsTable()
	if len(filteredRows) != 8 || len(filteredOrig) != 8 || filteredOrig[0] != 17 {
		t.Fatalf("expected 8 filtered hits starting at orig index 17, got len=%d orig=%v", len(filteredRows), filteredOrig)
	}
	if gotSel := m.selectedFilteredHitIndex(); gotSel != 17 {
		t.Fatalf("selectedFilteredHitIndex() = %d, want 17", gotSel)
	}

	// Filtered buildHitsTable() must also hit cache with 0 allocs/op.
	filteredAllocs := testing.AllocsPerRun(50, func() {
		_, r, _ := m.buildHitsTable()
		if len(r) != 8 {
			t.Fatal("unexpected filtered length")
		}
	})
	if filteredAllocs != 0 {
		t.Fatalf("expected 0 allocs/op on cached filtered buildHitsTable(), got %.2f", filteredAllocs)
	}

	// Clearing search via 'X' restores all 200 rows immediately.
	next, _ = m.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})
	m = next.(Model)
	_, restoredRows, _ := m.buildHitsTable()
	if len(restoredRows) != 200 {
		t.Fatalf("expected 200 rows after 'X' clear, got %d", len(restoredRows))
	}
}

func BenchmarkQueryHitsScroll(b *testing.B) {
	m := NewModel(nil, ui.NewStyles(true), Options{DisableOSClipboard: true})
	m.activeView = ViewQuery
	m.queryEditing = false
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = next.(Model)

	msg := buildSyntheticVectorSearchResult(200, 256)
	msg.profileGen = m.profileGen
	next, _ = m.Update(msg)
	m = next.(Model)

	downKey := tea.KeyPressMsg{Code: 'j', Text: "j"}
	upKey := tea.KeyPressMsg{Code: 'k', Text: "k"}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key := downKey
		if (i/150)%2 == 1 {
			key = upKey
		}
		nextModel, _ := m.Update(key)
		m = nextModel.(Model)
		v := m.View()
		if len(v.Content) == 0 {
			b.Fatal("empty view")
		}
	}
}
