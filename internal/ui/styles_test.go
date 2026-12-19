package ui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestHealthBadgeSanitization(t *testing.T) {
	st := NewStyles(false)
	got := st.HealthBadge("degraded\x1b]52;c;evil\x07")
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x07") {
		t.Fatalf("HealthBadge leaked terminal escape: %q", got)
	}
	if got != "DEGRADED" {
		t.Fatalf("HealthBadge() = %q, want DEGRADED", got)
	}
}

func TestNewStylesWithBgDarkLightAndNoColor(t *testing.T) {
	dark := NewStyles(true)
	if !dark.Color || !dark.DarkBg {
		t.Fatalf("NewStyles(true) expected Color=true DarkBg=true, got Color=%v DarkBg=%v", dark.Color, dark.DarkBg)
	}
	if ColorSecondary != "246" || ColorFail != "203" {
		t.Fatalf("expected WCAG AA dark tokens ColorSecondary=246 ColorFail=203, got %s / %s", ColorSecondary, ColorFail)
	}
	if dark.BadgeRed.GetForeground() != lipgloss.Color("231") || dark.BadgeRed.GetBackground() != lipgloss.Color("160") {
		t.Fatalf("expected dark BadgeRed 231 on 160, got fg=%v bg=%v", dark.BadgeRed.GetForeground(), dark.BadgeRed.GetBackground())
	}

	light := NewStylesWithBg(true, false)
	if !light.Color || light.DarkBg {
		t.Fatalf("NewStylesWithBg(true, false) expected Color=true DarkBg=false, got Color=%v DarkBg=%v", light.Color, light.DarkBg)
	}
	if light.Title.GetForeground() != lipgloss.Color("233") ||
		light.Value.GetForeground() != lipgloss.Color("235") ||
		light.Dim.GetForeground() != lipgloss.Color("240") ||
		light.Key.GetForeground() != lipgloss.Color("25") ||
		light.Pass.GetForeground() != lipgloss.Color("28") ||
		light.Warn.GetForeground() != lipgloss.Color("130") ||
		light.Fail.GetForeground() != lipgloss.Color("160") ||
		light.Divider.GetForeground() != lipgloss.Color("251") {
		t.Fatal("unexpected light foreground palette token")
	}
	if light.SelectedRow.GetBackground() != lipgloss.Color("189") ||
		light.BadgeRO.GetBackground() != lipgloss.Color("189") ||
		light.TabActive.GetBackground() != lipgloss.Color("189") ||
		light.Masthead1.GetBackground() != lipgloss.Color("254") ||
		light.Masthead1RW.GetBackground() != lipgloss.Color("224") ||
		light.Masthead1RW.GetForeground() != lipgloss.Color("52") ||
		light.Masthead2.GetBackground() != lipgloss.Color("255") ||
		light.BandHeader.GetBackground() != lipgloss.Color("253") ||
		light.FooterBar.GetBackground() != lipgloss.Color("254") {
		t.Fatal("unexpected light surface background token")
	}
	if dark.Key.Render("k") == light.Key.Render("k") {
		t.Fatal("expected distinct ANSI SGR sequences between dark and light Key styles")
	}

	for _, nc := range []Styles{NewStyles(false), NewStylesWithBg(false, false)} {
		if nc.Color {
			t.Fatal("expected Color=false")
		}
		samples := []string{
			nc.Title.Render("t"),
			nc.Section.Render("s"),
			nc.Key.Render("k"),
			nc.Value.Render("v"),
			nc.Dim.Render("d"),
			nc.Divider.Render("|"),
			nc.Pass.Render("ok"),
			nc.Warn.Render("warn"),
			nc.Fail.Render("fail"),
			nc.Accent.Render("acc"),
			nc.Bool.Render("true"),
			nc.SelectedRow.Render("row"),
			nc.Masthead1.Render("m1"),
			nc.Masthead1RW.Render("rw"),
			nc.Masthead2.Render("m2"),
			nc.BandHeader.Render("band"),
			nc.FooterBar.Render("foot"),
			nc.HealthBadge("green"),
			nc.HealthBadge("yellow"),
			nc.HealthBadge("red"),
		}
		for _, out := range samples {
			if strings.Contains(out, "\x1b") {
				t.Fatalf("NO_COLOR style emitted ANSI escape: %q", out)
			}
		}
	}
}
