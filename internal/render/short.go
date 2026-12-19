package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/ui"
)

const shortItemLimit = 4

// DoctorShort formats a compact ~4-8 line doctor summary for terminal and AI agent checks.
func DoctorShort(rep *doctor.Report, st ui.Styles) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder
	engine := strings.TrimSpace(sanitizeLine(string(rep.Flavor)) + " " + sanitizeLine(rep.Version))
	if engine == "" {
		engine = "unknown"
	}

	fmt.Fprintf(&b, "cluster: %s (%s)\n", sanitizeLine(rep.ClusterName), engine)
	fmt.Fprintf(&b, "status:  %s (exit=%d)\n", st.HealthBadge(rep.Status), rep.ExitCode)
	fmt.Fprintf(&b, "summary: nodes=%d(%d data) shards=%d(%d pri, %d unass) heap=%.0f%% disk=%.1f%%\n",
		rep.Summary.Nodes,
		rep.Summary.DataNodes,
		rep.Summary.ActiveShards,
		rep.Summary.ActivePrimaryShards,
		rep.Summary.UnassignedShards,
		rep.Summary.MaxHeapPercent,
		rep.Summary.MaxDiskUsedPercent,
	)
	if len(rep.Warnings) > 0 {
		fmt.Fprintf(&b, "warns:   %d (%s)\n", len(rep.Warnings), Truncate(sanitizeLine(rep.Warnings[0]), 90))
	}
	if len(rep.Findings) == 0 {
		fmt.Fprintf(&b, "issues:  %s\n", st.Pass.Render("none"))
		return b.String()
	}

	limit := min(len(rep.Findings), 8)
	seenFix := make(map[string]bool, limit)
	for i := 0; i < limit; i++ {
		f := rep.Findings[i]
		fmt.Fprintf(&b, "issue:   %s %s (%s)\n", severityBadge(f.Severity, st), Truncate(sanitizeLine(f.Title), 64), sanitizeLine(f.Code))
	}
	if len(rep.Findings) > limit {
		fmt.Fprintf(&b, "more:    +%d more finding(s)\n", len(rep.Findings)-limit)
	}
	for i := 0; i < limit; i++ {
		fix := sanitizeLine(rep.Findings[i].Fix)
		if fix == "" || seenFix[fix] {
			continue
		}
		seenFix[fix] = true
		fmt.Fprintf(&b, "fix:     %s\n", fix)
	}
	return b.String()
}

// ExplainShort formats a compact allocation explanation summary.
func ExplainShort(res *ExplainResult, st ui.Styles) string {
	if res == nil || res.Raw == nil {
		return fmt.Sprintf("status:  %s\n", st.Pass.Render("no unassigned shards found"))
	}
	var b strings.Builder
	raw := res.Raw
	role := "replica"
	if raw.Primary {
		role = "primary"
	}

	fmt.Fprintf(&b, "shard:   %s[%d] (%s) state=%s can_allocate=%s\n",
		sanitizeLine(raw.Index),
		raw.Shard,
		role,
		sanitizeLine(raw.CurrentState),
		sanitizeLine(raw.CanAllocate),
	)
	if raw.UnassignedInfo != nil && raw.UnassignedInfo.Reason != "" {
		fmt.Fprintf(&b, "reason:  %s\n", sanitizeLine(raw.UnassignedInfo.Reason))
	}
	if res.Diagnosis != nil {
		fmt.Fprintf(&b, "cause:   %s (%s)\n", Truncate(sanitizeLine(res.Diagnosis.Title), 64), sanitizeLine(res.Diagnosis.Code))
		if res.Diagnosis.Fix != "" {
			fmt.Fprintf(&b, "fix:     %s\n", sanitizeLine(res.Diagnosis.Fix))
		}
	} else if raw.AllocateExplanation != "" {
		fmt.Fprintf(&b, "detail:  %s\n", Truncate(sanitizeLine(raw.AllocateExplanation), 100))
	}

	blocked := collectBlockedNodes(raw.NodeAllocationDecisions)
	if len(blocked) > 0 {
		shown := blocked
		suffix := ""
		if len(blocked) > 3 {
			shown = blocked[:3]
			suffix = fmt.Sprintf(" (+%d more)", len(blocked)-3)
		}
		fmt.Fprintf(&b, "nodes:   %d blocked (%s%s)\n", len(blocked), sanitizeLine(strings.Join(shown, ", ")), suffix)
	}
	return b.String()
}

// InspectShort formats a compact overview of an inspected index.
func InspectShort(res *InspectResult, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "index:   %s\n", sanitizeLine(res.Index))
	if res.Summary != nil {
		fmt.Fprintf(&b, "state:   %s/%s shards=%dp/%dr docs=%d size=%s\n",
			sanitizeLine(res.Summary.Health),
			sanitizeLine(res.Summary.Status),
			res.Summary.Primary,
			res.Summary.Replica,
			res.Summary.DocsCount,
			FormatBytes(res.Summary.StoreBytes),
		)
	}
	if len(res.Aliases) > 0 {
		fmt.Fprintf(&b, "aliases: %s\n", formatInspectAliasesSummary(res.Aliases))
	}
	fmt.Fprintf(&b, "fields:  %s\n", summarizeFieldMappings(res.Mappings, 4))
	if len(res.Settings) > 0 {
		label := "index(es)"
		if len(res.Settings) == 1 {
			label = "index"
		}
		fmt.Fprintf(&b, "settings: %d %s\n", len(res.Settings), label)
	}
	if len(res.SampleDocs) > 0 || res.TotalHits > 0 {
		fmt.Fprintf(&b, "samples: %d of %d hit(s)\n", len(res.SampleDocs), res.TotalHits)
	}
	if len(res.SampleDocs) > 0 {
		compacted := CompactSearchHits(res.SampleDocs)
		limit := min(len(compacted), 5)
		for i := 0; i < limit; i++ {
			h := compacted[i]
			id := Truncate(sanitizeLine(h.ID), 28)
			if id == "" {
				id = "-"
			}
			fmt.Fprintf(&b, "  [%d] %s %s\n", i+1, id, compactHitPreview(h, 120))
		}
		if len(compacted) > limit {
			fmt.Fprintf(&b, "more:    +%d more sample(s)\n", len(compacted)-limit)
		}
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(&b, "warn:    %s\n", sanitizeLine(w))
	}
	if res.SampleWarning != "" {
		fmt.Fprintf(&b, "warn:    %s\n", sanitizeLine(res.SampleWarning))
	}
	return b.String()
}

func formatInspectAliasesSummary(aliases []client.AliasInfo) string {
	if len(aliases) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(aliases))
	for _, a := range aliases {
		entry := sanitizeLine(a.Alias)
		if a.Index != "" {
			entry += "->" + sanitizeLine(a.Index)
		}
		var flags []string
		if a.IsWriteIndex {
			flags = append(flags, "write=true")
		} else {
			flags = append(flags, "write=false")
		}
		if a.HasFilter {
			flags = append(flags, "filtered")
		}
		entry += "(" + strings.Join(flags, ",") + ")"
		parts = append(parts, entry)
	}
	if len(parts) > 6 {
		return strings.Join(parts[:6], ", ") + fmt.Sprintf(" (+%d more)", len(parts)-6)
	}
	return strings.Join(parts, ", ")
}

// SearchShort formats a compact summary of search hits.
func SearchShort(res *client.SearchResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	rel := sanitizeLine(res.TotalRel)
	if rel == "" {
		rel = "eq"
	}
	fmt.Fprintf(&b, "hits:    %d (%s) returned=%d took=%dms timed_out=%v\n",
		res.TotalHits,
		rel,
		len(res.Hits),
		res.Took,
		res.TimedOut,
	)
	if res.ShardFailed > 0 {
		fmt.Fprintf(&b, "warn:    partial results (%d of %d shard(s) failed)\n", res.ShardFailed, res.ShardTotal)
	}
	if len(res.Aggregations) > 0 {
		fmt.Fprintf(&b, "aggs:    %d aggregation(s)\n", len(res.Aggregations))
	}
	if len(res.Hits) == 0 {
		fmt.Fprintf(&b, "docs:    %s\n", st.Dim.Render("none"))
		return b.String()
	}

	compacted := CompactSearchHits(res.Hits)
	limit := min(len(compacted), shortItemLimit)
	for i := 0; i < limit; i++ {
		h := compacted[i]
		fmt.Fprintf(&b, "  [%d] %s/%s %s\n",
			i+1,
			Truncate(sanitizeLine(h.Index), 36),
			Truncate(sanitizeLine(h.ID), 22),
			compactHitPreview(h, 120),
		)
	}
	if len(compacted) > limit {
		fmt.Fprintf(&b, "more:    +%d more hit(s)\n", len(compacted)-limit)
	}
	return b.String()
}

const shortTabularRowLimit = 10

// TabularShort formats an ultra-compact 4-12 line summary of an ES|QL or PPL tabular response.
func TabularShort(res *TabularResult, st ui.Styles) string {
	if res == nil {
		return ""
	}
	dialect := strings.TrimSpace(sanitizeLine(res.Dialect))
	if dialect == "" {
		dialect = "query"
	}
	rowWord := "rows"
	if res.RowCount == 1 {
		rowWord = "row"
	}

	colNames := make([]string, 0, min(len(res.Columns), 8)+1)
	for i, c := range res.Columns {
		if i == 8 {
			colNames = append(colNames, fmt.Sprintf("+%d", len(res.Columns)-8))
			break
		}
		colNames = append(colNames, sanitizeLine(c.Name))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d %s cols=[%s]", dialect, res.RowCount, rowWord, strings.Join(colNames, ", "))
	if res.Took != nil {
		fmt.Fprintf(&b, " took=%dms", *res.Took)
	}
	if res.Truncated && res.TotalRows > res.RowCount {
		fmt.Fprintf(&b, " total=%d", res.TotalRows)
	}
	if res.IsPartial {
		fmt.Fprintf(&b, " %s", st.Warn.Render("[PARTIAL]"))
	}
	b.WriteByte('\n')

	if len(res.Rows) == 0 {
		fmt.Fprintf(&b, "  %s\n", st.Dim.Render("none"))
		return b.String()
	}

	limit := min(len(res.Rows), shortTabularRowLimit)
	for i := 0; i < limit; i++ {
		fmt.Fprintf(&b, "  %s\n", formatTabularShortRow(res.Columns, res.Rows[i]))
	}
	total := len(res.Rows)
	if res.Truncated && res.TotalRows > total {
		total = res.TotalRows
	}
	if total > limit {
		fmt.Fprintf(&b, "more:    +%d more row(s)\n", total-limit)
	}
	return b.String()
}

func formatTabularShortRow(cols []TabularColumn, row []any) string {
	parts := make([]string, 0, len(row))
	for i, cell := range row {
		name := fmt.Sprintf("col%d", i+1)
		if i < len(cols) && strings.TrimSpace(cols[i].Name) != "" {
			name = sanitizeLine(strings.TrimSpace(cols[i].Name))
		}
		val := formatTabularCell(cell)
		if _, isStr := cell.(string); isStr && !strings.HasPrefix(val, "[<numeric_array ") {
			if val == "" || strings.ContainsAny(val, " \t=\"") {
				val = `"` + strings.ReplaceAll(val, `"`, `\"`) + `"`
			}
		}
		parts = append(parts, name+"="+val)
	}
	return Truncate(strings.Join(parts, " "), 140)
}

// IndicesShort formats a compact summary of cluster indices.
func IndicesShort(indices []client.IndexInfo, st ui.Styles) string {
	if len(indices) == 0 {
		return st.Dim.Render("indices: 0 matched") + "\n"
	}
	var green, yellow, red int
	var totalDocs, totalBytes int64
	for _, idx := range indices {
		switch strings.ToLower(strings.TrimSpace(idx.Health)) {
		case "green":
			green++
		case "yellow":
			yellow++
		case "red":
			red++
		}
		totalDocs += idx.DocsCount
		totalBytes += idx.StoreBytes
	}

	var b strings.Builder
	fmt.Fprintf(&b, "indices: %d total (green=%d yellow=%d red=%d) docs=%d size=%s\n",
		len(indices), green, yellow, red, totalDocs, FormatBytes(totalBytes))

	ordered := prioritizeIndices(indices)
	limit := min(len(ordered), shortItemLimit)
	for i := 0; i < limit; i++ {
		idx := ordered[i]
		statusTag := ""
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			statusTag = " (closed)"
		}
		fmt.Fprintf(&b, "  %s %s%s %dp/%dr docs=%d size=%s\n",
			PadRight(sanitizeLine(idx.Health), 6),
			Truncate(sanitizeLine(idx.Index), 44),
			statusTag,
			idx.Primary,
			idx.Replica,
			idx.DocsCount,
			FormatBytes(idx.StoreBytes),
		)
	}
	if len(ordered) > limit {
		fmt.Fprintf(&b, "more:    +%d more index(es)\n", len(ordered)-limit)
	}
	return b.String()
}

// ShardsShort formats a compact summary of shard distribution and unassigned shards.
func ShardsShort(shards []client.ShardInfo, st ui.Styles) string {
	if len(shards) == 0 {
		return st.Dim.Render("shards:  0 matched") + "\n"
	}
	var started, unassigned, initCount, reloc int
	for _, sh := range shards {
		switch strings.ToUpper(strings.TrimSpace(sh.State)) {
		case "STARTED":
			started++
		case "UNASSIGNED":
			unassigned++
		case "INITIALIZING":
			initCount++
		case "RELOCATING":
			reloc++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "shards:  %d total (started=%d unassigned=%d init=%d reloc=%d)\n",
		len(shards), started, unassigned, initCount, reloc)

	ordered := prioritizeShards(shards)
	limit := min(len(ordered), shortItemLimit)
	for i := 0; i < limit; i++ {
		sh := ordered[i]
		prirep := sanitizeLine(sh.PriRep)
		if prirep == "" {
			if sh.Primary {
				prirep = "p"
			} else {
				prirep = "r"
			}
		}
		extra := ""
		if sh.Node != "" {
			extra = " node=" + Truncate(sanitizeLine(sh.Node), 18)
		}
		if sh.UnassignedReason != "" {
			extra += " reason=" + Truncate(sanitizeLine(sh.UnassignedReason), 24)
		}
		fmt.Fprintf(&b, "  %s[%d](%s) %s%s\n",
			Truncate(sanitizeLine(sh.Index), 40),
			sh.Shard,
			prirep,
			sanitizeLine(sh.State),
			extra,
		)
	}
	if len(ordered) > limit {
		fmt.Fprintf(&b, "more:    +%d more shard(s)\n", len(ordered)-limit)
	}
	return b.String()
}

// NodesShort formats a compact summary of cluster nodes and peak resource usage.
func NodesShort(nodes []client.NodeInfo, st ui.Styles) string {
	if len(nodes) == 0 {
		return st.Dim.Render("nodes:   0 matched") + "\n"
	}
	var maxHeap, maxDataDisk, maxAnyDisk float64
	var totalShards int
	hasDataNode := false
	for _, n := range nodes {
		if n.HeapPercent > maxHeap {
			maxHeap = n.HeapPercent
		}
		if n.DiskUsedPercent > maxAnyDisk {
			maxAnyDisk = n.DiskUsedPercent
		}
		if doctor.IsDataCapableRole(n.Role) {
			hasDataNode = true
			if n.DiskUsedPercent > maxDataDisk {
				maxDataDisk = n.DiskUsedPercent
			}
		}
		totalShards += n.ShardCount
	}
	maxDisk := maxAnyDisk
	if hasDataNode {
		maxDisk = maxDataDisk
	}

	var b strings.Builder
	fmt.Fprintf(&b, "nodes:   %d total  max_heap=%.0f%%  max_disk=%.1f%%  shards=%d\n",
		len(nodes), maxHeap, maxDisk, totalShards)

	limit := min(len(nodes), shortItemLimit)
	for i := 0; i < limit; i++ {
		n := nodes[i]
		master := ""
		if n.Master {
			master = "*"
		}
		fmt.Fprintf(&b, "  %s%s (%s) cpu=%.0f%% heap=%.0f%% disk=%.1f%% shards=%d\n",
			Truncate(sanitizeLine(n.Name), 20),
			master,
			Truncate(sanitizeLine(n.Role), 8),
			n.CPUPercent,
			n.HeapPercent,
			n.DiskUsedPercent,
			n.ShardCount,
		)
	}
	if len(nodes) > limit {
		fmt.Fprintf(&b, "more:    +%d more node(s)\n", len(nodes)-limit)
	}
	return b.String()
}

// ThreadPoolsShort formats a compact summary of thread-pool activity, queues, and rejections.
func ThreadPoolsShort(pools []client.ThreadPoolInfo, st ui.Styles) string {
	if len(pools) == 0 {
		return st.Dim.Render("pools:   0 matched") + "\n"
	}
	var active, queued, rejected int64
	for _, tp := range pools {
		active += tp.Active
		queued += tp.Queue
		rejected += tp.Rejected
	}

	var b strings.Builder
	fmt.Fprintf(&b, "pools:   %d entries  active=%d  queued=%d  rejected=%d\n",
		len(pools), active, queued, rejected)

	ordered := make([]client.ThreadPoolInfo, len(pools))
	copy(ordered, pools)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Rejected != ordered[j].Rejected {
			return ordered[i].Rejected > ordered[j].Rejected
		}
		if ordered[i].Queue != ordered[j].Queue {
			return ordered[i].Queue > ordered[j].Queue
		}
		return ordered[i].Active > ordered[j].Active
	})

	limit := min(len(ordered), shortItemLimit)
	for i := 0; i < limit; i++ {
		tp := ordered[i]
		fmt.Fprintf(&b, "  %s/%s active=%d queue=%d rejected=%d size=%d\n",
			Truncate(sanitizeLine(tp.NodeName), 18),
			Truncate(sanitizeLine(tp.Name), 16),
			tp.Active,
			tp.Queue,
			tp.Rejected,
			tp.Size,
		)
	}
	if len(ordered) > limit {
		fmt.Fprintf(&b, "more:    +%d more pool(s)\n", len(ordered)-limit)
	}
	return b.String()
}

// HotThreadsShort formats a compact summary of node hot threads.
func HotThreadsShort(res *client.HotThreadsResult, st ui.Styles) string {
	if res == nil || strings.TrimSpace(res.Raw) == "" {
		return st.Dim.Render("hot_threads: none") + "\n"
	}
	var b strings.Builder
	if len(res.Sections) == 0 {
		fmt.Fprintf(&b, "hot_threads: raw\n")
		fmt.Fprintf(&b, "sample:      %s\n", Truncate(sanitizeLine(firstNonEmptyLine(res.Raw)), 90))
		return b.String()
	}

	fmt.Fprintf(&b, "hot_threads: %d node section(s)\n", len(res.Sections))
	limit := min(len(res.Sections), shortItemLimit)
	for i := 0; i < limit; i++ {
		sec := res.Sections[i]
		label := sec.Node
		if label == "" {
			label = sec.Header
		}
		detail := firstNonEmptyLine(sec.Body)
		if detail == "" {
			detail = sec.Header
		}
		fmt.Fprintf(&b, "  %s: %s\n",
			Truncate(sanitizeLine(label), 20),
			Truncate(sanitizeLine(detail), 72),
		)
	}
	if len(res.Sections) > limit {
		fmt.Fprintf(&b, "more:        +%d more section(s)\n", len(res.Sections)-limit)
	}
	return b.String()
}

// AliasesShort formats a compact summary of alias mappings.
func AliasesShort(aliases []client.AliasInfo, st ui.Styles) string {
	if len(aliases) == 0 {
		return st.Dim.Render("aliases: 0 matched") + "\n"
	}
	writeCount := 0
	for _, a := range aliases {
		if a.IsWriteIndex {
			writeCount++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "aliases: %d mapping(s) (%d write-index)\n", len(aliases), writeCount)
	ordered := prioritizeAliases(aliases)
	limit := min(len(ordered), shortItemLimit)
	for i := 0; i < limit; i++ {
		a := ordered[i]
		flt := ""
		if a.HasFilter {
			flt = " [filter]"
		}
		fmt.Fprintf(&b, "  %s -> %s (write=%v%s)\n",
			Truncate(sanitizeLine(a.Alias), 32),
			Truncate(sanitizeLine(a.Index), 40),
			a.IsWriteIndex,
			flt,
		)
	}
	if len(ordered) > limit {
		fmt.Fprintf(&b, "more:    +%d more mapping(s)\n", len(ordered)-limit)
	}
	return b.String()
}

// TasksShort formats a compact summary of active cluster tasks.
func TasksShort(tasks []client.TaskInfo, st ui.Styles) string {
	if len(tasks) == 0 {
		return st.Dim.Render("tasks:   0 active") + "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "tasks:   %d active (top=%s)\n", len(tasks), sanitizeLine(tasks[0].RunningTime))
	limit := min(len(tasks), shortItemLimit)
	for i := 0; i < limit; i++ {
		t := tasks[i]
		fmt.Fprintf(&b, "  %-12s %s %s (%s)\n",
			sanitizeLine(t.RunningTime),
			Truncate(sanitizeLine(t.Node), 20),
			Truncate(sanitizeLine(t.Action), 36),
			Truncate(sanitizeLine(t.TaskID), 28),
		)
	}
	if len(tasks) > limit {
		fmt.Fprintf(&b, "more:    +%d more task(s)\n", len(tasks)-limit)
	}
	return b.String()
}

// RawShort formats a compact summary of a raw REST response.
func RawShort(res *client.RawResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "request: %s %s\n", sanitizeLine(res.Method), sanitizeLine(res.Path))
	fmt.Fprintf(&b, "status:  HTTP %d (%dms, %s)\n", res.StatusCode, res.DurationMs, FormatBytes(int64(len(res.Body))))
	trimmed := bytes.TrimSpace(res.Body)
	if len(trimmed) > 0 {
		fmt.Fprintf(&b, "body:    %s\n", compactBodyPreview(trimmed, 120))
	}
	return b.String()
}

func severityBadge(sev doctor.Severity, st ui.Styles) string {
	switch sev {
	case doctor.SeverityCritical:
		return st.Fail.Render("[CRIT]")
	case doctor.SeverityWarning:
		return st.Warn.Render("[WARN]")
	default:
		return st.Accent.Render("[INFO]")
	}
}

func collectBlockedNodes(decisions []client.NodeAllocationDecision) []string {
	var out []string
	for _, nd := range decisions {
		if strings.EqualFold(strings.TrimSpace(nd.NodeDecision), "yes") {
			continue
		}
		if nd.NodeName != "" {
			out = append(out, nd.NodeName)
		}
	}
	sort.Strings(out)
	return out
}

func summarizeFieldMappings(mappings []FieldMapping, maxShow int) string {
	if len(mappings) == 0 {
		return "0"
	}
	ordered := prioritizePreviewMappings(mappings)
	limit := min(len(ordered), maxShow)
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		m := ordered[i]
		parts = append(parts, fmt.Sprintf("%s:%s", sanitizeLine(m.Path), sanitizeLine(m.Type)))
	}
	summary := fmt.Sprintf("%d (%s", len(mappings), strings.Join(parts, ", "))
	if len(mappings) > limit {
		summary += fmt.Sprintf(", +%d more", len(mappings)-limit)
	}
	return summary + ")"
}

func prioritizePreviewMappings(mappings []FieldMapping) []FieldMapping {
	out := make([]FieldMapping, len(mappings))
	copy(out, mappings)
	sort.SliceStable(out, func(i, j int) bool {
		return fieldPreviewRank(out[i]) < fieldPreviewRank(out[j])
	})
	return out
}

func fieldPreviewRank(m FieldMapping) int {
	isDotted := strings.Contains(m.Path, ".")
	isVec := isVectorOrSemanticFieldType(m.Type)
	isContainer := m.Type == "object" || m.Type == "nested"
	switch {
	case !isDotted && isVec:
		return 0
	case !isDotted && !isContainer:
		return 1
	case isDotted && isVec:
		return 2
	case !isDotted && isContainer:
		return 3
	default:
		return 4
	}
}

func isVectorOrSemanticFieldType(typ string) bool {
	t := strings.ToLower(strings.TrimSpace(typ))
	return strings.HasPrefix(t, "dense_vector") ||
		strings.HasPrefix(t, "knn_vector") ||
		strings.HasPrefix(t, "sparse_vector") ||
		strings.HasPrefix(t, "rank_vector") ||
		t == "semantic_text"
}

func compactHitPreview(hit client.SearchHit, maxWidth int) string {
	payload := hit.Source
	if len(payload) == 0 {
		payload = hit.Fields
	}
	if len(payload) == 0 {
		return "{}"
	}
	encoded, err := encodeJSONCompact(payload)
	if err != nil {
		return "{}"
	}
	return Truncate(sanitizeLine(string(encoded)), maxWidth)
}

func compactBodyPreview(raw []byte, maxWidth int) string {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) == nil {
		return Truncate(sanitizeLine(compact.String()), maxWidth)
	}
	return Truncate(sanitizeLine(string(raw)), maxWidth)
}

func prioritizeIndices(indices []client.IndexInfo) []client.IndexInfo {
	rank := func(h string) int {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "red":
			return 0
		case "yellow":
			return 1
		case "green":
			return 2
		default:
			return 3
		}
	}
	out := make([]client.IndexInfo, len(indices))
	copy(out, indices)
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i].Health) < rank(out[j].Health)
	})
	return out
}

func prioritizeShards(shards []client.ShardInfo) []client.ShardInfo {
	rank := func(state string) int {
		switch strings.ToUpper(strings.TrimSpace(state)) {
		case "UNASSIGNED":
			return 0
		case "INITIALIZING":
			return 1
		case "RELOCATING":
			return 2
		default:
			return 3
		}
	}
	out := make([]client.ShardInfo, len(shards))
	copy(out, shards)
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i].State) < rank(out[j].State)
	})
	return out
}

func prioritizeAliases(aliases []client.AliasInfo) []client.AliasInfo {
	rank := func(a client.AliasInfo) int {
		switch {
		case a.IsWriteIndex && a.HasFilter:
			return 0
		case a.IsWriteIndex:
			return 1
		case a.HasFilter:
			return 2
		default:
			return 3
		}
	}
	out := make([]client.AliasInfo, len(aliases))
	copy(out, aliases)
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i]) < rank(out[j])
	})
	return out
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}
