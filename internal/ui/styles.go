// Package ui defines shared Lipgloss v2 colors and styles for terminal output and TUI views.
package ui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/redact"
)

// ANSI 256 color tokens tuned for calm dark slate chrome and WCAG AA contrast.
const (
	ColorSecondary = "248" // Slate gray (#a8a8a8): column headers, muted metadata (>= 5.5:1 on dark surfaces)
	ColorPass      = "42"  // Emerald green: healthy status, string literals
	ColorFail      = "210" // Soft coral red (#ff8787): critical errors, unassigned primaries (>= 5.7:1 on dark surfaces)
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

// Styles holds themed Lipgloss v2 styles with optional color disabling and dark/light adaptation.
type Styles struct {
	Color       bool
	DarkBg      bool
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
}

// NewStyles constructs a dark-background Styles palette. When color is false, no ANSI escapes are emitted.
func NewStyles(color bool) Styles {
	return NewStylesWithBg(color, true)
}

// NewStylesWithBg constructs a WCAG AA dark or light Styles palette. When color is false, no ANSI escapes are emitted.
func NewStylesWithBg(color, darkBg bool) Styles {
	if !color {
		plain := lipgloss.NewStyle()
		return Styles{
			Color:       false,
			DarkBg:      darkBg,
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
		}
	}

	if !darkBg {
		return Styles{
			Color:   true,
			DarkBg:  false,
			Title:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("233")),
			Section: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("240")),
			Key:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("25")),
			Value:   lipgloss.NewStyle().Foreground(lipgloss.Color("235")),
			Dim:     lipgloss.NewStyle().Foreground(lipgloss.Color("240")),
			Divider: lipgloss.NewStyle().Foreground(lipgloss.Color("251")),
			Pass:    lipgloss.NewStyle().Foreground(lipgloss.Color("22")),
			Warn:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("58")),
			Fail:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("124")),
			Accent:  lipgloss.NewStyle().Foreground(lipgloss.Color("25")),
			Bool:    lipgloss.NewStyle().Foreground(lipgloss.Color("58")),

			BadgeGreen:  lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("22")),
			BadgeYellow: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("214")).Padding(0, 1),
			BadgeRed:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("160")).Padding(0, 1),
			BadgeRO:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("25")).Background(lipgloss.Color("189")).Padding(0, 1),
			BadgeRW:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("214")).Padding(0, 1),

			SelectedRow: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("233")).Background(lipgloss.Color("189")),
			TabActive:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("233")).Background(lipgloss.Color("189")).Padding(0, 1),
			TabInactive: lipgloss.NewStyle().Foreground(lipgloss.Color("240")),

			Masthead1:   lipgloss.NewStyle().Background(lipgloss.Color("254")).Foreground(lipgloss.Color("235")),
			Masthead1RW: lipgloss.NewStyle().Background(lipgloss.Color("224")).Foreground(lipgloss.Color("52")),
			Masthead2:   lipgloss.NewStyle().Background(lipgloss.Color("255")).Foreground(lipgloss.Color("235")),
			BandHeader:  lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("253")).Foreground(lipgloss.Color("235")),
			FooterBar:   lipgloss.NewStyle().Background(lipgloss.Color("254")).Foreground(lipgloss.Color("235")),
		}
	}

	return Styles{
		Color:   true,
		DarkBg:  true,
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
		BadgeRed:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("160")).Padding(0, 1),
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
	}
}

// HealthBadge formats a cluster health string with shape + hue in color mode
// and pure ASCII status tokens when Color is disabled (NO_COLOR).
func (s Styles) HealthBadge(status string) string {
	upper := strings.ToUpper(strings.TrimSpace(redact.SanitizeInline(status)))
	if upper == "" {
		upper = "UNKNOWN"
	}
	if !s.Color {
		switch strings.ToLower(upper) {
		case "green":
			return "OK GREEN"
		case "yellow":
			return "WARN YELLOW"
		case "red":
			return "CRIT RED"
		default:
			return upper
		}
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
