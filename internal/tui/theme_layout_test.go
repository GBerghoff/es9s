package tui

import (
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

func seedPopulatedTUIModel(st ui.Styles, allowWrite bool) Model {
	m := NewModel(nil, st, Options{DisableOSClipboard: true})
	m.readOnly = !allowWrite
	m.profileName = "prod"
	m.info = &client.ClusterInfo{
		Name:        "es-prod-data-01",
		ClusterName: "payments-prod",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.2",
	}
	m.health = &client.ClusterHealth{
		ClusterName:         "payments-prod",
		Status:              "red",
		NumberOfNodes:       3,
		NumberOfDataNodes:   3,
		ActivePrimaryShards: 12,
		ActiveShards:        23,
		UnassignedShards:    2,
	}
	m.doctorRep = &doctor.Report{
		ClusterName: "payments-prod",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.2",
		Status:      "red",
		Summary: doctor.ClusterSummary{
			Nodes:              3,
			DataNodes:          3,
			ActiveShards:       23,
			UnassignedShards:   2,
			MaxHeapPercent:     94.0,
			MaxDiskUsedPercent: 91.5,
		},
		Findings: []doctor.Finding{
			{
				Severity:    doctor.SeverityCritical,
				Code:        "DISK_WATERMARK_BREACH",
				Title:       "Disk watermark exceeded",
				Explanation: "Node es-prod-data-01 exceeded 90% high disk watermark",
				Fix:         "es9s explain --index payments-2026.12.19 --shard 0 --primary",
				Nodes:       []string{"es-prod-data-01"},
				Indices:     []string{"payments-2026.12.19"},
				ShardCount:  2,
			},
		},
	}
	m.nodes = []client.NodeInfo{
		{Name: "es-prod-data-01", IP: "10.0.1.11", Role: "cdfhilmrstw", Master: true, CPUPercent: 78, Load1m: 3.14, HeapPercent: 94, DiskUsedPercent: 91.5, ShardCount: 14},
		{Name: "es-prod-data-02", IP: "10.0.1.12", Role: "cdfhilrstw", Master: false, CPUPercent: 42, Load1m: 1.20, HeapPercent: 68, DiskUsedPercent: 64.2, ShardCount: 9},
	}
	m.nodePressure = map[string]NodePressure{
		"es-prod-data-01": {TotalRejDelta: 15, TotalRejPerSec: 3.0, SearchRejPerSec: 3.0, TotalQueue: 18, SearchQueue: 18},
	}
	m.indices = []client.IndexInfo{
		{Health: "red", Status: "open", Index: "payments-2026.12.19-000042", Primary: 3, Replica: 1, DocsCount: 1250000, DocsDeleted: 80000, StoreBytes: 268435456 * 3},
		{Health: "green", Status: "open", Index: "orders-2026.12.19-000009", Primary: 2, Replica: 1, DocsCount: 42000, DocsDeleted: 100, StoreBytes: 67108864},
	}
	m.aliases = []client.AliasInfo{
		{Alias: "payments-write", Index: "payments-2026.12.19-000042", IsWriteIndex: true},
		{Alias: "orders-read", Index: "orders-2026.12.19-000009", IsWriteIndex: false, HasFilter: true},
	}
	m.shards = []client.ShardInfo{
		{Index: "payments-2026.12.19-000042", Shard: 0, PriRep: "p", Primary: true, State: "UNASSIGNED", Docs: 420000, StoreBytes: 268435456, Node: "", UnassignedReason: "ALLOCATION_FAILED"},
		{Index: "payments-2026.12.19-000042", Shard: 1, PriRep: "p", Primary: true, State: "STARTED", Docs: 415000, StoreBytes: 268435456, Node: "es-prod-data-01"},
	}
	m.tasks = []client.TaskInfo{
		{Node: "es-prod-data-01", Action: "indices:data/write/update/byquery", TaskID: "nodeA:10492", Type: "transport", RunningTime: "18.4s", RunningTimeNs: int64(18 * time.Second), Description: "update-by-query [payments-2026.12.19-000042]"},
		{Node: "es-prod-data-02", Action: "indices:data/write/reindex", TaskID: "nodeB:88310", Type: "transport", RunningTime: "95.0s", RunningTimeNs: int64(95 * time.Second), Description: "reindex from legacy"},
	}
	m.profileList = []profileEntry{
		{Name: "prod", URL: "https://es-prod.internal:9200", Active: true, AuthKind: "api_key"},
		{Name: "staging", URL: "https://es-staging.internal:9200", Active: false, AuthKind: "bearer"},
	}
	m.schemaCache["_all"] = []render.FieldMapping{
		{Path: "@timestamp", Type: "date_nanos"},
		{Path: "is_fraud", Type: "boolean"},
		{Path: "customer", Type: "object"},
		{Path: "status", Type: "keyword"},
	}
	return m
}

func TestBackgroundColorMsgRestylesCachedLinesAndRWMasthead(t *testing.T) {
	m := seedPopulatedTUIModel(ui.NewStylesWithBg(true, true), true)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = next.(Model)

	// Verify dark [RW] masthead avoids dark-red Fail token ("203") on #5f0000 maroon surface.
	row1Dark, _ := m.renderMasthead()
	if !strings.Contains(row1Dark, "38;5;229") {
		t.Fatalf("expected high-contrast 229 token for critical vitals on dark Masthead1RW, got %q", row1Dark)
	}

	// Seed pre-styled cached Inspector (Mappings) and Query JSON + Single Hit Detail lines.
	fields := m.schemaCache["_all"]
	rawMapJSON := `{"properties":{"status":{"type":"keyword"}}}`
	m.activeView = ViewIndices
	m.inspectorOpen = true
	m.inspectorTab = InspIndexMappings
	m.inspectorCacheKey = "0:mappings:payments"
	m.inspectorTitle = "Mappings · payments (4 fields)"
	m.inspectorRawJSON = rawMapJSON
	m.inspectorLines = formatMappingsInspectorLines(fields, rawMapJSON, m.styles)
	m.inspectorCache[m.inspectorCacheKey] = inspectorCacheEntry{
		title:    m.inspectorTitle,
		lines:    m.inspectorLines,
		rawJSON:  rawMapJSON,
		mappings: fields,
	}

	score := 1.5
	rawResp := []byte(`{"took":2,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"payments","_id":"1","_score":1.5,"_source":{"ok":true,"status":"paid"}}]}}`)
	m.applyQueryResult(queryResultMsg{
		mode:         QueryModeDSL,
		envelope:     "200 OK",
		envelopeTone: TonePass,
		rawBytes:     rawResp,
		searchResp: &client.SearchResponse{
			Took:        2,
			TotalHits:   1,
			RawResponse: rawResp,
			Hits:        []client.SearchHit{{Index: "payments", ID: "1", Score: &score, Source: map[string]any{"ok": true, "status": "paid"}}},
		},
	})
	m.queryHitDetailOpen = true
	m.queryHitDetailIdx = 0
	m.rebuildSingleHitDetailLines()

	darkAccent := ui.NewStylesWithBg(true, true).Accent.Render("status")
	lightAccent := ui.NewStylesWithBg(true, false).Accent.Render("status")
	if !strings.Contains(strings.Join(m.queryOutput, "\n"), darkAccent[:8]) {
		t.Fatal("expected dark accent SGR in initial queryOutput")
	}

	// Switch live terminal theme to Light via tea.BackgroundColorMsg.
	next, _ = m.Update(tea.BackgroundColorMsg{Color: color.White})
	m = next.(Model)
	if m.styles.DarkBg {
		t.Fatal("expected DarkBg=false after white BackgroundColorMsg")
	}
	if !strings.Contains(strings.Join(m.inspectorLines, "\n"), "38;5;25") {
		t.Fatalf("expected inspectorLines re-colored with light Accent token 25, got:\n%q", strings.Join(m.inspectorLines, "\n"))
	}
	if !strings.Contains(strings.Join(m.queryOutput, "\n"), lightAccent[:7]) {
		t.Fatalf("expected queryOutput re-colored with light Accent token, got:\n%q", strings.Join(m.queryOutput, "\n"))
	}
	if !strings.Contains(strings.Join(m.queryHitDetailLines, "\n"), "38;5;22") {
		t.Fatalf("expected queryHitDetailLines re-colored with light Pass token 22, got:\n%q", strings.Join(m.queryHitDetailLines, "\n"))
	}

	// Switch back to Dark and ensure cached lines re-color back to dark tokens.
	next, _ = m.Update(tea.BackgroundColorMsg{Color: color.Black})
	m = next.(Model)
	if !m.styles.DarkBg || !strings.Contains(strings.Join(m.queryOutput, "\n"), "38;5;117") {
		t.Fatal("expected queryOutput re-colored back to dark Accent token 117")
	}
}

func TestNoColorZeroEscapesCursorMarkersAndCompactBadges(t *testing.T) {
	m := seedPopulatedTUIModel(ui.NewStyles(false), false)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = next.(Model)

	// 1. Footer in NO_COLOR must render ": cmd" and never "::cmd", with zero ANSI escapes.
	triageOut := m.View().Content
	if strings.Contains(triageOut, "\x1b") {
		t.Fatalf("NO_COLOR Triage leaked ANSI escape:\n%q", triageOut)
	}
	if strings.ContainsAny(triageOut, "●▲✖✓") {
		t.Fatalf("NO_COLOR Triage leaked Unicode status glyph:\n%s", triageOut)
	}
	if strings.Contains(triageOut, "::cmd") || !strings.Contains(triageOut, ": cmd") {
		t.Fatalf("expected ': cmd' without '::cmd' in NO_COLOR footer:\n%s", triageOut)
	}

	// 2. Command Palette in NO_COLOR prefixes selected row with "> :" and resting rows with "  :".
	next, _ = m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = next.(Model)
	cmdView := m.View().Content
	if strings.Contains(cmdView, "\x1b") {
		t.Fatalf("NO_COLOR Command Palette leaked ANSI escape:\n%q", cmdView)
	}
	if !strings.Contains(cmdView, "\n> :triage ") || !strings.Contains(cmdView, "\n  :nodes ") {
		t.Fatalf("expected '> :triage' cursor and '  :nodes' resting row in NO_COLOR Command Palette:\n%s", cmdView)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(Model)
	if !strings.Contains(m.View().Content, "\n> :nodes ") {
		t.Fatalf("expected Down arrow to move '> ' marker to :nodes:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)

	// 3. Query Schema sidebar in NO_COLOR marks active field with ">" and uses bool/obj/date_n badges.
	next, _ = m.Update(tea.KeyPressMsg{Code: '7', Text: "7"})
	m = next.(Model)
	m.queryPane = QPaneSchema
	m.schemaSel = 1 // is_fraud (boolean -> bool)
	qView := m.View().Content
	if strings.Contains(qView, "\x1b") {
		t.Fatalf("NO_COLOR Query Workbench leaked ANSI escape:\n%q", qView)
	}
	if strings.Contains(qView, "boo...") {
		t.Fatalf("boolean badge truncated to boo... in Schema Rail:\n%s", qView)
	}
	if !strings.Contains(qView, "date_n") || !strings.Contains(qView, "bool") || !strings.Contains(qView, "obj") {
		t.Fatalf("expected date_n, bool, and obj schema badges:\n%s", qView)
	}
	foundSchemaCursor := false
	for _, line := range strings.Split(qView, "\n") {
		if strings.HasPrefix(line, ">is_fraud") && strings.Contains(line, "bool") {
			foundSchemaCursor = true
			break
		}
	}
	if !foundSchemaCursor {
		t.Fatalf("expected '>is_fraud ... bool' active marker on QPaneSchema in NO_COLOR:\n%s", qView)
	}

	// 4. Active '/' text search match in NO_COLOR Inspector and Query JSON marks matched line with '>'.
	m.queryPane = QPaneResults
	m.queryResultView = ResultViewJSON
	m.queryRawBytes = []byte(`{"status":"declined","code":502}`)
	m.rebuildQueryJSONLines()
	m.querySearch = "declined"
	m.recomputeQueryMatches()
	qSearchOut := m.View().Content
	if strings.Contains(qSearchOut, "\x1b") || !strings.Contains(qSearchOut, `> "status": "declined"`) {
		t.Fatalf("expected active search match marked with '>' in NO_COLOR Query JSON:\n%s", qSearchOut)
	}
}

func TestHelpOverlayAlignmentAndSoftWrapAt80x24(t *testing.T) {
	for _, hasColor := range []bool{true, false} {
		m := seedPopulatedTUIModel(ui.NewStyles(hasColor), false)
		next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m = next.(Model)
		next, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
		m = next.(Model)

		rawHelp := m.helpLines()
		sawContinuation := false
		sawFullCmdPaletteDesc := false
		for idx, line := range rawHelp {
			plain := ansi.Strip(line)
			if w := lipgloss.Width(line); w > 80 {
				t.Fatalf("color=%v helpLine[%d] width %d > 80: %q", hasColor, idx, w, plain)
			}
			if strings.Contains(plain, ":ctx, :q)") {
				sawFullCmdPaletteDesc = true
			}
			runes := []rune(plain)
			if strings.HasPrefix(plain, strings.Repeat(" ", 31)) && len(strings.TrimSpace(plain)) > 0 {
				sawContinuation = true
				if len(runes) > 31 && runes[31] == ' ' {
					t.Fatalf("color=%v continuation line misaligned past col 31: %q", hasColor, plain)
				}
			}
			if strings.HasPrefix(plain, "  ") && !strings.HasPrefix(plain, "   ") && len(runes) > 31 {
				if lipgloss.Width(string(runes[:31])) != 31 || runes[30] != ' ' || runes[31] == ' ' {
					t.Fatalf("color=%v key row description did not align at col 31: %q", hasColor, plain)
				}
			}
		}
		if !sawContinuation || !sawFullCmdPaletteDesc {
			t.Fatalf("color=%v expected soft-wrapped 31-col continuation preserving full descriptions (cont=%v full=%v)", hasColor, sawContinuation, sawFullCmdPaletteDesc)
		}

		assertFixedGridBounds(t, m)
		next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
		m = next.(Model)
		assertFixedGridBounds(t, m)
		if !strings.Contains(ansi.Strip(m.View().Content), "Cycle persistent per-profile query history") {
			t.Fatalf("color=%v expected G to scroll wrapped help to bottom row:\n%s", hasColor, ansi.Strip(m.View().Content))
		}
	}
}

func Test80x24GridBoundsAndOverlays(t *testing.T) {
	srv := newTUIMockServerWithCounts(nil)
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for _, st := range []ui.Styles{ui.NewStylesWithBg(true, true), ui.NewStylesWithBg(true, false), ui.NewStyles(false)} {
		m := seedPopulatedTUIModel(st, false)
		m.client = c
		next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m = next.(Model)

		// Verify 15s task uses unambiguous 1-col warning TASK badge (never 2-col U+23F1 stopwatch emoji).
		triageView := m.View().Content
		if strings.Contains(triageView, "⏱") || !strings.Contains(ansi.Strip(triageView), "! TASK") {
			t.Fatalf("expected 1-col warning TASK badge on Triage without U+23F1 emoji:\n%s", ansi.Strip(triageView))
		}

		verifyAllViewsAt80x24(t, m)
		verifyOverlayFootersAt80x24(t, m)
	}
}

func verifyAllViewsAt80x24(t *testing.T, m Model) {
	t.Helper()
	for _, key := range []rune{'1', '2', '3', '4', '5', '6', '7'} {
		next, _ := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = next.(Model)
		assertFixedGridBounds(t, m)
		if !m.styles.Color && strings.ContainsAny(m.View().Content, "●▲✖✓") {
			t.Fatalf("NO_COLOR view %c emitted Unicode status glyph:\n%s", key, m.View().Content)
		}

		footerPlain := ansi.Strip(strings.Split(m.View().Content, "\n")[23])
		if strings.Contains(footerPlain, "y y...") || strings.Contains(footerPlain, "Es...") || strings.HasSuffix(strings.TrimSpace(footerPlain), "...") {
			t.Fatalf("view %c sliced footer hint mid-word at 80x24: %q", key, footerPlain)
		}

		if m.activeView != ViewTriage && m.activeView != ViewQuery {
			m.inspectorOpen = true
			m.inspectorTab = defaultInspectorTabForView(m.activeView)
			m.inspectorTitle = "Mappings · payments-2026.12.19-000042 (24 fields)"
			m.inspectorLines = []string{" status                 keyword"}
			assertFixedGridBounds(t, m)
			inspPlain := ansi.Strip(m.View().Content)
			if !strings.Contains(inspPlain, "Tab·z") && !strings.Contains(inspPlain, "Tab focus") {
				t.Fatalf("expected Tab focus / Tab·z indicator preserved on 80-col Split Inspector:\n%s", inspPlain)
			}
			if m.activeView == ViewIndices && !strings.Contains(inspPlain, "Tab·z") {
				t.Fatalf("expected compact Tab·z indicator on 3-tab ViewIndices 80-col Split Inspector:\n%s", inspPlain)
			}
			m.closeInspector()
		}
	}
}

func verifyOverlayFootersAt80x24(t *testing.T, m Model) {
	t.Helper()
	next, _ := m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)

	m.overlay = OverlayProfiles
	assertFixedGridBounds(t, m)
	profFooter := ansi.Strip(strings.Split(m.View().Content, "\n")[23])
	if !strings.Contains(profFooter, "Enter switch · j/k move · Esc close") {
		t.Fatalf("expected contextual Profiles footer hint, got %q", profFooter)
	}
	if drawerLines := m.renderProfilesDrawerLines(min(9, max(3, len(m.profileList)+2))); len(drawerLines) != 4 {
		t.Fatalf("expected 4 dynamic profile drawer lines for 2 profiles, got %d", len(drawerLines))
	}

	m.overlay = OverlayYank
	assertFixedGridBounds(t, m)
	yankFooter := ansi.Strip(strings.Split(m.View().Content, "\n")[23])
	if !strings.Contains(yankFooter, "Enter/key select · j/k move · Esc cancel") {
		t.Fatalf("expected contextual Yank footer hint, got %q", yankFooter)
	}

	m.overlay = OverlaySort
	assertFixedGridBounds(t, m)
	sortFooter := ansi.Strip(strings.Split(m.View().Content, "\n")[23])
	if !strings.Contains(sortFooter, "Enter/key select · j/k move · Esc cancel") {
		t.Fatalf("expected contextual Sort footer hint, got %q", sortFooter)
	}
}

func Test132x38SplitViewPolish(t *testing.T) {
	srv := newTUIMockServerWithCounts(nil)
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	mWide := seedPopulatedTUIModel(ui.NewStylesWithBg(true, true), false)
	mWide.client = c
	next, _ := mWide.Update(tea.WindowSizeMsg{Width: 132, Height: 38})
	mWide = next.(Model)
	next, _ = mWide.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	mWide = next.(Model)
	next, cmd := mWide.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	mWide = runModelCmd(t, next.(Model), cmd)
	assertFixedGridBounds(t, mWide)

	widePlain := ansi.Strip(mWide.View().Content)
	if !strings.Contains(widePlain, "256.0 MB") || strings.Contains(widePlain, "256....") {
		t.Fatalf("expected '256.0 MB' untruncated in 132x38 Shards split view:\n%s", widePlain)
	}
	if strings.Contains(widePlain, "· Explain ·") {
		t.Fatalf("expected redundant 'Explain ·' prefix omitted from Split Inspector header:\n%s", widePlain)
	}
	if !strings.Contains(widePlain, "Tab·z") {
		t.Fatalf("expected right-side Tab·z indicator visible in 63-col Split Inspector header:\n%s", widePlain)
	}
	if !strings.Contains(widePlain, "│ es9s explain") {
		t.Fatalf("expected 1-space left margin after split divider on ExplainText lines:\n%s", widePlain)
	}

	mWide.inspectorFocused = true
	mWide.inspectorSearch = "replica"
	mWide.recomputeInspectorMatches()
	focusedPlain := ansi.Strip(mWide.View().Content)
	if !strings.Contains(focusedPlain, "FOCUSED") || !strings.Contains(focusedPlain, "/replica") {
		t.Fatalf("expected FOCUSED and /replica match indicator visible in 63-col Split Inspector header:\n%s", focusedPlain)
	}
}

func TestNarrowWorkbenchSchemaCollapseAndTableJumpKeys(t *testing.T) {
	m := seedPopulatedTUIModel(ui.NewStyles(true), false)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = next.(Model)

	// Switch to 7 Query Workbench at 80x24: schema sidebar auto-collapses with Ctrl+B hint.
	next, _ = m.Update(tea.KeyPressMsg{Code: '7', Text: "7"})
	m = next.(Model)
	if m.shouldShowQuerySchemaRail(m.width) {
		t.Fatal("expected Workbench schema sidebar auto-collapsed by default at width <= 92")
	}
	narrowPlain := ansi.Strip(m.View().Content)
	if !strings.Contains(narrowPlain, "Ctrl+B schema") {
		t.Fatalf("expected Ctrl+B schema toggle hint in narrow Workbench mode bar:\n%s", narrowPlain)
	}
	assertFixedGridBounds(t, m)

	// Pressing Ctrl+B explicitly opens the schema rail on demand at 80 cols; pressing again closes it.
	next, _ = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	m = next.(Model)
	if !m.shouldShowQuerySchemaRail(m.width) {
		t.Fatal("expected Ctrl+B to open Workbench schema sidebar on demand at width 80")
	}
	assertFixedGridBounds(t, m)

	next, _ = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	m = next.(Model)
	if m.shouldShowQuerySchemaRail(m.width) {
		t.Fatal("expected second Ctrl+B to collapse Workbench schema sidebar")
	}

	// Table navigation: G/End jumps to bottom row, 0/Home/g jumps back to top row.
	m.indices = []client.IndexInfo{
		{Index: "idx-a", Health: "green", Status: "open"},
		{Index: "idx-b", Health: "green", Status: "open"},
		{Index: "idx-c", Health: "green", Status: "open"},
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	m = next.(Model)
	if m.tableStates[ViewIndices].Selected != 2 {
		t.Fatalf("expected G to jump to last row (2), got %d", m.tableStates[ViewIndices].Selected)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: '0', Text: "0"})
	m = next.(Model)
	if m.tableStates[ViewIndices].Selected != 0 {
		t.Fatalf("expected 0 to jump to top row (0), got %d", m.tableStates[ViewIndices].Selected)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	m = next.(Model)
	if m.tableStates[ViewIndices].Selected != 2 {
		t.Fatalf("expected End to jump to last row (2), got %d", m.tableStates[ViewIndices].Selected)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	m = next.(Model)
	if m.tableStates[ViewIndices].Selected != 0 {
		t.Fatalf("expected Home to jump to top row (0), got %d", m.tableStates[ViewIndices].Selected)
	}

	// Verify '?' help overlay documents 0/Home and G/End navigation.
	next, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = next.(Model)
	helpPlain := ansi.Strip(strings.Join(m.helpLines(), "\n"))
	if !strings.Contains(helpPlain, "0/g/Home") || !strings.Contains(helpPlain, "G/End") {
		t.Fatalf("expected help overlay to document 0/g/Home and G/End:\n%s", helpPlain)
	}
}
