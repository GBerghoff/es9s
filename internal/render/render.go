package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/ui"
)

// FieldMapping represents one flattened field extracted from an index mapping.
type FieldMapping struct {
	Path      string   `json:"path"`
	Type      string   `json:"type"`
	Subfields []string `json:"subfields,omitempty"`
}

// InspectResult bundles index metadata, flattened mappings, settings, and sample docs.
type InspectResult struct {
	Index      string             `json:"index"`
	Summary    *client.IndexInfo  `json:"summary,omitempty"`
	Mappings   []FieldMapping     `json:"mappings,omitempty"`
	Settings   map[string]any     `json:"settings,omitempty"`
	SampleDocs []client.SearchHit `json:"sample_docs,omitempty"`
	TotalHits  int64              `json:"total_hits,omitempty"`
}

// ExplainResult wraps raw allocation explain output alongside its translated diagnosis.
type ExplainResult struct {
	Flavor    client.Flavor             `json:"flavor"`
	Raw       *client.AllocationExplain `json:"raw"`
	Diagnosis *doctor.Finding           `json:"diagnosis"`
}

// WriteJSON encodes v as 2-space indented JSON without HTML escaping.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// FormatBytes formats a byte count into human-readable units.
func FormatBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	val := float64(b)
	idx := 0
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d B", b)
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

// Truncate shortens s to at most maxRunes characters, appending "..." when truncated.
func Truncate(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-3]) + "..."
}

// FlattenMappings extracts nested mapping properties into sorted dot-delimited FieldMappings.
func FlattenMappings(raw map[string]any) []FieldMapping {
	var out []FieldMapping
	for _, idxVal := range raw {
		idxMap, ok := idxVal.(map[string]any)
		if !ok {
			continue
		}
		mappingsObj, ok := idxMap["mappings"].(map[string]any)
		if !ok {
			continue
		}
		if props, ok := mappingsObj["properties"].(map[string]any); ok {
			walkProperties("", props, &out)
			continue
		}
		// ES 7 compatibility where a single mapping type wraps properties.
		for _, typeVal := range mappingsObj {
			typeMap, ok := typeVal.(map[string]any)
			if !ok {
				continue
			}
			if props, ok := typeMap["properties"].(map[string]any); ok {
				walkProperties("", props, &out)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func walkProperties(prefix string, props map[string]any, out *[]FieldMapping) {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, name := range keys {
		fullPath := name
		if prefix != "" {
			fullPath = prefix + "." + name
		}
		def, ok := props[name].(map[string]any)
		if !ok {
			continue
		}

		typ, _ := def["type"].(string)
		subProps, hasNested := def["properties"].(map[string]any)
		if hasNested {
			if typ == "" {
				typ = "object"
			}
			*out = append(*out, FieldMapping{Path: fullPath, Type: typ})
			walkProperties(fullPath, subProps, out)
			continue
		}

		if typ == "" {
			typ = "object"
		}
		var subfields []string
		if fieldsObj, ok := def["fields"].(map[string]any); ok {
			sfKeys := make([]string, 0, len(fieldsObj))
			for sf := range fieldsObj {
				sfKeys = append(sfKeys, sf)
			}
			sort.Strings(sfKeys)
			for _, sf := range sfKeys {
				sfDef, ok := fieldsObj[sf].(map[string]any)
				if !ok {
					subfields = append(subfields, sf)
					continue
				}
				if sfType, ok := sfDef["type"].(string); ok && sfType != "" {
					subfields = append(subfields, sf+":"+sfType)
				} else {
					subfields = append(subfields, sf)
				}
			}
		}
		*out = append(*out, FieldMapping{
			Path:      fullPath,
			Type:      typ,
			Subfields: subfields,
		})
	}
}

// DoctorText renders a human-readable cluster doctor report.
func DoctorText(rep *doctor.Report, st ui.Styles) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%s  %s (%s %s)  %s\n",
		st.Title.Render("es9s doctor"),
		s(rep.ClusterName),
		s(string(rep.Flavor)),
		s(rep.Version),
		st.HealthBadge(rep.Status),
	)
	fmt.Fprintf(&b, "Nodes: %d (%d data)  Shards: %d active (%d primary, %d unassigned, %d relocating, %d initializing)  MaxHeap: %.0f%%  MaxDisk: %.1f%%\n",
		rep.Summary.Nodes,
		rep.Summary.DataNodes,
		rep.Summary.ActiveShards,
		rep.Summary.ActivePrimaryShards,
		rep.Summary.UnassignedShards,
		rep.Summary.RelocatingShards,
		rep.Summary.InitializingShards,
		rep.Summary.MaxHeapPercent,
		rep.Summary.MaxDiskUsedPercent,
	)

	if len(rep.Warnings) > 0 {
		b.WriteString("\n" + st.Section.Render("WARNINGS") + "\n")
		for _, w := range rep.Warnings {
			fmt.Fprintf(&b, "  %s %s\n", st.Warn.Render("!"), s(w))
		}
	}

	if len(rep.Findings) == 0 {
		b.WriteString("\n" + st.Pass.Render("No issues found.") + "\n")
		return b.String()
	}

	b.WriteString("\n" + st.Section.Render("FINDINGS") + "\n")
	for _, f := range rep.Findings {
		badge := st.Accent.Render("[INFO]")
		switch f.Severity {
		case doctor.SeverityCritical:
			badge = st.Fail.Render("[CRIT]")
		case doctor.SeverityWarning:
			badge = st.Warn.Render("[WARN]")
		}
		fmt.Fprintf(&b, "\n  %s %s (%s)\n", badge, st.Value.Render(s(f.Title)), s(f.Code))
		fmt.Fprintf(&b, "    %s\n", s(f.Explanation))
		if len(f.Indices) > 0 {
			fmt.Fprintf(&b, "    %s %s", st.Dim.Render("Indices:"), s(strings.Join(f.Indices, ", ")))
			if f.ShardCount > 0 {
				fmt.Fprintf(&b, " (%d shards)", f.ShardCount)
			}
			b.WriteByte('\n')
		}
		if len(f.Nodes) > 0 {
			fmt.Fprintf(&b, "    %s %s\n", st.Dim.Render("Nodes:"), s(strings.Join(f.Nodes, ", ")))
		}
		if f.Fix != "" {
			fmt.Fprintf(&b, "    %s %s\n", st.Key.Render("Fix:"), s(f.Fix))
		}
	}
	return b.String()
}

// IndicesText renders indices as a clean fixed-width table.
func IndicesText(indices []client.IndexInfo, st ui.Styles) string {
	if len(indices) == 0 {
		return st.Dim.Render("No indices matched.") + "\n"
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%-7s %-7s %-36s %4s %4s %10s %10s\n",
		"HEALTH", "STATUS", "INDEX", "PRI", "REP", "DOCS", "SIZE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", 84)) + "\n")

	for _, idx := range indices {
		health := s(idx.Health)
		switch idx.Health {
		case "green":
			health = st.Pass.Render(fmt.Sprintf("%-7s", idx.Health))
		case "yellow":
			health = st.Warn.Render(fmt.Sprintf("%-7s", idx.Health))
		case "red":
			health = st.Fail.Render(fmt.Sprintf("%-7s", idx.Health))
		default:
			health = fmt.Sprintf("%-7s", health)
		}
		fmt.Fprintf(&b, "%s %-7s %-36s %4d %4d %10d %10s\n",
			health,
			Truncate(s(idx.Status), 7),
			Truncate(s(idx.Index), 36),
			idx.Primary,
			idx.Replica,
			idx.DocsCount,
			FormatBytes(idx.StoreBytes),
		)
	}
	return b.String()
}

// ExplainText renders an allocation explanation with its translated finding.
func ExplainText(res *ExplainResult, st ui.Styles) string {
	if res == nil || res.Raw == nil {
		return st.Pass.Render("No unassigned shards found.") + "\n"
	}
	var b strings.Builder
	s := redact.SanitizeTerminal
	raw := res.Raw

	role := "replica"
	if raw.Primary {
		role = "primary"
	}
	fmt.Fprintf(&b, "%s  %s[%d] (%s)  state=%s  can_allocate=%s\n",
		st.Title.Render("es9s explain"),
		s(raw.Index),
		raw.Shard,
		role,
		s(raw.CurrentState),
		s(raw.CanAllocate),
	)
	if raw.UnassignedInfo != nil && raw.UnassignedInfo.Reason != "" {
		fmt.Fprintf(&b, "Reason: %s", s(raw.UnassignedInfo.Reason))
		if raw.UnassignedInfo.At != "" {
			fmt.Fprintf(&b, " at %s", s(raw.UnassignedInfo.At))
		}
		b.WriteByte('\n')
	}

	if res.Diagnosis != nil {
		b.WriteString("\n" + st.Section.Render("DIAGNOSIS") + "\n")
		fmt.Fprintf(&b, "  %s (%s)\n", st.Value.Render(s(res.Diagnosis.Title)), s(res.Diagnosis.Code))
		fmt.Fprintf(&b, "  %s\n", s(res.Diagnosis.Explanation))
		if res.Diagnosis.Fix != "" {
			fmt.Fprintf(&b, "  %s %s\n", st.Key.Render("Fix:"), s(res.Diagnosis.Fix))
		}
	}

	if len(raw.NodeAllocationDecisions) > 0 {
		b.WriteString("\n" + st.Section.Render("NODE DECISIONS") + "\n")
		for _, nd := range raw.NodeAllocationDecisions {
			fmt.Fprintf(&b, "  %s: %s\n", s(nd.NodeName), s(nd.NodeDecision))
			for _, dec := range nd.Deciders {
				if strings.EqualFold(dec.Decision, "YES") {
					continue
				}
				fmt.Fprintf(&b, "    - [%s] %s: %s\n", s(dec.Decision), s(dec.Decider), s(dec.Explanation))
			}
		}
	}
	return b.String()
}

// InspectText renders a compact index overview, flattened mappings, settings, and sample docs.
func InspectText(res *InspectResult, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%s  %s\n", st.Title.Render("es9s inspect"), s(res.Index))
	if res.Summary != nil {
		fmt.Fprintf(&b, "Health: %s  Status: %s  Shards: %dp/%dr  Docs: %d  Size: %s\n",
			s(res.Summary.Health),
			s(res.Summary.Status),
			res.Summary.Primary,
			res.Summary.Replica,
			res.Summary.DocsCount,
			FormatBytes(res.Summary.StoreBytes),
		)
	}

	if len(res.Mappings) > 0 {
		b.WriteString("\n" + st.Section.Render(fmt.Sprintf("MAPPINGS (%d fields)", len(res.Mappings))) + "\n")
		for _, m := range res.Mappings {
			line := fmt.Sprintf("  %-36s %s", s(m.Path), s(m.Type))
			if len(m.Subfields) > 0 {
				line += " (" + s(strings.Join(m.Subfields, ", ")) + ")"
			}
			b.WriteString(line + "\n")
		}
	}

	if len(res.Settings) > 0 {
		b.WriteString("\n" + st.Section.Render("SETTINGS") + "\n")
		encoded, err := json.Marshal(res.Settings)
		if err == nil {
			b.WriteString(FormatJSON(encoded, st) + "\n")
		}
	}

	if len(res.SampleDocs) > 0 {
		b.WriteString("\n" + st.Section.Render(fmt.Sprintf("SAMPLE DOCS (%d of %d)", len(res.SampleDocs), res.TotalHits)) + "\n")
		for _, hit := range res.SampleDocs {
			docBytes, err := json.Marshal(hit.Source)
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "  _id=%s\n%s\n", s(hit.ID), indentLines(FormatJSON(docBytes, st), "    "))
		}
	}
	return b.String()
}

// SearchText renders `_search` output concisely for humans.
func SearchText(res *client.SearchResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%s  hits=%d (%s)  returned=%d  took=%dms\n",
		st.Title.Render("es9s query"),
		res.TotalHits,
		s(res.TotalRel),
		len(res.Hits),
		res.Took,
	)
	if len(res.Hits) == 0 {
		b.WriteString(st.Dim.Render("No documents matched.") + "\n")
		return b.String()
	}

	for i, hit := range res.Hits {
		fmt.Fprintf(&b, "\n[%d] %s / %s\n", i+1, s(hit.Index), s(hit.ID))
		payload := hit.Source
		if len(payload) == 0 {
			payload = hit.Fields
		}
		docBytes, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		b.WriteString(indentLines(FormatJSON(docBytes, st), "  ") + "\n")
	}
	return b.String()
}

// RawText renders a raw REST response with optional syntax-highlighted JSON body.
func RawText(res *client.RawResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s -> HTTP %d (%dms)\n", res.Method, redact.SanitizeTerminal(res.Path), res.StatusCode, res.DurationMs)
	trimmed := bytes.TrimSpace(res.Body)
	if len(trimmed) > 0 {
		b.WriteString(FormatJSON(trimmed, st))
		if !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// AliasesText renders alias-to-index mappings as a fixed-width table.
func AliasesText(aliases []client.AliasInfo, st ui.Styles) string {
	if len(aliases) == 0 {
		return st.Dim.Render("No aliases matched.") + "\n"
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%-28s %-32s %-6s %-6s %-12s %-12s\n",
		"ALIAS", "INDEX", "WRITE", "FILTER", "IDX_ROUTE", "SRCH_ROUTE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", 100)) + "\n")

	for _, a := range aliases {
		writeCell := fmt.Sprintf("%-6s", "no")
		if a.IsWriteIndex {
			writeCell = st.Pass.Render(fmt.Sprintf("%-6s", "yes"))
		}
		fltCell := "no"
		if a.HasFilter {
			fltCell = "yes"
		}
		fmt.Fprintf(&b, "%-28s %-32s %s %-6s %-12s %-12s\n",
			Truncate(s(a.Alias), 28),
			Truncate(s(a.Index), 32),
			writeCell,
			fltCell,
			Truncate(s(a.RoutingIndex), 12),
			Truncate(s(a.RoutingSearch), 12),
		)
	}
	return b.String()
}

// NodesText renders cluster nodes and resource usage as a table.
func NodesText(nodes []client.NodeInfo, st ui.Styles) string {
	if len(nodes) == 0 {
		return st.Dim.Render("No nodes matched.") + "\n"
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%-22s %-15s %-12s %-2s %5s %6s %6s %5s %6s %6s\n",
		"NODE", "IP", "ROLES", "M", "CPU%", "LOAD", "HEAP%", "RAM%", "DISK%", "SHARDS")
	b.WriteString(st.Divider.Render(strings.Repeat("-", 96)) + "\n")

	for _, n := range nodes {
		master := ""
		if n.Master {
			master = "*"
		}
		heapCell := fmt.Sprintf("%5.0f%%", n.HeapPercent)
		switch {
		case n.HeapPercent >= 92:
			heapCell = st.Fail.Render(heapCell)
		case n.HeapPercent >= 85:
			heapCell = st.Warn.Render(heapCell)
		}
		diskCell := fmt.Sprintf("%5.1f%%", n.DiskUsedPercent)
		switch {
		case n.DiskUsedPercent >= 90:
			diskCell = st.Fail.Render(diskCell)
		case n.DiskUsedPercent >= 85:
			diskCell = st.Warn.Render(diskCell)
		}

		fmt.Fprintf(&b, "%-22s %-15s %-12s %-2s %4.0f%% %6.2f %s %4.0f%% %s %6d\n",
			Truncate(s(n.Name), 22),
			Truncate(s(n.IP), 15),
			Truncate(s(n.Role), 12),
			master,
			n.CPUPercent,
			n.Load1m,
			heapCell,
			n.RAMPercent,
			diskCell,
			n.ShardCount,
		)
	}
	return b.String()
}

// ThreadPoolsText renders thread-pool queue and rejection metrics as a table.
func ThreadPoolsText(pools []client.ThreadPoolInfo, st ui.Styles) string {
	if len(pools) == 0 {
		return st.Dim.Render("No thread pool entries matched.") + "\n"
	}
	var b strings.Builder
	s := redact.SanitizeTerminal

	fmt.Fprintf(&b, "%-22s %-22s %7s %7s %9s %11s %6s\n",
		"NODE", "POOL", "ACTIVE", "QUEUE", "REJECTED", "COMPLETED", "SIZE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", 90)) + "\n")

	for _, tp := range pools {
		queueCell := fmt.Sprintf("%7d", tp.Queue)
		if tp.Queue > 0 {
			queueCell = st.Warn.Render(queueCell)
		}
		rejCell := fmt.Sprintf("%9d", tp.Rejected)
		if tp.Rejected > 0 {
			rejCell = st.Fail.Render(rejCell)
		}
		fmt.Fprintf(&b, "%-22s %-22s %7d %s %s %11d %6d\n",
			Truncate(s(tp.NodeName), 22),
			Truncate(s(tp.Name), 22),
			tp.Active,
			queueCell,
			rejCell,
			tp.Completed,
			tp.Size,
		)
	}
	return b.String()
}

// HotThreadsText renders formatted hot-threads sections for one or more nodes.
func HotThreadsText(res *client.HotThreadsResult, st ui.Styles) string {
	if res == nil || strings.TrimSpace(res.Raw) == "" {
		return st.Dim.Render("No hot threads reported.") + "\n"
	}
	s := redact.SanitizeTerminal
	if len(res.Sections) == 0 {
		return s(res.Raw) + "\n"
	}
	var b strings.Builder
	for i, sec := range res.Sections {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(st.Section.Render(s(sec.Header)) + "\n")
		if sec.Body != "" {
			b.WriteString(s(sec.Body) + "\n")
		}
	}
	return b.String()
}

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}
