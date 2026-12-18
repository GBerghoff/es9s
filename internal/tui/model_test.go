package tui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/ui"
)

type mockCounts struct {
	infoCalls    atomic.Int32
	explainCalls atomic.Int32
	rejectedVal  atomic.Int64
}

func newTUIMockServerWithCounts(mc *mockCounts) *httptest.Server {
	if mc != nil {
		mc.rejectedVal.Store(2)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/":
			if mc != nil {
				mc.infoCalls.Add(1)
			}
			_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"tui-es","version":{"number":"8.17.0"}}`))
		case r.Method == "GET" && r.URL.Path == "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"tui-es","status":"yellow","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":2,"active_shards":2,"unassigned_shards":1,"number_of_pending_tasks":0}`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"yellow","status":"open","index":"app-logs","pri":"1","rep":"1","docs.count":"120","docs.deleted":"45","store.size":"4096"},
				{"health":"green","status":"open","index":".ds-logs-app-000001","pri":"1","rep":"0","docs.count":"3","docs.deleted":"0","store.size":"1024"},
				{"health":"green","status":"open","index":".kibana","pri":"1","rep":"0","docs.count":"5","docs.deleted":"0","store.size":"2048"}
			]`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			_, _ = w.Write([]byte(`[
				{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"120","store":"4096","node":"es1","unassigned.reason":null},
				{"index":"app-logs","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"es1","ip":"127.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"12","load_1m":"0.5","heap.percent":"50","ram.percent":"60","disk.used_percent":"35.0","disk.avail":"1000","disk.total":"2000"}]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[
				{"action":"indices:data/read/search","task_id":"es1:99","type":"transport","running_time":"14.2s","node":"es1","description":"indices[app-logs]"},
				{"action":"cluster:monitor/nodes/stats","task_id":"es1:2","type":"transport","running_time":"4ms","node":"es1","description":"monitor"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[
				{"alias":"payments-write","index":"app-logs","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/thread_pool":
			rej := int64(2)
			if mc != nil {
				rej = mc.rejectedVal.Load()
			}
			_, _ = w.Write([]byte(`[{"node_name":"es1","name":"search","active":"4","queue":"9","rejected":"` + itoa64(rej) + `","completed":"500","size":"8"}]`))
		case r.Method == "GET" && r.URL.Path == "/_nodes/es1/hot_threads":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {es1}{id1}{127.0.0.1}\n   75.0% cpu usage by thread 'search[T#1]'\n"))
		case r.URL.Path == "/_cluster/allocation/explain":
			if mc != nil {
				mc.explainCalls.Add(1)
			}
			_, _ = w.Write([]byte(`{
				"index":"app-logs","shard":0,"primary":false,"current_state":"unassigned","can_allocate":"no",
				"allocate_explanation":"cannot allocate",
				"unassigned_info":{"reason":"INDEX_CREATED"},
				"node_allocation_decisions":[{"node_name":"es1","node_decision":"no","deciders":[{"decider":"same_shard","decision":"NO","explanation":"already on node"}]}]
			}`))
		case strings.HasSuffix(r.URL.Path, "/_mapping"):
			_, _ = w.Write([]byte(`{"app-logs":{"mappings":{"properties":{
				"timestamp":{"type":"date"},
				"status":{"type":"integer"},
				"items":{"type":"nested","properties":{"sku":{"type":"keyword"}}},
				"embedding":{"type":"dense_vector","dims":64},
				"evil\u001b]52;c;cHduZWQ=\u0007field":{"type":"keyword"}
			}}}}`))
		case strings.HasSuffix(r.URL.Path, "/_settings"):
			_, _ = w.Write([]byte(`{"app-logs":{"settings":{"index":{"number_of_replicas":"1"}}}}`))
		case r.URL.Path == "/app-logs/_doc/doc1":
			_, _ = w.Write([]byte(`{"_index":"app-logs","_id":"doc1","found":true,"_source":{"status":500}}`))
		case strings.HasSuffix(r.URL.Path, "/_analyze"):
			_, _ = w.Write([]byte(`{"tokens":[{"token":"hello","position":0},{"token":"world","position":1}]}`))
		case r.URL.Path == "/_query":
			_, _ = w.Write([]byte(`{"columns":[{"name":"status","type":"integer"},{"name":"service","type":"keyword"}],"values":[[500,"checkout"]]}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			// Include a 40-float vector array to verify TUI vector compaction and width clamping.
			vec := strings.TrimRight(strings.Repeat("0.12,", 40), ",")
			_, _ = w.Write([]byte(`{"took":2,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"app-logs","_id":"doc1","_source":{"timestamp":"2026-12-18T10:00:00Z","status":500,"long_msg":"` + strings.Repeat("x", 220) + `","embedding":[` + vec + `]}}]},"aggregations":{"by_status":{"buckets":[{"key":500,"doc_count":1}]}}}`))
		case r.Method == "DELETE" && r.URL.Path == "/app-logs":
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func pressText(s string) []tea.KeyPressMsg {
	msgs := make([]tea.KeyPressMsg, 0, len(s))
	for _, r := range s {
		msgs = append(msgs, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return msgs
}

func runModelCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if msg == nil {
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			subMsg := sub()
			if subMsg == nil {
				continue
			}
			next, _ := m.Update(subMsg)
			m = next.(Model)
		}
		return m
	}
	next, _ := m.Update(msg)
	return next.(Model)
}

func assertFixedGridBounds(t *testing.T, m Model) {
	t.Helper()
	rendered := m.View().Content
	lines := strings.Split(rendered, "\n")
	wantH := max(4, m.height)
	if len(lines) != wantH {
		t.Fatalf("expected fixed viewport height %d lines, got %d:\n%s", wantH, len(lines), rendered)
	}
	for idx, line := range lines {
		if w := lipgloss.Width(line); w > m.width {
			t.Fatalf("line %d width %d exceeds viewport width %d: %q", idx+1, w, m.width, line)
		}
	}
}

func TestTUIWorkflowGridInvariantsAndPivots(t *testing.T) {
	var counts mockCounts
	srv := newTUIMockServerWithCounts(&counts)
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, APIKey: "id:supersecretkey"})
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 108, Height: 28})
	m = next.(Model)
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))

	assertFixedGridBounds(t, m)
	viewStr := m.View().Content
	if !strings.Contains(viewStr, "tui-es") || !strings.Contains(viewStr, "YELLOW") || !strings.Contains(viewStr, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected initial Triage view:\n%s", viewStr)
	}
	if !strings.Contains(viewStr, "[RO]") {
		t.Fatalf("expected [RO] badge in masthead:\n%s", viewStr)
	}
	if strings.Contains(viewStr, "--------") {
		t.Fatalf("expected zero ASCII hyphen fences in TUI chrome:\n%s", viewStr)
	}

	// Verify master-safe passive polling caches GET / and avoids re-running allocation/explain when unchanged,
	// while detecting live thread-pool rejection rate deltas (+N rej/s).
	initialInfo := counts.infoCalls.Load()
	initialExplain := counts.explainCalls.Load()
	counts.rejectedVal.Store(62)
	m.lastRefresh = time.Now().Add(-2 * time.Second)
	m.fetchSeq++
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(m.fetchSeq, false)))
	if counts.infoCalls.Load() != initialInfo {
		t.Fatalf("expected passive poll to reuse cached GET / ClusterInfo, got %d -> %d", initialInfo, counts.infoCalls.Load())
	}
	if counts.explainCalls.Load() != initialExplain {
		t.Fatalf("expected passive poll with unchanged unassigned shards to skip POST /_cluster/allocation/explain")
	}
	if !strings.Contains(m.View().Content, "REJECTING_REQUESTS (es1)") || !strings.Contains(m.View().Content, "+30 rej/s") {
		t.Fatalf("expected live rejection surge to surface on Triage:\n%s", m.View().Content)
	}
	// Verify entity-ID cursor locking kept selection on row 1 (SINGLE_NODE_REPLICA) when row 0 inserted above it!
	if m.tableStates[ViewTriage].Selected != 1 {
		t.Fatalf("expected entity-ID cursor lock on row 1, got %d", m.tableStates[ViewTriage].Selected)
	}
	// Move up ('k') to row 0 (rejection surge on es1) and pivot via Enter -> Nodes + Inspector, then Esc back!
	next, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = next.(Model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewNodes || !m.inspectorOpen {
		t.Fatalf("expected Enter on node finding to pivot to ViewNodes with Inspector open, got view=%v insp=%v", m.activeView, m.inspectorOpen)
	}
	assertFixedGridBounds(t, m)
	// First Esc closes open Inspector; second Esc pops breadcrumb stack back to ViewTriage.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.activeView != ViewTriage {
		t.Fatalf("expected Esc to pop breadcrumb back to ViewTriage, got %v", m.activeView)
	}

	// Switch to 3 Indices via '3' (causal tab order).
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	if m.activeView != ViewIndices {
		t.Fatalf("expected ViewIndices on key 3, got %v", m.activeView)
	}
	idxView := m.View().Content
	// Verify inline alias badge, deleted-doc bloat %, data stream visibility, and hidden .kibana.
	if !strings.Contains(idxView, "app-logs") || !strings.Contains(idxView, "payments-write★") ||
		!strings.Contains(idxView, "27.3%") || !strings.Contains(idxView, ".ds-logs-app-000001") ||
		strings.Contains(idxView, ".kibana") {
		t.Fatalf("unexpected Indices table contents:\n%s", idxView)
	}

	// Toggle system indices with '.'.
	next, _ = m.Update(tea.KeyPressMsg{Code: '.', Text: "."})
	m = next.(Model)
	if !strings.Contains(m.View().Content, ".kibana") {
		t.Fatalf("expected .kibana visible after '.' toggle")
	}

	// Multi-token + alias + !negation '/' filter, plus safe Esc edit cancellation!
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("payments-write !kibana") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if !strings.Contains(m.View().Content, "app-logs") || strings.Contains(m.View().Content, ".kibana") {
		t.Fatalf("expected multi-token alias filter to match app-logs only:\n%s", m.View().Content)
	}
	// Re-open '/', type garbage, press Esc -> must revert to "payments-write !kibana"!
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("zzzz") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.filters[ViewIndices] != "payments-write !kibana" {
		t.Fatalf("expected Esc during filter edit to restore prior filter, got %q", m.filters[ViewIndices])
	}

	// Open Split Inspector on Mappings via 'm' (verifying OSC-52 sanitization, nested! badge, & horizontal split <120 cols).
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m = runModelCmd(t, next.(Model), cmd)
	mappingView := m.View().Content
	if !m.inspectorOpen || !strings.Contains(mappingView, "evilfield") || !strings.Contains(mappingView, "nested!") ||
		strings.Contains(mappingView, "\x1b]52") || strings.Contains(mappingView, "\x07") {
		t.Fatalf("expected sanitized mappings Split Inspector with nested! warning:\n%s", mappingView)
	}
	assertFixedGridBounds(t, m)

	// Test wide >=120 col side-by-side split and 'z' full-width zoom.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 132, Height: 28})
	m = next.(Model)
	assertFixedGridBounds(t, m)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'z', Text: "z"})
	m = next.(Model)
	if !m.inspectorZoom {
		t.Fatal("expected z to enable full-width inspector zoom")
	}
	assertFixedGridBounds(t, m)

	// Test which-key 'y' Yank chord -> 'c' redacted curl (must never leak "supersecretkey"!).
	next, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = next.(Model)
	if m.overlay != OverlayYank {
		t.Fatalf("expected OverlayYank, got %v", m.overlay)
	}
	assertFixedGridBounds(t, m)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	m = next.(Model)
	if strings.Contains(m.lastYanked, "supersecretkey") || !strings.Contains(m.lastYanked, "$ES_API_KEY") {
		t.Fatalf("expected yanked curl to redact API key with $ES_API_KEY, got %q", m.lastYanked)
	}

	// Switch to 5 Shards and inspect Allocation Explain via 'e'.
	next, _ = m.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = runModelCmd(t, next.(Model), cmd)
	if !m.inspectorOpen || !strings.Contains(m.View().Content, "SINGLE_NODE_REPLICA") {
		t.Fatalf("expected shard explain in Inspector:\n%s", m.View().Content)
	}

	// Verify 6 Tasks hides <2s internal cluster:monitor/* tasks by default until '!' is pressed.
	next, _ = m.Update(tea.KeyPressMsg{Code: '6', Text: "6"})
	m = next.(Model)
	m.closeInspector()
	tasksDefault := m.View().Content
	if !strings.Contains(tasksDefault, "es1:99") || strings.Contains(tasksDefault, "cluster:monitor/nodes/stats") {
		t.Fatalf("expected workload task visible and <2s monitor task hidden by default:\n%s", tasksDefault)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: '!', Text: "!"})
	m = next.(Model)
	if !strings.Contains(m.View().Content, "cluster:monitor/nodes/stats") {
		t.Fatalf("expected '!' to reveal internal monitor tasks")
	}

	// Help overlay '?' and scrolling on compact height, plus extreme narrow resize safety.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 90, Height: 14})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = next.(Model)
	if m.overlay != OverlayHelp || !strings.Contains(m.View().Content, "Keybindings") {
		t.Fatalf("expected help overlay")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	m = next.(Model)
	if m.helpScroll == 0 || !strings.Contains(m.View().Content, "Alt+Up/Dn") {
		t.Fatalf("expected help overlay to scroll to bottom, scroll=%d view:\n%s", m.helpScroll, m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	next, _ = m.Update(tea.WindowSizeMsg{Width: 20, Height: 6})
	m = next.(Model)
	assertFixedGridBounds(t, m)
}

func TestTUIQueryWorkbenchSchemaEditorHistoryAndProfileReset(t *testing.T) {
	srvA := newTUIMockServerWithCounts(nil)
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"os2","cluster_name":"cluster-b","version":{"distribution":"opensearch","number":"2.19.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"cluster-b","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
		case "/_plugins/_ppl":
			_, _ = w.Write([]byte(`{"schema":[{"name":"status","type":"integer"}],"datarows":[[200]]}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srvB.Close()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	histPath := filepath.Join(tmpDir, "history.jsonl")
	if err := config.Save(cfgPath, &config.File{
		ActiveProfile: "alpha",
		Profiles: map[string]config.Profile{
			"alpha": {URL: srvA.URL},
			"beta":  {URL: srvB.URL},
		},
	}); err != nil {
		t.Fatal(err)
	}

	c, err := client.New(config.Resolved{ProfileName: "alpha", URL: srvA.URL, Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(c, ui.NewStyles(false), Options{
		ConfigPath:         cfgPath,
		ProfileName:        "alpha",
		HistoryPath:        histPath,
		DisableOSClipboard: true,
	})
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	if m.readOnly {
		t.Fatal("expected initial [RW] mode when AllowWrite=true")
	}

	// Verify ':doc app-logs doc1' point lookup via command palette.
	next, _ := m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = next.(Model)
	for _, kp := range pressText("doc app-logs doc1") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if !m.inspectorOpen || !strings.Contains(m.View().Content, "doc1") {
		t.Fatalf("expected :doc lookup in Inspector:\n%s", m.View().Content)
	}
	m.closeInspector()

	// Handoff from 3 Indices -> 'Q' opens 7 Query pre-targeted to write alias "payments-write" and loads schema!
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'Q', Text: "Q"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewQuery || m.targetInput.Text() != "payments-write" {
		t.Fatalf("expected Q handoff to ViewQuery targeting payments-write, got view=%v target=%q", m.activeView, m.targetInput.Text())
	}
	if len(m.schemaCache["payments-write"]) == 0 {
		t.Fatal("expected schemaCache loaded for payments-write")
	}

	// Verify multi-line cursor editing (Left arrow + insert + Ctrl+F JSON format) and $EDITOR reload!
	m.queryBuf.SetText(`{"query":{"match_all":{}}}`)
	_ = m.queryBuf.HandleKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	m = m.formatActiveQueryBuffer()
	if !strings.Contains(m.queryBuf.Text(), "\n  \"query\"") {
		t.Fatalf("expected Ctrl+F to pretty-print JSON, got:\n%s", m.queryBuf.Text())
	}
	tmpQueryFile := filepath.Join(tmpDir, "edited.json")
	if err := os.WriteFile(tmpQueryFile, []byte("{\n  \"query\": {\"term\": {\"status\": 500}}\n}"), 0o600); err != nil {
		t.Fatal(err)
	}
	next, _ = m.Update(editorFinishedMsg{tempPath: tmpQueryFile})
	m = next.(Model)
	if !strings.Contains(m.queryBuf.Text(), "500") || !m.queryBuf.Dirty() {
		t.Fatalf("expected external editor reload to update buffer and mark dirty")
	}

	// Dirty draft quit guard: first bare 'q' in normal mode warns instead of quitting!
	m.queryEditing = false
	next, quitCmd := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	m = next.(Model)
	if quitCmd != nil || !strings.Contains(m.activeStatusMsg(), "Unsaved query draft") {
		t.Fatalf("expected dirty draft quit protection on first q, status=%q", m.activeStatusMsg())
	}

	// Execute search via Ctrl+R and verify vector compaction (no 40-line float dump) + Hits Table + JSON toggle.
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(m.View().Content, "doc1") || !strings.Contains(m.View().Content, "500") {
		t.Fatalf("expected search hit doc1 / 500 in Hits Table:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	m = next.(Model)
	jsonView := m.View().Content
	if !strings.Contains(jsonView, "numeric_array len=40") {
		t.Fatalf("expected vector floats compacted in Query JSON view:\n%s", jsonView)
	}

	// Execute ES|QL pipe query via Alt+2 (QueryModePipe -> /_query).
	next, _ = m.Update(tea.KeyPressMsg{Code: '2', Mod: tea.ModAlt})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(m.View().Content, "checkout") {
		t.Fatalf("expected ES|QL tabular result containing checkout:\n%s", m.View().Content)
	}

	// Verify ConfirmWrite requires 'y'/'Y' (ignores Enter) in REST mode, and persists scrubbed history.jsonl.
	m.setQueryMode(QueryModeREST)
	m.methodInput.SetText("DELETE")
	m.pathInput.SetText("/app-logs")
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(Model)
	if cmd != nil || m.overlay != OverlayConfirmWrite {
		t.Fatalf("expected OverlayConfirmWrite, got %v", m.overlay)
	}
	next, enterCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.overlay != OverlayConfirmWrite || enterCmd != nil {
		t.Fatal("expected Enter NOT to confirm destructive write")
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayNone || !strings.Contains(m.queryEnvelope, "HTTP 200") {
		t.Fatalf("expected 'y' to execute DELETE write, env=%q", m.queryEnvelope)
	}
	if histBytes, rerr := os.ReadFile(histPath); rerr != nil || len(histBytes) == 0 {
		t.Fatalf("expected persistent history.jsonl written, err=%v", rerr)
	}

	// Profile switch via 'c' to OpenSearch cluster-b must reset write mode to [RO], block DELETE, and run PPL!
	next, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if !m.readOnly || m.profileName != "beta" || !strings.Contains(m.View().Content, "[RO]") || !strings.Contains(m.View().Content, "cluster-b") {
		t.Fatalf("expected profile switch to beta in [RO], got profile=%q ro=%v", m.profileName, m.readOnly)
	}
	// DELETE must now be blocked by read-only guard!
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(Model)
	if cmd != nil || !strings.Contains(m.errMsg, "read-only mode blocked DELETE") {
		t.Fatalf("expected RO guard block after profile switch, got err=%q", m.errMsg)
	}
	// Pipe mode on OpenSearch must auto-select PPL (/_plugins/_ppl)!
	m.setQueryMode(QueryModePipe)
	if m.pipeDialectName() != "PPL" {
		t.Fatalf("expected PPL dialect on OpenSearch, got %q", m.pipeDialectName())
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(m.View().Content, "200") {
		t.Fatalf("expected OpenSearch PPL tabular result:\n%s", m.View().Content)
	}
}
