package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/render"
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

func TestPollingDeduplicatesCatIndicesAcrossCadenceTicks(t *testing.T) {
	var catIndicesCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"es-1","cluster_name":"dedup-es","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"dedup-es","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":2,"active_shards":2,"unassigned_shards":0}`))
		case "/_cat/indices":
			catIndicesCalls.Add(1)
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"orders-2026","pri":"2","rep":"0","docs.count":"100","docs.deleted":"0","store.size":"8192","pri.store.size":"8192"}]`))
		case "/_cat/shards":
			_, _ = w.Write([]byte(`[{"index":"orders-2026","shard":"0","prirep":"p","state":"STARTED","docs":"100","store":"8192","node":"es-1"}]`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"es-1","ip":"10.0.0.1","node.role":"d","master":"*","cpu":"10","load_1m":"0.2","heap.percent":"40","ram.percent":"50","disk.used_percent":"30.0","disk.avail":"500000000000","disk.total":"1000000000000"}]`))
		case "/_cat/tasks", "/_cat/aliases", "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[]`))
		case "/_nodes/stats/breaker":
			_, _ = w.Write([]byte(`{"nodes":{}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})

	// Initial cadence tick (seq=1): exactly 1 /_cat/indices request (shared with IndexOperationalStates).
	m = runModelCmd(t, m, m.fetchClusterCmd(1))
	if got := catIndicesCalls.Load(); got != 1 {
		t.Fatalf("seq=1 expected exactly 1 /_cat/indices call, got %d", got)
	}
	if len(m.indices) != 1 || m.indices[0].Index != "orders-2026" {
		t.Fatalf("expected orders-2026 populated from shared operational fetch, got %+v", m.indices)
	}

	// Passive tick (seq=2): 1 more /_cat/indices call (total 2).
	m.fetchSeq = 2
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(2, false)))
	if got := catIndicesCalls.Load(); got != 2 {
		t.Fatalf("seq=2 expected 2 total /_cat/indices calls, got %d", got)
	}

	// Cadence tick (seq=3): 1 more /_cat/indices call (total 3, never 4).
	m.fetchSeq = 3
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(3, false)))
	if got := catIndicesCalls.Load(); got != 3 {
		t.Fatalf("seq=3 expected 3 total /_cat/indices calls, got %d", got)
	}
}

func TestFilteredSchemaFieldsCachedZeroAlloc(t *testing.T) {
	fields := make([]render.FieldMapping, 10000)
	for i := 0; i < len(fields); i++ {
		fields[i] = render.FieldMapping{
			Path:      fmt.Sprintf("service_%04d.message", i),
			Type:      "text",
			Subfields: []string{"keyword:keyword"},
		}
	}

	m := NewModel(nil, ui.NewStyles(true), Options{DisableOSClipboard: true})
	m.targetInput.SetText("big-index")
	m.schemaCache["big-index"] = fields
	m.schemaFilter.SetText("service_042 keyword")

	got := m.filteredSchemaFields()
	if len(got) != 10 {
		t.Fatalf("expected 10 matching schema fields, got %d", len(got))
	}

	allocs := testing.AllocsPerRun(50, func() {
		res := m.filteredSchemaFields()
		if len(res) != 10 {
			t.Fatal("unexpected filtered schema field count")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op on cached filteredSchemaFields(), got %.2f", allocs)
	}

	// Changing filter invalidates cache cleanly.
	m.schemaFilter.SetText("service_9999")
	got2 := m.filteredSchemaFields()
	if len(got2) != 1 || got2[0].Path != "service_9999.message" {
		t.Fatalf("expected cache invalidation on filter update, got %+v", got2)
	}
}

func TestWorkbenchHistoryInMemoryScrubAndSymlinkPreservation(t *testing.T) {
	tmpDir := t.TempDir()
	realHist := filepath.Join(tmpDir, "real-history.jsonl")
	if err := os.WriteFile(realHist, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	histPath := realHist
	useSymlink := false
	linkPath := filepath.Join(tmpDir, "history.jsonl")
	if err := os.Symlink(realHist, linkPath); err == nil {
		histPath = linkPath
		useSymlink = true
	}

	secretA := "SuperSecretProfileAPassword9876"
	clientA, err := client.New(config.Resolved{
		URL:      "http://127.0.0.1:9200",
		User:     "admin",
		Password: secretA,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer clientA.Close()

	clientB, err := client.New(config.Resolved{
		URL:      "http://127.0.0.1:9201",
		User:     "viewer",
		Password: "OtherProfilePassword1234",
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer clientB.Close()

	m := NewModel(clientA, ui.NewStyles(false), Options{
		ProfileName:        "prof-a",
		HistoryPath:        histPath,
		DisableOSClipboard: true,
	})

	// Record a REST entry containing Profile A's configured password and a bearer token.
	m.recordQueryHistory(QueryHistoryEntry{
		Profile: "prof-a",
		Mode:    QueryModeREST,
		Method:  "POST",
		Path:    "/_search?token=" + secretA,
		Body:    `{"Authorization":"Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload.signature","note":"` + secretA + `"}`,
	})
	if len(m.queryHistory) != 1 {
		t.Fatalf("expected 1 history entry, got %d", len(m.queryHistory))
	}
	if strings.Contains(m.queryHistory[0].Path, secretA) || strings.Contains(m.queryHistory[0].Body, secretA) {
		t.Fatalf("expected Profile A secret scrubbed in memory before storing, got %+v", m.queryHistory[0])
	}

	// Switch active client to Profile B and record another query; disk history must never leak Profile A's secret.
	m.client = clientB
	m.profileName = "prof-b"
	m.recordQueryHistory(QueryHistoryEntry{
		Profile: "prof-b",
		Mode:    QueryModeDSL,
		Target:  "logs",
		Query:   `{"query":{"match_all":{}}}`,
	})

	diskBytes, err := os.ReadFile(realHist)
	if err != nil {
		t.Fatalf("read real history file: %v", err)
	}
	diskStr := string(diskBytes)
	if strings.Contains(diskStr, secretA) || strings.Contains(diskStr, "secretpayload") {
		t.Fatalf("history.jsonl leaked secret across profile switch:\n%s", diskStr)
	}
	if useSymlink {
		info, lerr := os.Lstat(linkPath)
		if lerr != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s to remain intact after WriteAtomic0600, err=%v mode=%v", linkPath, lerr, info.Mode())
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal("expected symlink creation to succeed on non-Windows OS")
	}
}

func TestProfileSwitchCancelsInFlightPollContext(t *testing.T) {
	reqStarted := make(chan struct{}, 1)
	reqCanceled := make(chan struct{}, 1)

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			select {
			case reqStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case reqCanceled <- struct{}{}:
			default:
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer slowSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"b1","cluster_name":"prof-b","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"prof-b","status":"green","number_of_nodes":1,"number_of_data_nodes":1}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer fastSrv.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfgFile := &config.File{
		ActiveProfile: "prof-a",
		Profiles: map[string]config.Profile{
			"prof-a": {URL: slowSrv.URL},
			"prof-b": {URL: fastSrv.URL},
		},
	}
	if err := config.Save(cfgPath, cfgFile); err != nil {
		t.Fatal(err)
	}

	clientA, err := client.New(config.Resolved{URL: slowSrv.URL, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer clientA.Close()

	m := NewModel(clientA, ui.NewStyles(false), Options{
		ConfigPath:         cfgPath,
		ProfileName:        "prof-a",
		DisableOSClipboard: true,
	})

	pollCmd := m.fetchClusterCmd(m.fetchSeq)
	pollDone := make(chan tea.Msg, 1)
	go func() {
		pollDone <- pollCmd()
	}()

	select {
	case <-reqStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Profile A poll request to start")
	}

	// Switch to Profile B: Profile A's in-flight HTTP request context must cancel immediately.
	nextModel, _ := m.switchProfile("prof-b")
	m2 := nextModel.(Model)
	defer m2.cancelProfileContext()

	select {
	case <-reqCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected Profile A in-flight poll request to be canceled immediately on profile switch")
	}

	select {
	case <-pollDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected Profile A poll goroutine to exit promptly after cancel")
	}
}
