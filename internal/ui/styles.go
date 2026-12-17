// Package ui defines shared Lipgloss v2 colors and styles for terminal output and TUI views.
package ui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/redact"
)

// ANSI 256 color tokens consistent across CLI output and TUI views.
const (
	ColorPrimary   = "99"  // Purple: titles and active highlights
	ColorSecondary = "241" // Gray: headers, dim labels
	ColorPass      = "42"  // Green: healthy status, string literals
	ColorFail      = "196" // Red: critical errors, red cluster status
	ColorWarn      = "214" // Orange/Yellow: warnings, yellow cluster status
	ColorValue     = "250" // Light gray: primary values
	ColorDivider   = "238" // Dark gray: borders and dividers
	ColorAccent    = "39"  // Cyan: keys, commands, paths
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
	BadgeGreen  lipgloss.Style
	BadgeYellow lipgloss.Style
	BadgeRed    lipgloss.Style
	BadgeRO     lipgloss.Style
	BadgeRW     lipgloss.Style
	SelectedRow lipgloss.Style
	TabActive   lipgloss.Style
	TabInactive lipgloss.Style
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
			BadgeGreen:  plain,
			BadgeYellow: plain,
			BadgeRed:    plain,
			BadgeRO:     plain,
			BadgeRW:     plain,
			SelectedRow: plain,
			TabActive:   plain,
			TabInactive: plain,
		}
	}

	return Styles{
		Color:   true,
		Title:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorPrimary)),
		Section: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorSecondary)),
		Key:     lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent)),
		Value:   lipgloss.NewStyle().Foreground(lipgloss.Color(ColorValue)),
		Dim:     lipgloss.NewStyle().Foreground(lipgloss.Color(ColorSecondary)),
		Divider: lipgloss.NewStyle().Foreground(lipgloss.Color(ColorDivider)),
		Pass:    lipgloss.NewStyle().Foreground(lipgloss.Color(ColorPass)),
		Warn:    lipgloss.NewStyle().Foreground(lipgloss.Color(ColorWarn)),
		Fail:    lipgloss.NewStyle().Foreground(lipgloss.Color(ColorFail)),
		Accent:  lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent)),

		BadgeGreen:  lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color(ColorPass)).Padding(0, 1),
		BadgeYellow: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color(ColorWarn)).Padding(0, 1),
		BadgeRed:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color(ColorFail)).Padding(0, 1),
		BadgeRO:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorAccent)),
		BadgeRW:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorWarn)),

		SelectedRow: lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")),
		TabActive:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color(ColorPrimary)).Padding(0, 1),
		TabInactive: lipgloss.NewStyle().Foreground(lipgloss.Color(ColorSecondary)).Padding(0, 1),
	}
}

// HealthBadge formats a cluster health string (green, yellow, red).
func (s Styles) HealthBadge(status string) string {
	upper := strings.ToUpper(strings.TrimSpace(redact.SanitizeInline(status)))
	if upper == "" {
		upper = "UNKNOWN"
	}
	switch strings.ToLower(upper) {
	case "green":
		return s.BadgeGreen.Render("GREEN")
	case "yellow":
		return s.BadgeYellow.Render("YELLOW")
	case "red":
		return s.BadgeRed.Render("RED")
	default:
		return s.Dim.Render(upper)
	}
}
