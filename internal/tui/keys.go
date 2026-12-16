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
)

type helpRow struct {
	Key  string
	Desc string
}

var globalHelpRows = []helpRow{
	{"1 - 6", "Switch view (Doctor, Indices, Shards, Nodes, Tasks, Query)"},
	{":", "Open command palette (:indices, :shards, :nodes, :tasks, :query, :health, :q)"},
	{"/", "Filter rows in current view (Esc clears)"},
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
	{"Indices: .", "Toggle hidden dot/system indices"},
	{"Shards: Enter / e", "Run live _cluster/allocation/explain on selected shard"},
	{"Shards: u", "Toggle unassigned-only shards filter"},
	{"Query: i / Enter", "Edit query fields (Search mode vs REST mode via m or Tab)"},
	{"Query: Ctrl+R", "Execute search or REST request (write guard enforced)"},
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
