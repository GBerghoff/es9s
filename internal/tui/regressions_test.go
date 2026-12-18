package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestBlindUXRegressionsNarrow84MultiClusterRelevanceAndOutage(t *testing.T) {
	// Mock server exercising:
	// - 14-node naming prefix (es-prod-us-east-data-11 at 91.8% disk -> DISK_HIGH_WATERMARK)
	// - Multi-write alias collision (orders-write -> orders-v1 AND orders-v2)
	// - Search response with _score, _explanation, inner_hits, 40-float vector, and partial _shards.failed with caused_by
	var lastAnalyzeBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			buf := make([]byte, 512)
			n, _ := r.Body.Read(buf)
			lastAnalyzeBody = string(buf[:n])
			_, _ = w.Write([]byte(`{"tokens":[{"token":"wireless","position":0}]}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			vec := strings.TrimRight(strings.Repeat("0.25,", 40), ",")
			_, _ = w.Write([]byte(`{
				"took":5,
				"timed_out":false,
				"_shards":{"total":4,"successful":3,"failed":1,"failures":[{"shard":1,"index":"catalog-old","node":"nodeA","reason":{"type":"query_shard_exception","reason":"failed to create query","caused_by":{"type":"illegal_argument_exception","reason":"vector dims mismatch 768 vs 1536"}}}]},
				"hits":{"total":{"value":2,"relation":"eq"},"hits":[
					{"_index":"catalog-v4","_id":"sku-alpha","_score":1.25,"_source":{"status":"ok","title":"Alpha","vec":[` + vec + `]}},
					{"_index":"catalog-v4","_id":"sku-target","_score":4.80,"_explanation":{"value":4.8,"description":"bm25"},"inner_hits":{"variants":{"hits":{"hits":[{"_id":"v1"}]}}},"_source":{"status":"ok","title":"Target Headphone","vec":[` + vec + `]}}
				]}
			}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: true})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify [RW] continuous maroon surface SGR re-injection & 84x26 strict grid bounds!
	m := NewModel(c, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 84, Height: 26})
	m = next.(Model)
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	assertFixedGridBounds(t, m)

	row1, _ := m.renderMasthead()
	// Verify ColorBgMast1RW ("52") is re-injected after inner SGR resets so maroon spans the full bar.
	if strings.Count(row1, "52m") < 2 {
		t.Fatalf("expected Masthead1RW background (52m) re-injected across inner resets, got %q", row1)
	}
	// Verify NO_COLOR [!RW!] salience.
	mNoColor := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	mNoColor.health = m.health
	r1NC, _ := mNoColor.renderMasthead()
	if !strings.Contains(r1NC, "[!RW!]") {
		t.Fatalf("expected [!RW!] salience in NO_COLOR mode, got %q", r1NC)
	}

	// 2. Verify MULTI_WRITE_ALIAS and DISK_HIGH_WATERMARK appear on 1 Triage and DO NOT duplicate on 5s passive poll!
	triageBefore := len(m.buildTriageItems())
	m.fetchSeq++
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(m.fetchSeq, false)))
	triageAfter := len(m.buildTriageItems())
	if triageBefore != triageAfter || triageAfter < 2 {
		t.Fatalf("expected stable non-duplicating Triage items across passive refresh, got %d -> %d", triageBefore, triageAfter)
	}

	// Verify node-ordinal preservation on middle truncation of REJECTING_REQUESTS (es-prod-us-east-data-11).
	subj11 := "REJECTING_REQUESTS (es-prod-us-east-data-11)"
	subj01 := "REJECTING_REQUESTS (es-prod-us-east-data-01)"
	for _, colW := range []int{28, 37, 41} {
		t11 := render.TruncateMiddle(subj11, colW)
		t01 := render.TruncateMiddle(subj01, colW)
		if t11 == t01 || !strings.Contains(t11, "11") {
			t.Fatalf("middle truncation aliased data-11 (%q) with data-01 (%q) at width %d", t11, t01, colW)
		}
	}

	// 3. Verify DISK_HIGH_WATERMARK pivots via Enter directly to es-prod-us-east-data-11 (Row 0 of 2 Nodes)
	// and compact Thread Pools Inspector shows LIVE REJ/S at width=120!
	next, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	m = next.(Model)
	items := m.buildTriageItems()
	for idx, it := range items {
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

	// 4. Verify Q on catalog-v4 (which only has read alias catalog-read) targets concrete index "catalog-v4"!
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	m.closeInspector()
	tsIdx := m.tableStates[ViewIndices]
	tsIdx.SelectedKey = "catalog-v4"
	m.tableStates[ViewIndices] = tsIdx
	m.syncAllTableSelections()
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'Q', Text: "Q"})
	m = runModelCmd(t, next.(Model), cmd)
	if m.targetInput.Text() != "catalog-v4" {
		t.Fatalf("expected Q on index without write-alias to keep concrete index catalog-v4, got %q", m.targetInput.Text())
	}

	// 5. Verify Schema Rail '/' filter focus isolation (typing "variants" + "q" never hijacks keys or quits!)
	// AND bare Enter on "title" inserts "title" (not "title.keyword")!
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
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // commit schema filter
	m = next.(Model)
	m.queryBuf.SetText("")
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // insert selected field path ("title")
	m = next.(Model)
	if m.queryBuf.Text() != "title" {
		t.Fatalf("expected bare Enter on text+keyword field to insert 'title', got %q", m.queryBuf.Text())
	}

	// 6. Verify ':analyze catalog-v4 field=title wireless' sends {"field":"title","text":"wireless"}
	// and splits 7 Query cleanly without chopping or panicking!
	m.queryEditing = false
	next, _ = m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = next.(Model)
	for _, kp := range pressText("analyze catalog-v4 field=title wireless") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(lastAnalyzeBody, `"field":"title"`) {
		t.Fatalf("expected :analyze to send field=title, got body=%s", lastAnalyzeBody)
	}
	assertFixedGridBounds(t, m)
	// Single Esc closes focused custom (:analyze) inspector!
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.inspectorOpen {
		t.Fatal("expected Esc to close custom :analyze inspector")
	}

	// 7. Run search, verify partial shard failure (with caused_by) in [Table], _SCORE column,
	// '/' filter to "sku-target" -> Enter opens sku-target (not sku-alpha!) with _explanation & inner_hits,
	// and 'v' toggles raw vectors live inside Single Hit Detail!
	m.queryBuf.SetText(defaultDSLTemplate)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = runModelCmd(t, next.(Model), cmd)
	tableOut := m.View().Content
	if !strings.Contains(tableOut, "_SCORE") || !strings.Contains(tableOut, "vector dims mismatch") {
		t.Fatalf("expected _SCORE column and caused_by partial shard failure banner in [Table]:\n%s", tableOut)
	}

	// Filter Hits Table via '/' to "Target Headphone" (hit index 1, filtered row 0).
	next, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = next.(Model)
	for _, kp := range pressText("Target") {
		next, _ = m.Update(kp)
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // open Single Hit Detail on filtered row 0!
	m = next.(Model)
	if !m.queryHitDetailOpen {
		t.Fatal("expected Single Hit Detail to open")
	}
	hitJoined := strings.Join(m.queryHitDetailLines, "\n")
	if !strings.Contains(hitJoined, "sku-target") || !strings.Contains(hitJoined, "_explanation") || !strings.Contains(hitJoined, "inner_hits") {
		t.Fatalf("expected filtered hit sku-target with unstripped _explanation and inner_hits, got:\n%s", hitJoined)
	}
	if !strings.Contains(hitJoined, "numeric_array len=40") {
		t.Fatalf("expected vectors compacted by default in Single Hit Detail")
	}
	// Toggle 'v' inside Single Hit Detail -> must expand raw 0.25 floats!
	next, _ = m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	m = next.(Model)
	if !strings.Contains(strings.Join(m.queryHitDetailLines, "\n"), "0.25") {
		t.Fatal("expected 'v' to expand raw vector floats inside Single Hit Detail")
	}

	// 8. Verify 'y e' in REST mode includes --allow-write on mutating POST /_tasks/.../_cancel
	// and scrubs secret query params in Path!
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
