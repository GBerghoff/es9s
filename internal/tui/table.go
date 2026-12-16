package tui

import (
	"fmt"
	"strings"

	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// Column describes one table column.
type Column struct {
	Title      string
	MinWidth   int
	Weight     int
	RightAlign bool
}

// TableState tracks selection, scroll offset, and sort state for one view.
type TableState struct {
	Selected int
	Offset   int
	SortCol  int
	SortDesc bool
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

// Move shifts selection by delta and keeps the selected row visible.
func (t *TableState) Move(delta, rowCount, visibleRows int) {
	t.Selected += delta
	t.Clamp(rowCount, visibleRows)
}

func renderTable(cols []Column, rows [][]string, state TableState, width, height int, st ui.Styles) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	if len(cols) == 0 {
		return ""
	}

	// Reserve 2 lines for header + divider when height permits.
	bodyHeight := max(1, height-2)
	if height <= 2 {
		bodyHeight = 1
	}
	state.Clamp(len(rows), bodyHeight)

	widths := computeColWidths(cols, width)

	var b strings.Builder

	// Header row (with 2-char marker gutter so selection '>' aligns cleanly).
	b.WriteString("  ")
	for i, c := range cols {
		if i > 0 {
			b.WriteByte(' ')
		}
		title := c.Title
		if i == state.SortCol {
			if state.SortDesc {
				title += "▼"
			} else {
				title += "▲"
			}
		}
		b.WriteString(st.Section.Render(padCell(title, widths[i], c.RightAlign)))
	}
	b.WriteByte('\n')

	if height >= 2 {
		b.WriteString(st.Divider.Render(strings.Repeat("-", max(0, width))) + "\n")
	}

	if len(rows) == 0 {
		b.WriteString(st.Dim.Render("  (no matching items)") + "\n")
		return b.String()
	}

	end := min(len(rows), state.Offset+bodyHeight)
	for rIdx := state.Offset; rIdx < end; rIdx++ {
		row := rows[rIdx]
		selected := rIdx == state.Selected
		prefix := "  "
		if selected {
			prefix = "> "
		}

		var line strings.Builder
		line.WriteString(prefix)
		for cIdx, c := range cols {
			if cIdx > 0 {
				line.WriteByte(' ')
			}
			val := ""
			if cIdx < len(row) {
				val = row[cIdx]
			}
			line.WriteString(padCell(val, widths[cIdx], c.RightAlign))
		}
		rendered := line.String()
		if selected {
			rendered = st.SelectedRow.Render(rendered)
		}
		b.WriteString(rendered + "\n")
	}

	return b.String()
}

func computeColWidths(cols []Column, totalWidth int) []int {
	// Account for 2-char prefix + 1 space separator per column gap.
	usable := max(len(cols), totalWidth-2-max(0, len(cols)-1))
	widths := make([]int, len(cols))

	totalWeight := 0
	for i, c := range cols {
		w := max(1, c.MinWidth)
		widths[i] = w
		if c.Weight > 0 {
			totalWeight += c.Weight
		}
	}

	sumMin := 0
	for _, w := range widths {
		sumMin += w
	}

	if sumMin > usable {
		// Shrink proportional to fit narrow terminals without negative widths.
		for i := range widths {
			widths[i] = max(1, (widths[i]*usable)/max(1, sumMin))
		}
		return widths
	}

	extra := usable - sumMin
	if extra > 0 && totalWeight > 0 {
		for i, c := range cols {
			if c.Weight > 0 {
				add := (extra * c.Weight) / totalWeight
				widths[i] += add
			}
		}
	}
	return widths
}

func padCell(val string, width int, right bool) string {
	if width <= 0 {
		return ""
	}
	clipped := render.Truncate(val, width)
	runeLen := len([]rune(clipped))
	pad := max(0, width-runeLen)
	if right {
		return fmt.Sprintf("%s%s", strings.Repeat(" ", pad), clipped)
	}
	return fmt.Sprintf("%s%s", clipped, strings.Repeat(" ", pad))
}
