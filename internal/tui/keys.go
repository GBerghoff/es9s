// Package tui implements the interactive k9s-style Bubble Tea v2 terminal interface.
package tui

import (
	"unicode"

	tea "charm.land/bubbletea/v2"
)

// ViewID identifies the active workspace tab.
type ViewID int

const (
	ViewDoctor ViewID = iota
	ViewIndices
	ViewShards
	ViewNodes
	ViewTasks
	ViewQuery
	ViewAliases
)

func (v ViewID) String() string {
	switch v {
	case ViewDoctor:
		return "Doctor"
	case ViewIndices:
		return "Indices"
	case ViewShards:
		return "Shards"
	case ViewNodes:
		return "Nodes"
	case ViewTasks:
		return "Tasks"
	case ViewQuery:
		return "Query"
	case ViewAliases:
		return "Aliases"
	default:
		return "Unknown"
	}
}

// OverlayID identifies a modal or prompt layered over the main view.
type OverlayID int

const (
	OverlayNone OverlayID = iota
	OverlayHelp
	OverlayCommand
	OverlayFilter
	OverlayDetail
	OverlayConfirmWrite
	OverlayProfiles
)

type helpRow struct {
	Key  string
	Desc string
}

var globalHelpRows = []helpRow{
	{"1 - 7", "Switch view (Doctor, Indices, Shards, Nodes, Tasks, Query, Aliases)"},
	{":", "Command palette (:doctor, :indices, :shards, :nodes, :tasks, :query, :aliases, :ctx, :q)"},
	{"c", "Open profile/context switcher (resets session to [RO])"},
	{"/", "Filter rows in current view (Esc clears filter or error)"},
	{"j / k / Up / Down", "Move selection or scroll"},
	{"g / G / PgUp / PgDn", "Jump to top, bottom, or page"},
	{"o / O", "Cycle sort column / reverse sort direction"},
	{"r", "Refresh cluster state now"},
	{"?", "Toggle this help screen"},
	{"q / Ctrl+C", "Quit"},
}

var viewHelpRows = []helpRow{
	{"Indices: Enter / d", "Inspect sample documents for selected index"},
	{"Indices: m / s", "Inspect mappings (m) or settings (s) for selected index"},
	{"Indices: h", "Jump to Shards filtered by selected index"},
	{"Indices / Shards: .", "Toggle hidden dot/system indices"},
	{"Shards: Enter / e", "Run live _cluster/allocation/explain on selected shard"},
	{"Shards: u", "Toggle unassigned-only shards filter"},
	{"Nodes: Enter / p", "Inspect thread-pool queues and rejections for selected node"},
	{"Nodes: t", "Inspect _nodes/<node>/hot_threads for selected node"},
	{"Tasks: Enter / d", "Inspect full task metadata and description"},
	{"Aliases: Enter / d / m", "Jump to target index, sample docs (d), or mappings (m)"},
	{"Query: i / Enter", "Edit query fields (Ctrl+U clears field; m toggles Search vs REST)"},
	{"Query: Ctrl+R", "Execute search or REST request (write guard enforced)"},
	{"Query: Alt+Up/Dn or [/]", "Cycle session query history"},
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
