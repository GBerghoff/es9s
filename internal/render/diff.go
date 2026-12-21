package render

import (
	"fmt"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/ui"
)

const shortDiffLimit = 8

// DiffText renders a crisp human-readable schema and settings drift report.
func DiffText(rep *diff.Report, st ui.Styles) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder

	leftLabel := sanitizeLine(rep.Left.Label)
	rightLabel := sanitizeLine(rep.Right.Label)
	fmt.Fprintf(&b, "%s  %s -> %s  %s\n",
		st.Title.Render("es9s diff"),
		leftLabel,
		rightLabel,
		diffStatusBadge(rep, st),
	)
	if isSettingsOnlyDiffReport(rep) {
		fmt.Fprintf(&b, "Summary: %s\n", formatDiffSummaryCounts(rep, st))
	} else {
		fmt.Fprintf(&b, "Fields: %d -> %d  Summary: %s\n",
			rep.Left.FieldCount,
			rep.Right.FieldCount,
			formatDiffSummaryCounts(rep, st),
		)
	}

	if len(rep.Warnings) > 0 {
		b.WriteString("\n" + st.Section.Render("WARNINGS") + "\n")
		for _, w := range rep.Warnings {
			fmt.Fprintf(&b, "  %s %s\n", st.Warn.Render("!"), sanitizeLine(w))
		}
	}

	if rep.Identical {
		b.WriteString("\n" + st.Pass.Render("No schema or settings differences found.") + "\n")
		return b.String()
	}

	if len(rep.MappingDiffs) > 0 {
		b.WriteString("\n" + st.Section.Render(fmt.Sprintf("MAPPING DRIFT (%d)", len(rep.MappingDiffs))) + "\n")
		for _, md := range rep.MappingDiffs {
			fmt.Fprintf(&b, "  %s\n", formatFieldDiffLine(md, st))
		}
	}

	if len(rep.SettingDiffs) > 0 {
		b.WriteString("\n" + st.Section.Render(fmt.Sprintf("SETTINGS DRIFT (%d)", len(rep.SettingDiffs))) + "\n")
		for _, sd := range rep.SettingDiffs {
			fmt.Fprintf(&b, "  %s\n", formatSettingDiffLine(sd, st))
		}
	}

	if unchanged := formatUnchangedDiffFooter(rep); unchanged != "" {
		b.WriteString("\n" + st.Dim.Render(unchanged) + "\n")
	}

	return b.String()
}

func formatUnchangedDiffFooter(rep *diff.Report) string {
	var parts []string
	if len(rep.UnchangedFields) > 0 {
		parts = append(parts, fmt.Sprintf("fields=[%s]", formatIndexListPreview(rep.UnchangedFields, 8)))
	} else if rep.Left.FieldCount > 0 || rep.Right.FieldCount > 0 {
		parts = append(parts, "fields=none")
	}
	if rep.UnchangedRoot != "" {
		parts = append(parts, fmt.Sprintf("root=[%s]", sanitizeLine(rep.UnchangedRoot)))
	}
	if len(rep.UnchangedSettings) > 0 {
		parts = append(parts, fmt.Sprintf("settings=[%s]", formatIndexListPreview(rep.UnchangedSettings, 6)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Unchanged: " + strings.Join(parts, "  ")
}

// DiffShort formats a 3-12 line token-bounded diff summary for terminal checks and coding agents.
func DiffShort(rep *diff.Report, st ui.Styles) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder

	leftLabel := Truncate(sanitizeLine(rep.Left.Label), 56)
	rightLabel := Truncate(sanitizeLine(rep.Right.Label), 56)
	fmt.Fprintf(&b, "diff: %s -> %s\n", leftLabel, rightLabel)

	if rep.Identical {
		if isSettingsOnlyDiffReport(rep) {
			fmt.Fprintf(&b, "status: %s (exit=%d)\n", st.Pass.Render("IDENTICAL"), rep.ExitCode)
		} else {
			fmt.Fprintf(&b, "status: %s (fields=%d exit=%d)\n", st.Pass.Render("IDENTICAL"), rep.Left.FieldCount, rep.ExitCode)
		}
		if len(rep.Warnings) > 0 {
			fmt.Fprintf(&b, "warn: %s\n", Truncate(sanitizeLine(rep.Warnings[0]), 100))
		} else {
			fmt.Fprintf(&b, "drift: %s\n", st.Pass.Render("none"))
		}
		return b.String()
	}

	driftLabel := st.Accent.Render("DRIFT")
	switch {
	case rep.Summary.Breaking > 0:
		driftLabel = st.Fail.Render("DRIFT")
	case rep.Summary.Warning > 0:
		driftLabel = st.Warn.Render("DRIFT")
	}
	fmt.Fprintf(&b, "status: %s (breaking=%d warn=%d info=%d)\n",
		driftLabel,
		rep.Summary.Breaking,
		rep.Summary.Warning,
		rep.Summary.Info,
	)

	items := collectShortDiffItems(rep, st)
	limit := min(len(items), shortDiffLimit)
	for i := 0; i < limit; i++ {
		fmt.Fprintf(&b, "  %s\n", items[i])
	}
	if len(items) > limit {
		fmt.Fprintf(&b, "more: +%d more diff(s)\n", len(items)-limit)
	}
	if len(rep.Warnings) > 0 {
		fmt.Fprintf(&b, "warn: %s\n", Truncate(sanitizeLine(rep.Warnings[0]), 100))
	}
	return b.String()
}

type rankedDiffItem struct {
	sevRank int
	isSet   bool
	line    string
}

func collectShortDiffItems(rep *diff.Report, st ui.Styles) []string {
	total := len(rep.MappingDiffs) + len(rep.SettingDiffs)
	ranked := make([]rankedDiffItem, 0, total)

	for _, md := range rep.MappingDiffs {
		ranked = append(ranked, rankedDiffItem{
			sevRank: diffSeverityRank(md.Severity),
			isSet:   false,
			line:    Truncate(formatFieldDiffLine(md, st), 120),
		})
	}
	for _, sd := range rep.SettingDiffs {
		ranked = append(ranked, rankedDiffItem{
			sevRank: diffSeverityRank(sd.Severity),
			isSet:   true,
			line:    Truncate(formatSettingDiffLine(sd, st), 120),
		})
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].sevRank != ranked[j].sevRank {
			return ranked[i].sevRank < ranked[j].sevRank
		}
		if ranked[i].isSet != ranked[j].isSet {
			return !ranked[i].isSet
		}
		return false
	})

	out := make([]string, 0, len(ranked))
	for _, r := range ranked {
		out = append(out, r.line)
	}
	return out
}

func diffStatusBadge(rep *diff.Report, st ui.Styles) string {
	if !st.Color {
		if rep.Identical {
			return "OK IDENTICAL"
		}
		switch {
		case rep.Summary.Breaking > 0:
			return "CRIT DRIFT"
		case rep.Summary.Warning > 0:
			return "WARN DRIFT"
		default:
			return "INFO DRIFT"
		}
	}
	if rep.Identical {
		return st.BadgeGreen.Render("● IDENTICAL")
	}
	switch {
	case rep.Summary.Breaking > 0:
		return st.BadgeRed.Render("✖ DRIFT")
	case rep.Summary.Warning > 0:
		return st.BadgeYellow.Render("▲ DRIFT")
	default:
		return st.Accent.Render("● DRIFT")
	}
}

func formatDiffSummaryCounts(rep *diff.Report, st ui.Styles) string {
	if rep.Identical {
		return st.Pass.Render("0 differences")
	}
	addedFields := 0
	for _, md := range rep.MappingDiffs {
		if md.Kind == diff.MappingAdded {
			addedFields++
		}
	}

	brk := fmt.Sprintf("%d breaking", rep.Summary.Breaking)
	if rep.Summary.Breaking > 0 {
		brk = st.Fail.Render(brk)
	}
	wrn := fmt.Sprintf("%d warning", rep.Summary.Warning)
	if rep.Summary.Warning > 0 {
		wrn = st.Warn.Render(wrn)
	}

	infoWord := "info"
	if len(rep.MappingDiffs) > 0 && rep.Summary.Info == addedFields {
		infoWord = "added"
	}
	inf := fmt.Sprintf("%d %s", rep.Summary.Info, infoWord)
	if rep.Summary.Info > 0 {
		if infoWord == "added" {
			inf = st.Pass.Render(inf)
		} else {
			inf = st.Accent.Render(inf)
		}
	}
	return brk + " · " + wrn + " · " + inf
}

func formatFieldDiffLine(d diff.FieldDiff, st ui.Styles) string {
	path := sanitizeLine(d.Path)
	switch d.Kind {
	case diff.MappingTypeMismatch:
		lType := sanitizeLine(d.LeftType)
		rType := sanitizeLine(d.RightType)
		detail := sanitizeLine(d.Detail)
		if lType == rType && detail != "" {
			return fmt.Sprintf("%s %s: %s (%s) %s",
				st.Fail.Render("!"),
				st.Key.Render(path),
				lType,
				detail,
				st.Fail.Render("[BREAKING]"),
			)
		}
		extra := ""
		if detail != "" {
			extra = " (" + detail + ")"
		}
		return fmt.Sprintf("%s %s: %s -> %s%s %s",
			st.Fail.Render("!"),
			st.Key.Render(path),
			lType,
			rType,
			extra,
			st.Fail.Render("[BREAKING]"),
		)

	case diff.MappingMetaChanged:
		detail := sanitizeLine(d.Detail)
		if detail == "" {
			detail = fallbackMetaDetail(d)
		}
		if d.Severity == diff.SeverityBreaking {
			return fmt.Sprintf("%s %s: %s %s",
				st.Fail.Render("!"),
				st.Key.Render(path),
				detail,
				st.Fail.Render("[BREAKING]"),
			)
		}
		return fmt.Sprintf("%s %s: %s %s",
			st.Warn.Render("~"),
			st.Key.Render(path),
			detail,
			st.Warn.Render("[WARN]"),
		)

	case diff.MappingRemoved:
		return fmt.Sprintf("%s %s (%s) %s",
			st.Warn.Render("-"),
			path,
			sanitizeLine(d.LeftType),
			st.Warn.Render("[REMOVED]"),
		)

	case diff.MappingAdded:
		return fmt.Sprintf("%s %s (%s) %s",
			st.Pass.Render("+"),
			path,
			sanitizeLine(d.RightType),
			st.Pass.Render("[ADDED]"),
		)

	default:
		return fmt.Sprintf("~ %s %s", path, diffSeverityTag(d.Severity, st))
	}
}

func fallbackMetaDetail(d diff.FieldDiff) string {
	if len(d.LeftSubfields) > 0 || len(d.RightSubfields) > 0 {
		return fmt.Sprintf("subfields [%s] -> [%s]",
			sanitizeLine(diff.FormatSubfieldsList(d.LeftSubfields)),
			sanitizeLine(diff.FormatSubfieldsList(d.RightSubfields)),
		)
	}
	lMeta := sanitizeLine(d.LeftMeta)
	if lMeta == "" {
		lMeta = "default"
	}
	rMeta := sanitizeLine(d.RightMeta)
	if rMeta == "" {
		rMeta = "default"
	}
	return fmt.Sprintf("meta [%s] -> [%s]", lMeta, rMeta)
}

func formatSettingDiffLine(d diff.SettingDiff, st ui.Styles) string {
	key := sanitizeLine(d.Key)
	lVal := sanitizeLine(d.LeftValue)
	rVal := sanitizeLine(d.RightValue)
	badge := diffSeverityTag(d.Severity, st)

	switch d.Kind {
	case diff.SettingOnlyLeft:
		sym := st.Warn.Render("-")
		switch d.Severity {
		case diff.SeverityBreaking:
			sym = st.Fail.Render("!")
		case diff.SeverityInfo:
			sym = st.Accent.Render("-")
		}
		return fmt.Sprintf("%s %s: %s -> <unset> %s", sym, key, lVal, badge)

	case diff.SettingOnlyRight:
		sym := st.Pass.Render("+")
		switch d.Severity {
		case diff.SeverityBreaking:
			sym = st.Fail.Render("!")
		case diff.SeverityWarning:
			sym = st.Warn.Render("+")
		}
		return fmt.Sprintf("%s %s: <unset> -> %s %s", sym, key, rVal, badge)

	default:
		sym := st.Accent.Render("~")
		switch d.Severity {
		case diff.SeverityBreaking:
			sym = st.Fail.Render("!")
		case diff.SeverityWarning:
			sym = st.Warn.Render("~")
		}
		return fmt.Sprintf("%s %s: %s -> %s %s", sym, key, lVal, rVal, badge)
	}
}

func diffSeverityTag(sev diff.Severity, st ui.Styles) string {
	switch sev {
	case diff.SeverityBreaking:
		return st.Fail.Render("[BREAKING]")
	case diff.SeverityWarning:
		return st.Warn.Render("[WARN]")
	default:
		return st.Accent.Render("[INFO]")
	}
}

func isSettingsOnlyDiffReport(rep *diff.Report) bool {
	return rep.Left.FieldCount == 0 &&
		rep.Right.FieldCount == 0 &&
		len(rep.MappingDiffs) == 0 &&
		len(rep.UnchangedFields) == 0 &&
		(len(rep.SettingDiffs) > 0 || len(rep.UnchangedSettings) > 0)
}

func diffSeverityRank(sev diff.Severity) int {
	switch sev {
	case diff.SeverityBreaking:
		return 0
	case diff.SeverityWarning:
		return 1
	default:
		return 2
	}
}
