package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

type regressionMockState struct {
	mu              sync.Mutex
	lastAnalyzeBody string
}

func (s *regressionMockState) setAnalyzeBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastAnalyzeBody = body
}

func (s *regressionMockState) analyzeBody() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAnalyzeBody
}

func newRegressionMockServer(state *regressionMockState) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"es-prod-us-east-data-11","cluster_name":"prod-east","version":{"number":"8.17.0"}}`))
		case r.URL.Path == "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"prod-east","status":"green","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":4,"active_shards":8,"unassigned_shards":0}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"green","status":"open","index":"catalog-v4","pri":"2","rep":"1","docs.count":"1000","docs.deleted":"180","store.size":"1048576"},
				{"health":"green","status":"open","index":"orders-v1","pri":"1","rep":"1","docs.count":"50","docs.deleted":"0","store.size":"2048"},
				{"health":"green","status":"open","index":"orders-v2","pri":"1","rep":"1","docs.count":"60","docs.deleted":"0","store.size":"2048"}
			]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			_, _ = w.Write([]byte(`[
				{"index":"catalog-v4","shard":"0","prirep":"p","state":"STARTED","docs":"500","store":"524288","node":"es-prod-us-east-data-11","unassigned.reason":null}
			]`))
		case r.URL.Path == "/_cat/nodes":
			_, _ = w.Write([]byte(`[
				{"name":"es-prod-us-east-data-01","ip":"10.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"20","load_1m":"0.8","heap.percent":"55","ram.percent":"60","disk.used_percent":"48.0","disk.avail":"500000000000","disk.total":"1000000000000"},
				{"name":"es-prod-us-east-data-11","ip":"10.0.0.11","node.role":"cdfhilrstw","master":"-","cpu":"88","load_1m":"4.2","heap.percent":"82","ram.percent":"75","disk.used_percent":"91.8","disk.avail":"50000000000","disk.total":"1000000000000"}
			]`))
		case r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[
				{"alias":"catalog-read","index":"catalog-v4","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"false"},
				{"alias":"orders-write","index":"orders-v1","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"},
				{"alias":"orders-write","index":"orders-v2","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"}
			]`))
		case r.URL.Path == "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[
				{"node_name":"es-prod-us-east-data-11","name":"write","active":"8","queue":"12","rejected":"5","completed":"9000","size":"8"}
			]`))
		case strings.HasSuffix(r.URL.Path, "/_mapping"):
			_, _ = w.Write([]byte(`{"catalog-v4":{"mappings":{"properties":{
				"title":{"type":"text","analyzer":"english","fields":{"keyword":{"type":"keyword"}}},
				"variants":{"type":"nested","properties":{"sku":{"type":"keyword"}}}
			}}}}`))
		case strings.HasSuffix(r.URL.Path, "/_analyze"):
			bodyBytes, _ := io.ReadAll(r.Body)
			if state != nil {
				state.setAnalyzeBody(string(bodyBytes))
			}
			_, _ = w.Write([]byte(`{"tokens":[{"token":"wireless","position":0}]}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			vec := strings.TrimRight(strings.Repeat("0.25,", 40), ",")
			longNote := strings.Repeat("stacktrace_segment_", 8)
			_, _ = w.Write([]byte(`{
				"took":5,
				"timed_out":false,
				"_shards":{"total":4,"successful":3,"failed":1,"failures":[{"shard":1,"index":"catalog-old","node":"nodeA","reason":{"type":"query_shard_exception","reason":"failed to create query","caused_by":{"type":"illegal_argument_exception","reason":"vector dims mismatch 768 vs 1536"}}}]},
				"hits":{"total":{"value":2,"relation":"eq"},"hits":[
					{"_index":"catalog-v4","_id":"sku-alpha","_score":1.25,"_source":{"status":"ok","title":"Alpha","vec":[` + vec + `]}},
					{"_index":"catalog-v4","_id":"sku-target","_score":4.80,"_explanation":{"value":4.8,"description":"bm25"},"inner_hits":{"variants":{"hits":{"hits":[{"_id":"v1"}]}}},"_source":{"status":"ok","title":"Target Headphone","note":"` + longNote + `","vec":[` + vec + `]}}
				]}
			}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
}

func TestNarrow84ColumnLayout(t *testing.T) {
	srv := newRegressionMockServer(nil)
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 84, Height: 26})
	m = next.(Model)
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	assertFixedGridBounds(t, m)

	row1, _ := m.renderMasthead()
	if lipgloss.Width(row1) != 84 || !strings.Contains(ansi.Strip(row1), "[RW]") {
		t.Fatalf("expected 84-col [RW] masthead row, width=%d plain=%q", lipgloss.Width(row1), ansi.Strip(row1))
	}
	sampleRW := m.styles.Masthead1RW.Render("X")
	if xIdx := strings.IndexByte(sampleRW, 'X'); xIdx > 0 {
		rwPrefix := sampleRW[:xIdx]
		if strings.Count(row1, rwPrefix) < 2 {
			t.Fatalf("expected Masthead1RW surface prefix re-injected after inner SGR resets, got %q", row1)
		}
	}

	mNoColor := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	mNoColor.health = m.health
	r1NC, _ := mNoColor.renderMasthead()
	if !strings.Contains(r1NC, "[!RW!]") {
		t.Fatalf("expected [!RW!] salience in NO_COLOR mode, got %q", r1NC)
	}

	// Verify MULTI_WRITE_ALIAS and DISK_HIGH_WATERMARK appear on 1 Triage and do not duplicate across passive refreshes.
	triageBefore := len(m.buildTriageItems())
	m.fetchSeq++
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(m.fetchSeq, false)))
	triageAfter := len(m.buildTriageItems())
	if triageBefore != triageAfter || triageAfter < 2 {
		t.Fatalf("expected stable non-duplicating Triage items across passive refresh, got %d -> %d", triageBefore, triageAfter)
	}

	// Verify topology matrix omits microMeter blocks while displaying clean heap/disk percentages.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 110, Height: 26})
	m = next.(Model)
	triageRender := m.View().Content
	if strings.ContainsAny(triageRender, "▰▱") {
		t.Fatalf("expected redundant microMeter bars removed from Triage topology matrix:\n%s", triageRender)
	}

	// Verify node-ordinal preservation under middle truncation.
	subj11 := "REJECTING_REQUESTS (es-prod-us-east-data-11)"
	subj01 := "REJECTING_REQUESTS (es-prod-us-east-data-01)"
	for _, colW := range []int{28, 37, 41} {
		t11 := render.TruncateMiddle(subj11, colW)
		t01 := render.TruncateMiddle(subj01, colW)
		if t11 == t01 || !strings.Contains(t11, "11") {
			t.Fatalf("middle truncation aliased data-11 (%q) with data-01 (%q) at width %d", t11, t01, colW)
		}
	}

	// Verify DISK_HIGH_WATERMARK pivots via Enter to es-prod-us-east-data-11 on ViewNodes with LIVE REJ/S visible.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	m = next.(Model)
	for idx, it := range m.buildTriageItems() {
		if it.Code == "DISK_HIGH_WATERMARK" {
			ts := m.tableStates[ViewTriage]
			ts.Selected = idx
			ts.SelectedKey = it.Key
			m.tableStates[ViewTriage] = ts
			break
		}
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewNodes || m.selectedNodeName() != "es-prod-us-east-data-11" || !m.inspectorOpen {
		t.Fatalf("expected DISK_HIGH_WATERMARK Enter to pivot to data-11 on ViewNodes, got view=%v sel=%q", m.activeView, m.selectedNodeName())
	}
	if !strings.Contains(m.View().Content, "LIVE REJ/S") {
		t.Fatalf("expected compact Thread Pools Inspector to keep LIVE REJ/S visible at 120 cols:\n%s", m.View().Content)
	}
	assertFixedGridBounds(t, m)
}

func TestAnalyzeFieldSelection(t *testing.T) {
	var state regressionMockState
	srv := newRegressionMockServer(&state)
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	m = next.(Model)
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))

	// Verify Q on catalog-v4 (which only has read alias catalog-read) targets concrete index "catalog-v4".
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	tsIdx := m.tableStates[ViewIndices]
	tsIdx.SelectedKey = "catalog-v4"
	m.tableStates[ViewIndices] = tsIdx
	m.syncTableSelection(ViewIndices)
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'Q', Text: "Q"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.targetInput.Text() != "catalog-v4" {
		t.Fatalf("expected Q on index without write-alias to keep concrete index catalog-v4, got %q", m.targetInput.Text())
	}

	// Verify Schema Rail '/' filter focus isolation and bare Enter inserting exact field path ("title").
	m.queryEditing = false
	m.queryPane = QPaneSchema
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	if !m.schemaFiltering {
		t.Fatal("expected '/' on QPaneSchema to start schemaFiltering")
	}
	for _, kp := range pressText("title") {
		next, quitCheck := m.Update(kp)
		if quitCheck != nil {
			t.Fatal("typing inside schemaFilter unexpectedly returned a Cmd")
		}
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	m.queryBuf.SetText("")
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.queryBuf.Text() != "title" {
		t.Fatalf("expected bare Enter on text+keyword field to insert 'title', got %q", m.queryBuf.Text())
	}

	// Verify ':analyze catalog-v4 field=title wireless' sends {"field":"title","text":"wireless"}.
	m.queryEditing = false
	next, _ = m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = next.(Model)
	for _, kp := range pressText("analyze catalog-v4 field=title wireless") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(state.analyzeBody(), `"field":"title"`) {
		t.Fatalf("expected :analyze to send field=title, got body=%s", state.analyzeBody())
	}
	assertFixedGridBounds(t, m)

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.inspectorOpen {
		t.Fatal("expected Esc to close custom :analyze inspector")
	}

	// Run search, filter Hits Table, open Single Hit Detail (soft-wrapped by default), and toggle raw vectors ('v').
	m.queryBuf.SetText(defaultDSLTemplate)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	tableOut := m.View().Content
	if !strings.Contains(tableOut, "_SCORE") || !strings.Contains(tableOut, "vector dims mismatch") {
		t.Fatalf("expected _SCORE column and caused_by partial shard failure banner in [Table]:\n%s", tableOut)
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("Target") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if !m.queryHitDetailOpen || !m.shouldSoftWrapQueryResults() {
		t.Fatal("expected Single Hit Detail to open with soft-wrap enabled by default")
	}
	hitJoined := strings.Join(m.queryHitDetailLines, "\n")
	if !strings.Contains(hitJoined, "sku-target") || !strings.Contains(hitJoined, "_explanation") || !strings.Contains(hitJoined, "inner_hits") {
		t.Fatalf("expected filtered hit sku-target with unstripped _explanation and inner_hits, got:\n%s", hitJoined)
	}
	if !strings.Contains(hitJoined, "numeric_array len=40") {
		t.Fatal("expected vectors compacted by default in Single Hit Detail")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m = next.(Model)
	if !strings.Contains(strings.Join(m.queryHitDetailLines, "\n"), "0.25") {
		t.Fatal("expected 'v' to expand raw vector floats inside Single Hit Detail")
	}

	// Verify 'y e' in REST mode includes --allow-write on mutating POST /_tasks/.../_cancel and scrubs secret query params.
	m.queryHitDetailOpen = false
	m.setQueryMode(QueryModeREST)
	m.methodInput.SetText("POST")
	m.pathInput.SetText("/_tasks/node1:99/_cancel?api_key=leaksecret")
	next, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = next.(Model)
	if !strings.Contains(m.lastYanked, "--allow-write") || strings.Contains(m.lastYanked, "leaksecret") {
		t.Fatalf("expected --allow-write and redacted query param in yanked REST CLI cmd, got %q", m.lastYanked)
	}
}

func TestMutatingSQLWriteGuardAndHistoryPermissions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"acknowledged":true}`))
	}))
	defer srv.Close()

	// 1. In [RO] mode, mutating SQL POST /_plugins/_sql is blocked and query-string secrets in errMsg are redacted.
	cRO, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: false})
	if err != nil {
		t.Fatal(err)
	}
	defer cRO.Close()

	mRO := NewModel(cRO, ui.NewStyles(false), Options{DisableOSClipboard: true})
	mRO.activeView = ViewQuery
	mRO.setQueryMode(QueryModeREST)
	mRO.methodInput.SetText("POST")
	mRO.pathInput.SetText("/_plugins/_sql?api_key=topsecret123")
	mRO.restBodyBuf.SetText(`{"query":"DELETE FROM orders WHERE status = 'old'"}`)

	next, cmd := mRO.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	mRO = next.(Model)
	if cmd != nil || !strings.Contains(mRO.errMsg, "read-only mode blocked POST") {
		t.Fatalf("expected mutating SQL blocked in [RO], got cmd=%v err=%q", cmd, mRO.errMsg)
	}
	if strings.Contains(mRO.errMsg, "topsecret123") {
		t.Fatalf("expected query-string secret redacted in write-guard errMsg, got %q", mRO.errMsg)
	}
	if gotCLI := findYankPayload(mRO.buildQueryYankOptions(), 'e'); !strings.Contains(gotCLI, "--allow-write") {
		t.Fatalf("expected 'y e' for mutating SQL to include --allow-write, got %q", gotCLI)
	}

	// 2. In [RW] mode, mutating SQL POST /_plugins/_sql must trigger OverlayConfirmWrite (y/n).
	cRW, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cRW.Close()

	histDir := t.TempDir()
	histPath := filepath.Join(histDir, "history.jsonl")
	// Pre-create loose 0644 history file to verify atomic 0600 temp-file replacement.
	//nolint:gosec // Intentionally creating a 0644 file in test temp dir to verify saveQueryHistoryToDisk tightens it to 0600.
	if err := os.WriteFile(histPath, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	mRW := NewModel(cRW, ui.NewStyles(false), Options{HistoryPath: histPath, DisableOSClipboard: true})
	mRW.activeView = ViewQuery
	mRW.setQueryMode(QueryModeREST)
	mRW.methodInput.SetText("POST")
	mRW.pathInput.SetText("/_plugins/_sql")
	mRW.restBodyBuf.SetText(`{"query":"DELETE FROM orders WHERE status = 'old'"}`)

	next, cmd = mRW.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	mRW = next.(Model)
	if cmd != nil || mRW.overlay != OverlayConfirmWrite {
		t.Fatalf("expected mutating SQL in [RW] to require OverlayConfirmWrite, got overlay=%v", mRW.overlay)
	}
	next, cmd = mRW.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	mRW = runModelCmd(t, next.(Model), cmd)
	if mRW.overlay != OverlayNone {
		t.Fatalf("expected OverlayConfirmWrite closed after 'y', got %v", mRW.overlay)
	}

	info, err := os.Stat(histPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty saved history file, err=%v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected history.jsonl permissions tightened to 0600, got %04o", info.Mode().Perm())
	}
	dirEntries, err := os.ReadDir(histDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 || dirEntries[0].Name() != "history.jsonl" {
		t.Fatalf("expected zero leftover temp files in history dir, got %v", dirEntries)
	}
}

func TestReadlineCtrlESoftWrapPopupClipAndPureView(t *testing.T) {
	// 1. Readline Ctrl+A / Ctrl+E in TextBuffer moves cursor to BOL/EOL rather than launching $EDITOR;
	// bare 'e' in Query normal mode does not launch $EDITOR; Ctrl+G launches $EDITOR in both modes.
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "/nonexistent-es9s-test-editor")

	m := NewModel(nil, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	m = next.(Model)
	m.activeView = ViewQuery
	m.queryPane = QPaneEditor
	m.queryEditing = true
	m.queryBuf.SetText("SELECT * FROM logs")
	_ = m.queryBuf.HandleKey(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if m.queryBuf.col != 0 {
		t.Fatalf("expected Ctrl+A to move to col 0, got %d", m.queryBuf.col)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	m = next.(Model)
	if cmd != nil || m.queryBuf.col != len("SELECT * FROM logs") {
		t.Fatalf("expected Ctrl+E while editing to move to EOL without spawning editor, col=%d cmd=%v", m.queryBuf.col, cmd)
	}
	_, editCmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if editCmd == nil {
		t.Fatal("expected Ctrl+G while editing to return external editor Cmd")
	}

	m.queryEditing = false
	_, bareECmd := m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	if bareECmd != nil {
		t.Fatal("expected bare 'e' in Query normal mode NOT to launch external editor")
	}
	_, normalCtrlECmd := m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	if normalCtrlECmd == nil {
		t.Fatal("expected Ctrl+E in Query normal mode to return external editor Cmd")
	}
	_, normalCtrlGCmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if normalCtrlGCmd == nil {
		t.Fatal("expected Ctrl+G in Query normal mode to return external editor Cmd")
	}

	// 2. overlayBottomRightCard clips background with empty tail (never "...╭" or "...│" border bleed).
	bgLines := make([]string, 12)
	for i := range bgLines {
		bgLines[i] = strings.Repeat("W", 90)
	}
	cardOut := m.overlayBottomRightCard(bgLines, "y — Yank", []string{" y  index name "})
	for idx, line := range cardOut {
		plain := ansi.Strip(line)
		if strings.Contains(plain, "...╭") || strings.Contains(plain, "...│") || strings.Contains(plain, "...╰") {
			t.Fatalf("row %d leaked '...' ellipsis against popup border: %q", idx, plain)
		}
	}

	// 3. Scroll clamping ("0 dead k presses after G") and 'w' soft-wrap toggle in Split Inspector & Query JSON.
	m.activeView = ViewIndices
	m.indices = []client.IndexInfo{
		{Index: "idx-a", Health: "green", Status: "open"},
		{Index: "idx-b", Health: "yellow", Status: "open"},
	}
	m.syncTableSelection(ViewIndices)
	// Verify pure View(): Row 2 immediately shows 1/2 on first frame without mutating m.tableStates inside View().
	tsBeforeView := m.tableStates[ViewIndices]
	firstFrame := ansi.Strip(m.View().Content)
	tsAfterView := m.tableStates[ViewIndices]
	if tsBeforeView != tsAfterView || !strings.Contains(firstFrame, "1/2") {
		t.Fatalf("expected pure View() with synced 1/2 counter, before=%+v after=%+v", tsBeforeView, tsAfterView)
	}

	longDocLines := make([]string, 60)
	for i := range longDocLines {
		longDocLines[i] = fmt.Sprintf("  \"line_%02d\": %q,", i, strings.Repeat("abcdefghij", 14))
	}
	m.inspectorOpen = true
	m.inspectorFocused = true
	m.inspectorTab = InspIndexDocs
	m.inspectorCacheKey = "0:docs:idx-a"
	m.inspectorLines = longDocLines

	next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	m = next.(Model)
	atBottom := m.inspectorScroll
	if atBottom <= 0 {
		t.Fatalf("expected positive inspector maxOff, got %d", atBottom)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = next.(Model)
	if m.inspectorScroll != atBottom-1 {
		t.Fatalf("expected 1 'k' press after 'G' to move from %d to %d", atBottom, atBottom-1)
	}
	if m.shouldSoftWrapInspector() {
		t.Fatal("expected InspIndexDocs soft-wrap off by default")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = next.(Model)
	if !m.shouldSoftWrapInspector() {
		t.Fatal("expected 'w' to enable soft-wrap in focused Split Inspector")
	}

	// Query JSON view 'G' -> 'k' scroll clamping and 'w' soft-wrap toggle.
	m.closeInspector()
	m.activeView = ViewQuery
	m.queryEditing = false
	m.queryResultView = ResultViewJSON
	m.queryOutput = longDocLines
	m.wrapLines = false
	next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	m = next.(Model)
	qBottom := m.queryRespScroll
	if qBottom <= 0 || qBottom != m.queryResultsMaxScroll() {
		t.Fatalf("expected queryRespScroll=%d to equal exact maxScroll=%d", qBottom, m.queryResultsMaxScroll())
	}
	bottomRendered := m.View().Content
	next, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = next.(Model)
	afterOneKRendered := m.View().Content
	if bottomRendered == afterOneKRendered {
		t.Fatal("expected a single 'k' press after 'G' in Query JSON results to scroll the viewport immediately")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = next.(Model)
	if !m.shouldSoftWrapQueryResults() {
		t.Fatal("expected 'w' to toggle soft-wrap on in Query JSON results")
	}

	// 4. isNumericAnySlice validates all elements and uses >32 threshold with [<numeric_array len=N>].
	mixed := make([]any, 40)
	for i := range mixed {
		mixed[i] = float64(i)
	}
	mixed[35] = "not-a-number"
	if isNumericAnySlice(mixed) {
		t.Fatal("expected mixed slice with string at index 35 to fail isNumericAnySlice")
	}
	pure40 := make([]any, 40)
	for i := range pure40 {
		pure40[i] = json.Number("0.5")
	}
	if got := formatScalarCell(pure40, false); got != "[<numeric_array len=40>]" {
		t.Fatalf("formatScalarCell(40 numbers, raw=false) = %q, want [<numeric_array len=40>]", got)
	}
	if got := formatScalarCell(pure40[:20], false); strings.Contains(got, "numeric_array") {
		t.Fatalf("expected <=32 numeric slice not to compact, got %q", got)
	}
	if got := formatScalarCell(pure40, true); strings.Contains(got, "numeric_array") {
		t.Fatalf("expected rawVectors=true to preserve raw numbers, got %q", got)
	}
}
