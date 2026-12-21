package tui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// CellTone specifies semantic salience for a single table cell.
// Healthy resting rows stay calm default/dim slate; saturated color highlights anomalies.
type CellTone int

const (
	ToneDefault CellTone = iota
	ToneBright
	ToneDim
	ToneAccent
	TonePass
	ToneWarn
	ToneFail
)

// Cell holds raw sanitized text plus display formatting hints so padding/truncation
// occurs on exact terminal display width prior to ANSI styling.
type Cell struct {
	Text        string
	Tone        CellTone
	TruncMiddle bool
}

// Column describes one adaptive table column.
type Column struct {
	Title       string
	MinWidth    int
	Weight      int
	RightAlign  bool
	TruncMiddle bool
}

// TableRow pairs a stable entity key (for refresh-safe cursor locking) with styled cells.
type TableRow struct {
	Key   string
	Cells []Cell
}

// TableState tracks selection, entity key locking, scroll offset, and sort state for one view.
type TableState struct {
	Selected    int
	SelectedKey string
	Offset      int
	SortCol     int
	SortDesc    bool
}

// Clamp ensures selection and scroll offset stay valid for rowCount and visibleRows.
func (t *TableState) Clamp(rowCount, visibleRows int) {
	if rowCount <= 0 {
		t.Selected = 0
		t.Offset = 0
		return
	}
	if t.Selected < 0 {
		t.Selected = 0
	}
	if t.Selected >= rowCount {
		t.Selected = rowCount - 1
	}
	if visibleRows < 1 {
		visibleRows = 1
	}
	if t.Selected < t.Offset {
		t.Offset = t.Selected
	}
	if t.Selected >= t.Offset+visibleRows {
		t.Offset = t.Selected - visibleRows + 1
	}
	if t.Offset < 0 {
		t.Offset = 0
	}
}

// SyncVirtual locks selection onto SelectedKey if present without allocating full TableRow slices.
func (t *TableState) SyncVirtual(total, visibleRows int, keyAt func(int) string, findKey func(string) int) {
	if total <= 0 {
		t.Selected = 0
		t.Offset = 0
		return
	}
	if t.SelectedKey != "" {
		if t.Selected >= 0 && t.Selected < total && keyAt(t.Selected) == t.SelectedKey {
			t.Clamp(total, visibleRows)
			return
		}
		found := -1
		if findKey != nil {
			found = findKey(t.SelectedKey)
		} else {
			for i := 0; i < total; i++ {
				if keyAt(i) == t.SelectedKey {
					found = i
					break
				}
			}
		}
		if found >= 0 && found < total {
			t.Selected = found
			t.Clamp(total, visibleRows)
			return
		}
	}
	t.Clamp(total, visibleRows)
	t.SelectedKey = keyAt(t.Selected)
}

// MoveCount shifts selection by delta across total virtual rows without constructing TableRow stubs.
func (t *TableState) MoveCount(delta, total, visibleRows int, keyAt func(int) string, findKey func(string) int) {
	t.SyncVirtual(total, visibleRows, keyAt, findKey)
	if total <= 0 {
		return
	}
	t.Selected += delta
	t.Clamp(total, visibleRows)
	t.SelectedKey = keyAt(t.Selected)
}

// SyncRows locks selection onto SelectedKey if present after a sort or background refresh,
// then clamps scroll offset cleanly.
func (t *TableState) SyncRows(rows []TableRow, visibleRows int) {
	t.SyncVirtual(len(rows), visibleRows, func(i int) string { return rows[i].Key }, nil)
}

// Move shifts selection by delta, updates SelectedKey, and keeps the selected row visible.
func (t *TableState) Move(delta int, rows []TableRow, visibleRows int) {
	t.MoveCount(delta, len(rows), visibleRows, func(i int) string { return rows[i].Key }, nil)
}

func renderStyledTable(
	cols []Column,
	rows []TableRow,
	state *TableState,
	width, height int,
	emptyHint string,
	st ui.Styles,
) []string {
	return renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return rows[i].Key },
		nil,
		func(i int) TableRow { return rows[i] },
		state,
		width,
		height,
		emptyHint,
		st,
	)
}

func renderVirtualStyledTable(
	cols []Column,
	totalRows int,
	keyAt func(int) string,
	findKey func(string) int,
	buildRow func(int) TableRow,
	state *TableState,
	width, height int,
	emptyHint string,
	st ui.Styles,
) []string {
	if width <= 0 || height <= 0 || len(cols) == 0 {
		return nil
	}

	bodyHeight := max(1, height-1)
	state.SyncVirtual(totalRows, bodyHeight, keyAt, findKey)

	// In color mode, use 1-space calm left margin (no "> " clutter polluting copy-paste);
	// in NO_COLOR mode, reserve 2 cols so "> " marks the active row accessibly.
	marginW := 1
	if !st.Color {
		marginW = 2
	}
	widths := computeStyledColWidths(cols, width, marginW)

	out := make([]string, 0, height)

	// Surface-shaded single-row column header band (zero "------" ASCII hyphen fences).
	var hdr strings.Builder
	hdr.WriteString(strings.Repeat(" ", marginW))
	for i, c := range cols {
		if i > 0 {
			hdr.WriteByte(' ')
		}
		title := c.Title
		if i == state.SortCol {
			if state.SortDesc {
				if st.Color {
					title += "▼"
				} else {
					title += "v"
				}
			} else {
				if st.Color {
					title += "▲"
				} else {
					title += "^"
				}
			}
		}
		hdr.WriteString(padPlainCell(title, widths[i], c.RightAlign, false))
	}
	out = append(out, renderSurfaceLine(hdr.String(), width, st.BandHeader, st.Color))

	if height == 1 {
		return out
	}

	if totalRows <= 0 {
		msg := emptyHint
		if msg == "" {
			msg = "(no matching items)"
		}
		out = append(out, st.Dim.Render(render.Truncate(" "+msg, width)))
		for len(out) < height {
			out = append(out, "")
		}
		return out
	}

	end := min(totalRows, state.Offset+bodyHeight)
	for rIdx := state.Offset; rIdx < end; rIdx++ {
		row := buildRow(rIdx)
		if rIdx == state.Selected {
			out = append(out, renderSelectedTableRow(cols, row, widths, width, marginW, st))
		} else {
			out = append(out, renderRestingTableRow(cols, row, widths, width, marginW, st))
		}
	}

	for len(out) < height {
		out = append(out, "")
	}
	return out
}

func renderSelectedTableRow(cols []Column, row TableRow, widths []int, totalWidth, marginW int, st ui.Styles) string {
	var plain strings.Builder
	if !st.Color {
		plain.WriteString("> ")
	} else {
		plain.WriteString(strings.Repeat(" ", marginW))
	}
	for cIdx, c := range cols {
		if cIdx > 0 {
			plain.WriteByte(' ')
		}
		var cell Cell
		if cIdx < len(row.Cells) {
			cell = row.Cells[cIdx]
		}
		useMid := c.TruncMiddle || cell.TruncMiddle
		plain.WriteString(padPlainCell(cell.Text, widths[cIdx], c.RightAlign, useMid))
	}
	return renderSurfaceLine(plain.String(), totalWidth, st.SelectedRow, st.Color)
}

func renderRestingTableRow(cols []Column, row TableRow, widths []int, totalWidth, marginW int, st ui.Styles) string {
	var line strings.Builder
	line.WriteString(strings.Repeat(" ", marginW))
	used := marginW
	for cIdx, c := range cols {
		if cIdx > 0 {
			line.WriteByte(' ')
			used++
		}
		var cell Cell
		if cIdx < len(row.Cells) {
			cell = row.Cells[cIdx]
		}
		useMid := c.TruncMiddle || cell.TruncMiddle
		padded := padPlainCell(cell.Text, widths[cIdx], c.RightAlign, useMid)
		used += widths[cIdx]
		line.WriteString(applyCellTone(padded, cell.Tone, st))
	}
	if used > totalWidth {
		return render.Truncate(line.String(), totalWidth)
	}
	return line.String()
}

func applyCellTone(padded string, tone CellTone, st ui.Styles) string {
	if !st.Color {
		return padded
	}
	switch tone {
	case ToneBright:
		return st.Title.Render(padded)
	case ToneDim:
		return st.Dim.Render(padded)
	case ToneAccent:
		return st.Accent.Render(padded)
	case TonePass:
		return st.Pass.Render(padded)
	case ToneWarn:
		return st.Warn.Render(padded)
	case ToneFail:
		return st.Fail.Render(padded)
	default:
		return st.Value.Render(padded)
	}
}

func renderSurfaceLine(plainOrStyled string, width int, barStyle lipgloss.Style, hasColor bool) string {
	clipped := render.Truncate(plainOrStyled, width)
	w := lipgloss.Width(clipped)
	if w < width {
		clipped += strings.Repeat(" ", width-w)
	}
	if !hasColor {
		return strings.TrimRight(clipped, " ")
	}
	// Lipgloss v2 barStyle.Render wraps "\x1b[<sgr>m" + str + "\x1b[m".
	// If str contains inner styled tokens ending in "\x1b[m" or "\x1b[0m", re-inject the
	// outer bar's SGR prefix immediately after each inner reset so background surfaces
	// (such as the [RW] maroon danger bar or slate masthead) never drop mid-line.
	sample := barStyle.Render("X")
	if idx := strings.IndexByte(sample, 'X'); idx > 0 {
		prefix := sample[:idx]
		reinjected := strings.ReplaceAll(clipped, "\x1b[0m", "\x1b[m")
		reinjected = strings.ReplaceAll(reinjected, "\x1b[m", "\x1b[m"+prefix)
		return prefix + reinjected + "\x1b[m"
	}
	return barStyle.Render(clipped)
}

func computeStyledColWidths(cols []Column, totalWidth, marginW int) []int {
	gaps := max(0, len(cols)-1)
	usable := max(len(cols), totalWidth-marginW-gaps)
	widths := make([]int, len(cols))

	totalWeight := 0
	sumMin := 0
	for i, c := range cols {
		w := max(1, c.MinWidth)
		widths[i] = w
		sumMin += w
		if c.Weight > 0 {
			totalWeight += c.Weight
		}
	}

	if sumMin > usable {
		allocated := 0
		for i := range widths {
			widths[i] = max(1, (widths[i]*usable)/max(1, sumMin))
			allocated += widths[i]
		}
		for i := 0; allocated < usable && i < len(widths); i++ {
			widths[i]++
			allocated++
		}
		return widths
	}

	extra := usable - sumMin
	if extra > 0 && totalWeight > 0 {
		distributed := 0
		lastWeighted := -1
		for i, c := range cols {
			if c.Weight > 0 {
				add := (extra * c.Weight) / totalWeight
				widths[i] += add
				distributed += add
				lastWeighted = i
			}
		}
		if rem := extra - distributed; rem > 0 && lastWeighted >= 0 {
			widths[lastWeighted] += rem
		}
	}
	return widths
}

func padPlainCell(val string, width int, rightAlign, truncMid bool) string {
	if width <= 0 {
		return ""
	}
	var clipped string
	if truncMid {
		clipped = render.TruncateMiddle(val, width)
	} else {
		clipped = render.Truncate(val, width)
	}
	pad := max(0, width-lipgloss.Width(clipped))
	if pad == 0 {
		return clipped
	}
	if rightAlign {
		return strings.Repeat(" ", pad) + clipped
	}
	return clipped + strings.Repeat(" ", pad)
}

type compiledFilter struct {
	empty bool
	pos   []string
	neg   []string
}

func compileFilter(query string) compiledFilter {
	q := strings.TrimSpace(query)
	if q == "" {
		return compiledFilter{empty: true}
	}
	tokens := strings.Fields(strings.ToLower(q))
	if len(tokens) == 0 {
		return compiledFilter{empty: true}
	}
	var cf compiledFilter
	for _, tok := range tokens {
		if (tok[0] == '!' || tok[0] == '-') && len(tok) > 1 {
			cf.neg = append(cf.neg, tok[1:])
		} else {
			cf.pos = append(cf.pos, tok)
		}
	}
	return cf
}

func (cf compiledFilter) matches(fields ...string) bool {
	if cf.empty {
		return true
	}
	for _, tok := range cf.neg {
		if anyFieldContainsFold(fields, tok) {
			return false
		}
	}
	for _, tok := range cf.pos {
		if !anyFieldContainsFold(fields, tok) {
			return false
		}
	}
	return true
}

func anyFieldContainsFold(fields []string, lowerNeedle string) bool {
	for _, f := range fields {
		if containsFold(f, lowerNeedle) {
			return true
		}
	}
	return false
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

// containsFold reports whether haystack contains lowerNeedle case-insensitively,
// using a zero-allocation ASCII fast path when both strings are pure ASCII.
func containsFold(haystack, lowerNeedle string) bool {
	if lowerNeedle == "" {
		return true
	}
	if len(haystack) < len(lowerNeedle) {
		return false
	}
	if hasNonASCII(lowerNeedle) || hasNonASCII(haystack) {
		return strings.Contains(strings.ToLower(haystack), lowerNeedle)
	}
	n0 := lowerNeedle[0]
	nLen := len(lowerNeedle)
	limit := len(haystack) - nLen
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != n0 {
			continue
		}
		if equalFoldASCIIPrefix(haystack[i+1:], lowerNeedle[1:]) {
			return true
		}
	}
	return false
}

func equalFoldASCIIPrefix(hay, lowerNeedle string) bool {
	for j := 0; j < len(lowerNeedle); j++ {
		hc := hay[j]
		if hc >= 'A' && hc <= 'Z' {
			hc += 'a' - 'A'
		}
		if hc != lowerNeedle[j] {
			return false
		}
	}
	return true
}

// matchesFilter performs multi-token AND and negation-prefix matching across fields.
// For example, "/yellow checkout -kibana" requires both "yellow" and "checkout" across the row's
// fields while excluding any row containing "kibana".
func matchesFilter(query string, fields ...string) bool {
	return compileFilter(query).matches(fields...)
}
