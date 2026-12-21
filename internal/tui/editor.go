package tui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// LineEditor is a single-line rune-accurate text input with cursor movement and horizontal scrolling.
type LineEditor struct {
	runes  []rune
	cursor int
	text   string
}

// NewLineEditor constructs a LineEditor initialized with text and cursor at the end.
func NewLineEditor(text string) LineEditor {
	var e LineEditor
	e.SetText(text)
	return e
}

// SetText replaces the buffer contents and places the cursor at the end.
func (e *LineEditor) SetText(s string) {
	clean := redact.SanitizeInline(s)
	e.runes = []rune(clean)
	e.cursor = len(e.runes)
	e.text = clean
}

// Text returns the current string value without allocating.
func (e *LineEditor) Text() string {
	if len(e.runes) == 0 {
		return ""
	}
	if e.text != "" {
		return e.text
	}
	return string(e.runes)
}

// Clear empties the editor buffer.
func (e *LineEditor) Clear() {
	e.runes = nil
	e.cursor = 0
	e.text = ""
}

// InsertText inserts sanitized inline text at the current cursor position.
func (e *LineEditor) InsertText(s string) {
	clean := redact.SanitizeInline(s)
	if clean == "" {
		return
	}
	ins := []rune(clean)
	e.clamp()
	out := make([]rune, 0, len(e.runes)+len(ins))
	out = append(out, e.runes[:e.cursor]...)
	out = append(out, ins...)
	out = append(out, e.runes[e.cursor:]...)
	e.runes = out
	e.cursor += len(ins)
	e.text = string(e.runes)
}

func (e *LineEditor) clamp() {
	if e.cursor < 0 {
		e.cursor = 0
	}
	if e.cursor > len(e.runes) {
		e.cursor = len(e.runes)
	}
}

// HandleKey processes editing and cursor-navigation keys, returning true if handled.
func (e *LineEditor) HandleKey(msg tea.KeyPressMsg) bool {
	e.clamp()
	k := msg.Key()
	ks := msg.String()

	switch {
	case k.Code == tea.KeyLeft && k.Mod&tea.ModCtrl != 0, ks == "alt+b":
		e.moveWordLeft()
		return true
	case k.Code == tea.KeyRight && k.Mod&tea.ModCtrl != 0, ks == "alt+f":
		e.moveWordRight()
		return true
	case k.Code == tea.KeyLeft:
		if e.cursor > 0 {
			e.cursor--
		}
		return true
	case k.Code == tea.KeyRight:
		if e.cursor < len(e.runes) {
			e.cursor++
		}
		return true
	case k.Code == tea.KeyHome, ks == "ctrl+a":
		e.cursor = 0
		return true
	case k.Code == tea.KeyEnd, ks == "ctrl+e":
		e.cursor = len(e.runes)
		return true
	case ks == "ctrl+u":
		e.Clear()
		return true
	case ks == "ctrl+k":
		e.runes = e.runes[:e.cursor]
		e.text = string(e.runes)
		return true
	case ks == "ctrl+w", k.Code == tea.KeyBackspace && k.Mod&tea.ModAlt != 0:
		e.deleteWordBack()
		return true
	case k.Code == tea.KeyBackspace:
		if e.cursor > 0 {
			e.runes = append(e.runes[:e.cursor-1], e.runes[e.cursor:]...)
			e.cursor--
			e.text = string(e.runes)
		}
		return true
	case k.Code == tea.KeyDelete, ks == "ctrl+d":
		if e.cursor < len(e.runes) {
			e.runes = append(e.runes[:e.cursor], e.runes[e.cursor+1:]...)
			e.text = string(e.runes)
		}
		return true
	}

	if txt := printableText(msg); txt != "" {
		e.InsertText(txt)
		return true
	}
	return false
}

func (e *LineEditor) moveWordLeft() {
	for e.cursor > 0 && unicode.IsSpace(e.runes[e.cursor-1]) {
		e.cursor--
	}
	for e.cursor > 0 && !unicode.IsSpace(e.runes[e.cursor-1]) {
		e.cursor--
	}
}

func (e *LineEditor) moveWordRight() {
	n := len(e.runes)
	for e.cursor < n && !unicode.IsSpace(e.runes[e.cursor]) {
		e.cursor++
	}
	for e.cursor < n && unicode.IsSpace(e.runes[e.cursor]) {
		e.cursor++
	}
}

func (e *LineEditor) deleteWordBack() {
	orig := e.cursor
	e.moveWordLeft()
	if e.cursor < orig {
		e.runes = append(e.runes[:e.cursor], e.runes[orig:]...)
		e.text = string(e.runes)
	}
}

// Render formats the line editor clipped to maxWidth display columns with a visible cursor when focused.
func (e *LineEditor) Render(maxWidth int, st ui.Styles, focused bool) string {
	if maxWidth <= 0 {
		return ""
	}
	e.clamp()
	if !focused {
		return render.Truncate(string(e.runes), maxWidth)
	}

	// Keep cursor visible inside a sliding horizontal rune window.
	avail := max(1, maxWidth-1)
	start := 0
	if e.cursor > avail {
		start = e.cursor - avail
	}
	for start < e.cursor && lipgloss.Width(string(e.runes[start:e.cursor])) > avail {
		start++
	}

	before := string(e.runes[start:e.cursor])
	curGlyph := " "
	after := ""
	if e.cursor < len(e.runes) {
		curGlyph = string(e.runes[e.cursor])
		after = string(e.runes[e.cursor+1:])
	}

	var curRendered string
	if st.Color {
		curRendered = st.SelectedRow.Render(curGlyph)
	} else {
		if e.cursor < len(e.runes) {
			curRendered = "_" + curGlyph
		} else {
			curRendered = "_"
		}
	}

	rem := maxWidth - lipgloss.Width(before) - lipgloss.Width(curRendered)
	if rem > 0 && after != "" {
		return before + curRendered + render.Truncate(after, rem)
	}
	return render.Truncate(before+curRendered, maxWidth)
}

// TextBuffer is a multi-line rune-cursor editor for Query DSL, ES|QL, PPL, and REST bodies.
type TextBuffer struct {
	lines     [][]rune
	row       int
	col       int
	scrollTop int
	dirty     bool
	undoText  string
	hasUndo   bool
}

// NewTextBuffer constructs a multi-line editor initialized with text.
func NewTextBuffer(text string) TextBuffer {
	var b TextBuffer
	b.SetText(text)
	b.dirty = false
	return b
}

// SetText replaces the entire buffer content and resets dirty state.
func (b *TextBuffer) SetText(s string) {
	clean := sanitizeMultiline(s)
	rawLines := strings.Split(clean, "\n")
	b.lines = make([][]rune, len(rawLines))
	for i, l := range rawLines {
		b.lines[i] = []rune(l)
	}
	if len(b.lines) == 0 {
		b.lines = [][]rune{{}}
	}
	b.row = len(b.lines) - 1
	b.col = len(b.lines[b.row])
	b.scrollTop = 0
	b.dirty = false
}

// Dirty reports whether the user modified the buffer since the last SetText or MarkClean.
func (b *TextBuffer) Dirty() bool {
	return b.dirty
}

// MarkClean resets the dirty flag.
func (b *TextBuffer) MarkClean() {
	b.dirty = false
}

// Text returns the full multi-line string joined by '\n'.
func (b *TextBuffer) Text() string {
	if len(b.lines) == 0 {
		return ""
	}
	parts := make([]string, len(b.lines))
	for i, l := range b.lines {
		parts[i] = string(l)
	}
	return strings.Join(parts, "\n")
}

// LineCount returns the number of lines in the buffer.
func (b *TextBuffer) LineCount() int {
	return max(1, len(b.lines))
}

func sanitizeMultiline(s string) string {
	clean := redact.SanitizeTerminal(s)
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	clean = strings.ReplaceAll(clean, "\t", "  ")
	return clean
}

func (b *TextBuffer) clamp() {
	if len(b.lines) == 0 {
		b.lines = [][]rune{{}}
	}
	if b.row < 0 {
		b.row = 0
	}
	if b.row >= len(b.lines) {
		b.row = len(b.lines) - 1
	}
	if b.col < 0 {
		b.col = 0
	}
	if b.col > len(b.lines[b.row]) {
		b.col = len(b.lines[b.row])
	}
}

func (b *TextBuffer) snapshotUndo() {
	b.undoText = b.Text()
	b.hasUndo = true
}

func (b *TextBuffer) undo() {
	if !b.hasUndo {
		return
	}
	cur := b.Text()
	prev := b.undoText
	b.SetText(prev)
	b.undoText = cur
	b.hasUndo = true
	b.dirty = true
}

// InsertText inserts single- or multi-line text at the current cursor position.
func (b *TextBuffer) InsertText(s string) {
	clean := sanitizeMultiline(s)
	if clean == "" {
		return
	}
	b.snapshotUndo()
	b.clamp()
	parts := strings.Split(clean, "\n")
	curLine := b.lines[b.row]
	prefix := append([]rune(nil), curLine[:b.col]...)
	suffix := append([]rune(nil), curLine[b.col:]...)

	if len(parts) == 1 {
		ins := []rune(parts[0])
		merged := make([]rune, 0, len(prefix)+len(ins)+len(suffix))
		merged = append(merged, prefix...)
		merged = append(merged, ins...)
		merged = append(merged, suffix...)
		b.lines[b.row] = merged
		b.col += len(ins)
		b.dirty = true
		return
	}

	newLines := make([][]rune, 0, len(b.lines)+len(parts)-1)
	newLines = append(newLines, b.lines[:b.row]...)
	first := append(prefix, []rune(parts[0])...)
	newLines = append(newLines, first)
	for i := 1; i < len(parts)-1; i++ {
		newLines = append(newLines, []rune(parts[i]))
	}
	lastIns := []rune(parts[len(parts)-1])
	last := make([]rune, 0, len(lastIns)+len(suffix))
	last = append(last, lastIns...)
	last = append(last, suffix...)
	newLines = append(newLines, last)
	newLines = append(newLines, b.lines[b.row+1:]...)

	b.lines = newLines
	b.row += len(parts) - 1
	b.col = len(lastIns)
	b.dirty = true
}

func (b *TextBuffer) insertNewlineWithIndent() {
	b.clamp()
	cur := b.lines[b.row]
	indent := leadingSpaces(cur[:b.col])
	if b.col > 0 && (cur[b.col-1] == '{' || cur[b.col-1] == '[') {
		indent += "  "
	}
	b.InsertText("\n" + indent)
}

func leadingSpaces(r []rune) string {
	n := 0
	for n < len(r) && r[n] == ' ' {
		n++
	}
	return strings.Repeat(" ", n)
}

// FormatJSON pretty-prints the buffer as 2-space indented JSON, returning an error if invalid.
func (b *TextBuffer) FormatJSON() error {
	full := b.Text()
	if strings.TrimSpace(full) == "" {
		return nil
	}
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(full), "", "  "); err != nil {
		var synErr *json.SyntaxError
		if errors.As(err, &synErr) && synErr != nil {
			line, col := byteOffsetToLineCol(full, int(synErr.Offset))
			b.row = min(max(0, line-1), max(0, len(b.lines)-1))
			b.col = min(max(0, col-1), len(b.lines[b.row]))
			return fmt.Errorf("JSON syntax error at line %d, col %d: %w", line, col, err)
		}
		return err
	}
	b.snapshotUndo()
	prevRow, prevCol := b.row, b.col
	wasDirty := b.dirty
	b.SetText(out.String())
	b.row = min(prevRow, len(b.lines)-1)
	b.col = min(prevCol, len(b.lines[b.row]))
	b.dirty = wasDirty
	return nil
}

func byteOffsetToLineCol(s string, offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(s) {
		offset = len(s)
	}
	line, col := 1, 1
	for i := 0; i < offset; i++ {
		if s[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

// HandleKey processes multi-line editing and navigation keys, returning true if consumed.
func (b *TextBuffer) HandleKey(msg tea.KeyPressMsg) bool {
	b.clamp()
	k := msg.Key()
	ks := msg.String()

	switch {
	case k.Code == tea.KeyEnter:
		b.insertNewlineWithIndent()
		return true
	case k.Code == tea.KeyUp:
		if b.row > 0 {
			b.row--
			b.col = min(b.col, len(b.lines[b.row]))
		}
		return true
	case k.Code == tea.KeyDown:
		if b.row < len(b.lines)-1 {
			b.row++
			b.col = min(b.col, len(b.lines[b.row]))
		}
		return true
	case k.Code == tea.KeyLeft && k.Mod&tea.ModCtrl != 0, ks == "alt+b":
		b.moveWordLeft()
		return true
	case k.Code == tea.KeyRight && k.Mod&tea.ModCtrl != 0, ks == "alt+f":
		b.moveWordRight()
		return true
	case k.Code == tea.KeyLeft:
		if b.col > 0 {
			b.col--
		} else if b.row > 0 {
			b.row--
			b.col = len(b.lines[b.row])
		}
		return true
	case k.Code == tea.KeyRight:
		if b.col < len(b.lines[b.row]) {
			b.col++
		} else if b.row < len(b.lines)-1 {
			b.row++
			b.col = 0
		}
		return true
	case k.Code == tea.KeyHome, ks == "ctrl+a":
		b.col = 0
		return true
	case k.Code == tea.KeyEnd, ks == "ctrl+e":
		b.col = len(b.lines[b.row])
		return true
	case k.Code == tea.KeyPgUp:
		b.row = max(0, b.row-5)
		b.col = min(b.col, len(b.lines[b.row]))
		return true
	case k.Code == tea.KeyPgDown:
		b.row = min(len(b.lines)-1, b.row+5)
		b.col = min(b.col, len(b.lines[b.row]))
		return true
	case ks == "ctrl+z":
		b.undo()
		return true
	case ks == "ctrl+u":
		// Standard readline kill-to-BOL on the active line.
		if b.col > 0 {
			b.snapshotUndo()
			b.lines[b.row] = b.lines[b.row][b.col:]
			b.col = 0
			b.dirty = true
		}
		return true
	case ks == "ctrl+k":
		b.snapshotUndo()
		b.lines[b.row] = b.lines[b.row][:b.col]
		b.dirty = true
		return true
	case ks == "ctrl+w":
		b.deleteWordBack()
		return true
	case k.Code == tea.KeyBackspace:
		b.backspace()
		return true
	case k.Code == tea.KeyDelete, ks == "ctrl+d":
		b.deleteForward()
		return true
	}

	if txt := printableText(msg); txt != "" {
		b.InsertText(txt)
		return true
	}
	return false
}

func (b *TextBuffer) backspace() {
	if b.col > 0 {
		cur := b.lines[b.row]
		b.lines[b.row] = append(cur[:b.col-1], cur[b.col:]...)
		b.col--
		b.dirty = true
		return
	}
	if b.row > 0 {
		prevLen := len(b.lines[b.row-1])
		b.lines[b.row-1] = append(b.lines[b.row-1], b.lines[b.row]...)
		b.lines = append(b.lines[:b.row], b.lines[b.row+1:]...)
		b.row--
		b.col = prevLen
		b.dirty = true
	}
}

func (b *TextBuffer) deleteForward() {
	cur := b.lines[b.row]
	if b.col < len(cur) {
		b.lines[b.row] = append(cur[:b.col], cur[b.col+1:]...)
		b.dirty = true
		return
	}
	if b.row < len(b.lines)-1 {
		b.lines[b.row] = append(cur, b.lines[b.row+1]...)
		b.lines = append(b.lines[:b.row+1], b.lines[b.row+2:]...)
		b.dirty = true
	}
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '-'
}

func (b *TextBuffer) moveWordLeft() {
	cur := b.lines[b.row]
	if b.col == 0 && b.row > 0 {
		b.row--
		b.col = len(b.lines[b.row])
		return
	}
	for b.col > 0 && !isWordRune(cur[b.col-1]) {
		b.col--
	}
	for b.col > 0 && isWordRune(cur[b.col-1]) {
		b.col--
	}
}

func (b *TextBuffer) moveWordRight() {
	cur := b.lines[b.row]
	if b.col >= len(cur) && b.row < len(b.lines)-1 {
		b.row++
		b.col = 0
		return
	}
	for b.col < len(cur) && isWordRune(cur[b.col]) {
		b.col++
	}
	for b.col < len(cur) && !isWordRune(cur[b.col]) {
		b.col++
	}
}

func (b *TextBuffer) deleteWordBack() {
	if b.col == 0 {
		b.snapshotUndo()
		b.backspace()
		return
	}
	b.snapshotUndo()
	orig := b.col
	b.moveWordLeft()
	if b.col < orig {
		cur := b.lines[b.row]
		b.lines[b.row] = append(cur[:b.col], cur[orig:]...)
		b.dirty = true
	}
}

// Render returns exactly height clamped terminal lines showing line numbers and cursor.
func (b *TextBuffer) Render(width, height int, st ui.Styles, focused bool) []string {
	if height <= 0 || width <= 0 {
		return nil
	}
	b.clamp()
	if b.row < b.scrollTop {
		b.scrollTop = b.row
	}
	if b.row >= b.scrollTop+height {
		b.scrollTop = b.row - height + 1
	}
	if b.scrollTop < 0 {
		b.scrollTop = 0
	}

	digits := max(2, len(fmt.Sprintf("%d", len(b.lines))))
	gutterW := digits + 2
	if width < 16 {
		gutterW = 0
	}
	textW := max(1, width-gutterW)

	out := make([]string, 0, height)
	for i := 0; i < height; i++ {
		idx := b.scrollTop + i
		if idx >= len(b.lines) {
			if gutterW > 0 {
				out = append(out, st.Dim.Render(fmt.Sprintf("%*s  ", digits, "~")))
			} else {
				out = append(out, "")
			}
			continue
		}
		gutter := ""
		if gutterW > 0 {
			numStr := fmt.Sprintf("%*d  ", digits, idx+1)
			if focused && idx == b.row {
				gutter = st.Key.Render(numStr)
			} else {
				gutter = st.Dim.Render(numStr)
			}
		}

		lineRunes := b.lines[idx]
		var content string
		if focused && idx == b.row {
			le := LineEditor{runes: lineRunes, cursor: b.col}
			content = le.Render(textW, st, true)
		} else {
			content = render.Truncate(string(lineRunes), textW)
		}
		out = append(out, gutter+content)
	}
	return out
}
