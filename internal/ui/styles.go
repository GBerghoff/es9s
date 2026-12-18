// Package ui defines shared Lipgloss v2 colors and styles for terminal output and TUI views.
package ui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/redact"
)

// ANSI 256 color tokens tuned for calm slate chrome and high-salience anomalies.
const (
	ColorPrimary   = "110" // Steel blue: titles and primary identifiers
	ColorSecondary = "243" // Slate gray: column headers, muted metadata
	ColorPass      = "42"  // Emerald green: healthy status, string literals
	ColorFail      = "196" // Crimson red: critical errors, red cluster status, unassigned primaries
	ColorWarn      = "214" // Amber: warnings, yellow status, unassigned replicas, watermarks
	ColorValue     = "252" // Crisp off-white: primary table values
	ColorDivider   = "237" // Hairline gray: subtle pane dividers
	ColorAccent    = "117" // Sky cyan: shortcut keys, paths, JSON object keys
	ColorBool      = "173" // Muted terracotta: JSON boolean literals

	ColorBgMast1   = "235" // Top telemetry bar surface
	ColorBgMast1RW = "52"  // Warm dark maroon surface when --allow-write [RW] is active
	ColorBgMast2   = "234" // Workspace navigation bar surface
	ColorBgBand    = "236" // Table header & section band surface
	ColorBgSelect  = "237" // Active row / active tab surface
)

// Styles holds themed Lipgloss v2 styles with optional color disabling.
type Styles struct {
	Color       bool
	Title       lipgloss.Style
	Section     lipgloss.Style
	Key         lipgloss.Style
	Value       lipgloss.Style
	Dim         lipgloss.Style
	Divider     lipgloss.Style
	Pass        lipgloss.Style
	Warn        lipgloss.Style
	Fail        lipgloss.Style
	Accent      lipgloss.Style
	Bool        lipgloss.Style
	BadgeGreen  lipgloss.Style
	BadgeYellow lipgloss.Style
	BadgeRed    lipgloss.Style
	BadgeRO     lipgloss.Style
	BadgeRW     lipgloss.Style
	SelectedRow lipgloss.Style
	TabActive   lipgloss.Style
	TabInactive lipgloss.Style

	Masthead1   lipgloss.Style
	Masthead1RW lipgloss.Style
	Masthead2   lipgloss.Style
	BandHeader  lipgloss.Style
	FooterBar   lipgloss.Style
	ScopeChip   lipgloss.Style
	PopupBorder lipgloss.Style
}

// NewStyles constructs a Styles palette. When color is false, no ANSI escapes are emitted.
func NewStyles(color bool) Styles {
	if !color {
		plain := lipgloss.NewStyle()
		return Styles{
			Color:       false,
			Title:       plain,
			Section:     plain,
			Key:         plain,
			Value:       plain,
			Dim:         plain,
			Divider:     plain,
			Pass:        plain,
			Warn:        plain,
			Fail:        plain,
			Accent:      plain,
			Bool:        plain,
			BadgeGreen:  plain,
			BadgeYellow: plain,
			BadgeRed:    plain,
			BadgeRO:     plain,
			BadgeRW:     plain,
			SelectedRow: plain,
			TabActive:   plain,
			TabInactive: plain,
			Masthead1:   plain,
			Masthead1RW: plain,
			Masthead2:   plain,
			BandHeader:  plain,
			FooterBar:   plain,
			ScopeChip:   plain,
			PopupBorder: plain,
		}
	}

	return Styles{
		Color:   true,
		Title:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")),
		Section: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorSecondary)),
		Key:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorAccent)),
		Value:   lipgloss.NewStyle().Foreground(lipgloss.Color(ColorValue)),
		Dim:     lipgloss.NewStyle().Foreground(lipgloss.Color(ColorSecondary)),
		Divider: lipgloss.NewStyle().Foreground(lipgloss.Color(ColorDivider)),
		Pass:    lipgloss.NewStyle().Foreground(lipgloss.Color(ColorPass)),
		Warn:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorWarn)),
		Fail:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorFail)),
		Accent:  lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent)),
		Bool:    lipgloss.NewStyle().Foreground(lipgloss.Color(ColorBool)),

		BadgeGreen:  lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorPass)),
		BadgeYellow: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color(ColorWarn)).Padding(0, 1),
		BadgeRed:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color(ColorFail)).Padding(0, 1),
		BadgeRO:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorAccent)).Background(lipgloss.Color(ColorBgSelect)).Padding(0, 1),
		BadgeRW:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color(ColorWarn)).Padding(0, 1),

		SelectedRow: lipgloss.NewStyle().Bold(true).Background(lipgloss.Color(ColorBgSelect)).Foreground(lipgloss.Color("255")),
		TabActive:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Background(lipgloss.Color(ColorBgSelect)).Padding(0, 1),
		TabInactive: lipgloss.NewStyle().Foreground(lipgloss.Color(ColorSecondary)),

		Masthead1:   lipgloss.NewStyle().Background(lipgloss.Color(ColorBgMast1)).Foreground(lipgloss.Color(ColorValue)),
		Masthead1RW: lipgloss.NewStyle().Background(lipgloss.Color(ColorBgMast1RW)).Foreground(lipgloss.Color("255")),
		Masthead2:   lipgloss.NewStyle().Background(lipgloss.Color(ColorBgMast2)).Foreground(lipgloss.Color(ColorValue)),
		BandHeader:  lipgloss.NewStyle().Bold(true).Background(lipgloss.Color(ColorBgBand)).Foreground(lipgloss.Color("248")),
		FooterBar:   lipgloss.NewStyle().Background(lipgloss.Color(ColorBgMast1)).Foreground(lipgloss.Color(ColorValue)),
		ScopeChip:   lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent)).Background(lipgloss.Color(ColorBgBand)).Padding(0, 1),
		PopupBorder: lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(ColorPrimary)).Padding(0, 1),
	}
}

// HealthBadge formats a cluster health string with shape + hue (● GREEN, ▲ YELLOW, ✖ RED).
func (s Styles) HealthBadge(status string) string {
	upper := strings.ToUpper(strings.TrimSpace(redact.SanitizeInline(status)))
	if upper == "" {
		upper = "UNKNOWN"
	}
	switch strings.ToLower(upper) {
	case "green":
		return s.BadgeGreen.Render("● GREEN")
	case "yellow":
		return s.BadgeYellow.Render("▲ YELLOW")
	case "red":
		return s.BadgeRed.Render("✖ RED")
	default:
		return s.Dim.Render(upper)
	}
}
