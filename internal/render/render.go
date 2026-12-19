package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/ui"
)

// FieldMapping represents one flattened field extracted from an index mapping.
type FieldMapping struct {
	Path         string   `json:"path"`
	Type         string   `json:"type"`
	Subfields    []string `json:"subfields,omitempty"`
	NestedParent string   `json:"-"`
	Meta         string   `json:"meta,omitempty"`
}

// InspectResult bundles index metadata, aliases, flattened mappings, settings, and sample docs.
type InspectResult struct {
	Index         string             `json:"index"`
	Summary       *client.IndexInfo  `json:"summary,omitempty"`
	Aliases       []client.AliasInfo `json:"aliases,omitempty"`
	MappingRoot   string             `json:"mapping_root,omitempty"`
	Mappings      []FieldMapping     `json:"mappings,omitempty"`
	Settings      map[string]any     `json:"settings,omitempty"`
	SampleDocs    []client.SearchHit `json:"sample_docs,omitempty"`
	TotalHits     int64              `json:"total_hits,omitempty"`
	Warnings      []string           `json:"warnings,omitempty"`
	SampleWarning string             `json:"sample_warning,omitempty"`
}

// ExplainResult wraps raw allocation explain output alongside its translated diagnosis.
type ExplainResult struct {
	Flavor    client.Flavor             `json:"flavor"`
	Raw       *client.AllocationExplain `json:"raw"`
	Diagnosis *doctor.Finding           `json:"diagnosis"`
}

// TabularColumn describes one column in an ES|QL or PPL tabular response.
type TabularColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// TabularResult normalizes Elasticsearch ES|QL and OpenSearch PPL/SQL responses.
type TabularResult struct {
	Dialect   string          `json:"dialect"`
	Took      *int64          `json:"took,omitempty"`
	Columns   []TabularColumn `json:"columns"`
	Rows      [][]any         `json:"rows"`
	RowCount  int             `json:"row_count"`
	TotalRows int             `json:"total_rows,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	IsPartial bool            `json:"is_partial,omitempty"`
}

// WriteJSON encodes v as 2-space indented JSON without HTML escaping, while
// escaping DEL, C1 control characters, and Unicode BiDi overrides as \uXXXX.
func WriteJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(redact.EscapeJSONControls(buf.Bytes()))
	return err
}

// WriteJSONCompact encodes v as single-line compact JSON without HTML escaping,
// while escaping DEL, C1 control characters, and Unicode BiDi overrides as \uXXXX.
func WriteJSONCompact(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(redact.EscapeJSONControls(buf.Bytes()))
	return err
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

// FormatCount formats a document or event count using compact SI suffixes for large values.
func FormatCount(n int64) string {
	if n < 0 {
		return "0"
	}
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	case n >= 1_000:
		return fmt.Sprintf("%d,%03d", n/1000, n%1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// TruncateMiddle shortens plain text s to maxWidth display columns while preserving
// both prefix and differentiating suffix (e.g. "es-prod-checkout-data-04" -> "es-prod…data-04").
func TruncateMiddle(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\ufffd")
	}
	if lipgloss.Width(s) <= maxWidth {
		return s
	}
	if maxWidth <= 4 {
		return Truncate(s, maxWidth)
	}
	// Keep slightly more suffix so numeric indices/node ordinals/task IDs stay legible.
	avail := maxWidth - 1 // 1 col for "…"
	tailTarget := max(2, (avail+1)/2)
	headTarget := max(1, avail-tailTarget)

	head := ansi.Truncate(s, headTarget, "")
	runes := []rune(s)
	var tailRunes []rune
	tailW := 0
	for i := len(runes) - 1; i >= 0; i-- {
		rw := lipgloss.Width(string(runes[i]))
		if tailW+rw > tailTarget {
			break
		}
		tailRunes = append(tailRunes, runes[i])
		tailW += rw
	}
	for l, r := 0, len(tailRunes)-1; l < r; l, r = l+1, r-1 {
		tailRunes[l], tailRunes[r] = tailRunes[r], tailRunes[l]
	}
	out := head + "…" + string(tailRunes)
	if lipgloss.Width(out) > maxWidth {
		return Truncate(s, maxWidth)
	}
	return out
}

func sanitizeLine(s string) string {
	clean := redact.SanitizeTerminal(s)
	return strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(clean)
}

// Truncate shortens s to at most maxWidth terminal display columns, appending "..." when truncated.
func Truncate(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\ufffd")
	}
	if lipgloss.Width(s) <= maxWidth {
		return s
	}
	suffix := ""
	if maxWidth > 3 {
		suffix = "..."
	}
	return ansi.Truncate(s, maxWidth, suffix)
}

// PadRight truncates s to width display columns and right-pads with spaces.
func PadRight(s string, width int) string {
	if width <= 0 {
		return ""
	}
	clipped := Truncate(s, width)
	pad := max(0, width-lipgloss.Width(clipped))
	if pad == 0 {
		return clipped
	}
	return clipped + strings.Repeat(" ", pad)
}

// PadLeft truncates s to width display columns and left-pads with spaces.
func PadLeft(s string, width int) string {
	if width <= 0 {
		return ""
	}
	clipped := Truncate(s, width)
	pad := max(0, width-lipgloss.Width(clipped))
	if pad == 0 {
		return clipped
	}
	return strings.Repeat(" ", pad) + clipped
}

// FlattenMappings extracts nested mapping properties into sorted, deduplicated dot-delimited FieldMappings.
func FlattenMappings(raw map[string]any) []FieldMapping {
	if len(raw) == 0 {
		return nil
	}
	idxNames := make([]string, 0, len(raw))
	for k := range raw {
		idxNames = append(idxNames, k)
	}
	sort.Strings(idxNames)

	var collected []FieldMapping
	for _, idxName := range idxNames {
		collectIndexMappings(raw[idxName], &collected)
	}
	return mergeFieldMappings(collected)
}

func collectIndexMappings(idxVal any, out *[]FieldMapping) {
	idxMap, ok := idxVal.(map[string]any)
	if !ok {
		return
	}
	mappingsObj, ok := idxMap["mappings"].(map[string]any)
	if !ok {
		return
	}
	foundDirect := false
	if runtimeProps, ok := mappingsObj["runtime"].(map[string]any); ok {
		walkProperties("", "", runtimeProps, out)
		foundDirect = true
	}
	if props, ok := mappingsObj["properties"].(map[string]any); ok {
		walkProperties("", "", props, out)
		foundDirect = true
	}
	if foundDirect {
		return
	}
	// ES 7 compatibility where a single mapping type wraps properties.
	typeNames := make([]string, 0, len(mappingsObj))
	for k := range mappingsObj {
		if strings.HasPrefix(k, "_") && k != "_doc" {
			continue
		}
		typeNames = append(typeNames, k)
	}
	sort.Strings(typeNames)
	for _, typeName := range typeNames {
		typeMap, ok := mappingsObj[typeName].(map[string]any)
		if !ok {
			continue
		}
		if runtimeProps, ok := typeMap["runtime"].(map[string]any); ok {
			walkProperties("", "", runtimeProps, out)
		}
		if props, ok := typeMap["properties"].(map[string]any); ok {
			walkProperties("", "", props, out)
		}
	}
}

func mergeFieldMappings(entries []FieldMapping) []FieldMapping {
	if len(entries) == 0 {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	out := make([]FieldMapping, 0, len(entries))
	for i := 0; i < len(entries); {
		j := i + 1
		for j < len(entries) && entries[j].Path == entries[i].Path {
			j++
		}
		if j == i+1 && !strings.Contains(entries[i].Type, "|") {
			out = append(out, entries[i])
		} else {
			out = append(out, mergeFieldMappingRun(entries[i:j]))
		}
		i = j
	}
	return out
}

func mergeFieldMappingRun(run []FieldMapping) FieldMapping {
	return FieldMapping{
		Path:         run[0].Path,
		Type:         mergeRenderPipeField(run, func(m FieldMapping) string { return m.Type }),
		Subfields:    mergeRenderSubfields(run),
		NestedParent: mergeRenderPipeField(run, func(m FieldMapping) string { return m.NestedParent }),
		Meta:         mergeRenderPipeField(run, func(m FieldMapping) string { return m.Meta }),
	}
}

func mergeRenderPipeField(run []FieldMapping, get func(FieldMapping) string) string {
	first := ""
	var extra []string
	for _, m := range run {
		v := get(m)
		if v == "" || v == first {
			continue
		}
		if first == "" && !strings.Contains(v, "|") {
			first = v
			continue
		}
		if extra == nil && first != "" {
			extra = append(extra, first)
		}
		for _, part := range strings.Split(v, "|") {
			if part != "" {
				extra = append(extra, part)
			}
		}
	}
	if extra == nil {
		return first
	}
	return strings.Join(sortDedupRenderStrings(extra), "|")
}

func mergeRenderSubfields(run []FieldMapping) []string {
	var base []string
	var combined []string
	for _, m := range run {
		if len(m.Subfields) == 0 {
			continue
		}
		if base == nil && combined == nil {
			base = m.Subfields
			continue
		}
		if combined == nil {
			if equalRenderSlices(base, m.Subfields) {
				continue
			}
			combined = make([]string, 0, len(base)+len(m.Subfields))
			combined = append(combined, base...)
		}
		combined = append(combined, m.Subfields...)
	}
	if combined != nil {
		return sortDedupRenderStrings(combined)
	}
	return sortDedupRenderStrings(base)
}

func equalRenderSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sortDedupRenderStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	if len(in) == 1 {
		if in[0] == "" {
			return nil
		}
		return in
	}
	sort.Strings(in)
	w := 0
	for _, s := range in {
		if s == "" {
			continue
		}
		if w == 0 || in[w-1] != s {
			in[w] = s
			w++
		}
	}
	if w == 0 {
		return nil
	}
	return in[:w]
}

func walkProperties(prefix, nestedParent string, props map[string]any, out *[]FieldMapping) {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	cleanNested := redact.SanitizeInline(nestedParent)
	for _, name := range keys {
		cleanName := redact.SanitizeInline(name)
		fullPath := cleanName
		if prefix != "" {
			fullPath = prefix + "." + cleanName
		}
		def, ok := props[name].(map[string]any)
		if !ok {
			continue
		}

		rawTypStr, _ := def["type"].(string)
		rawTyp := redact.SanitizeInline(strings.TrimSpace(rawTypStr))
		subProps, hasNested := def["properties"].(map[string]any)
		typ := rawTyp
		if typ == "" {
			typ = "object"
		}
		typ = decorateMappingType(typ, def)
		subfields := extractMappingSubfields(def)
		*out = append(*out, FieldMapping{
			Path:         fullPath,
			Type:         typ,
			Subfields:    subfields,
			NestedParent: cleanNested,
			Meta:         extractMappingMeta(rawTyp, def),
		})
		if hasNested {
			childNested := cleanNested
			if rawTyp == "nested" {
				childNested = fullPath
			}
			walkProperties(fullPath, childNested, subProps, out)
		}
	}
}

func extractMappingMeta(rawTyp string, def map[string]any) string {
	var parts []string
	if sim := cleanRenderMappingStr(def["similarity"]); sim != "" {
		parts = append(parts, sim)
	}
	if an := cleanRenderMappingStr(def["analyzer"]); an != "" {
		parts = append(parts, "analyzer:"+an)
	}
	if san := cleanRenderMappingStr(def["search_analyzer"]); san != "" {
		parts = append(parts, "search_analyzer:"+san)
	}
	if norm := cleanRenderMappingStr(def["normalizer"]); norm != "" {
		parts = append(parts, "norm:"+norm)
	}
	if ig := redact.SanitizeInline(formatMappingInt(def["ignore_above"])); ig != "" {
		parts = append(parts, "ignore_above:"+ig)
	}
	if isRenderExplicitFalse(def["index"]) {
		parts = append(parts, "index=false")
	}
	if isRenderExplicitFalse(def["doc_values"]) {
		parts = append(parts, "doc_values=false")
	}
	if isRenderExplicitFalse(def["enabled"]) {
		parts = append(parts, "enabled=false")
	}
	if isRenderExplicitTrue(def["fielddata"]) {
		parts = append(parts, "fielddata=true")
	}
	if isRenderExplicitTrue(def["store"]) {
		parts = append(parts, "store=true")
	}
	if isRenderExplicitFalse(def["coerce"]) {
		parts = append(parts, "coerce=false")
	}
	if nv := cleanRenderMappingScalar(def["null_value"]); nv != "" {
		parts = append(parts, "null_value:"+nv)
	}
	if ct := formatRenderCopyToMeta(def["copy_to"]); ct != "" {
		parts = append(parts, "copy_to:"+ct)
	}
	parts = appendRenderTypeSpecificMeta(parts, rawTyp, def)
	return redact.SanitizeInline(strings.Join(parts, " · "))
}

func appendRenderTypeSpecificMeta(parts []string, rawTyp string, def map[string]any) []string {
	switch rawTyp {
	case "date":
		if fmtStr := cleanRenderMappingStr(def["format"]); fmtStr != "" {
			parts = append(parts, fmtStr)
		}
	case "scaled_float":
		if sf := cleanRenderMappingScalar(def["scaling_factor"]); sf != "" {
			parts = append(parts, "scaling_factor:"+sf)
		}
	case "semantic_text":
		if infID := cleanRenderMappingStr(def["inference_id"]); infID != "" {
			parts = append(parts, "inference_id:"+infID)
		}
	case "constant_keyword":
		if val, ok := formatRenderConstantKeywordValue(def); ok {
			parts = append(parts, "value:"+val)
		}
	case "dense_vector":
		parts = appendRenderDenseVectorMeta(parts, def)
	case "knn_vector":
		parts = appendRenderKNNVectorMeta(parts, def)
	}
	return parts
}

func formatRenderConstantKeywordValue(def map[string]any) (string, bool) {
	raw, exists := def["value"]
	if !exists || raw == nil {
		return "", false
	}
	if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
		return `""`, true
	}
	val := cleanRenderMappingScalar(raw)
	if val == "" {
		return "", false
	}
	return val, true
}

func appendRenderDenseVectorMeta(parts []string, def map[string]any) []string {
	if elemType := cleanRenderMappingStr(def["element_type"]); elemType != "" && !strings.EqualFold(elemType, "float") {
		parts = append(parts, "element_type:"+elemType)
	}
	if idxOpts, ok := def["index_options"].(map[string]any); ok {
		if optType := cleanRenderMappingStr(idxOpts["type"]); optType != "" {
			parts = append(parts, "index_options.type:"+optType)
		}
	}
	return parts
}

func appendRenderKNNVectorMeta(parts []string, def map[string]any) []string {
	methodMap, _ := def["method"].(map[string]any)
	if methodMap != nil {
		if eng := cleanRenderMappingStr(methodMap["engine"]); eng != "" {
			parts = append(parts, "method.engine:"+eng)
		}
		if mn := cleanRenderMappingStr(methodMap["name"]); mn != "" {
			parts = append(parts, "method.name:"+mn)
		}
	}
	spaceType := cleanRenderMappingStr(def["space_type"])
	if spaceType == "" && methodMap != nil {
		spaceType = cleanRenderMappingStr(methodMap["space_type"])
	}
	if spaceType != "" {
		parts = append(parts, "space_type:"+spaceType)
	}
	if dt := cleanRenderMappingStr(def["data_type"]); dt != "" {
		parts = append(parts, "data_type:"+dt)
	}
	if cl := cleanRenderMappingScalar(def["compression_level"]); cl != "" {
		parts = append(parts, "compression_level:"+cl)
	}
	if mode := cleanRenderMappingStr(def["mode"]); mode != "" {
		parts = append(parts, "mode:"+mode)
	}
	return parts
}

func cleanRenderMappingStr(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return redact.SanitizeInline(strings.TrimSpace(s))
}

func cleanRenderMappingScalar(v any) string {
	switch val := v.(type) {
	case string:
		return redact.SanitizeInline(strings.TrimSpace(val))
	case json.Number:
		return redact.SanitizeInline(val.String())
	case bool:
		return strconv.FormatBool(val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return ""
	}
}

func isRenderExplicitFalse(v any) bool {
	switch val := v.(type) {
	case bool:
		return !val
	case string:
		return strings.EqualFold(strings.TrimSpace(val), "false")
	default:
		return false
	}
}

func isRenderExplicitTrue(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return strings.EqualFold(strings.TrimSpace(val), "true")
	default:
		return false
	}
}

func formatRenderCopyToMeta(v any) string {
	switch val := v.(type) {
	case string:
		return redact.SanitizeInline(strings.TrimSpace(val))
	case []any:
		var items []string
		for _, item := range val {
			if s := cleanRenderMappingStr(item); s != "" {
				items = append(items, s)
			}
		}
		items = sortDedupRenderStrings(items)
		return strings.Join(items, ",")
	default:
		return ""
	}
}

func decorateMappingType(typ string, def map[string]any) string {
	switch typ {
	case "dense_vector":
		if dims := redact.SanitizeInline(formatMappingInt(def["dims"])); dims != "" {
			return fmt.Sprintf("dense_vector[%s]", dims)
		}
	case "knn_vector":
		dims := formatMappingInt(def["dimension"])
		if dims == "" {
			dims = formatMappingInt(def["dims"])
		}
		if cleanDims := redact.SanitizeInline(dims); cleanDims != "" {
			return fmt.Sprintf("knn_vector[%s]", cleanDims)
		}
	case "alias":
		if target := cleanRenderMappingStr(def["path"]); target != "" {
			return "alias->" + target
		}
	}
	return redact.SanitizeInline(typ)
}

func formatMappingInt(v any) string {
	switch n := v.(type) {
	case json.Number:
		return n.String()
	case float64:
		return fmt.Sprintf("%.0f", n)
	case int:
		return fmt.Sprintf("%d", n)
	case int64:
		return fmt.Sprintf("%d", n)
	default:
		return ""
	}
}

func extractMappingSubfields(def map[string]any) []string {
	fieldsObj, ok := def["fields"].(map[string]any)
	if !ok || len(fieldsObj) == 0 {
		return nil
	}
	sfKeys := make([]string, 0, len(fieldsObj))
	for sf := range fieldsObj {
		sfKeys = append(sfKeys, sf)
	}
	sort.Strings(sfKeys)
	subfields := make([]string, 0, len(sfKeys))
	for _, sf := range sfKeys {
		cleanSF := redact.SanitizeInline(sf)
		sfDef, ok := fieldsObj[sf].(map[string]any)
		if !ok {
			subfields = append(subfields, cleanSF)
			continue
		}
		sfTypeRaw, _ := sfDef["type"].(string)
		sfType := redact.SanitizeInline(strings.TrimSpace(sfTypeRaw))
		if sfType != "" {
			entry := cleanSF + ":" + sfType
			if sfAn := cleanRenderMappingStr(sfDef["analyzer"]); sfAn != "" {
				entry += "(" + sfAn + ")"
			} else if sfNorm := cleanRenderMappingStr(sfDef["normalizer"]); sfNorm != "" {
				entry += "(" + sfNorm + ")"
			}
			subfields = append(subfields, entry)
		} else {
			subfields = append(subfields, cleanSF)
		}
	}
	return sortDedupRenderStrings(subfields)
}

// PruneExplain returns a shallow copy of exp containing only non-YES deciders per node,
// and omits nodes whose node_decision is "yes" with no non-YES deciders remaining.
func PruneExplain(exp *client.AllocationExplain) *client.AllocationExplain {
	if exp == nil {
		return nil
	}
	cp := *exp
	if len(exp.NodeAllocationDecisions) == 0 {
		return &cp
	}

	pruned := make([]client.NodeAllocationDecision, 0, len(exp.NodeAllocationDecisions))
	for _, nd := range exp.NodeAllocationDecisions {
		var kept []client.ExplainDecider
		for _, d := range nd.Deciders {
			if strings.EqualFold(strings.TrimSpace(d.Decision), "YES") {
				continue
			}
			kept = append(kept, d)
		}
		if strings.EqualFold(strings.TrimSpace(nd.NodeDecision), "yes") && len(kept) == 0 {
			continue
		}
		ndCopy := nd
		ndCopy.Deciders = kept
		pruned = append(pruned, ndCopy)
	}
	cp.NodeAllocationDecisions = pruned
	return &cp
}

// WrapLine word-wraps s (preserving ANSI escapes) into display lines of at most width columns,
// falling back to character-level hardwrap only for unbroken tokens wider than width.
func WrapLine(s string, width int) []string {
	if width <= 0 {
		return nil
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\ufffd")
	}
	if lipgloss.Width(s) <= width {
		return []string{s}
	}
	wordWrapped := ansi.Wordwrap(s, width, " ")
	rawLines := strings.Split(wordWrapped, "\n")
	out := make([]string, 0, len(rawLines))
	for _, wl := range rawLines {
		if lipgloss.Width(wl) > width {
			out = append(out, strings.Split(ansi.Hardwrap(wl, width, true), "\n")...)
		} else {
			out = append(out, wl)
		}
	}
	return out
}

// CompactJSONBytes pretty-prints raw JSON while collapsing numeric slices (len > 32)
// into "[<numeric_array len=N>]", preserving all top-level and hit-level fields
// (_explanation, inner_hits, highlight, sort, matched_queries) with 64-bit integer precision.
func CompactJSONBytes(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if !json.Valid(trimmed) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return raw
	}
	compacted, _ := compactValue(root)
	var buf bytes.Buffer
	if err := WriteJSON(&buf, compacted); err != nil {
		return raw
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// ExtractRawHits decodes hits.hits from a raw _search JSON payload as unstripped maps
// (preserving _score, _explanation, inner_hits, highlight, sort, matched_queries),
// optionally compacting long numeric vector slices.
func ExtractRawHits(raw []byte, compactVectors bool) []map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var payload struct {
		Hits struct {
			Hits []map[string]any `json:"hits"`
		} `json:"hits"`
	}
	if err := dec.Decode(&payload); err != nil || len(payload.Hits.Hits) == 0 {
		return nil
	}
	if !compactVectors {
		return payload.Hits.Hits
	}
	out := make([]map[string]any, len(payload.Hits.Hits))
	for i, h := range payload.Hits.Hits {
		if cm, changed := compactMap(h); changed {
			out[i] = cm
		} else {
			out[i] = h
		}
	}
	return out
}

// CompactSearchHits returns a copy of hits where long numeric slices (len > 32)
// in _source and fields are replaced with a compact summary string.
func CompactSearchHits(hits []client.SearchHit) []client.SearchHit {
	if hits == nil {
		return nil
	}
	out := make([]client.SearchHit, len(hits))
	for i, h := range hits {
		out[i] = h
		if m, changed := compactMap(h.Source); changed {
			out[i].Source = m
		}
		if m, changed := compactMap(h.Fields); changed {
			out[i].Fields = m
		}
	}
	return out
}

func compactMap(m map[string]any) (map[string]any, bool) {
	if len(m) == 0 {
		return m, false
	}
	var cloned map[string]any
	for k, v := range m {
		nv, changed := compactValue(v)
		if !changed {
			continue
		}
		if cloned == nil {
			cloned = make(map[string]any, len(m))
			for ek, ev := range m {
				cloned[ek] = ev
			}
		}
		cloned[k] = nv
	}
	if cloned == nil {
		return m, false
	}
	return cloned, true
}

func compactSlice(arr []any) (any, bool) {
	if len(arr) > 32 && isNumericSlice(arr) {
		return fmt.Sprintf("[<numeric_array len=%d>]", len(arr)), true
	}
	var cloned []any
	for i, v := range arr {
		nv, changed := compactValue(v)
		if !changed {
			continue
		}
		if cloned == nil {
			cloned = make([]any, len(arr))
			copy(cloned, arr)
		}
		cloned[i] = nv
	}
	if cloned == nil {
		return arr, false
	}
	return cloned, true
}

func compactValue(v any) (any, bool) {
	switch val := v.(type) {
	case map[string]any:
		return compactMap(val)
	case []any:
		return compactSlice(val)
	default:
		return v, false
	}
}

func isNumericSlice(arr []any) bool {
	for _, item := range arr {
		switch item.(type) {
		case float64, int, int64, json.Number:
		default:
			return false
		}
	}
	return true
}

// DoctorText renders a human-readable cluster doctor report.
func DoctorText(rep *doctor.Report, st ui.Styles) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder

	fmt.Fprintf(&b, "%s  %s (%s %s)  %s\n",
		st.Title.Render("es9s doctor"),
		sanitizeLine(rep.ClusterName),
		sanitizeLine(string(rep.Flavor)),
		sanitizeLine(rep.Version),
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
			fmt.Fprintf(&b, "  %s %s\n", st.Warn.Render("!"), sanitizeLine(w))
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
		fmt.Fprintf(&b, "\n  %s %s (%s)\n", badge, st.Value.Render(sanitizeLine(f.Title)), sanitizeLine(f.Code))
		fmt.Fprintf(&b, "    %s\n", sanitizeLine(f.Explanation))
		if len(f.Indices) > 0 {
			unit := "shards"
			if f.ShardCount == 1 {
				unit = "shard"
			}
			fmt.Fprintf(&b, "    %s %s", st.Dim.Render("Indices:"), sanitizeLine(strings.Join(f.Indices, ", ")))
			if f.ShardCount > 0 {
				fmt.Fprintf(&b, " (%d %s)", f.ShardCount, unit)
			}
			b.WriteByte('\n')
		}
		if len(f.Nodes) > 0 {
			fmt.Fprintf(&b, "    %s %s\n", st.Dim.Render("Nodes:"), sanitizeLine(strings.Join(f.Nodes, ", ")))
		}
		if f.Fix != "" {
			fmt.Fprintf(&b, "    %s %s\n", st.Key.Render("Fix:"), sanitizeLine(f.Fix))
		}
	}
	return b.String()
}

// IndicesText renders indices as a clean fixed-width table.
func IndicesText(indices []client.IndexInfo, st ui.Styles) string {
	if len(indices) == 0 {
		return st.Dim.Render("No indices matched.") + "\n"
	}
	idxW := calcColWidth(24, 60, len(indices), func(i int) string { return sanitizeLine(indices[i].Index) })
	var b strings.Builder

	fmt.Fprintf(&b, "%-7s %-7s %s %4s %4s %10s %10s\n",
		"HEALTH", "STATUS", PadRight("INDEX", idxW), "PRI", "REP", "DOCS", "SIZE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", idxW+48)) + "\n")

	for _, idx := range indices {
		healthVal := sanitizeLine(idx.Health)
		health := PadRight(healthVal, 7)
		switch strings.ToLower(strings.TrimSpace(healthVal)) {
		case "green":
			health = st.Pass.Render(health)
		case "yellow":
			health = st.Warn.Render(health)
		case "red":
			health = st.Fail.Render(health)
		}
		fmt.Fprintf(&b, "%s %s %s %4d %4d %10d %10s\n",
			health,
			PadRight(sanitizeLine(idx.Status), 7),
			PadRight(sanitizeLine(idx.Index), idxW),
			idx.Primary,
			idx.Replica,
			idx.DocsCount,
			FormatBytes(idx.StoreBytes),
		)
	}
	return b.String()
}

// ShardsText renders shard assignments and states as a fixed-width table.
func ShardsText(shards []client.ShardInfo, st ui.Styles) string {
	if len(shards) == 0 {
		return st.Dim.Render("No shards matched.") + "\n"
	}
	idxW := calcColWidth(24, 56, len(shards), func(i int) string { return sanitizeLine(shards[i].Index) })
	nodeW := calcColWidth(14, 32, len(shards), func(i int) string { return sanitizeLine(shards[i].Node) })
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s %s %s %s %s %s %s\n",
		PadRight("INDEX", idxW),
		PadLeft("SHARD", 5),
		PadRight("P/R", 3),
		PadRight("STATE", 12),
		PadLeft("DOCS", 10),
		PadLeft("SIZE", 10),
		PadRight("NODE", nodeW),
		"REASON",
	)
	b.WriteString(st.Divider.Render(strings.Repeat("-", idxW+nodeW+62)) + "\n")

	for _, sh := range shards {
		prirep := sanitizeLine(sh.PriRep)
		if prirep == "" {
			if sh.Primary {
				prirep = "p"
			} else {
				prirep = "r"
			}
		}
		stateRaw := strings.ToUpper(strings.TrimSpace(sanitizeLine(sh.State)))
		stateCell := PadRight(stateRaw, 12)
		switch stateRaw {
		case "STARTED":
			stateCell = st.Pass.Render(stateCell)
		case "INITIALIZING", "RELOCATING":
			stateCell = st.Warn.Render(stateCell)
		case "UNASSIGNED":
			stateCell = st.Fail.Render(stateCell)
		}

		fmt.Fprintf(&b, "%s %5d %s %s %10d %s %s %s\n",
			PadRight(sanitizeLine(sh.Index), idxW),
			sh.Shard,
			PadRight(prirep, 3),
			stateCell,
			sh.Docs,
			PadLeft(FormatBytes(sh.StoreBytes), 10),
			PadRight(sanitizeLine(sh.Node), nodeW),
			Truncate(sanitizeLine(sh.UnassignedReason), 32),
		)
	}
	return b.String()
}

// TasksText renders active cluster tasks as a fixed-width table.
func TasksText(tasks []client.TaskInfo, st ui.Styles) string {
	if len(tasks) == 0 {
		return st.Dim.Render("No tasks matched.") + "\n"
	}
	nodeW := calcColWidth(14, 32, len(tasks), func(i int) string { return sanitizeLine(tasks[i].Node) })
	actW := calcColWidth(24, 44, len(tasks), func(i int) string { return sanitizeLine(tasks[i].Action) })
	typeW := calcColWidth(8, 16, len(tasks), func(i int) string { return sanitizeLine(tasks[i].Type) })
	runW := calcColWidth(7, 24, len(tasks), func(i int) string { return sanitizeLine(tasks[i].RunningTime) })
	idW := calcColWidth(12, 36, len(tasks), func(i int) string { return sanitizeLine(tasks[i].TaskID) })
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s %s %s %s %s\n",
		PadRight("NODE", nodeW),
		PadRight("ACTION", actW),
		PadRight("TYPE", typeW),
		PadLeft("RUNNING", runW),
		PadRight("TASK_ID", idW),
		"DESCRIPTION",
	)
	b.WriteString(st.Divider.Render(strings.Repeat("-", nodeW+actW+typeW+runW+idW+18)) + "\n")

	for _, t := range tasks {
		fmt.Fprintf(&b, "%s %s %s %s %s %s\n",
			PadRight(sanitizeLine(t.Node), nodeW),
			PadRight(sanitizeLine(t.Action), actW),
			PadRight(sanitizeLine(t.Type), typeW),
			PadLeft(sanitizeLine(t.RunningTime), runW),
			PadRight(sanitizeLine(t.TaskID), idW),
			Truncate(sanitizeLine(t.Description), 48),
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
	raw := res.Raw

	role := "replica"
	if raw.Primary {
		role = "primary"
	}
	fmt.Fprintf(&b, "%s  %s[%d] (%s)  state=%s  can_allocate=%s\n",
		st.Title.Render("es9s explain"),
		sanitizeLine(raw.Index),
		raw.Shard,
		role,
		sanitizeLine(raw.CurrentState),
		sanitizeLine(raw.CanAllocate),
	)
	if raw.UnassignedInfo != nil && raw.UnassignedInfo.Reason != "" {
		fmt.Fprintf(&b, "Reason: %s", sanitizeLine(raw.UnassignedInfo.Reason))
		if raw.UnassignedInfo.At != "" {
			fmt.Fprintf(&b, " at %s", sanitizeLine(raw.UnassignedInfo.At))
		}
		b.WriteByte('\n')
	}

	if res.Diagnosis != nil {
		b.WriteString("\n" + st.Section.Render("DIAGNOSIS") + "\n")
		fmt.Fprintf(&b, "  %s (%s)\n", st.Value.Render(sanitizeLine(res.Diagnosis.Title)), sanitizeLine(res.Diagnosis.Code))
		fmt.Fprintf(&b, "  %s\n", sanitizeLine(res.Diagnosis.Explanation))
		if res.Diagnosis.Fix != "" {
			fmt.Fprintf(&b, "  %s %s\n", st.Key.Render("Fix:"), sanitizeLine(res.Diagnosis.Fix))
		}
	}

	if len(raw.NodeAllocationDecisions) > 0 {
		b.WriteString("\n" + st.Section.Render("NODE DECISIONS") + "\n")
		for _, nd := range raw.NodeAllocationDecisions {
			fmt.Fprintf(&b, "  %s: %s\n", sanitizeLine(nd.NodeName), sanitizeLine(nd.NodeDecision))
			for _, dec := range nd.Deciders {
				if strings.EqualFold(dec.Decision, "YES") {
					continue
				}
				fmt.Fprintf(&b, "    - [%s] %s: %s\n", sanitizeLine(dec.Decision), sanitizeLine(dec.Decider), sanitizeLine(dec.Explanation))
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

	fmt.Fprintf(&b, "%s  %s\n", st.Title.Render("es9s inspect"), sanitizeLine(res.Index))
	if res.Summary != nil {
		fmt.Fprintf(&b, "Health: %s  Status: %s  Shards: %dp/%dr  Docs: %d  Size: %s\n",
			sanitizeLine(res.Summary.Health),
			sanitizeLine(res.Summary.Status),
			res.Summary.Primary,
			res.Summary.Replica,
			res.Summary.DocsCount,
			FormatBytes(res.Summary.StoreBytes),
		)
	}
	if len(res.Aliases) > 0 {
		fmt.Fprintf(&b, "Aliases: %s\n", formatInspectAliasesSummary(res.Aliases))
	}

	if len(res.Warnings) > 0 || res.SampleWarning != "" {
		b.WriteString("\n" + st.Section.Render("WARNINGS") + "\n")
		for _, w := range res.Warnings {
			fmt.Fprintf(&b, "  %s %s\n", st.Warn.Render("!"), sanitizeLine(w))
		}
		if res.SampleWarning != "" {
			fmt.Fprintf(&b, "  %s %s\n", st.Warn.Render("!"), sanitizeLine(res.SampleWarning))
		}
	}

	if len(res.Mappings) > 0 || res.MappingRoot != "" {
		hdr := fmt.Sprintf("MAPPINGS (%d fields", len(res.Mappings))
		if res.MappingRoot != "" {
			hdr += " · " + sanitizeLine(res.MappingRoot)
		}
		hdr += ")"
		b.WriteString("\n" + st.Section.Render(hdr) + "\n")
		for _, m := range res.Mappings {
			line := fmt.Sprintf("  %s %s", PadRight(sanitizeLine(m.Path), 36), sanitizeLine(m.Type))
			if len(m.Subfields) > 0 {
				line += " (" + sanitizeLine(strings.Join(m.Subfields, ", ")) + ")"
			}
			if m.Meta != "" {
				line += " [" + sanitizeLine(m.Meta) + "]"
			}
			b.WriteString(line + "\n")
		}
	}

	writeInspectSettingsSection(&b, res, st)
	writeInspectSampleDocsSection(&b, res, st)
	return b.String()
}

func writeInspectSettingsSection(b *strings.Builder, res *InspectResult, st ui.Styles) {
	if len(res.Settings) == 0 {
		return
	}
	b.WriteString("\n" + st.Section.Render("SETTINGS") + "\n")
	eff, warns := diff.ExtractSettings(res.Index, res.Settings)
	if len(eff) > 0 {
		keys := make([]string, 0, len(eff))
		for k := range eff {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(b, "  %s: %s\n", sanitizeLine(k), sanitizeLine(eff[k]))
		}
		for _, w := range warns {
			fmt.Fprintf(b, "  ! %s\n", sanitizeLine(w))
		}
		return
	}
	if encoded, err := encodeJSONCompact(res.Settings); err == nil {
		b.WriteString(FormatJSON(encoded, st) + "\n")
	}
}

func writeInspectSampleDocsSection(b *strings.Builder, res *InspectResult, st ui.Styles) {
	if len(res.SampleDocs) == 0 {
		return
	}
	b.WriteString("\n" + st.Section.Render(fmt.Sprintf("SAMPLE DOCS (%d of %d)", len(res.SampleDocs), res.TotalHits)) + "\n")
	for _, hit := range res.SampleDocs {
		payload := hit.Source
		if len(payload) == 0 && len(hit.Fields) > 0 {
			payload = hit.Fields
		}
		docBytes, err := encodeJSONCompact(payload)
		if err != nil {
			continue
		}
		if hit.Index != "" {
			fmt.Fprintf(b, "  [%s] _id=%s\n%s\n", sanitizeLine(hit.Index), sanitizeLine(hit.ID), indentLines(FormatJSON(docBytes, st), "    "))
		} else {
			fmt.Fprintf(b, "  _id=%s\n%s\n", sanitizeLine(hit.ID), indentLines(FormatJSON(docBytes, st), "    "))
		}
	}
}

// SearchText renders `_search` output concisely for humans.
func SearchText(res *client.SearchResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder

	fmt.Fprintf(&b, "%s  hits=%d (%s)  returned=%d  took=%dms\n",
		st.Title.Render("es9s query"),
		res.TotalHits,
		sanitizeLine(res.TotalRel),
		len(res.Hits),
		res.Took,
	)
	if res.ShardFailed > 0 {
		fmt.Fprintf(&b, "%s partial results: %d of %d shard(s) failed\n", st.Warn.Render("!"), res.ShardFailed, res.ShardTotal)
		if res.Shards != nil {
			limit := min(len(res.Shards.Failures), 3)
			for i := 0; i < limit; i++ {
				f := res.Shards.Failures[i]
				fmt.Fprintf(&b, "  shard %s[%d]: %s\n", sanitizeLine(f.Index), f.Shard, sanitizeLine(f.Reason))
			}
		}
	}
	if len(res.Hits) == 0 && len(res.Aggregations) == 0 {
		b.WriteString(st.Dim.Render("No documents matched.") + "\n")
		return b.String()
	}

	for i, hit := range res.Hits {
		fmt.Fprintf(&b, "\n[%d] %s / %s\n", i+1, sanitizeLine(hit.Index), sanitizeLine(hit.ID))
		payload := hit.Source
		if len(payload) == 0 {
			payload = hit.Fields
		}
		docBytes, err := encodeJSONCompact(payload)
		if err != nil {
			continue
		}
		b.WriteString(indentLines(FormatJSON(docBytes, st), "  ") + "\n")
	}
	if len(res.Aggregations) > 0 {
		b.WriteString("\n" + st.Section.Render("AGGREGATIONS") + "\n")
		if aggBytes, err := encodeJSONCompact(res.Aggregations); err == nil {
			b.WriteString(FormatJSON(aggBytes, st) + "\n")
		}
	}
	return b.String()
}

const maxTabularColWidth = 56

// ParseTabularResult decodes an Elasticsearch ES|QL or OpenSearch PPL/SQL JSON payload
// while preserving 64-bit integer precision, optionally compacting vector cells (len > 32)
// and capping emitted rows when maxRows > 0.
func ParseTabularResult(dialect string, raw []byte, compactVectors bool, maxRows int) (*TabularResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty tabular response")
	}

	var payload struct {
		Took      *int64          `json:"took"`
		IsPartial bool            `json:"is_partial"`
		Columns   []TabularColumn `json:"columns"`
		Values    [][]any         `json:"values"`
		Schema    []TabularColumn `json:"schema"`
		Datarows  [][]any         `json:"datarows"`
		Total     *int            `json:"total"`
		Status    any             `json:"status"`
		Error     any             `json:"error"`
		Shards    *struct {
			Total  int `json:"total"`
			Failed int `json:"failed"`
		} `json:"_shards"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, err
	}

	statusCode := parseTabularStatus(payload.Status)
	if statusCode >= 400 || isTabularErrorPresent(payload.Error) {
		return nil, buildTabularPayloadError(dialect, statusCode, payload.Error)
	}

	if payload.Columns == nil && payload.Schema == nil {
		return nil, fmt.Errorf("unrecognized tabular response: missing columns or schema")
	}

	cols := payload.Columns
	allRows := payload.Values
	if cols == nil {
		cols = payload.Schema
		allRows = payload.Datarows
	}
	if cols == nil {
		cols = []TabularColumn{}
	}

	rows := allRows
	truncated := false
	totalRows := 0
	if maxRows > 0 && len(allRows) > maxRows {
		rows = allRows[:maxRows]
		truncated = true
		totalRows = len(allRows)
		if payload.Total != nil && *payload.Total > totalRows {
			totalRows = *payload.Total
		}
	} else if payload.Total != nil && *payload.Total > len(allRows) {
		truncated = true
		totalRows = *payload.Total
	}

	outRows := make([][]any, len(rows))
	for i, row := range rows {
		if row == nil {
			outRows[i] = []any{}
			continue
		}
		if compactVectors {
			outRows[i] = compactTabularRow(row)
		} else {
			outRows[i] = row
		}
	}

	isPartial := payload.IsPartial || (payload.Shards != nil && payload.Shards.Failed > 0)

	return &TabularResult{
		Dialect:   dialect,
		Took:      payload.Took,
		Columns:   cols,
		Rows:      outRows,
		RowCount:  len(outRows),
		TotalRows: totalRows,
		Truncated: truncated,
		IsPartial: isPartial,
	}, nil
}

func parseTabularStatus(v any) int {
	switch val := v.(type) {
	case json.Number:
		n, err := val.Int64()
		if err == nil {
			return int(n)
		}
	case float64:
		return int(val)
	case int:
		return val
	case int64:
		return int(val)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err == nil {
			return n
		}
	}
	return 0
}

func isTabularErrorPresent(errVal any) bool {
	if errVal == nil {
		return false
	}
	switch v := errVal.(type) {
	case bool:
		return v
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

func buildTabularPayloadError(dialect string, statusCode int, errVal any) error {
	msg := extractTabularError(errVal)
	safeDialect := strings.TrimSpace(sanitizeLine(dialect))
	if safeDialect == "" {
		safeDialect = "tabular"
	}
	code := exitcode.BadRequest
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		code = exitcode.Auth
	case statusCode >= 500:
		code = exitcode.Critical
	}
	if statusCode >= 400 {
		if msg != "" {
			return exitcode.New(code, fmt.Sprintf("%s query failed (HTTP %d): %s", safeDialect, statusCode, msg), nil)
		}
		return exitcode.New(code, fmt.Sprintf("%s query failed (HTTP %d)", safeDialect, statusCode), nil)
	}
	if msg == "" {
		msg = fmt.Sprintf("%s query returned error response", safeDialect)
	}
	return exitcode.New(code, msg, nil)
}

func extractTabularError(errVal any) string {
	switch v := errVal.(type) {
	case string:
		return sanitizeLine(strings.TrimSpace(v))
	case map[string]any:
		reason, _ := v["reason"].(string)
		details, _ := v["details"].(string)
		reason = strings.TrimSpace(reason)
		details = strings.TrimSpace(details)
		if reason != "" && details != "" && !strings.Contains(reason, details) {
			return sanitizeLine(reason + " (" + details + ")")
		}
		if reason != "" {
			return sanitizeLine(reason)
		}
		if details != "" {
			return sanitizeLine(details)
		}
		if message, ok := v["message"].(string); ok && strings.TrimSpace(message) != "" {
			return sanitizeLine(strings.TrimSpace(message))
		}
		if typ, ok := v["type"].(string); ok && strings.TrimSpace(typ) != "" {
			return sanitizeLine(strings.TrimSpace(typ))
		}
		if encoded, err := encodeJSONCompact(v); err == nil && len(encoded) > 0 {
			return Truncate(sanitizeLine(string(encoded)), 160)
		}
	}
	return ""
}

func compactTabularRow(row []any) []any {
	var cloned []any
	for i, cell := range row {
		nv, changed := compactValue(cell)
		if !changed {
			continue
		}
		if cloned == nil {
			cloned = make([]any, len(row))
			copy(cloned, row)
		}
		cloned[i] = nv
	}
	if cloned == nil {
		return row
	}
	return cloned
}

// TabularText renders normalized ES|QL or PPL tabular results as an aligned columnar table.
func TabularText(res *TabularResult, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(formatTabularHeader(res, st) + "\n")

	if len(res.Columns) == 0 {
		b.WriteString(st.Dim.Render("No columns returned.") + "\n")
		return b.String()
	}

	numCols := len(res.Columns)
	colNames := make([]string, numCols)
	colTypes := make([]string, numCols)
	rightAlign := make([]bool, numCols)
	colWidths := make([]int, numCols)
	hasTypes := false

	for c, col := range res.Columns {
		name := strings.ToUpper(strings.TrimSpace(sanitizeLine(col.Name)))
		if name == "" {
			name = fmt.Sprintf("COL_%d", c+1)
		}
		typ := strings.TrimSpace(sanitizeLine(col.Type))
		if typ != "" {
			hasTypes = true
		}
		colNames[c] = name
		colTypes[c] = typ
		rightAlign[c] = isNumericTabularType(typ)
		colWidths[c] = max(1, max(lipgloss.Width(name), lipgloss.Width(typ)))
	}

	grid := buildTabularCellGrid(res.Rows, numCols, colWidths)
	for c := range colWidths {
		if colWidths[c] > maxTabularColWidth {
			colWidths[c] = maxTabularColWidth
		}
	}

	b.WriteByte('\n')
	writeTabularRow(&b, colNames, colWidths, rightAlign, nil)
	if hasTypes {
		writeTabularRow(&b, colTypes, colWidths, rightAlign, &st.Dim)
	}

	totalWidth := (numCols - 1) * 2
	for _, w := range colWidths {
		totalWidth += w
	}
	b.WriteString(st.Divider.Render(strings.Repeat("-", totalWidth)) + "\n")

	if len(grid) == 0 {
		b.WriteString(st.Dim.Render("No rows matched.") + "\n")
		return b.String()
	}
	for _, row := range grid {
		writeTabularRow(&b, row, colWidths, rightAlign, nil)
	}
	return b.String()
}

func formatTabularHeader(res *TabularResult, st ui.Styles) string {
	dialect := strings.TrimSpace(sanitizeLine(res.Dialect))
	if dialect == "" {
		dialect = "query"
	}
	rowWord := "rows"
	if res.RowCount == 1 {
		rowWord = "row"
	}
	var meta []string
	if res.Truncated && res.TotalRows > res.RowCount {
		meta = append(meta, fmt.Sprintf("of %d", res.TotalRows))
	}
	if res.Took != nil {
		meta = append(meta, fmt.Sprintf("took %dms", *res.Took))
	}
	header := fmt.Sprintf("%s · %d %s", st.Title.Render(dialect), res.RowCount, rowWord)
	if len(meta) > 0 {
		header = fmt.Sprintf("%s · %d %s (%s)", st.Title.Render(dialect), res.RowCount, rowWord, strings.Join(meta, ", "))
	}
	if res.IsPartial {
		header += "  " + st.Warn.Render("[PARTIAL]")
	}
	return header
}

func buildTabularCellGrid(rows [][]any, numCols int, colWidths []int) [][]string {
	grid := make([][]string, len(rows))
	for r, row := range rows {
		cells := make([]string, numCols)
		for c := 0; c < numCols; c++ {
			var cellVal any
			if c < len(row) {
				cellVal = row[c]
			}
			s := formatTabularCell(cellVal)
			cells[c] = s
			if w := lipgloss.Width(s); w > colWidths[c] {
				colWidths[c] = w
			}
		}
		grid[r] = cells
	}
	return grid
}

func writeTabularRow(b *strings.Builder, cells []string, widths []int, rightAlign []bool, style *lipgloss.Style) {
	for c, cell := range cells {
		if c > 0 {
			b.WriteString("  ")
		}
		var padded string
		if rightAlign[c] {
			padded = PadLeft(cell, widths[c])
		} else {
			padded = PadRight(cell, widths[c])
		}
		if style != nil {
			padded = style.Render(padded)
		}
		b.WriteString(padded)
	}
	b.WriteByte('\n')
}

func isNumericTabularType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "integer", "int", "long", "bigint", "short", "smallint", "byte", "tinyint",
		"double", "float", "half_float", "scaled_float", "unsigned_long",
		"decimal", "number", "counter_long", "counter_integer", "counter_double":
		return true
	default:
		return false
	}
}

func formatTabularCell(v any) string {
	if v == nil {
		return "null"
	}
	switch val := v.(type) {
	case string:
		return sanitizeLine(val)
	case json.Number:
		return sanitizeLine(val.String())
	case bool:
		if val {
			return "true"
		}
		return "false"
	case float64, int, int64:
		return sanitizeLine(fmt.Sprintf("%v", val))
	default:
		encoded, err := encodeJSONCompact(val)
		if err != nil {
			return sanitizeLine(fmt.Sprintf("%v", val))
		}
		return sanitizeLine(string(encoded))
	}
}

// RawText renders a raw REST response with optional syntax-highlighted JSON body.
func RawText(res *client.RawResponse, st ui.Styles) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s -> HTTP %d (%dms)\n", sanitizeLine(res.Method), sanitizeLine(res.Path), res.StatusCode, res.DurationMs)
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
	aliasW := calcColWidth(20, 48, len(aliases), func(i int) string { return sanitizeLine(aliases[i].Alias) })
	idxW := calcColWidth(24, 56, len(aliases), func(i int) string { return sanitizeLine(aliases[i].Index) })
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s %-6s %-6s %-12s %-12s\n",
		PadRight("ALIAS", aliasW), PadRight("INDEX", idxW), "WRITE", "FILTER", "IDX_ROUTE", "SRCH_ROUTE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", aliasW+idxW+40)) + "\n")

	for _, a := range aliases {
		writeCell := PadRight("no", 6)
		if a.IsWriteIndex {
			writeCell = st.Pass.Render(PadRight("yes", 6))
		}
		fltCell := "no"
		if a.HasFilter {
			fltCell = "yes"
		}
		fmt.Fprintf(&b, "%s %s %s %-6s %s %s\n",
			PadRight(sanitizeLine(a.Alias), aliasW),
			PadRight(sanitizeLine(a.Index), idxW),
			writeCell,
			fltCell,
			PadRight(sanitizeLine(a.RoutingIndex), 12),
			PadRight(sanitizeLine(a.RoutingSearch), 12),
		)
	}
	return b.String()
}

// NodesText renders cluster nodes and resource usage as a table.
func NodesText(nodes []client.NodeInfo, st ui.Styles) string {
	if len(nodes) == 0 {
		return st.Dim.Render("No nodes matched.") + "\n"
	}
	nodeW := calcColWidth(16, 36, len(nodes), func(i int) string { return sanitizeLine(nodes[i].Name) })
	var b strings.Builder

	fmt.Fprintf(&b, "%s %-15s %-12s %-2s %5s %6s %6s %5s %6s %6s\n",
		PadRight("NODE", nodeW), "IP", "ROLES", "M", "CPU%", "LOAD", "HEAP%", "RAM%", "DISK%", "SHARDS")
	b.WriteString(st.Divider.Render(strings.Repeat("-", nodeW+74)) + "\n")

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
		if doctor.IsDataCapableRole(n.Role) {
			switch {
			case n.DiskUsedPercent >= 90:
				diskCell = st.Fail.Render(diskCell)
			case n.DiskUsedPercent >= 85:
				diskCell = st.Warn.Render(diskCell)
			}
		}

		fmt.Fprintf(&b, "%s %s %s %-2s %4.0f%% %6.2f %s %4.0f%% %s %6d\n",
			PadRight(sanitizeLine(n.Name), nodeW),
			PadRight(sanitizeLine(n.IP), 15),
			PadRight(sanitizeLine(n.Role), 12),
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
	nodeW := calcColWidth(16, 36, len(pools), func(i int) string { return sanitizeLine(pools[i].NodeName) })
	poolW := calcColWidth(18, 44, len(pools), func(i int) string { return sanitizeLine(pools[i].Name) })
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s %7s %7s %9s %11s %6s\n",
		PadRight("NODE", nodeW), PadRight("POOL", poolW), "ACTIVE", "QUEUE", "REJECTED", "COMPLETED", "SIZE")
	b.WriteString(st.Divider.Render(strings.Repeat("-", nodeW+poolW+46)) + "\n")

	for _, tp := range pools {
		queueCell := fmt.Sprintf("%7d", tp.Queue)
		if tp.Queue > 0 {
			queueCell = st.Warn.Render(queueCell)
		}
		rejCell := fmt.Sprintf("%9d", tp.Rejected)
		if tp.Rejected > 0 {
			rejCell = st.Fail.Render(rejCell)
		}
		fmt.Fprintf(&b, "%s %s %7d %s %s %11d %6d\n",
			PadRight(sanitizeLine(tp.NodeName), nodeW),
			PadRight(sanitizeLine(tp.Name), poolW),
			tp.Active,
			queueCell,
			rejCell,
			tp.Completed,
			tp.Size,
		)
	}
	return b.String()
}

func calcColWidth(minW, maxW, n int, at func(int) string) int {
	w := minW
	for i := 0; i < n; i++ {
		cw := lipgloss.Width(at(i))
		if cw > w {
			w = cw
		}
	}
	if w > maxW {
		w = maxW
	}
	return w
}

// HotThreadsText renders formatted hot-threads sections for one or more nodes.
func HotThreadsText(res *client.HotThreadsResult, st ui.Styles) string {
	if res == nil || strings.TrimSpace(res.Raw) == "" {
		return st.Dim.Render("No hot threads reported.") + "\n"
	}
	if len(res.Sections) == 0 {
		return redact.SanitizeTerminal(res.Raw) + "\n"
	}
	var b strings.Builder
	for i, sec := range res.Sections {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(st.Section.Render(sanitizeLine(sec.Header)) + "\n")
		if sec.Body != "" {
			b.WriteString(redact.SanitizeTerminal(sec.Body) + "\n")
		}
	}
	return b.String()
}

func encodeJSONCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}
