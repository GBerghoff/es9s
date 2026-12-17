package tui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/ui"
)

func newTUIMockServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"es1","cluster_name":"tui-es","version":{"number":"8.17.0"}}`))
		case r.Method == "GET" && r.URL.Path == "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"tui-es","status":"yellow","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":2,"active_shards":2,"unassigned_shards":1}`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"yellow","status":"open","index":"app-logs","pri":"1","rep":"1","docs.count":"12","docs.deleted":"0","store.size":"4096"},
				{"health":"green","status":"open","index":".ds-logs-app-000001","pri":"1","rep":"0","docs.count":"3","docs.deleted":"0","store.size":"1024"},
				{"health":"green","status":"open","index":".kibana","pri":"1","rep":"0","docs.count":"5","docs.deleted":"0","store.size":"2048"}
			]`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			_, _ = w.Write([]byte(`[
				{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"12","store":"4096","node":"es1","unassigned.reason":null},
				{"index":"app-logs","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/nodes":
			_, _ = w.Write([]byte(`[{"name":"es1","ip":"127.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"12","load_1m":"0.5","heap.percent":"50","ram.percent":"60","disk.used_percent":"35.0","disk.avail":"1000","disk.total":"2000"}]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[{"action":"indices:data/read/search","task_id":"es1:1","type":"transport","running_time":"1.2s","node":"es1","description":"search"}]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[
				{"alias":"payments-write","index":"app-logs","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[
				{"node_name":"es1","name":"search","active":"4","queue":"9","rejected":"2","completed":"500","size":"8"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_nodes/es1/hot_threads":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {es1}{id1}{127.0.0.1}\n   75.0% cpu usage by thread 'search[T#1]'\n"))
		case r.URL.Path == "/_cluster/allocation/explain":
			_, _ = w.Write([]byte(`{
				"index":"app-logs","shard":0,"primary":false,"current_state":"unassigned","can_allocate":"no",
				"allocate_explanation":"cannot allocate",
				"unassigned_info":{"reason":"INDEX_CREATED"},
				"node_allocation_decisions":[{"node_name":"es1","node_decision":"no","deciders":[{"decider":"same_shard","decision":"NO","explanation":"already on node"}]}]
			}`))
		case r.URL.Path == "/app-logs/_mapping":
			_, _ = w.Write([]byte(`{"app-logs":{"mappings":{"properties":{"status":{"type":"integer"},"evil\u001b]52;c;cHduZWQ=\u0007field":{"type":"keyword"}}}}}`))
		case r.URL.Path == "/app-logs/_settings":
			_, _ = w.Write([]byte(`{"app-logs":{"settings":{"index":{"number_of_replicas":"1"}}}}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			_, _ = w.Write([]byte(`{"took":2,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"app-logs","_id":"doc1","_source":{"status":500}}]}}`))
		case r.Method == "DELETE" && r.URL.Path == "/app-logs":
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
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
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			// Skip infinite tick timer calls in unit tests.
			next, nextCmd := m.Update(sub())
			m = next.(Model)
			_ = nextCmd
		}
		return m
	}
	next, _ := m.Update(msg)
	return next.(Model)
}

func TestTUIWorkflowAndNarrowResize(t *testing.T) {
	srv := newTUIMockServer()
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(c, ui.NewStyles(false))
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))

	viewStr := m.View().Content
	if !strings.Contains(viewStr, "tui-es") || !strings.Contains(viewStr, "YELLOW") || !strings.Contains(viewStr, "SINGLE_NODE_REPLICA") {
		t.Fatalf("unexpected initial Doctor view:\n%s", viewStr)
	}
	if !strings.Contains(viewStr, "[RO]") {
		t.Fatalf("expected [RO] badge in header:\n%s", viewStr)
	}

	// Switch to Indices via ':' command palette.
	var next tea.Model
	var cmd tea.Cmd
	next, _ = m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = next.(Model)
	for _, kp := range pressText("indices") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.activeView != ViewIndices {
		t.Fatalf("expected ViewIndices, got %v", m.activeView)
	}
	idxView := m.View().Content
	if !strings.Contains(idxView, "app-logs") || !strings.Contains(idxView, ".ds-logs-app-000001") || strings.Contains(idxView, ".kibana") {
		t.Fatalf("expected app-logs and .ds-logs-app-000001 visible and .kibana hidden by default:\n%s", idxView)
	}

	// Toggle system indices with '.'.
	next, _ = m.Update(tea.KeyPressMsg{Code: '.', Text: "."})
	m = next.(Model)
	if !strings.Contains(m.View().Content, ".kibana") {
		t.Fatalf("expected .kibana visible after '.' toggle")
	}

	// Live '/' filter to "app-logs".
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("app-logs") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if strings.Contains(m.View().Content, ".kibana") || !strings.Contains(m.View().Content, "app-logs") {
		t.Fatalf("expected live filter to keep only app-logs")
	}

	// Inspect mappings via 'm' (verifying OSC-52 escape stripping), then close overlay via Esc.
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m = runModelCmd(t, next.(Model), cmd)
	mappingView := m.View().Content
	if m.overlay != OverlayDetail || !strings.Contains(mappingView, "evilfield") || !strings.Contains(mappingView, "status") || strings.Contains(mappingView, "\x1b]52") || strings.Contains(mappingView, "\x07") {
		t.Fatalf("expected sanitized mappings detail overlay, got overlay=%v view=%q", m.overlay, mappingView)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	// Switch to Shards via '3' and run live explain via 'e'.
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	if m.activeView != ViewShards {
		t.Fatalf("expected ViewShards, got %v", m.activeView)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayDetail || !strings.Contains(m.View().Content, "SINGLE_NODE_REPLICA") {
		t.Fatalf("expected shard explain overlay, got:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	// Help overlay toggle '?' and scrolling on compact height.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 90, Height: 14})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = next.(Model)
	if m.overlay != OverlayHelp || !strings.Contains(m.View().Content, "Keybindings") {
		t.Fatalf("expected help overlay")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	m = next.(Model)
	if m.helpScroll == 0 || !strings.Contains(m.View().Content, "Query: Alt+Up/Dn") {
		t.Fatalf("expected help overlay to scroll to bottom rows, scroll=%d view:\n%s", m.helpScroll, m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	next, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)

	// Switch to Query view via '6', execute Search, then test RO block on REST DELETE.
	next, _ = m.Update(tea.KeyPressMsg{Code: '6', Text: "6"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(m.View().Content, "500") {
		t.Fatalf("expected search hit 500 in Query view:\n%s", m.View().Content)
	}

	// Switch to REST mode and block DELETE in RO mode.
	m.queryRestMode = true
	m.restMethod = "DELETE"
	m.restPath = "/app-logs"
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(Model)
	if cmd != nil {
		m = runModelCmd(t, m, cmd)
	}
	if !strings.Contains(m.errMsg, "read-only mode blocked DELETE") {
		t.Fatalf("expected read-only guard error, got errMsg=%q", m.errMsg)
	}

	// Narrow terminal resize must never panic.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 20, Height: 6})
	m = next.(Model)
	_ = m.View()
}

func TestTUIAliasesNodesDrillDownHistoryAndContextSwitch(t *testing.T) {
	srvA := newTUIMockServer()
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"os2","cluster_name":"cluster-b","version":{"distribution":"opensearch","number":"2.17.1"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"cluster-b","status":"green","number_of_nodes":1,"number_of_data_nodes":1,"active_primary_shards":1,"active_shards":1,"unassigned_shards":0}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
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

	m := NewModel(c, ui.NewStyles(false), Options{ConfigPath: cfgPath, ProfileName: "alpha"})
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	if m.readOnly {
		t.Fatal("expected initial [RW] mode when client AllowWrite=true")
	}

	// Verify tickMsg skips refresh while m.loading is true, and stale seq snapshots are dropped.
	m.loading = true
	_, tickCmd := m.Update(tickMsg{})
	if tickCmd == nil {
		t.Fatal("expected scheduleTickCmd while loading")
	}
	// Verify stale snapshot (seq != fetchSeq) does not clear loading or overwrite cluster name.
	staleNext, _ := m.Update(clusterSnapshotMsg{seq: m.fetchSeq - 1, info: &client.ClusterInfo{ClusterName: "stale"}})
	if !staleNext.(Model).loading || (staleNext.(Model).info != nil && staleNext.(Model).info.ClusterName == "stale") {
		t.Fatal("expected stale clusterSnapshotMsg to be ignored")
	}
	m.loading = false

	// ConfirmWrite must ignore Enter and require 'y'/'Y'.
	next, _ := m.Update(tea.KeyPressMsg{Code: '6', Text: "6"})
	m = next.(Model)
	m.queryRestMode = true
	m.restMethod = "DELETE"
	m.restPath = "/app-logs"
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(Model)
	if cmd != nil || m.overlay != OverlayConfirmWrite {
		t.Fatalf("expected OverlayConfirmWrite, got overlay=%v", m.overlay)
	}
	next, enterCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.overlay != OverlayConfirmWrite || enterCmd != nil {
		t.Fatalf("expected Enter NOT to confirm destructive write, overlay=%v", m.overlay)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayNone || !strings.Contains(m.statusMsg, "HTTP 200") {
		t.Fatalf("expected 'y' to execute write, overlay=%v status=%q err=%q", m.overlay, m.statusMsg, m.errMsg)
	}

	// 1. Aliases view via '7' and jump to index via Enter.
	next, _ = m.Update(tea.KeyPressMsg{Code: '7', Text: "7"})
	m = next.(Model)
	if m.activeView != ViewAliases || !strings.Contains(m.View().Content, "payments-write") {
		t.Fatalf("expected ViewAliases with payments-write:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.activeView != ViewIndices || m.filters[ViewIndices] != "app-logs" {
		t.Fatalf("expected Enter on alias to jump to ViewIndices filtered to app-logs")
	}

	// 2. Nodes view drill-downs: 'p' thread pools and 't' hot threads.
	next, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayDetail || !strings.Contains(m.View().Content, "search") || !strings.Contains(m.View().Content, "2") {
		t.Fatalf("expected thread pools overlay:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	next, cmd = m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayDetail || !strings.Contains(m.View().Content, "75.0%") {
		t.Fatalf("expected hot threads overlay:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	// 3. Query history recording & cycling.
	next, _ = m.Update(tea.KeyPressMsg{Code: '6', Text: "6"})
	m = next.(Model)
	m.queryRestMode = false
	m.queryIndex = "app-logs"
	m.queryInput = "status:500"
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)

	m.queryRestMode = true
	m.restMethod = "GET"
	m.restPath = "/_cluster/health"
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)

	if len(m.queryHistory) != 3 {
		t.Fatalf("expected 3 query history entries, got %d", len(m.queryHistory))
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	m = next.(Model)
	if m.queryRestMode || m.queryInput != "status:500" {
		t.Fatalf("expected '[' to cycle back to Search entry, got rest=%v q=%q", m.queryRestMode, m.queryInput)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	m = next.(Model)
	if !m.queryRestMode || m.restPath != "/_cluster/health" {
		t.Fatalf("expected ']' to cycle forward to REST entry, got rest=%v path=%q", m.queryRestMode, m.restPath)
	}

	// 4. Context / profile switcher via 'c' must reset write mode back to [RO].
	next, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	m = next.(Model)
	if m.overlay != OverlayProfiles || !strings.Contains(m.View().Content, "beta") {
		t.Fatalf("expected OverlayProfiles listing beta:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = next.(Model)
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if m.overlay != OverlayNone || m.profileName != "beta" || !m.readOnly || !strings.Contains(m.View().Content, "[RO]") || !strings.Contains(m.View().Content, "cluster-b") {
		t.Fatalf("expected profile switch to beta / cluster-b in [RO], got profile=%q ro=%v view:\n%s", m.profileName, m.readOnly, m.View().Content)
	}

	// 5. Bracketed paste (tea.PasteMsg) appends sanitized text in filter overlay & clamps selection.
	next, _ = m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	m = next.(Model)
	st := m.tableStates[ViewIndices]
	st.Selected = 99
	m.tableStates[ViewIndices] = st
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	next, _ = m.Update(tea.PasteMsg{Content: "app\x1b[31m\n"})
	m = next.(Model)
	if m.filterInput != "app " {
		t.Fatalf("expected sanitized paste in filterInput, got %q", m.filterInput)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.tableStates[ViewIndices].Selected != 0 {
		t.Fatalf("expected selection clamped after filter shrink, got %d", m.tableStates[ViewIndices].Selected)
	}
	// Esc clears active filter in table view.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.filters[ViewIndices] != "" {
		t.Fatalf("expected Esc to clear active filter, got %q", m.filters[ViewIndices])
	}
}
