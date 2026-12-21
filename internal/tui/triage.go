package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// TriagePivotKind specifies where pressing Enter on a Triage finding navigates.
type TriagePivotKind int

const (
	PivotNone TriagePivotKind = iota
	PivotNode
	PivotShards
	PivotTask
	PivotIndices
	PivotAliases
)

// TriageItem represents one actionable finding row on 1 Triage.
type TriageItem struct {
	Key         string
	Badge       string
	Tone        CellTone
	Code        string
	Subject     string
	Summary     string
	Impact      string
	Fix         string
	Pivot       TriagePivotKind
	TargetNode  string
	TargetIndex string
	TargetTask  string
	TargetAlias string
}

func (m Model) unfilteredTriageCount() int {
	_, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	rc.mu.Lock()
	if rc.triageUnfilteredValid && rc.triageUnfilteredStamp == stamp {
		n := len(rc.triageUnfiltered)
		rc.mu.Unlock()
		return n
	}
	rc.mu.Unlock()

	items := m.buildTriageItemsFiltered("")
	rc.mu.Lock()
	rc.triageUnfilteredStamp = stamp
	rc.triageUnfiltered = items
	rc.triageUnfilteredValid = true
	rc.mu.Unlock()
	return len(items)
}

func (m Model) buildTriageItems() []TriageItem {
	flt := m.filters[ViewTriage]
	_, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := triageCacheKey{stamp: stamp, filter: flt}

	rc.mu.Lock()
	if flt == "" && rc.triageUnfilteredValid && rc.triageUnfilteredStamp == stamp {
		items := rc.triageUnfiltered
		rc.mu.Unlock()
		return items
	}
	if rc.triageValid && rc.triageKey == key {
		items := rc.triageItems
		rc.mu.Unlock()
		return items
	}
	rc.mu.Unlock()

	items := m.buildTriageItemsFiltered(flt)

	rc.mu.Lock()
	rc.triageKey = key
	rc.triageItems = items
	rc.triageValid = true
	if flt == "" {
		rc.triageUnfilteredStamp = stamp
		rc.triageUnfiltered = items
		rc.triageUnfilteredValid = true
	}
	rc.mu.Unlock()
	return items
}

func (m Model) doctorHasFindingCode(code string) bool {
	if m.doctorRep == nil {
		return false
	}
	for _, f := range m.doctorRep.Findings {
		if f.Code == code {
			return true
		}
	}
	return false
}

func (m Model) buildTriageItemsFiltered(flt string) []TriageItem {
	cf := compileFilter(flt)
	items := m.buildLivePressureTriageItems(cf)
	if !m.doctorHasFindingCode("MULTI_WRITE_ALIAS") {
		items = append(items, m.buildMultiWriteAliasTriageItems(cf)...)
	}
	items = append(items, m.buildDoctorTriageItems(cf)...)
	items = append(items, m.buildTaskTriageItems(cf)...)
	return items
}

func (m Model) buildLivePressureTriageItems(cf compiledFilter) []TriageItem {
	if len(m.nodePressure) == 0 {
		return nil
	}
	s := redact.SanitizeInline
	nodeNames := make([]string, 0, len(m.nodePressure))
	for n := range m.nodePressure {
		nodeNames = append(nodeNames, n)
	}
	sort.Strings(nodeNames)

	var items []TriageItem
	for _, n := range nodeNames {
		np := m.nodePressure[n]
		if np.TotalRejDelta <= 0 && np.TotalQueue < 50 {
			continue
		}
		cleanNode := s(n)
		quotedNode := shellQuoteSafe(n)
		var it TriageItem
		if np.TotalRejDelta > 0 {
			badge := "✖ REJECT"
			if !m.styles.Color {
				badge = "X REJECT"
			}
			// Put node name at tail so middle-truncation preserves node ordinal (-01 vs -11).
			it = TriageItem{
				Key:        "rej:" + cleanNode,
				Badge:      badge,
				Tone:       ToneFail,
				Code:       "THREAD_POOL_REJECTIONS",
				Subject:    fmt.Sprintf("REJECTING_REQUESTS (%s)", cleanNode),
				Summary:    fmt.Sprintf("search %.0f/s (q:%d) · write %.0f/s (q:%d)", np.SearchRejPerSec, np.SearchQueue, np.WriteRejPerSec, np.WriteQueue),
				Impact:     fmt.Sprintf("+%.0f rej/s", max(1.0, np.TotalRejPerSec)),
				Fix:        fmt.Sprintf("es9s nodes --node=%s --thread-pools --hot-threads", quotedNode),
				Pivot:      PivotNode,
				TargetNode: n,
			}
		} else {
			badge := "▲ QUEUE"
			if !m.styles.Color {
				badge = "! QUEUE"
			}
			it = TriageItem{
				Key:        "queue:" + cleanNode,
				Badge:      badge,
				Tone:       ToneWarn,
				Code:       "THREAD_POOL_QUEUE_HIGH",
				Subject:    fmt.Sprintf("QUEUE_ELEVATED (%s)", cleanNode),
				Summary:    fmt.Sprintf("search queue %d · write queue %d", np.SearchQueue, np.WriteQueue),
				Impact:     fmt.Sprintf("queue %d", np.TotalQueue),
				Fix:        fmt.Sprintf("es9s nodes --node=%s --thread-pools", quotedNode),
				Pivot:      PivotNode,
				TargetNode: n,
			}
		}
		if cf.matches(it.Badge, it.Code, it.Subject, it.Summary, it.Impact) {
			items = append(items, it)
		}
	}
	return items
}

func (m Model) buildMultiWriteAliasTriageItems(cf compiledFilter) []TriageItem {
	d, _ := m.derivedSnapshot()
	if len(d.multiWriteAliases) == 0 {
		return nil
	}
	s := redact.SanitizeInline
	items := make([]TriageItem, 0, len(d.multiWriteAliases))
	for _, mw := range d.multiWriteAliases {
		al := mw.alias
		targets := mw.sanitizedTargets
		cleanAlias := s(al)
		subj := fmt.Sprintf("MULTI_WRITE_ALIAS (%s)", cleanAlias)
		sum := fmt.Sprintf("alias has %d is_write_index:true targets (%s) - writes will fail", len(targets), strings.Join(targets, ", "))
		badge := "✖ CRIT"
		if !m.styles.Color {
			badge = "X CRIT"
		}
		if !cf.matches(badge, "CRIT", "MULTI_WRITE_ALIAS", subj, sum) {
			continue
		}
		items = append(items, TriageItem{
			Key:         "alias:" + cleanAlias,
			Badge:       badge,
			Tone:        ToneFail,
			Code:        "MULTI_WRITE_ALIAS",
			Subject:     subj,
			Summary:     sum,
			Impact:      fmt.Sprintf("%d write idx", len(targets)),
			Fix:         fmt.Sprintf("es9s aliases --write-only -- %s", shellQuoteSafe(al)),
			Pivot:       PivotAliases,
			TargetAlias: al,
		})
	}
	return items
}

func boundedKeySlice(vals []string, limit int) string {
	if len(vals) == 0 {
		return ""
	}
	if len(vals) <= limit {
		return strings.Join(vals, ",")
	}
	return fmt.Sprintf("%s+%d", strings.Join(vals[:limit], ","), len(vals))
}

func (m Model) buildDoctorTriageItems(cf compiledFilter) []TriageItem {
	if m.doctorRep == nil {
		return nil
	}
	s := redact.SanitizeInline
	items := make([]TriageItem, 0, len(m.doctorRep.Findings))
	seenKeys := make(map[string]int)
	for _, f := range m.doctorRep.Findings {
		tone, badge := ToneAccent, "● INFO"
		if !m.styles.Color {
			badge = "* INFO"
		}
		switch f.Severity {
		case doctor.SeverityCritical:
			tone, badge = ToneFail, "✖ CRIT"
			if !m.styles.Color {
				badge = "X CRIT"
			}
		case doctor.SeverityWarning:
			tone, badge = ToneWarn, "▲ WARN"
			if !m.styles.Color {
				badge = "! WARN"
			}
		}
		subject, pivot, tNode, tIndex := classifyDoctorFindingPivot(f)
		impact := s(f.Code)
		switch {
		case f.ShardCount > 0:
			impact = fmt.Sprintf("%d shards", f.ShardCount)
		case len(f.Nodes) > 0:
			impact = fmt.Sprintf("%d node(s)", len(f.Nodes))
		case len(f.Indices) == 1:
			impact = "1 index"
		case len(f.Indices) > 1:
			impact = fmt.Sprintf("%d indices", len(f.Indices))
		}
		summary := s(f.Explanation)
		if summary == "" {
			summary = s(f.Title)
		}
		if !cf.matches(badge, f.Code, subject, summary, f.Fix) {
			continue
		}
		baseKey := fmt.Sprintf("doc:%s:%s:%s", f.Code, boundedKeySlice(f.Nodes, 3), boundedKeySlice(f.Indices, 3))
		seenKeys[baseKey]++
		stableKey := baseKey
		if seenKeys[baseKey] > 1 {
			stableKey = fmt.Sprintf("%s#%d", baseKey, seenKeys[baseKey])
		}
		items = append(items, TriageItem{
			Key:         stableKey,
			Badge:       badge,
			Tone:        tone,
			Code:        s(f.Code),
			Subject:     subject,
			Summary:     summary,
			Impact:      impact,
			Fix:         s(f.Fix),
			Pivot:       pivot,
			TargetNode:  tNode,
			TargetIndex: tIndex,
		})
	}
	return items
}

func classifyDoctorFindingPivot(f doctor.Finding) (string, TriagePivotKind, string, string) {
	s := redact.SanitizeInline
	if len(f.Nodes) > 0 && isNodeResourceFinding(f.Code) {
		return fmt.Sprintf("%s (%s)", s(f.Code), s(f.Nodes[0])), PivotNode, f.Nodes[0], ""
	}
	if isLifecycleFinding(f.Code) {
		if len(f.Indices) == 1 {
			return fmt.Sprintf("%s (%s)", s(f.Code), s(f.Indices[0])), PivotIndices, "", f.Indices[0]
		}
		if len(f.Indices) > 1 {
			return fmt.Sprintf("%s (%s +%d)", s(f.Code), s(f.Indices[0]), len(f.Indices)-1), PivotIndices, "", f.Indices[0]
		}
		return s(f.Title), PivotIndices, "", ""
	}
	if len(f.Indices) == 1 {
		return fmt.Sprintf("%s (%s)", s(f.Code), s(f.Indices[0])), PivotShards, "", f.Indices[0]
	}
	if len(f.Indices) > 1 {
		// Leave TargetIndex empty so pivoting shows unassigned shards across all affected indices.
		return fmt.Sprintf("%s (%d indices)", s(f.Code), len(f.Indices)), PivotShards, "", ""
	}
	if f.ShardCount > 0 {
		return fmt.Sprintf("%s (%d shards)", s(f.Code), f.ShardCount), PivotShards, "", ""
	}
	return s(f.Title), PivotNone, "", ""
}

// PivotTriageToIndices navigates from a 1 Triage index-lifecycle finding directly to 3 Indices
// filtered and locked onto the offending index.
func (m Model) PivotTriageToIndices(it TriageItem) (tea.Model, tea.Cmd) {
	m.pushPivotTo(ViewIndices, it.Code, it.TargetIndex)
	m.closeInspector()
	m.activeView = ViewIndices
	if isSystemIndex(it.TargetIndex) {
		m.showSystem = true
	}
	m.filters[ViewIndices] = it.TargetIndex
	ts := m.tableStates[ViewIndices]
	ts.SelectedKey = it.TargetIndex
	m.tableStates[ViewIndices] = ts
	m.syncTableSelection(ViewIndices)
	return m, nil
}

func (m Model) buildTaskTriageItems(cf compiledFilter) []TriageItem {
	s := redact.SanitizeInline
	var items []TriageItem
	for _, t := range m.tasks {
		if isInternalMonitorTask(t) || t.RunningTimeNs < int64(10*time.Second) {
			continue
		}
		tone, badge := ToneWarn, "! TASK"
		if t.RunningTimeNs >= int64(60*time.Second) {
			tone, badge = ToneFail, "✖ TASK"
			if !m.styles.Color {
				badge = "X TASK"
			}
		}
		// Keep task ordinal and node suffix legible under middle truncation.
		shortTask := render.TruncateMiddle(s(t.TaskID), 18)
		subj := fmt.Sprintf("%s (%s)", shortTask, s(t.Node))
		desc := s(t.Action)
		if t.Description != "" {
			desc += " · " + s(t.Description)
		}
		if !cf.matches(badge, t.TaskID, t.Node, subj, desc, t.RunningTime) {
			continue
		}
		items = append(items, TriageItem{
			Key:        "task:" + s(t.TaskID),
			Badge:      badge,
			Tone:       tone,
			Code:       "LONG_RUNNING_TASK",
			Subject:    subj,
			Summary:    desc,
			Impact:     s(t.RunningTime),
			Fix:        fmt.Sprintf("es9s req POST '/_tasks/%s/_cancel' --allow-write", safeTaskPathID(t.TaskID)),
			Pivot:      PivotTask,
			TargetNode: t.Node,
			TargetTask: t.TaskID,
		})
	}
	return items
}

func (m Model) activePrecomputedMatrix() precomputedMatrix {
	d, _ := m.derivedSnapshot()
	if m.showSystem {
		return d.matrixAll
	}
	return d.matrixUser
}

func (m Model) renderTriageViewWidth(w, bodyHeight int) []string {
	st := m.styles
	s := redact.SanitizeInline
	w = max(1, w)

	if m.doctorRep == nil && m.health == nil {
		var lines []string
		switch {
		case m.loading:
			lines = []string{st.Dim.Render(render.Truncate(" Connecting and running cluster triage…", w))}
		case m.errMsg != "":
			lines = []string{
				st.Fail.Render(render.Truncate(" Connection / authentication failed:", w)),
				"   " + render.Truncate(s(m.errMsg), max(4, w-4)),
				"",
				st.Dim.Render(render.Truncate(" Press c to switch profile, r to retry, : for commands, or q to quit.", w)),
			}
		default:
			lines = []string{st.Dim.Render(render.Truncate(" No cluster snapshot yet. Press r to refresh.", w))}
		}
		return padLinesToHeight(lines, bodyHeight)
	}

	items := m.buildTriageItems()
	matrixNodes := m.sortedNodesByPressure()
	pm := m.activePrecomputedMatrix()
	hotIndices := pm.hotIndices

	wantMatrixRows := 0
	if len(matrixNodes) > 0 && len(hotIndices) > 0 && bodyHeight >= 9 {
		unassignedExtra := 0
		if m.health != nil && m.health.UnassignedShards > 0 {
			unassignedExtra = 1
		}
		wantMatrixRows = min(bodyHeight/2, 1+min(5, len(matrixNodes))+unassignedExtra)
	}

	findingsHeight := max(3, bodyHeight-wantMatrixRows-1)
	if wantMatrixRows == 0 {
		findingsHeight = max(2, bodyHeight-1)
	}

	out := make([]string, 0, bodyHeight)
	ts := m.tableStates[ViewTriage]
	if len(items) == 0 {
		hdr := renderBandBetween("FINDINGS", "0 ISSUES", w, st)
		out = append(out, hdr)
		if flt := m.filters[ViewTriage]; flt != "" {
			out = append(out, st.Dim.Render(render.Truncate(fmt.Sprintf(" No findings matching /%s (press Esc or X to clear)", s(flt)), w)))
		} else {
			okPrefix := " ● "
			if !st.Color {
				okPrefix = " OK "
			}
			out = append(out, st.Pass.Render(render.Truncate(okPrefix+"Cluster checks healthy - 0 unassigned shards, watermark breaches, or runaway tasks.", w)))
		}
		for len(out) < findingsHeight {
			out = append(out, "")
		}
	} else {
		cols := []Column{
			{Title: "SEV", MinWidth: 8, Weight: 0},
			{Title: "FINDING", MinWidth: 20, Weight: 2, TruncMiddle: true},
			{Title: "EXPLANATION / CONTEXT", MinWidth: 22, Weight: 3},
			{Title: "IMPACT", MinWidth: 11, Weight: 0, RightAlign: true},
		}
		rendered := renderVirtualStyledTable(
			cols,
			len(items),
			func(i int) string { return items[i].Key },
			nil,
			func(i int) TableRow {
				it := items[i]
				return TableRow{
					Key: it.Key,
					Cells: []Cell{
						{Text: it.Badge, Tone: it.Tone},
						{Text: it.Subject, Tone: ToneBright, TruncMiddle: true},
						{Text: it.Summary, Tone: ToneDefault},
						{Text: it.Impact, Tone: it.Tone},
					},
				}
			},
			&ts,
			w,
			findingsHeight,
			"No matching findings",
			st,
		)
		out = append(out, rendered...)
	}

	fixLine := ""
	if len(items) > 0 {
		sel := min(max(0, ts.Selected), len(items)-1)
		if items[sel].Fix != "" {
			fixLine = st.Key.Render(" Fix: ") + st.Dim.Render(render.Truncate(items[sel].Fix, max(8, w-7)))
		}
	}
	out = append(out, render.Truncate(fixLine, w))

	if wantMatrixRows > 0 && len(out) < bodyHeight {
		rem := bodyHeight - len(out)
		out = append(out, m.renderTopologyMatrix(matrixNodes, pm, w, rem)...)
	}

	return padLinesToHeight(out, bodyHeight)
}

func (m Model) sortedNodesByPressure() []client.NodeInfo {
	return m.cachedFilteredNodes("", 0, true)
}

func (m Model) nodeScore(n client.NodeInfo) float64 {
	np := m.nodePressure[n.Name]
	diskPct := 0.0
	if doctor.IsDataCapableRole(n.Role) {
		diskPct = n.DiskUsedPercent
	}
	score := max(n.HeapPercent, max(diskPct, n.CPUPercent))
	if np.TotalRejDelta > 0 {
		score += 1000 + np.TotalRejPerSec
	}
	if diskPct >= 90 || n.HeapPercent >= 92 {
		score += 200
	} else if diskPct >= 85 || n.HeapPercent >= 85 {
		score += 100
	}
	return score
}

func (m Model) renderTopologyMatrix(nodes []client.NodeInfo, pm precomputedMatrix, w, maxRows int) []string {
	hotIndices := pm.hotIndices
	if maxRows <= 1 || len(hotIndices) == 0 {
		return nil
	}
	st := m.styles
	s := redact.SanitizeInline
	w = max(1, w)

	nodeW := min(20, max(12, w/5))
	showMeters := w >= 88
	leftFixedW := 1 + nodeW + 2 // " " + nodeCol + "  "
	if showMeters {
		leftFixedW += 22 // "  heap  95%  disk  91%"
	}

	// Compute fixed column width per hot index so header labels and shard pipes align vertically.
	remW := max(10, w-leftFixedW)
	sepTotal := max(0, len(hotIndices)-1) * 3
	colW := max(8, min(18, (remW-sepTotal)/max(1, len(hotIndices))))

	reserveUnassigned := 0
	if len(pm.unassignedByIdx) > 0 && maxRows >= 3 {
		reserveUnassigned = 1
	}
	nodeLimit := min(len(nodes), maxRows-1-reserveUnassigned)

	titleLeft := "NODE × HOT-INDEX TOPOLOGY"
	if hidden := len(nodes) - nodeLimit; hidden > 0 {
		titleLeft = fmt.Sprintf("NODE × HOT-INDEX TOPOLOGY (+%d nodes)", hidden)
	}
	idxLabels := make([]string, len(hotIndices))
	for i, idxName := range hotIndices {
		lbl := s(idxName)
		if al := m.writeAliasForIndex(idxName); al != "" {
			lbl = s(al) + "★"
		}
		idxLabels[i] = padPlainCell(lbl, colW, false, true)
	}
	hdrPlain := " " + padPlainCell(titleLeft, leftFixedW-1, false, false) + strings.Join(idxLabels, " │ ")
	out := []string{renderSurfaceLine(hdrPlain, w, st.BandHeader, st.Color)}

	for i := 0; i < nodeLimit; i++ {
		n := nodes[i]
		isData := doctor.IsDataCapableRole(n.Role)
		name := s(n.Name)
		if n.Master {
			name += " ★"
		}
		nameCol := padPlainCell(name, nodeW, false, true)
		if n.HeapPercent >= 90 || (isData && n.DiskUsedPercent >= 90) {
			nameCol = applyCellTone(nameCol, ToneFail, st)
		} else if n.HeapPercent >= 85 || (isData && n.DiskUsedPercent >= 85) {
			nameCol = applyCellTone(nameCol, ToneWarn, st)
		} else {
			nameCol = applyCellTone(nameCol, ToneBright, st)
		}

		meterStr := ""
		if showMeters {
			hTone := percentTone(n.HeapPercent, 85, 92)
			dTone := ToneDim
			if isData {
				dTone = percentTone(n.DiskUsedPercent, 85, 90)
			}
			hCell := applyCellTone(fmt.Sprintf("heap %3.0f%%", n.HeapPercent), hTone, st)
			dCell := applyCellTone(fmt.Sprintf("disk %3.0f%%", n.DiskUsedPercent), dTone, st)
			meterStr = "  " + hCell + "  " + dCell
		}

		groups := make([]string, len(hotIndices))
		for gIdx, hIdx := range hotIndices {
			groups[gIdx] = formatShardCellGroupPreSorted(pm.byCell[matrixCellKey{node: n.Name, idx: hIdx}], false, colW, st)
		}
		line := " " + nameCol + meterStr + "  " + strings.Join(groups, st.Dim.Render(" │ "))
		out = append(out, render.Truncate(line, w))
	}

	if reserveUnassigned == 1 {
		uCol := applyCellTone(padPlainCell("unassigned pool", nodeW, false, false), ToneWarn, st)
		padMeters := ""
		if showMeters {
			padMeters = "  " + st.Dim.Render(padPlainCell("unallocated shards", 20, false, false))
		}
		groups := make([]string, len(hotIndices))
		for gIdx, hIdx := range hotIndices {
			groups[gIdx] = formatShardCellGroupPreSorted(pm.unassignedByIdx[hIdx], true, colW, st)
		}
		line := " " + uCol + padMeters + "  " + strings.Join(groups, st.Dim.Render(" │ "))
		out = append(out, render.Truncate(line, w))
	}

	return out
}

func formatShardCellGroupPreSorted(cp []client.ShardInfo, unassigned bool, colW int, st ui.Styles) string {
	if len(cp) == 0 {
		return st.Dim.Render(padPlainCell("·", colW, false, false))
	}

	var badges []string
	usedW := 0
	shown := 0
	for i, sh := range cp {
		pr := "r"
		if sh.Primary {
			pr = "p"
		}
		rawLbl := fmt.Sprintf("%d%s", sh.Shard, pr)
		if unassigned {
			rawLbl = "!" + rawLbl
		}
		rem := len(cp) - i - 1
		reserveMore := 0
		if rem > 0 {
			reserveMore = 3 // " +N"
		}
		sepW := 0
		if len(badges) > 0 {
			sepW = 1
		}
		if len(badges) > 0 && usedW+sepW+len(rawLbl)+reserveMore > colW {
			break
		}
		var styled string
		if unassigned {
			if sh.Primary {
				styled = st.Fail.Render(rawLbl)
			} else {
				styled = st.Warn.Render(rawLbl)
			}
		} else {
			if sh.Primary {
				styled = st.Pass.Render(rawLbl)
			} else {
				styled = st.Value.Render(rawLbl)
			}
		}
		badges = append(badges, styled)
		usedW += sepW + len(rawLbl)
		shown++
	}
	if rem := len(cp) - shown; rem > 0 {
		extra := fmt.Sprintf("+%d", rem)
		if unassigned {
			badges = append(badges, st.Warn.Render(extra))
		} else {
			badges = append(badges, st.Dim.Render(extra))
		}
	}
	joined := strings.Join(badges, " ")
	jw := lipgloss.Width(joined)
	if jw < colW {
		return joined + strings.Repeat(" ", colW-jw)
	}
	return render.Truncate(joined, colW)
}

func percentTone(pct, warnAt, critAt float64) CellTone {
	switch {
	case pct >= critAt:
		return ToneFail
	case pct >= warnAt:
		return ToneWarn
	default:
		return ToneDefault
	}
}
