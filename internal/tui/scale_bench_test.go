package tui

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

func buildSynthetic30kClusterModel(tb testing.TB) Model {
	tb.Helper()

	const (
		numNodes   = 50
		numIndices = 5000
		numAliases = 2000
		numShards  = 30000
		numTasks   = 120
	)

	nodes := make([]client.NodeInfo, numNodes)
	pools := make([]client.ThreadPoolInfo, 0, numNodes*2)
	for i := 0; i < numNodes; i++ {
		role := "cdfhilrstw"
		master := false
		if i < 3 {
			role = "m"
			master = i == 0
		}
		name := fmt.Sprintf("es-prod-data-%02d", i)
		nodes[i] = client.NodeInfo{
			Name:            name,
			IP:              fmt.Sprintf("10.42.%d.%d", i/250, (i%250)+1),
			Role:            role,
			Master:          master,
			CPUPercent:      float64(20 + (i*7)%70),
			Load1m:          1.5 + float64(i%8)*0.4,
			HeapPercent:     float64(45 + (i*5)%46),
			RAMPercent:      72,
			DiskUsedPercent: float64(50 + (i*3)%42),
			DiskAvailBytes:  500 << 30,
			DiskTotalBytes:  2000 << 30,
			ShardCount:      numShards / numNodes,
		}
		pools = append(pools,
			client.ThreadPoolInfo{NodeName: name, Name: "search", Active: 4, Queue: int64(i % 5), Rejected: int64(i % 3), Completed: 10000, Size: 16},
			client.ThreadPoolInfo{NodeName: name, Name: "write", Active: 2, Queue: 0, Rejected: 0, Completed: 8000, Size: 8},
		)
	}

	indices := make([]client.IndexInfo, numIndices)
	for i := 0; i < numIndices; i++ {
		health := "green"
		if i == 0 {
			health = "red"
		} else if i < 12 {
			health = "yellow"
		}
		name := fmt.Sprintf("logs-service-%04d-2026.12", i)
		if i%20 == 0 {
			name = fmt.Sprintf(".ds-metrics-%04d-000001", i)
		} else if i%50 == 1 {
			name = fmt.Sprintf(".internal-sys-%04d", i)
		}
		indices[i] = client.IndexInfo{
			Index:         name,
			Health:        health,
			Status:        "open",
			Primary:       3,
			Replica:       1,
			DocsCount:     int64(100000 + i*37),
			DocsDeleted:   int64((i % 25) * 1200),
			StoreBytes:    int64(50<<20) + int64(i)*65536,
			PriStoreBytes: int64(25<<20) + int64(i)*32768,
		}
	}

	aliases := make([]client.AliasInfo, numAliases)
	for i := 0; i < numAliases; i++ {
		targetIdx := indices[(i*2)%numIndices].Index
		aliases[i] = client.AliasInfo{
			Alias:        fmt.Sprintf("alias-stream-%04d", i%1200),
			Index:        targetIdx,
			IsWriteIndex: i < 1200,
			HasFilter:    i%10 == 0,
		}
	}

	shards := make([]client.ShardInfo, numShards)
	unassignedCount := 0
	for i := 0; i < numShards; i++ {
		idxName := indices[i%numIndices].Index
		shardNum := (i / numIndices) / 2
		primary := (i/numIndices)%2 == 0
		priRep := "r"
		if primary {
			priRep = "p"
		}
		state := "STARTED"
		nodeName := nodes[3+(i%(numNodes-3))].Name
		reason := ""
		if i < 24 {
			state = "UNASSIGNED"
			nodeName = ""
			reason = "NODE_LEFT"
			unassignedCount++
		}
		shards[i] = client.ShardInfo{
			Index:            idxName,
			Shard:            shardNum,
			PriRep:           priRep,
			Primary:          primary,
			State:            state,
			Docs:             25000,
			StoreBytes:       12 << 20,
			Node:             nodeName,
			UnassignedReason: reason,
		}
	}

	tasks := make([]client.TaskInfo, numTasks)
	for i := 0; i < numTasks; i++ {
		durNs := int64(500*time.Millisecond) + int64(i%15)*int64(2*time.Second)
		act := "indices:data/read/search"
		if i%3 == 0 {
			act = "cluster:monitor/nodes/stats"
			durNs = int64(15 * time.Millisecond)
		}
		tasks[i] = client.TaskInfo{
			Node:          nodes[i%numNodes].Name,
			Action:        act,
			TaskID:        fmt.Sprintf("%s:%d", nodes[i%numNodes].Name, 10000+i),
			Type:          "transport",
			RunningTime:   fmt.Sprintf("%dms", durNs/1e6),
			RunningTimeNs: durNs,
			Description:   fmt.Sprintf("indices[%s]", indices[i%50].Index),
		}
	}

	affectedAll := make([]string, numIndices)
	for i := range indices {
		affectedAll[i] = indices[i].Index
	}

	rep := &doctor.Report{
		ClusterName: "scale-prod-30k",
		Flavor:      client.FlavorElasticsearch,
		Version:     "8.17.0",
		Status:      "red",
		Summary: doctor.ClusterSummary{
			Nodes:               numNodes,
			DataNodes:           numNodes - 3,
			ActivePrimaryShards: (numShards - unassignedCount) / 2,
			ActiveShards:        numShards - unassignedCount,
			UnassignedShards:    unassignedCount,
			MaxHeapPercent:      89,
			MaxDiskUsedPercent:  91.0,
		},
		Findings: []doctor.Finding{
			{
				Code:        "NODE_LEFT_UNASSIGNED",
				Severity:    doctor.SeverityCritical,
				Title:       "24 shards unassigned after node left",
				Explanation: "Node left cluster leaving primary and replica shards unallocated.",
				Fix:         "es9s shards --unassigned",
				Indices:     affectedAll,
				ShardCount:  unassignedCount,
			},
		},
	}

	m := NewModel(nil, ui.NewStyles(true), Options{DisableOSClipboard: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 132, Height: 34})
	m = next.(Model)

	snap := clusterSnapshotMsg{
		seq:         m.fetchSeq,
		fetchedAt:   time.Now(),
		pollMs:      42,
		info:        &client.ClusterInfo{ClusterName: "scale-prod-30k", Flavor: client.FlavorElasticsearch, Version: "8.17.0"},
		health:      &client.ClusterHealth{ClusterName: "scale-prod-30k", Status: "red", NumberOfNodes: numNodes, NumberOfDataNodes: numNodes - 3, ActivePrimaryShards: (numShards - unassignedCount) / 2, ActiveShards: numShards - unassignedCount, UnassignedShards: unassignedCount},
		doctor:      rep,
		explainFP:   "red:24:0",
		indices:     indices,
		shards:      shards,
		nodes:       nodes,
		tasks:       tasks,
		aliases:     aliases,
		threadPools: pools,
	}
	next, _ = m.Update(snap)
	m = next.(Model)
	return m
}

func build10kMappingFields() ([]render.FieldMapping, string) {
	const numFields = 10000
	flat := make([]render.FieldMapping, numFields)
	for i := 0; i < numFields; i++ {
		flat[i] = render.FieldMapping{
			Path:      fmt.Sprintf("service.payload.attr_%05d.value", i),
			Type:      "keyword",
			Subfields: []string{"raw:keyword"},
		}
	}
	return flat, `{"mappings":{"properties":{"synthetic":{"type":"keyword"}}}}`
}

func BenchmarkScale30kShardsKeypress(b *testing.B) {
	base := buildSynthetic30kClusterModel(b)
	downKey := tea.KeyPressMsg{Code: 'j', Text: "j"}
	upKey := tea.KeyPressMsg{Code: 'k', Text: "k"}

	views := []struct {
		name string
		view ViewID
	}{
		{"1_Triage", ViewTriage},
		{"2_Nodes", ViewNodes},
		{"3_Indices", ViewIndices},
		{"4_Aliases", ViewAliases},
		{"5_Shards", ViewShards},
		{"6_Tasks", ViewTasks},
	}

	for _, tc := range views {
		b.Run(tc.name, func(b *testing.B) {
			m := base
			next, _ := m.switchWorkspace(tc.view)
			m = next.(Model)
			_ = m.View()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				key := downKey
				if (i/25)%2 == 1 {
					key = upKey
				}
				nm, _ := m.Update(key)
				m = nm.(Model)
				v := m.View()
				if len(v.Content) == 0 {
					b.Fatal("empty view")
				}
			}
		})
	}

	b.Run("Inspector_10kMappings_Scroll", func(b *testing.B) {
		m := base
		next, _ := m.switchWorkspace(ViewIndices)
		m = next.(Model)
		flat, rawJSON := build10kMappingFields()
		lines := formatMappingsInspectorLines(flat, rawJSON, m.styles)
		m.inspectorOpen = true
		m.inspectorFocused = true
		m.inspectorTab = InspIndexMappings
		m.inspectorCacheKey = "0:mappings:bench"
		m.inspectorTitle = "Mappings · bench (10000 fields)"
		m.inspectorLines = lines
		m.inspectorRawJSON = rawJSON
		_ = m.View()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			key := downKey
			if (i/40)%2 == 1 {
				key = upKey
			}
			nm, _ := m.Update(key)
			m = nm.(Model)
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("Inspector_SoftWrap_Scroll", func(b *testing.B) {
		m := base
		next, _ := m.switchWorkspace(ViewShards)
		m = next.(Model)
		explainLines := make([]string, 4000)
		for i := range explainLines {
			explainLines[i] = fmt.Sprintf("  node[%02d] decider=disk_threshold explanation=\"node exceeds high watermark 90%% with long detail message segment %d\"", i%50, i)
		}
		m.inspectorOpen = true
		m.inspectorFocused = true
		m.inspectorTab = InspShardExplain
		m.inspectorCacheKey = "0:explain:bench"
		m.inspectorTitle = "Explain · bench [0p]"
		m.inspectorLines = explainLines
		_ = m.View()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			key := downKey
			if (i/40)%2 == 1 {
				key = upKey
			}
			nm, _ := m.Update(key)
			m = nm.(Model)
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("SnapshotIngest_OnTriage", func(b *testing.B) {
		m := base
		snap := clusterSnapshotMsg{
			seq:         0,
			fetchedAt:   time.Now(),
			pollMs:      35,
			info:        base.info,
			health:      base.health,
			doctor:      base.doctorRep,
			explainFP:   base.lastExplainFP,
			indices:     base.indices,
			shards:      base.shards,
			nodes:       base.nodes,
			tasks:       base.tasks,
			aliases:     base.aliases,
			threadPools: base.threadPools,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			m.fetchSeq++
			snap.seq = m.fetchSeq
			nm, _ := m.Update(snap)
			m = nm.(Model)
		}
	})
}

func TestScale30kShardsViewportVirtualization(t *testing.T) {
	base := buildSynthetic30kClusterModel(t)
	downKey := tea.KeyPressMsg{Code: 'j', Text: "j"}

	// Verify bounded baseKey in Triage even when Finding.Indices has 5,000 entries.
	triageItems := base.buildTriageItems()
	if len(triageItems) == 0 || len(triageItems[0].Key) > 200 {
		t.Fatalf("expected bounded triage key (<200 bytes), got len=%d", len(triageItems))
	}

	// Verify renderVirtualStyledTable only builds visible viewport rows, not all 30,000 rows.
	var builtRows int
	cols := []Column{{Title: "SHARD", MinWidth: 12, Weight: 1}}
	ts := TableState{Selected: 0}
	rendered := renderVirtualStyledTable(
		cols,
		len(base.shards),
		func(i int) string { return formatShardKey(base.shards[i]) },
		nil,
		func(i int) TableRow {
			builtRows++
			return TableRow{Key: formatShardKey(base.shards[i]), Cells: []Cell{{Text: base.shards[i].Index}}}
		},
		&ts,
		120,
		28,
		"none",
		base.styles,
	)
	if len(rendered) != 28 || builtRows != 27 {
		t.Fatalf("expected virtual table to build 27 visible rows for height 28, built=%d lines=%d", builtRows, len(rendered))
	}

	views := []struct {
		name string
		view ViewID
	}{
		{"1_Triage", ViewTriage},
		{"2_Nodes", ViewNodes},
		{"3_Indices", ViewIndices},
		{"4_Aliases", ViewAliases},
		{"5_Shards", ViewShards},
		{"6_Tasks", ViewTasks},
	}

	for _, tc := range views {
		m := base
		next, _ := m.switchWorkspace(tc.view)
		m = next.(Model)
		assertFixedGridBounds(t, m)

		nm, _ := m.Update(downKey)
		m = nm.(Model)
		assertFixedGridBounds(t, m)
	}

	// Verify cached filtered slices reuse backing arrays across consecutive reads and invalidate on state change.
	shardsA := base.filteredShards()
	shardsB := base.filteredShards()
	if len(shardsA) == 0 || &shardsA[0] != &shardsB[0] {
		t.Fatal("expected consecutive filteredShards calls to hit tuiRuntimeCache")
	}
	filteredModel := base
	filteredModel.activeView = ViewShards
	filteredModel.unassignedOnly = true
	if got := len(filteredModel.filteredShards()); got != 23 {
		t.Fatalf("expected 23 user unassigned shards, got %d", got)
	}
	filteredModel.showSystem = true
	if got := len(filteredModel.filteredShards()); got != 24 {
		t.Fatalf("expected 24 total unassigned shards with showSystem=true, got %d", got)
	}

	// Verify 30k-shard _cat/shards 3-tick throttling on ViewTriage and ViewIndices,
	// and immediate refresh if health is nil or shard counts change.
	for _, view := range []ViewID{ViewTriage, ViewIndices} {
		mv := base
		mv.activeView = view
		if opts := mv.buildFetchOptions(2, false); !opts.skipShards {
			t.Fatalf("view %v seq=2: expected _cat/shards skipped on >2000-shard cluster", view)
		}
		if opts := mv.buildFetchOptions(3, false); opts.skipShards {
			t.Fatalf("view %v seq=3: expected _cat/shards refreshed on 3rd tick", view)
		}
		mvNilHealth := mv
		mvNilHealth.health = nil
		if opts := mvNilHealth.buildFetchOptions(2, false); opts.skipShards {
			t.Fatalf("view %v: expected _cat/shards fetched when health is nil", view)
		}
		mvReloc := mv
		hCopy := *mv.health
		hCopy.RelocatingShards = 2
		mvReloc.health = &hCopy
		if opts := mvReloc.buildFetchOptions(2, false); opts.skipShards {
			t.Fatalf("view %v: expected _cat/shards fetched when RelocatingShards changed", view)
		}
	}
	mvShards := base
	mvShards.activeView = ViewShards
	if opts := mvShards.buildFetchOptions(2, false); opts.skipShards {
		t.Fatal("ViewShards must not skip _cat/shards fetches")
	}

	// Verify 10k-field mapping inspector omits 100k-line RAW MAPPING JSON while keeping inspectorRawJSON intact.
	flat, rawJSON := build10kMappingFields()
	mInsp := base
	next, _ := mInsp.switchWorkspace(ViewIndices)
	mInsp = next.(Model)
	lines := formatMappingsInspectorLines(flat, rawJSON, mInsp.styles)
	if len(lines) > 10010 || !strings.Contains(strings.Join(lines[len(lines)-3:], "\n"), "raw mapping JSON omitted for >1,000 fields") {
		t.Fatalf("expected >1,000 field mappings to omit raw JSON lines with hint, got %d lines", len(lines))
	}
	mInsp.inspectorOpen = true
	mInsp.inspectorFocused = true
	mInsp.inspectorTab = InspIndexMappings
	mInsp.inspectorCacheKey = "0:mappings:test"
	mInsp.inspectorLines = lines
	mInsp.inspectorRawJSON = rawJSON
	assertFixedGridBounds(t, mInsp)

	// Verify direct struct literal Model (nil runtimeCache) and direct field mutation invalidate derived cache.
	direct := Model{
		width:       100,
		height:      24,
		activeView:  ViewIndices,
		styles:      ui.NewStyles(false),
		tableStates: map[ViewID]TableState{ViewIndices: {SortCol: 0}},
		filters:     map[ViewID]string{},
		indices:     []client.IndexInfo{{Index: "direct-alpha", Health: "green", Status: "open"}},
		aliases:     []client.AliasInfo{{Alias: "alpha-write", Index: "direct-alpha", IsWriteIndex: true}},
	}
	if !strings.Contains(direct.View().Content, "alpha-write★") {
		t.Fatalf("expected lazy derived cache on direct Model literal:\n%s", direct.View().Content)
	}
	direct.aliases = []client.AliasInfo{{Alias: "alpha-mutated", Index: "direct-alpha", IsWriteIndex: true}}
	if !strings.Contains(direct.View().Content, "alpha-mutated★") {
		t.Fatalf("expected direct slice mutation on Model to invalidate derived cache:\n%s", direct.View().Content)
	}
}

func TestYankCurlSingleLineControlEscape(t *testing.T) {
	// 1. OS-aware shellQuoteSafeForOS and leading '-' / '*' quoting.
	if got := shellQuoteSafeForOS("a'b", "windows"); got != "'a''b'" {
		t.Fatalf("windows shellQuoteSafeForOS = %q, want 'a''b'", got)
	}
	if got := shellQuoteSafeForOS("a'b", "linux"); got != `'a'\''b'` {
		t.Fatalf("posix shellQuoteSafeForOS = %q, want 'a'\\''b'", got)
	}
	if got := shellQuoteSafeForOS("--allow-write", "linux"); got != "'--allow-write'" {
		t.Fatalf("leading-dash arg must be quoted, got %q", got)
	}
	if got := shellQuoteSafeForOS("logs-*", "linux"); got != "'logs-*'" {
		t.Fatalf("wildcard '*' arg must be quoted, got %q", got)
	}

	// 2. formatSafeCurl hardening: single-quote %27 encoding, control/newline scrubbing, method validation, AWS token validation.
	c, err := client.NewWithEnv(config.Resolved{
		URL:        "https://es.us-east-1.amazonaws.com",
		AWSSigV4:   true,
		AWSRegion:  `us-east-1" ; id #`,
		AWSService: `es:evil`,
		Headers:    map[string]string{"X-Safe": "secretval"},
	}, func(k string) string {
		switch k {
		case "AWS_ACCESS_KEY_ID":
			return "AKIAIOSFODNN7EXAMPLE"
		case "AWS_SECRET_ACCESS_KEY":
			return "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	curlCmd := m.formatSafeCurl("POST -o /tmp/pwn", "/idx'break\n\x1b]52;c;x\x07/_search", "")
	if strings.Contains(curlCmd, "-o /tmp/pwn") || strings.Contains(curlCmd, "-X ") {
		t.Fatalf("invalid HTTP method must normalize to GET, got %q", curlCmd)
	}
	if strings.ContainsAny(curlCmd, "\r\n\x1b\x07") {
		t.Fatalf("expected yanked curl command to be single-line and free of control chars, got %q", curlCmd)
	}
	if !strings.Contains(curlCmd, "%27break") || strings.Contains(curlCmd, "idx'break") {
		t.Fatalf("single quote in path must be percent-encoded as %%27, got %q", curlCmd)
	}
	if !strings.Contains(curlCmd, `--aws-sigv4 "aws:amz:$AWS_REGION:es"`) {
		t.Fatalf("malformed AWSRegion/AWSService must fall back safely, got %q", curlCmd)
	}
	if gotHdr := sanitizeCurlHeaderName(`Evil"$(whoami):foo`); gotHdr != "Evilwhoamifoo" {
		t.Fatalf("sanitizeCurlHeaderName = %q, want Evilwhoamifoo", gotHdr)
	}

	// 3. Flag-injection '--' protection vs backwards-compatible normal index CLI command.
	m.indices = []client.IndexInfo{
		{Index: "app-logs", Health: "green", Status: "open"},
		{Index: "--allow-write", Health: "red", Status: "open"},
	}
	m.activeView = ViewIndices
	m.syncTableSelection(ViewIndices) // row 0 is "--allow-write" (red first)
	if got := findYankPayload(m.buildIndexYankOptions(), 'e'); got != "es9s inspect --mappings -- '--allow-write'" {
		t.Fatalf("expected '--' separator for leading-dash index, got %q", got)
	}
	ts := m.tableStates[ViewIndices]
	ts.Selected = 1
	ts.SelectedKey = "app-logs"
	m.tableStates[ViewIndices] = ts
	if got := findYankPayload(m.buildIndexYankOptions(), 'e'); got != "es9s inspect app-logs --mappings" {
		t.Fatalf("expected normal index CLI format preserved, got %q", got)
	}
}

func findYankPayload(opts []YankOption, key rune) string {
	for _, o := range opts {
		if o.Key == key {
			return o.Payload
		}
	}
	return ""
}

func TestTaskCancelPathSegmentEscape(t *testing.T) {
	m := NewModel(nil, ui.NewStyles(false), Options{DisableOSClipboard: true})

	// 1. TaskID path escaping across chords.go, triage.go, inspector.go, and 'C' REST staging.
	evilTaskID := "node1:99/../../prod/_delete_by_query#' ; rm -rf / #"
	m.tasks = []client.TaskInfo{{
		TaskID:        evilTaskID,
		Node:          "node\x1b]52;c;cHdu\x07\u202e1",
		Action:        "indices:data/write/reindex",
		RunningTime:   "95s",
		RunningTimeNs: int64(95 * time.Second),
	}}
	m.doctorRep = &doctor.Report{ClusterName: "sec", Status: "green"}
	m.health = &client.ClusterHealth{ClusterName: "sec", Status: "green"}

	tItems := m.buildTriageItems()
	if len(tItems) == 0 || strings.Contains(tItems[0].Fix, "../../") || !strings.Contains(tItems[0].Fix, "%2F..%2F..") {
		t.Fatalf("expected Triage task cancel Fix to URL-path-escape TaskID, got %+v", tItems)
	}
	tEntry := m.buildTaskInspectorEntry(m.tasks[0])
	cancelLine := tEntry.lines[len(tEntry.lines)-1]
	if strings.Contains(cancelLine, "../../") || !strings.Contains(cancelLine, "%2F..%2F..") || strings.ContainsRune(tEntry.rawJSON, '\u202e') {
		t.Fatalf("expected buildTaskInspectorEntry to escape TaskID in cancel line and BiDi in rawJSON, got line=%q json=%q", cancelLine, tEntry.rawJSON)
	}

	m.activeView = ViewTasks
	m.syncTableSelection(ViewTasks)
	for _, opt := range m.buildTaskYankOptions() {
		if strings.Contains(opt.Payload, "\x1b") || strings.Contains(opt.Payload, "\x07") {
			t.Fatalf("unsanitized control chars in task yank %c: %q", opt.Key, opt.Payload)
		}
		if (opt.Key == 'c' || opt.Key == 'e') && (strings.Contains(opt.Payload, "../../") || !strings.Contains(opt.Payload, "%2F")) {
			t.Fatalf("unescaped path traversal in task cancel yank %c: %q", opt.Key, opt.Payload)
		}
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	m = next.(Model)
	if strings.Contains(m.pathInput.Text(), "../../") || !strings.Contains(m.pathInput.Text(), "%2F..%2F..") {
		t.Fatalf("expected 'C' staged cancel path to URL-escape TaskID, got %q", m.pathInput.Text())
	}

	// 2. Sanitize queryRawBytes yanks (DEL / C1 / BiDi / ESC) & Subfields & :ctx palette rows.
	m.activeView = ViewQuery
	m.queryRawBytes = []byte("{\"msg\":\"hello\u202e\x7fworld\"}")
	jPayload := findYankPayload(m.buildQueryYankOptions(), 'j')
	if strings.ContainsRune(jPayload, '\u202e') || strings.ContainsRune(jPayload, '\x7f') || !strings.Contains(jPayload, `\u202e`) {
		t.Fatalf("expected BiDi & DEL escaped in yanked queryRawBytes, got %q", jPayload)
	}
	evilMapLines := formatMappingsInspectorLines([]render.FieldMapping{{
		Path:      "title",
		Type:      "text",
		Subfields: []string{"kw\x1b]52;c;evil\x07:keyword"},
	}}, "", m.styles)
	if strings.Contains(strings.Join(evilMapLines, "\n"), "\x1b]52") {
		t.Fatalf("expected f.Subfields sanitized in formatMappingsInspectorLines")
	}
	m.profileList = []profileEntry{{Name: "evil\x1b]52;c;x\x07prof", URL: "http://host\x1b[31m:9200"}}
	drawer := strings.Join(m.renderCommandDrawerLines(8), "\n")
	if strings.Contains(drawer, "\x1b]52") || strings.Contains(drawer, "\x1b[31m") {
		t.Fatalf("expected :ctx palette drawer sanitized, got %q", drawer)
	}

	// 3. Isolated 0700 es9s-edit-* directory removal (wiping .swp files) and 4 MiB LimitReader cap.
	editDir, err := os.MkdirTemp("", "es9s-edit-*")
	if err != nil {
		t.Fatal(err)
	}
	editFile := filepath.Join(editDir, "query.json")
	swapFile := filepath.Join(editDir, ".query.json.swp")
	if err := os.WriteFile(editFile, []byte(`{"query":{"match_all":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(swapFile, []byte("vim-swap-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	m = m.handleEditorFinished(editorFinishedMsg{tempPath: editFile})
	if _, statErr := os.Stat(editDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected private es9s-edit-* dir (and .swp file) removed, statErr=%v", statErr)
	}

	bigDir, err := os.MkdirTemp("", "es9s-edit-*")
	if err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(bigDir, "query.json")
	if err := os.WriteFile(bigFile, make([]byte, maxEditorFileBytes+64), 0o600); err != nil {
		t.Fatal(err)
	}
	m = m.handleEditorFinished(editorFinishedMsg{tempPath: bigFile})
	if !strings.Contains(m.errMsg, "exceeds 4 MiB limit") {
		t.Fatalf("expected >4 MiB editor file rejection, got errMsg=%q", m.errMsg)
	}
	if _, statErr := os.Stat(bigDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected oversized es9s-edit-* dir removed on error, statErr=%v", statErr)
	}
}

func TestProfileSwitchScrubsAmbientEnv(t *testing.T) {
	var gotAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"env-prof-cluster","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"env-prof-cluster","status":"green","number_of_nodes":1,"number_of_data_nodes":1}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	t.Setenv("ES_URL", "http://127.0.0.1:1")
	t.Setenv("ES_API_KEY", "wrong:ambient")
	t.Setenv("ES_INSECURE", "true")
	t.Setenv("ES9S_INSECURE", "true")
	t.Setenv("OPENSEARCH_INSECURE", "true")
	t.Setenv("ES_CACERT", "/nonexistent/ambient-ca.pem")
	t.Setenv("ES9S_CERT", "/nonexistent/ambient-cert.pem")
	t.Setenv("ES9S_KEY", "/nonexistent/ambient-key.pem")
	t.Setenv("AWS_PROFILE", "ambient-hijack-profile")
	t.Setenv("ES9S_AWS_REGION", "eu-west-9")
	t.Setenv("TARGET_PROF_KEY", "id1:secretKey1")

	cloudPayload := base64.StdEncoding.EncodeToString([]byte("us-east-1.aws.found.io$abcd1234$efgh5678"))
	cloudID := "prod-deploy:" + cloudPayload

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(cfgPath, &config.File{
		ActiveProfile: "cloud-p",
		Profiles: map[string]config.Profile{
			"cloud-p":  {CloudID: cloudID, APIKeyEnv: "TARGET_PROF_KEY"},
			"env-srv":  {URL: srv.URL, APIKeyEnv: "TARGET_PROF_KEY"},
			"aws-p":    {URL: "https://search-x.us-east-1.es.amazonaws.com", AWSSigV4: true},
			"basic-p":  {URL: srv.URL, User: "elastic", PasswordEnv: " MY_PASS "},
			"bearer-p": {URL: srv.URL, BearerEnv: "MY_TOK"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	entries, _, err := loadProfileEntries(cfgPath, "cloud-p")
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]profileEntry)
	for _, e := range entries {
		byName[e.Name] = e
	}
	if byName["cloud-p"].URL != "https://abcd1234.us-east-1.aws.found.io:443" || byName["cloud-p"].AuthKind != "api_key(env)" {
		t.Fatalf("unexpected cloud-p entry: %+v", byName["cloud-p"])
	}
	if byName["aws-p"].AuthKind != "aws-sigv4" || byName["basic-p"].AuthKind != "basic(env)" || byName["bearer-p"].AuthKind != "bearer(env)" {
		t.Fatalf("unexpected auth kinds: aws=%q basic=%q bearer=%q", byName["aws-p"].AuthKind, byName["basic-p"].AuthKind, byName["bearer-p"].AuthKind)
	}

	m := NewModel(nil, ui.NewStyles(false), Options{ConfigPath: cfgPath, DisableOSClipboard: true})
	next, cmd := m.switchProfile("env-srv")
	m = runModelCmd(t, next.(Model), cmd)
	if m.errMsg != "" || m.profileName != "env-srv" {
		t.Fatalf("switchProfile(env-srv) failed: errMsg=%q", m.errMsg)
	}
	if m.client.Config().Insecure {
		t.Fatal("ambient ES_INSECURE=true must not disable TLS verification on switched profile")
	}
	if m.client.Config().AWSProfile != "" || m.client.Config().AWSRegion != "" {
		t.Fatalf("ambient AWS_PROFILE/ES9S_AWS_REGION must not leak into switched profile, got %+v", m.client.Config())
	}
	wantHeader := "ApiKey " + base64.StdEncoding.EncodeToString([]byte("id1:secretKey1"))
	if got, _ := gotAuth.Load().(string); got != wantHeader {
		t.Fatalf("Authorization header = %q, want %q (ambient ES_API_KEY/ES_URL must not hijack :ctx switch)", got, wantHeader)
	}
}

func TestPPLLegacyEndpointFallbacks(t *testing.T) {
	var mode atomic.Int32 // 0 = fallback to /_ppl, 1 = HTTP-200 embedded error, 2 = partial shard failure
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			if r.URL.Path == "/_plugins/_ppl" || r.URL.Path == "/_opendistro/_ppl" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no handler found"}`))
				return
			}
			if r.URL.Path == "/_ppl" {
				_, _ = w.Write([]byte(`{"schema":[{"name":"host","type":"string"}],"datarows":[["web-01"]]}`))
				return
			}
		case 1:
			// OpenSearch HTTP 200 with embedded error and status 400.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":{"reason":"Invalid Query","details":"line 1:8 mismatched input","type":"SyntaxCheckException"},"status":400}`))
			return
		case 2:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"columns":[{"name":"cnt","type":"long"}],"values":[[42]],"is_partial":true,"_shards":{"total":5,"failed":1}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m.info = &client.ClusterInfo{Flavor: client.FlavorOpenSearch, Version: "3.0.0"}
	m.activeView = ViewQuery
	m.setQueryMode(QueryModePipe)

	// Case 0: /_plugins/_ppl (404) -> /_opendistro/_ppl (404) -> /_ppl (200)
	m = runModelCmd(t, m, m.runPipeWorkbenchCmd("source = logs | head 1"))
	if m.queryEnvelopeTone != TonePass || len(m.queryPipeRows) != 1 || m.queryPipeRows[0][0] != "web-01" {
		t.Fatalf("expected fallback to /_ppl to succeed, tone=%v env=%q rows=%v", m.queryEnvelopeTone, m.queryEnvelope, m.queryPipeRows)
	}

	// Case 1: HTTP 200 with embedded error renders ToneFail rather than green 0 rows.
	mode.Store(1)
	m = runModelCmd(t, m, m.runPipeWorkbenchCmd("source = bad"))
	if m.queryEnvelopeTone != ToneFail || len(m.queryPipeCols) != 0 || !strings.Contains(strings.Join(m.queryOutput, "\n"), "mismatched input") {
		t.Fatalf("expected HTTP-200 embedded PPL error to render as ToneFail, tone=%v env=%q out=%v", m.queryEnvelopeTone, m.queryEnvelope, m.queryOutput)
	}

	// Case 2: ES|QL is_partial:true and _shards.failed:1 renders ToneWarn.
	mode.Store(2)
	m.info = &client.ClusterInfo{Flavor: client.FlavorElasticsearch, Version: "8.17.0"}
	m = runModelCmd(t, m, m.runPipeWorkbenchCmd("FROM logs | STATS cnt = COUNT(*)"))
	if m.queryEnvelopeTone != ToneWarn || !strings.Contains(m.queryEnvelope, "PARTIAL") || !strings.Contains(m.queryEnvelope, "SHARD FAILURES") {
		t.Fatalf("expected partial ES|QL response to surface ToneWarn, tone=%v env=%q", m.queryEnvelopeTone, m.queryEnvelope)
	}
}

func TestAnalyzeDocumentTargetGuard(t *testing.T) {
	var lastPath atomic.Value
	var lastSearchBody atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/logs-stream/_analyze":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"illegal_argument_exception","reason":"request [/logs-stream/_analyze] contains more than one index; [logs-stream] is a data stream"},"status":400}`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/indices/logs-stream"):
			_, _ = w.Write([]byte(`[
				{"health":"green","status":"close","index":".ds-logs-stream-000001","pri":"1","rep":"0"},
				{"health":"green","status":"open","index":".ds-logs-stream-000002","pri":"1","rep":"0"}
			]`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/_analyze"):
			lastPath.Store(r.URL.Path)
			_, _ = w.Write([]byte(`{"tokens":[{"token":"ok","position":0}]}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			b, _ := io.ReadAll(r.Body)
			lastSearchBody.Store(string(b))
			if strings.Contains(string(b), "missing-doc") {
				_, _ = w.Write([]byte(`{"took":1,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"took":1,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"logs-000002","_id":"found","found":true,"_source":{"ok":true}}]}}`))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/_doc/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"_index":"logs-alias","_id":"missing-doc","found":false}`))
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

	m := NewModel(c, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m.indices = []client.IndexInfo{
		{Index: "orders-000001", Status: "open"},
		{Index: "orders-000002", Status: "close"},
		{Index: "orders-000003", Status: "open"},
	}
	m.aliases = []client.AliasInfo{
		{Alias: "orders-all", Index: "orders-000001", IsWriteIndex: false},
		{Alias: "orders-all", Index: "orders-000002", IsWriteIndex: true}, // closed
		{Alias: "orders-all", Index: "orders-000003", IsWriteIndex: false},
	}

	// 1. :analyze on multi-index alias in m.aliases picks newest open index (skipping closed write index).
	next, cmd := m.executeCommand("analyze orders-all hello")
	m = runModelCmd(t, next.(Model), cmd)
	if got, _ := lastPath.Load().(string); got != "/orders-000003/_analyze" {
		t.Fatalf("expected multi-index alias :analyze to resolve to open orders-000003, got %q", got)
	}

	// 2. :analyze on data stream resolves HTTP 400 via CatIndices to open .ds-logs-stream-000002.
	next, cmd = m.executeCommand("analyze logs-stream hello")
	m = runModelCmd(t, next.(Model), cmd)
	if got, _ := lastPath.Load().(string); got != "/.ds-logs-stream-000002/_analyze" {
		t.Fatalf("expected data stream :analyze fallback to /.ds-logs-stream-000002/_analyze, got %q", got)
	}

	// 3. :doc with slash ID ("acct/42/item") goes straight to _search ids query (size: 10).
	next, cmd = m.executeCommand("doc logs-alias acct/42/item")
	m = runModelCmd(t, next.(Model), cmd)
	if body, _ := lastSearchBody.Load().(string); !strings.Contains(body, `"acct/42/item"`) || !strings.Contains(body, `"size":10`) {
		t.Fatalf("expected slash docID to use _search ids size:10, got body=%q", body)
	}

	// 4. :doc returning 404 where _search fallback finds 0 hits keeps the HTTP 404 result.
	next, cmd = m.executeCommand("doc logs-alias missing-doc")
	m = runModelCmd(t, next.(Model), cmd)
	if !strings.Contains(m.inspectorTitle, "HTTP 404") || !strings.Contains(m.inspectorRawJSON, `"found": false`) {
		t.Fatalf("expected 0-hit 404 fallback to preserve HTTP 404 response, title=%q json=%q", m.inspectorTitle, m.inspectorRawJSON)
	}

	// 5. handleDetailResult on index_closed_exception clears stale inspectorRawJSON and shows friendly message.
	m.inspectorCacheKey = "0:docs:closed-idx"
	m.inspectorTitle = "Sample Docs · previous-open-idx"
	m.inspectorLines = []string{"STALE_SECRET_DOC_CONTENT"}
	m.inspectorRawJSON = `{"secret":"STALE"}`
	m = m.handleDetailResult(detailResultMsg{
		profileGen: m.profileGen,
		cacheKey:   "0:docs:closed-idx",
		tab:        InspIndexDocs,
		targetKey:  "closed-idx",
		err:        fmt.Errorf("request failed (HTTP 400): index_closed_exception: closed"),
	})
	if m.inspectorRawJSON != "" || strings.Contains(strings.Join(m.inspectorLines, "\n"), "STALE") || !strings.Contains(m.inspectorTitle, "Closed Index") {
		t.Fatalf("expected stale inspector content cleared on index_closed_exception, title=%q lines=%v raw=%q", m.inspectorTitle, m.inspectorLines, m.inspectorRawJSON)
	}
}

func TestServerlessDegradedPolling(t *testing.T) {
	// 1. Verify doctor.IsDataCapableRole gating.
	for _, nonData := range []string{"-", "m", "mi", "i", "master", "cluster_manager", "ingest", "coordinating", "coordinating_only", "ml"} {
		if doctor.IsDataCapableRole(nonData) {
			t.Fatalf("doctor.IsDataCapableRole(%q) = true, want false", nonData)
		}
	}
	for _, dataRole := range []string{"d", "dh", "w", "c", "f", "s", "cdfhilmrstw", "data", "data_hot", "master,data_warm", "search"} {
		if !doctor.IsDataCapableRole(dataRole) {
			t.Fatalf("doctor.IsDataCapableRole(%q) = false, want true", dataRole)
		}
	}

	coordNode := client.NodeInfo{Name: "coord-01", Role: "-", HeapPercent: 50, DiskUsedPercent: 94.5}
	marker, tone := nodeStatusMarker(coordNode, NodePressure{})
	if marker == "✖" || tone == ToneFail || tone == ToneWarn {
		t.Fatalf("coordinating node high disk must not trigger fail/warn marker, got %q tone=%v", marker, tone)
	}

	// 2. Verify Serverless / AOSS graceful degradation when GET / (403) and /_cluster/health (404) are unsupported.
	srvAOSS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Forbidden"}`))
		case strings.HasPrefix(r.URL.Path, "/_cluster/health"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not supported on serverless"}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"aoss-vectors","pri":"2","rep":"0","docs.count":"100","store.size":"4096"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srvAOSS.Close()

	cAOSS, err := client.New(config.Resolved{URL: srvAOSS.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cAOSS.Close()

	m := NewModel(cAOSS, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m = runModelCmd(t, m, m.fetchClusterCmd(1))
	if m.errMsg != "" || m.health == nil || m.health.Status != "unknown" || len(m.indices) != 1 {
		t.Fatalf("expected serverless TUI snapshot to degrade gracefully, err=%q health=%+v indices=%v", m.errMsg, m.health, m.indices)
	}
	foundHealthWarn := false
	for _, w := range m.partialWarnings {
		if w == "health unavailable" {
			foundHealthWarn = true
		}
	}
	if !foundHealthWarn {
		t.Fatalf("expected 'health unavailable' in partialWarnings, got %v", m.partialWarnings)
	}

	// 3. Verify LifecycleErrorsForFlavor throttling (seq=1 fetches, seq=2 reuses cache, seq=3 refreshes).
	var ilmHits atomic.Int32
	srvLC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"lc","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"lc","status":"green","number_of_nodes":1,"number_of_data_nodes":1}`))
		case "/_all/_ilm/explain", "/_ilm/explain":
			ilmHits.Add(1)
			_, _ = w.Write([]byte(`{"indices":{}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srvLC.Close()

	cLC, err := client.New(config.Resolved{URL: srvLC.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cLC.Close()

	mLC := NewModel(cLC, ui.NewStyles(false), Options{DisableOSClipboard: true})
	mLC = runModelCmd(t, mLC, mLC.fetchClusterCmd(1))
	if ilmHits.Load() != 1 {
		t.Fatalf("seq=1 ilmHits = %d, want 1", ilmHits.Load())
	}
	mLC.fetchSeq = 2
	mLC = runModelCmd(t, mLC, mLC.fetchClusterWithOptsCmd(mLC.buildFetchOptions(2, false)))
	if ilmHits.Load() != 1 {
		t.Fatalf("seq=2 passive poll must reuse cached lifecycle state (1 hit), got %d", ilmHits.Load())
	}
	mLC.fetchSeq = 3
	mLC = runModelCmd(t, mLC, mLC.fetchClusterWithOptsCmd(mLC.buildFetchOptions(3, false)))
	if ilmHits.Load() != 2 {
		t.Fatalf("seq=3 passive poll must refresh lifecycle state (2 hits), got %d", ilmHits.Load())
	}
}

func TestVectorAndSemanticSchemaBadges(t *testing.T) {
	cases := []struct {
		field render.FieldMapping
		want  string
	}{
		{render.FieldMapping{Path: "v1", Type: "dense_vector"}, "vec"},
		{render.FieldMapping{Path: "v2", Type: "knn_vector"}, "vec"},
		{render.FieldMapping{Path: "v3", Type: "sparse_vector"}, "vec"},
		{render.FieldMapping{Path: "v4", Type: "dense_vector[1536]"}, "v1536"},
		{render.FieldMapping{Path: "s1", Type: "semantic_text"}, "sem"},
		{render.FieldMapping{Path: "m1", Type: "match_only_text", Subfields: []string{"keyword:keyword"}}, "txt+kw"},
		{render.FieldMapping{Path: "c1", Type: "constant_keyword"}, "ckw"},
		{render.FieldMapping{Path: "f1", Type: "flattened"}, "flat"},
		{render.FieldMapping{Path: "f2", Type: "flat_object"}, "flat"},
		{render.FieldMapping{Path: "r1", Type: "rank_feature"}, "rank"},
		{render.FieldMapping{Path: "e1", Type: "custom\x1b]52;c;x\x07type"}, "cus..."},
	}
	for _, tc := range cases {
		if got := compactSchemaTypeBadge(tc.field); got != tc.want {
			t.Fatalf("compactSchemaTypeBadge(%+v) = %q, want %q", tc.field, got, tc.want)
		}
	}

	m := NewModel(nil, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m.activeView = ViewQuery
	m.setQueryMode(QueryModeDSL)

	// 'f' on semantic_text emits {"semantic":{"field":path,"query":""}}
	m.insertSchemaFieldIntoQuery(render.FieldMapping{Path: "body_semantic", Type: "semantic_text"}, true)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(m.queryBuf.Text()), &parsed); err != nil {
		t.Fatalf("invalid semantic_text DSL JSON: %v\n%s", err, m.queryBuf.Text())
	}
	if !strings.Contains(m.queryBuf.Text(), `"semantic"`) || !strings.Contains(m.queryBuf.Text(), `"body_semantic"`) {
		t.Fatalf("expected semantic query clause, got:\n%s", m.queryBuf.Text())
	}

	// 'f' on match_only_text with keyword subfield upgrades to .keyword
	m.queryBuf.SetText(defaultDSLTemplate)
	m.insertSchemaFieldIntoQuery(render.FieldMapping{Path: "log.msg", Type: "match_only_text", Subfields: []string{"keyword:constant_keyword"}}, true)
	if !strings.Contains(m.queryBuf.Text(), `"log.msg.keyword"`) {
		t.Fatalf("expected match_only_text clause to upgrade to log.msg.keyword, got:\n%s", m.queryBuf.Text())
	}
}
