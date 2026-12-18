// Package tui implements the search-cluster terminal interface for es9s.
package tui

import (
	"unicode"

	tea "charm.land/bubbletea/v2"
)

// ViewID identifies the active workspace surface in causal diagnostic order.
type ViewID int

const (
	ViewTriage ViewID = iota
	ViewNodes
	ViewIndices
	ViewAliases
	ViewShards
	ViewTasks
	ViewQuery

	// ViewDoctor is preserved as an alias for ViewTriage.
	ViewDoctor = ViewTriage
)

var orderedViews = []ViewID{
	ViewTriage,
	ViewNodes,
	ViewIndices,
	ViewAliases,
	ViewShards,
	ViewTasks,
	ViewQuery,
}

func (v ViewID) String() string {
	switch v {
	case ViewTriage:
		return "Triage"
	case ViewNodes:
		return "Nodes"
	case ViewIndices:
		return "Indices"
	case ViewAliases:
		return "Aliases"
	case ViewShards:
		return "Shards"
	case ViewTasks:
		return "Tasks"
	case ViewQuery:
		return "Query"
	default:
		return "Unknown"
	}
}

func (v ViewID) ShortString() string {
	switch v {
	case ViewTriage:
		return "Tri"
	case ViewNodes:
		return "Nod"
	case ViewIndices:
		return "Idx"
	case ViewAliases:
		return "Ali"
	case ViewShards:
		return "Shd"
	case ViewTasks:
		return "Tsk"
	case ViewQuery:
		return "Qry"
	default:
		return "Unk"
	}
}

// OverlayID identifies a docked drawer, chord popup, or full-body help screen.
type OverlayID int

const (
	OverlayNone OverlayID = iota
	OverlayHelp
	OverlayCommand
	OverlayFilter
	OverlayConfirmWrite
	OverlayProfiles
	OverlayYank
	OverlaySort
	OverlayTextSearch
)

// navCrumb records a cross-view pivot so Esc / Backspace pops cleanly back to the origin row
// and restores any view filter that was overwritten by the pivot.
type navCrumb struct {
	view              ViewID
	filter            string
	selectedKey       string
	unassignedOnly    bool
	showSystem        bool
	targetView        ViewID
	targetPrevFilter  string
	appliedPivotScope string
	label             string
}

type helpSection struct {
	Title string
	Rows  []helpRow
}

type helpRow struct {
	Key  string
	Desc string
}

var helpSections = []helpSection{
	{
		Title: "NAVIGATION & SCOPE",
		Rows: []helpRow{
			{"1 - 7", "Switch workspace (1 Triage · 2 Nodes · 3 Indices · 4 Aliases · 5 Shards · 6 Tasks · 7 Query)"},
			{":", "Live command palette (:triage, :nodes, :indices, :query <idx>, :doc <idx> <id>, :analyze <idx> <txt>, :ctx, :q)"},
			{"/", "Multi-token filter (e.g. '/yellow logs !kibana'); inside Inspector or Query searches text (n/N next/prev)"},
			{"Esc / Backspace", "Close popup, cancel input edit, or pop back through cross-view pivot trail"},
			{"X", "Clear active filter on current view"},
			{"j / k · g / G · PgUp/Dn", "Move row selection or scroll active pane"},
			{"Tab", "Switch focus between Table and open Inspector (or cycle Query Workbench panes)"},
			{"c", "Switch saved cluster profile / context (resets session to read-only [RO])"},
			{"r · P", "Refresh cluster snapshot (r), or pause/resume 5s background polling (P)"},
			{"?", "Toggle this keybinding reference"},
			{"q / Ctrl+C", "Quit es9s (prompts if an unsaved Query draft is active; :q quits immediately)"},
		},
	},
	{
		Title: "INSPECTOR, PIVOTS & CHORDS",
		Rows: []helpRow{
			{"Space", "Toggle synchronized Split Inspector (bottom split <120 cols, right split >=120 cols)"},
			{"z", "Zoom open Inspector to 100% full-width (clean native multi-line mouse drag-select)"},
			{"y", "Open which-key Yank menu (OSC 52 + OS clipboard: ID, alias/IP, JSON, curl, es9s CLI, incident line)"},
			{"s · o / O", "Open mnemonic Sort column menu (s) or cycle/reverse sort column (o / O)"},
			{"Triage: Enter", "Pivot directly to the offending Node, Unassigned Shards, or Runaway Task"},
			{"Nodes: Enter/p · H · t · h", "Inspect thread pools & live rej/s (p), Hot Threads (H), node Tasks (t), node Shards (h)"},
			{"Indices: Enter/h · m · d · i", "Pivot to index Shards (Enter/h), or open Inspector on Mappings (m), Sample Docs (d), Settings (i)"},
			{"Indices / Aliases: Q", "Open 7 Query Workbench pre-targeted to selected write alias or index with schema loaded"},
			{"Indices / Shards: .", "Toggle hidden dot/system indices (.ds-* data streams are always shown)"},
			{"Shards: Enter/e · u · n · i", "Inspect Allocation Explain (Enter/e), unassigned-only (u), jump to Node (n) or Index (i)"},
			{"Tasks: Enter/d · ! · n · C", "Inspect task metadata (Enter/d), toggle monitor tasks (!), jump to Node (n), draft _cancel in REST (C)"},
		},
	},
	{
		Title: "QUERY & ES|QL / PPL WORKBENCH (7)",
		Rows: []helpRow{
			{"i / Enter · Esc", "Focus editor / target field, or return to normal Workbench navigation (Esc)"},
			{"m · Alt+1..4", "Switch query mode: DSL (_search) · ES|QL or PPL pipe query · Lucene (q=) · Raw REST"},
			{"Ctrl+R", "Execute active query or REST request (read-only write guard enforced)"},
			{"Ctrl+E", "Edit multi-line query buffer in external $VISUAL / $EDITOR (e.g. nvim, vim, code --wait)"},
			{"Ctrl+F · Ctrl+Z", "Pretty-print & syntax-check JSON buffer (Ctrl+F), undo last edit (Ctrl+Z)"},
			{"Ctrl+B", "Toggle left Field Schema sidebar (/ filters fields, Enter inserts path, f inserts filter clause)"},
			{"t · J · a · v · C", "Toggle Hits Table/JSON (t), jump to JSON (J) or Aggs (a), raw vectors (v), fold JSON (C)"},
			{"Alt+Up/Dn · [ / ]", "Cycle persistent per-profile query history"},
		},
	},
}

func printableText(msg tea.KeyPressMsg) string {
	k := msg.Key()
	if k.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModSuper|tea.ModMeta|tea.ModHyper) != 0 {
		return ""
	}
	if k.Text != "" {
		return k.Text
	}
	if k.Code == tea.KeySpace {
		return " "
	}
	if k.Code >= 0x20 && unicode.IsPrint(k.Code) && k.Code != tea.KeyDelete {
		return string(k.Code)
	}
	return ""
}
