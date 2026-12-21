package ui

import (
	"image/color"
	"math"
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
	if ColorSecondary != "248" || ColorFail != "210" {
		t.Fatalf("expected WCAG AA dark tokens ColorSecondary=248 ColorFail=210, got %s / %s", ColorSecondary, ColorFail)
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
		light.Pass.GetForeground() != lipgloss.Color("22") ||
		light.Warn.GetForeground() != lipgloss.Color("58") ||
		light.Fail.GetForeground() != lipgloss.Color("124") ||
		light.Bool.GetForeground() != lipgloss.Color("58") ||
		light.BadgeGreen.GetForeground() != lipgloss.Color("22") ||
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
			if strings.ContainsAny(out, "●▲✖✓") {
				t.Fatalf("NO_COLOR style emitted Unicode status glyph: %q", out)
			}
		}
		if nc.HealthBadge("green") != "OK GREEN" || nc.HealthBadge("yellow") != "WARN YELLOW" || nc.HealthBadge("red") != "CRIT RED" {
			t.Fatalf("expected ASCII NO_COLOR HealthBadge tokens, got green=%q yellow=%q red=%q",
				nc.HealthBadge("green"), nc.HealthBadge("yellow"), nc.HealthBadge("red"))
		}
	}
}

func relativeLuminance(c color.Color) float64 {
	r16, g16, b16, _ := c.RGBA()
	lin := func(v uint32) float64 {
		s := float64(v) / 65535.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r16) + 0.7152*lin(g16) + 0.0722*lin(b16)
}

func contrastRatio(fg, bg color.Color) float64 {
	l1 := relativeLuminance(fg)
	l2 := relativeLuminance(bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func TestWCAGAAContrastDarkAndLight(t *testing.T) {
	const minAA = 4.5

	type namedColor struct {
		name string
		col  color.Color
	}

	dark := NewStylesWithBg(true, true)
	darkSurfaces := []namedColor{
		{"#1b1e1f", color.RGBA{R: 0x1b, G: 0x1e, B: 0x1f, A: 0xff}},
		{"#002b36", color.RGBA{R: 0x00, G: 0x2b, B: 0x36, A: 0xff}},
		{"bg234", lipgloss.Color("234")},
		{"bg235", lipgloss.Color("235")},
		{"bg236", lipgloss.Color("236")},
	}
	darkForegrounds := []namedColor{
		{"Title", dark.Title.GetForeground()},
		{"Section", dark.Section.GetForeground()},
		{"Key", dark.Key.GetForeground()},
		{"Value", dark.Value.GetForeground()},
		{"Dim", dark.Dim.GetForeground()},
		{"Pass", dark.Pass.GetForeground()},
		{"Warn", dark.Warn.GetForeground()},
		{"Fail", dark.Fail.GetForeground()},
		{"Accent", dark.Accent.GetForeground()},
		{"Bool", dark.Bool.GetForeground()},
		{"BadgeGreen", dark.BadgeGreen.GetForeground()},
		{"TabInactive", dark.TabInactive.GetForeground()},
	}
	for _, fg := range darkForegrounds {
		for _, bg := range darkSurfaces {
			if cr := contrastRatio(fg.col, bg.col); cr < minAA {
				t.Errorf("dark %s on %s contrast %.2f:1 < %.1f:1", fg.name, bg.name, cr, minAA)
			}
		}
	}

	light := NewStylesWithBg(true, false)
	lightSurfaces := []namedColor{
		{"#ffffff", color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}},
		{"#fdf6e3", color.RGBA{R: 0xfd, G: 0xf6, B: 0xe3, A: 0xff}},
		{"bg253", lipgloss.Color("253")},
		{"bg254", lipgloss.Color("254")},
		{"bg255", lipgloss.Color("255")},
		{"bg224", lipgloss.Color("224")},
	}
	lightForegrounds := []namedColor{
		{"Title", light.Title.GetForeground()},
		{"Section", light.Section.GetForeground()},
		{"Key", light.Key.GetForeground()},
		{"Value", light.Value.GetForeground()},
		{"Dim", light.Dim.GetForeground()},
		{"Pass", light.Pass.GetForeground()},
		{"Warn", light.Warn.GetForeground()},
		{"Fail", light.Fail.GetForeground()},
		{"Accent", light.Accent.GetForeground()},
		{"Bool", light.Bool.GetForeground()},
		{"BadgeGreen", light.BadgeGreen.GetForeground()},
		{"TabInactive", light.TabInactive.GetForeground()},
	}
	for _, fg := range lightForegrounds {
		for _, bg := range lightSurfaces {
			if cr := contrastRatio(fg.col, bg.col); cr < minAA {
				t.Errorf("light %s on %s contrast %.2f:1 < %.1f:1", fg.name, bg.name, cr, minAA)
			}
		}
	}

	type styledPair struct {
		name  string
		style lipgloss.Style
	}
	for _, p := range []styledPair{
		{"dark.BadgeYellow", dark.BadgeYellow},
		{"dark.BadgeRed", dark.BadgeRed},
		{"dark.BadgeRO", dark.BadgeRO},
		{"dark.BadgeRW", dark.BadgeRW},
		{"dark.SelectedRow", dark.SelectedRow},
		{"dark.TabActive", dark.TabActive},
		{"dark.Masthead1", dark.Masthead1},
		{"dark.Masthead1RW", dark.Masthead1RW},
		{"dark.Masthead2", dark.Masthead2},
		{"dark.BandHeader", dark.BandHeader},
		{"dark.FooterBar", dark.FooterBar},
		{"light.BadgeYellow", light.BadgeYellow},
		{"light.BadgeRed", light.BadgeRed},
		{"light.BadgeRO", light.BadgeRO},
		{"light.BadgeRW", light.BadgeRW},
		{"light.SelectedRow", light.SelectedRow},
		{"light.TabActive", light.TabActive},
		{"light.Masthead1", light.Masthead1},
		{"light.Masthead1RW", light.Masthead1RW},
		{"light.Masthead2", light.Masthead2},
		{"light.BandHeader", light.BandHeader},
		{"light.FooterBar", light.FooterBar},
	} {
		if cr := contrastRatio(p.style.GetForeground(), p.style.GetBackground()); cr < minAA {
			t.Errorf("%s fg-on-bg contrast %.2f:1 < %.1f:1", p.name, cr, minAA)
		}
	}
}
