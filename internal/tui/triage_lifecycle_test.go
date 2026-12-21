package tui

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/ui"
)

func TestTUIPollingLifecycleAndCircuitBreakerPivots(t *testing.T) {
	var breakerCalls atomic.Int32
	var ilmCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"es-data-01","cluster_name":"prod-diag","version":{"number":"8.17.0"}}`))
		case "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"prod-diag","status":"green","number_of_nodes":2,"number_of_data_nodes":2,"active_primary_shards":4,"active_shards":8,"unassigned_shards":0}`))
		case "/_cat/indices":
			_, _ = w.Write([]byte(`[
				{"health":"green","status":"open","index":"logs-app-000001","pri":"1","rep":"1","docs.count":"500","docs.deleted":"0","store.size":"4096"},
				{"health":"green","status":"open","index":"logs-app-000002","pri":"1","rep":"1","docs.count":"600","docs.deleted":"0","store.size":"8192"}
			]`))
		case "/_cat/shards":
			_, _ = w.Write([]byte(`[
				{"index":"logs-app-000001","shard":"0","prirep":"p","state":"STARTED","docs":"500","store":"4096","node":"es-data-01","unassigned.reason":null},
				{"index":"logs-app-000002","shard":"0","prirep":"p","state":"STARTED","docs":"600","store":"8192","node":"es-data-02","unassigned.reason":null}
			]`))
		case "/_cat/nodes":
			_, _ = w.Write([]byte(`[
				{"name":"es-data-01","ip":"10.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"20","load_1m":"0.5","heap.percent":"55","ram.percent":"60","disk.used_percent":"40.0","disk.avail":"500000000000","disk.total":"1000000000000"},
				{"name":"es-data-02","ip":"10.0.0.2","node.role":"cdfhilrstw","master":"-","cpu":"65","load_1m":"2.1","heap.percent":"78","ram.percent":"70","disk.used_percent":"45.0","disk.avail":"500000000000","disk.total":"1000000000000"}
			]`))
		case "/_cat/tasks":
			_, _ = w.Write([]byte(`[]`))
		case "/_cat/aliases":
			_, _ = w.Write([]byte(`[]`))
		case "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[
				{"node_name":"es-data-02","name":"search","active":"4","queue":"0","rejected":"0","completed":"200","size":"8"}
			]`))
		case "/_ilm/explain":
			ilmCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"indices": {
					"logs-app-000002": {
						"managed": true,
						"policy": "logs-hot-warm",
						"phase": "hot",
						"action": "rollover",
						"step": "ERROR",
						"step_info": {"type": "illegal_argument_exception", "reason": "index.lifecycle.rollover_alias [logs-write] does not point to index"}
					},
					"logs-app-000001": {
						"managed": true,
						"policy": "logs-hot-warm",
						"phase": "hot",
						"action": "rollover",
						"step": "ERROR",
						"step_info": {"type": "illegal_argument_exception", "reason": "index.lifecycle.rollover_alias [logs-write] does not point to index"}
					}
				}
			}`))
		case "/_nodes/stats/breaker":
			breakerCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"nodes": {
					"n2": {
						"name": "es-data-02",
						"breakers": {
							"parent": {"limit_size_in_bytes": 1000, "estimated_size_in_bytes": 950, "overhead": 1.0, "tripped": 3}
						}
					}
				}
			}`))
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
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	m = next.(Model)

	// Initial full fetch (seq=1) queries both ILM and NodeBreakers.
	m = runModelCmd(t, m, m.fetchClusterCmd(m.fetchSeq))
	assertFixedGridBounds(t, m)
	if ilmCalls.Load() != 1 || breakerCalls.Load() != 1 {
		t.Fatalf("expected 1 ILM call and 1 breaker call on initial load, got ilm=%d breaker=%d", ilmCalls.Load(), breakerCalls.Load())
	}

	items := m.buildTriageItems()
	if len(items) != 3 {
		t.Fatalf("expected 3 triage items (correlated JVM_HEAP_HIGH + CIRCUIT_BREAKER_TRIPPED + grouped ILM_POLICY_ERROR), got %d: %+v", len(items), items)
	}

	// Passive poll seq=2 (non-3rd tick) skips NodeBreakers HTTP call, reuses cached breaker state, and avoids duplicating findings.
	m.fetchSeq = 2
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(m.fetchSeq, false)))
	if breakerCalls.Load() != 1 {
		t.Fatalf("expected passive seq=2 poll to reuse cached breakers (1 call), got %d", breakerCalls.Load())
	}
	itemsSeq2 := m.buildTriageItems()
	if len(itemsSeq2) != 3 {
		t.Fatalf("expected stable 3 triage items on passive seq=2 poll without duplication, got %d: %+v", len(itemsSeq2), itemsSeq2)
	}

	// Passive poll seq=3 (3%3 == 0) refreshes NodeBreakers.
	m.fetchSeq = 3
	m = runModelCmd(t, m, m.fetchClusterWithOptsCmd(m.buildFetchOptions(m.fetchSeq, false)))
	if breakerCalls.Load() != 2 {
		t.Fatalf("expected passive seq=3 poll to refresh NodeBreakers (2 calls), got %d", breakerCalls.Load())
	}

	// Verify Enter on CIRCUIT_BREAKER_TRIPPED pivots to 2 Nodes on es-data-02.
	var cbIdx int
	var ilmItem TriageItem
	for idx, it := range m.buildTriageItems() {
		switch it.Code {
		case "CIRCUIT_BREAKER_TRIPPED":
			cbIdx = idx
		case "ILM_POLICY_ERROR":
			ilmItem = it
		}
	}
	ts := m.tableStates[ViewTriage]
	ts.Selected = cbIdx
	ts.SelectedKey = m.buildTriageItems()[cbIdx].Key
	m.tableStates[ViewTriage] = ts

	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewNodes || m.selectedNodeName() != "es-data-02" || !m.inspectorOpen {
		t.Fatalf("expected Enter on CIRCUIT_BREAKER_TRIPPED to pivot to es-data-02 on ViewNodes, got view=%v sel=%q insp=%v", m.activeView, m.selectedNodeName(), m.inspectorOpen)
	}
	assertFixedGridBounds(t, m)

	// Esc closes inspector, second Esc returns to 1 Triage.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.activeView != ViewTriage {
		t.Fatalf("expected Esc to return to ViewTriage, got %v", m.activeView)
	}

	// Verify ILM_POLICY_ERROR / ISM_POLICY_ERROR pivots to 3 Indices filtered to f.Indices[0] ("logs-app-000001").
	if ilmItem.Pivot != PivotIndices || ilmItem.TargetIndex != "logs-app-000001" || ilmItem.Impact != "2 indices" {
		t.Fatalf("unexpected ILM triage item classification: %+v", ilmItem)
	}
	next, cmd = m.PivotTriageToIndices(ilmItem)
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewIndices || m.filters[ViewIndices] != "logs-app-000001" || m.selectedIndexName() != "logs-app-000001" {
		t.Fatalf("expected PivotTriageToIndices to filter ViewIndices to logs-app-000001, got view=%v flt=%q sel=%q", m.activeView, m.filters[ViewIndices], m.selectedIndexName())
	}
	assertFixedGridBounds(t, m)

	// Esc pops pivot scope back to ViewTriage cleanly.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.activeView != ViewTriage || m.filters[ViewIndices] != "" {
		t.Fatalf("expected Esc from pivoted ViewIndices to restore ViewTriage and clear pivot filter, got view=%v flt=%q", m.activeView, m.filters[ViewIndices])
	}
}

func TestClassifyISMPolicyErrorPivot(t *testing.T) {
	f := doctor.Finding{
		Code:     "ISM_POLICY_ERROR",
		Severity: doctor.SeverityWarning,
		Title:    `ISM policy "orders-ism" failed during rollover on .internal-orders-000001`,
		Indices:  []string{".internal-orders-000001"},
	}
	subj, pivot, tNode, tIdx := classifyDoctorFindingPivot(f)
	if pivot != PivotIndices || tNode != "" || tIdx != ".internal-orders-000001" || subj != "ISM_POLICY_ERROR (.internal-orders-000001)" {
		t.Fatalf("unexpected ISM pivot classification: subj=%q pivot=%v node=%q idx=%q", subj, pivot, tNode, tIdx)
	}
}

func TestOperationalFindingsDeduplicationAndIndexPivots(t *testing.T) {
	operationalCodes := []string{
		"CLOSED_INDEX",
		"INDEX_WRITE_BLOCK",
		"ROLLOVER_MISCONFIGURED",
		"MULTI_WRITE_ALIAS",
	}
	for _, code := range operationalCodes {
		if !isLifecycleFinding(code) {
			t.Fatalf("expected isLifecycleFinding(%q) = true", code)
		}
		f := doctor.Finding{
			Code:     code,
			Severity: doctor.SeverityWarning,
			Title:    code + " detected",
			Indices:  []string{"orders-000001", "orders-000002"},
		}
		_, pivot, _, tIdx := classifyDoctorFindingPivot(f)
		if pivot != PivotIndices || tIdx != "orders-000001" {
			t.Fatalf("%s: expected PivotIndices targeting orders-000001, got pivot=%v target=%q", code, pivot, tIdx)
		}

		// Verify mergeCachedExplainFindings never duplicates operational/lifecycle findings from prev.
		merged := mergeCachedExplainFindings([]doctor.Finding{f}, []doctor.Finding{f})
		if len(merged) != 1 {
			t.Fatalf("%s: expected mergeCachedExplainFindings not to duplicate finding, got %d", code, len(merged))
		}
	}

	// Verify Triage does not emit a duplicate local MULTI_WRITE_ALIAS row when doctor already emitted MULTI_WRITE_ALIAS.
	m := NewModel(nil, ui.NewStyles(false), Options{DisableOSClipboard: true})
	m.health = &client.ClusterHealth{ClusterName: "op-test", Status: "green"}
	m.indices = []client.IndexInfo{
		{Index: "orders-000001", Health: "green", Status: "open"},
		{Index: "orders-000002", Health: "green", Status: "open"},
	}
	m.aliases = []client.AliasInfo{
		{Alias: "orders-write", Index: "orders-000001", IsWriteIndex: true},
		{Alias: "orders-write", Index: "orders-000002", IsWriteIndex: true},
	}
	m.doctorRep = &doctor.Report{
		ClusterName: "op-test",
		Status:      "green",
		Findings: []doctor.Finding{
			{
				Code:        "MULTI_WRITE_ALIAS",
				Severity:    doctor.SeverityCritical,
				Title:       `Alias "orders-write" has multiple write indices`,
				Explanation: "writes fail when is_write_index is true on more than one index",
				Indices:     []string{"orders-000001", "orders-000002"},
			},
			{
				Code:        "CLOSED_INDEX",
				Severity:    doctor.SeverityWarning,
				Title:       "Closed index orders-000002",
				Explanation: "index is closed",
				Indices:     []string{"orders-000002"},
			},
		},
	}
	m.syncTableSelection(ViewTriage)

	items := m.buildTriageItems()
	multiCount := 0
	for _, it := range items {
		if it.Code == "MULTI_WRITE_ALIAS" {
			multiCount++
		}
	}
	if multiCount != 1 {
		t.Fatalf("expected exactly 1 MULTI_WRITE_ALIAS triage item (no duplicate local row), got %d in %+v", multiCount, items)
	}

	// Pressing Enter on MULTI_WRITE_ALIAS from doctor must pivot to ViewIndices (not ViewShards unassigned).
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = runModelCmd(t, next.(Model), cmd)
	if m.activeView != ViewIndices || m.unassignedOnly || m.selectedIndexName() != "orders-000001" {
		t.Fatalf("expected Enter on operational finding to pivot to ViewIndices on orders-000001, got view=%v unassignedOnly=%v sel=%q",
			m.activeView, m.unassignedOnly, m.selectedIndexName())
	}
}
