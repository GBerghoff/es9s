package tui

import (
	"fmt"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func (m Model) renderHeader() string {
	w := max(1, m.width)
	st := m.styles
	s := redact.SanitizeInline

	cluster := "connecting..."
	if !m.loading && m.info == nil && m.health == nil && m.errMsg != "" {
		cluster = "disconnected"
	}
	flavorVer := ""
	status := "unknown"
	nodesStr := "Nodes: -"
	shardsStr := "Shards: -"
	heapStr := "Heap: -"
	diskStr := "Disk: -"

	if m.info != nil {
		cluster = s(m.info.ClusterName)
		if cluster == "" {
			cluster = s(m.info.Name)
		}
		fv := strings.TrimSpace(fmt.Sprintf("%s %s", s(string(m.info.Flavor)), s(m.info.Version)))
		if fv != "" && fv != "unknown" {
			flavorVer = fv
		}
	}
	if m.health != nil {
		if m.health.ClusterName != "" {
			cluster = s(m.health.ClusterName)
		}
		status = m.health.Status
		nodesStr = fmt.Sprintf("Nodes: %d (%dd)", m.health.NumberOfNodes, m.health.NumberOfDataNodes)
		shardsStr = fmt.Sprintf("Shards: %d (%du)", m.health.ActiveShards, m.health.UnassignedShards)
	}
	if m.doctorRep != nil {
		heapStr = fmt.Sprintf("Heap: %.0f%%", m.doctorRep.Summary.MaxHeapPercent)
		diskStr = fmt.Sprintf("Disk: %.1f%%", m.doctorRep.Summary.MaxDiskUsedPercent)
	}

	modeBadge := st.BadgeRO.Render("[RO]")
	if !m.readOnly {
		modeBadge = st.BadgeRW.Render("[RW]")
	}

	ctxBadge := ""
	if m.profileName != "" {
		ctxBadge = "  " + st.Accent.Render("[profile:"+s(m.profileName)+"]")
	}

	clusterTitle := cluster
	if flavorVer != "" {
		clusterTitle = fmt.Sprintf("%s (%s)", cluster, flavorVer)
	}
	topLine := fmt.Sprintf("%s  %s%s  %s  %s  %s  %s  %s  %s",
		st.Title.Render("es9s"),
		clusterTitle,
		ctxBadge,
		modeBadge,
		st.HealthBadge(status),
		nodesStr,
		shardsStr,
		heapStr,
		diskStr,
	)

	// Tab strip.
	tabs := make([]string, 0, 7)
	views := []ViewID{ViewDoctor, ViewIndices, ViewShards, ViewNodes, ViewTasks, ViewQuery, ViewAliases}
	for i, v := range views {
		label := fmt.Sprintf("[%d] %s", i+1, v.String())
		if v == m.activeView {
			tabs = append(tabs, st.TabActive.Render(label))
		} else {
			tabs = append(tabs, st.TabInactive.Render(label))
		}
	}

	tabLine := strings.Join(tabs, " ")
	if f := m.currentFilter(); f != "" {
		tabLine += "  " + st.Warn.Render("filter="+s(f))
	}
	if m.activeView == ViewShards && m.unassignedOnly {
		tabLine += "  " + st.Warn.Render("[unassigned-only]")
	}
	if (m.activeView == ViewIndices || m.activeView == ViewShards) && m.showSystem {
		tabLine += "  " + st.Accent.Render("[+system]")
	}

	divider := st.Divider.Render(strings.Repeat("-", max(0, w)))
	return render.Truncate(topLine, w) + "\n" + render.Truncate(tabLine, w) + "\n" + divider
}

func (m Model) renderFooter() string {
	st := m.styles
	s := redact.SanitizeInline

	switch m.overlay {
	case OverlayCommand:
		return st.Accent.Render(":"+s(m.commandInput)+"_") + "   " + st.Dim.Render("(Enter run | Esc cancel)")
	case OverlayFilter:
		return st.Accent.Render("/"+s(m.filterInput)+"_") + "   " + st.Dim.Render("(live filter | Enter keep | Esc clear)")
	case OverlayDetail:
		return st.Dim.Render("[j/k/PgUp/PgDn] scroll  [g/G] top/bottom  [Esc/q] close")
	case OverlayHelp:
		return st.Dim.Render("[j/k/PgUp/PgDn] scroll  [g/G] top/bottom  [Esc/?/q] close")
	case OverlayConfirmWrite:
		return st.Warn.Render("[y] confirm write  [n/Esc] cancel")
	case OverlayProfiles:
		return st.Dim.Render("[j/k] select  [Enter] switch profile  [Esc/q] cancel")
	}

	if m.errMsg != "" {
		return render.Truncate(st.Fail.Render("Error: "+s(m.errMsg)), max(1, m.width))
	}

	hints := m.viewHints()
	if m.statusMsg != "" {
		return render.Truncate(st.Pass.Render(s(m.statusMsg))+"  "+st.Dim.Render(hints), max(1, m.width))
	}
	return render.Truncate(st.Dim.Render(hints), max(1, m.width))
}

func (m Model) viewHints() string {
	switch m.activeView {
	case ViewDoctor:
		return "[1-7] views  [:] cmd  [c] ctx  [r] refresh  [?] help  [q] quit"
	case ViewIndices:
		return "[Enter/d] docs  [m] mappings  [s] settings  [h] shards  [.] system  [/] filter  [o/O] sort"
	case ViewShards:
		return "[Enter/e] explain  [u] unassigned-only  [.] system  [/] filter  [o/O] sort  [?] help"
	case ViewNodes:
		return "[Enter/p] thread pools  [t] hot threads  [/] filter  [o/O] sort  [?] help"
	case ViewTasks:
		return "[Enter/d] detail  [/] filter  [o/O] sort  [r] refresh  [:] cmd  [?] help"
	case ViewAliases:
		return "[Enter] jump to index  [d] docs  [m] mappings  [/] filter  [o/O] sort  [?] help"
	case ViewQuery:
		if m.queryEditing {
			return "[EDITING] [Tab] next  [Alt+Up/Dn] history  [Ctrl+R] run  [Esc] done"
		}
		return "[i] edit  [m] Search/REST  [Ctrl+R] run  [ [/] ] history  [j/k] scroll  [?] help"
	default:
		return "[1-7] views  [:] cmd  [c] ctx  [/] filter  [?] help  [q] quit"
	}
}

func (m Model) renderBody(bodyHeight int) string {
	switch m.overlay {
	case OverlayHelp:
		return m.renderHelpOverlay(bodyHeight)
	case OverlayDetail:
		return m.renderDetailOverlay(bodyHeight)
	case OverlayConfirmWrite:
		return m.renderConfirmOverlay(bodyHeight)
	case OverlayProfiles:
		return m.renderProfilesOverlay(bodyHeight)
	}

	switch m.activeView {
	case ViewDoctor:
		return m.renderDoctorView(bodyHeight)
	case ViewIndices:
		rows := m.filteredIndices()
		cols := []Column{
			{Title: "HEALTH", MinWidth: 7, Weight: 0},
			{Title: "STATUS", MinWidth: 6, Weight: 0},
			{Title: "INDEX", MinWidth: 16, Weight: 4},
			{Title: "PRI", MinWidth: 4, Weight: 0, RightAlign: true},
			{Title: "REP", MinWidth: 4, Weight: 0, RightAlign: true},
			{Title: "DOCS", MinWidth: 9, Weight: 1, RightAlign: true},
			{Title: "SIZE", MinWidth: 9, Weight: 1, RightAlign: true},
		}
		tableRows := make([][]string, 0, len(rows))
		for _, idx := range rows {
			tableRows = append(tableRows, []string{
				redact.SanitizeInline(idx.Health),
				redact.SanitizeInline(idx.Status),
				redact.SanitizeInline(idx.Index),
				fmt.Sprintf("%d", idx.Primary),
				fmt.Sprintf("%d", idx.Replica),
				fmt.Sprintf("%d", idx.DocsCount),
				render.FormatBytes(idx.StoreBytes),
			})
		}
		return renderTable(cols, tableRows, m.tableStates[ViewIndices], m.width, bodyHeight, m.styles)

	case ViewShards:
		rows := m.filteredShards()
		cols := []Column{
			{Title: "INDEX", MinWidth: 16, Weight: 3},
			{Title: "SHARD", MinWidth: 5, Weight: 0, RightAlign: true},
			{Title: "P/R", MinWidth: 3, Weight: 0},
			{Title: "STATE", MinWidth: 12, Weight: 1},
			{Title: "DOCS", MinWidth: 8, Weight: 1, RightAlign: true},
			{Title: "SIZE", MinWidth: 9, Weight: 1, RightAlign: true},
			{Title: "NODE", MinWidth: 12, Weight: 2},
			{Title: "REASON", MinWidth: 14, Weight: 2},
		}
		tableRows := make([][]string, 0, len(rows))
		for _, sh := range rows {
			tableRows = append(tableRows, []string{
				redact.SanitizeInline(sh.Index),
				fmt.Sprintf("%d", sh.Shard),
				redact.SanitizeInline(sh.PriRep),
				redact.SanitizeInline(sh.State),
				fmt.Sprintf("%d", sh.Docs),
				render.FormatBytes(sh.StoreBytes),
				redact.SanitizeInline(sh.Node),
				redact.SanitizeInline(sh.UnassignedReason),
			})
		}
		return renderTable(cols, tableRows, m.tableStates[ViewShards], m.width, bodyHeight, m.styles)

	case ViewNodes:
		rows := m.filteredNodes()
		cols := []Column{
			{Title: "NODE", MinWidth: 14, Weight: 3},
			{Title: "IP", MinWidth: 12, Weight: 2},
			{Title: "ROLES", MinWidth: 8, Weight: 1},
			{Title: "M", MinWidth: 2, Weight: 0},
			{Title: "CPU%", MinWidth: 5, Weight: 0, RightAlign: true},
			{Title: "LOAD", MinWidth: 5, Weight: 0, RightAlign: true},
			{Title: "HEAP%", MinWidth: 6, Weight: 0, RightAlign: true},
			{Title: "RAM%", MinWidth: 5, Weight: 0, RightAlign: true},
			{Title: "DISK%", MinWidth: 6, Weight: 0, RightAlign: true},
			{Title: "SHARDS", MinWidth: 6, Weight: 0, RightAlign: true},
		}
		tableRows := make([][]string, 0, len(rows))
		for _, n := range rows {
			master := ""
			if n.Master {
				master = "*"
			}
			tableRows = append(tableRows, []string{
				redact.SanitizeInline(n.Name),
				redact.SanitizeInline(n.IP),
				redact.SanitizeInline(n.Role),
				master,
				fmt.Sprintf("%.0f", n.CPUPercent),
				fmt.Sprintf("%.2f", n.Load1m),
				fmt.Sprintf("%.0f", n.HeapPercent),
				fmt.Sprintf("%.0f", n.RAMPercent),
				fmt.Sprintf("%.1f", n.DiskUsedPercent),
				fmt.Sprintf("%d", n.ShardCount),
			})
		}
		return renderTable(cols, tableRows, m.tableStates[ViewNodes], m.width, bodyHeight, m.styles)

	case ViewTasks:
		rows := m.filteredTasks()
		cols := []Column{
			{Title: "NODE", MinWidth: 12, Weight: 2},
			{Title: "ACTION", MinWidth: 20, Weight: 3},
			{Title: "TYPE", MinWidth: 10, Weight: 1},
			{Title: "RUNNING", MinWidth: 9, Weight: 0, RightAlign: true},
			{Title: "TASK_ID", MinWidth: 14, Weight: 2},
			{Title: "DESCRIPTION", MinWidth: 16, Weight: 3},
		}
		tableRows := make([][]string, 0, len(rows))
		for _, t := range rows {
			tableRows = append(tableRows, []string{
				redact.SanitizeInline(t.Node),
				redact.SanitizeInline(t.Action),
				redact.SanitizeInline(t.Type),
				redact.SanitizeInline(t.RunningTime),
				redact.SanitizeInline(t.TaskID),
				redact.SanitizeInline(t.Description),
			})
		}
		return renderTable(cols, tableRows, m.tableStates[ViewTasks], m.width, bodyHeight, m.styles)

	case ViewQuery:
		return m.renderQueryView(bodyHeight)

	case ViewAliases:
		rows := m.filteredAliases()
		cols := []Column{
			{Title: "ALIAS", MinWidth: 18, Weight: 3},
			{Title: "INDEX", MinWidth: 20, Weight: 3},
			{Title: "WRITE", MinWidth: 6, Weight: 0},
			{Title: "FILTER", MinWidth: 6, Weight: 0},
			{Title: "IDX_ROUTE", MinWidth: 10, Weight: 1},
			{Title: "SRCH_ROUTE", MinWidth: 10, Weight: 1},
		}
		tableRows := make([][]string, 0, len(rows))
		for _, a := range rows {
			wr := "no"
			if a.IsWriteIndex {
				wr = "yes"
			}
			flt := "no"
			if a.HasFilter {
				flt = "yes"
			}
			tableRows = append(tableRows, []string{
				redact.SanitizeInline(a.Alias),
				redact.SanitizeInline(a.Index),
				wr,
				flt,
				redact.SanitizeInline(a.RoutingIndex),
				redact.SanitizeInline(a.RoutingSearch),
			})
		}
		return renderTable(cols, tableRows, m.tableStates[ViewAliases], m.width, bodyHeight, m.styles)
	}
	return ""
}

func (m Model) doctorLines() []string {
	if m.doctorRep == nil {
		return nil
	}
	text := render.DoctorText(m.doctorRep, m.styles)
	if f := strings.ToLower(strings.TrimSpace(m.currentFilter())); f != "" {
		lines := strings.Split(text, "\n")
		filtered := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.Contains(strings.ToLower(line), f) {
				filtered = append(filtered, line)
			}
		}
		text = strings.Join(filtered, "\n")
	}
	trimmed := strings.TrimRight(text, "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func (m Model) renderDoctorView(bodyHeight int) string {
	if m.doctorRep == nil {
		if m.loading {
			return m.styles.Dim.Render("Fetching cluster diagnostics...")
		}
		if m.errMsg != "" {
			msg := m.styles.Fail.Render("Connection / authentication failed:") + "\n  " + redact.SanitizeInline(m.errMsg) + "\n\n" +
				m.styles.Dim.Render("Press [c] to switch profile, [r] to retry, or [q] to quit.")
			return sliceScrollableLines(strings.Split(msg, "\n"), 0, bodyHeight)
		}
		return m.styles.Dim.Render("No diagnostics loaded yet. Press r to refresh.")
	}
	lines := m.doctorLines()
	if len(lines) == 0 {
		return m.styles.Dim.Render("(no matching lines)")
	}
	return sliceScrollableLines(lines, m.doctorScroll, bodyHeight)
}

func (m Model) renderQueryView(bodyHeight int) string {
	st := m.styles
	var b strings.Builder

	modeLabel := "Search (_search)"
	if m.queryRestMode {
		modeLabel = "REST Request"
	}
	histLabel := ""
	if len(m.queryHistory) > 0 && m.queryHistoryIdx >= 0 && m.queryHistoryIdx < len(m.queryHistory) {
		histLabel = "  " + st.Dim.Render(fmt.Sprintf("(history %d/%d)", m.queryHistoryIdx+1, len(m.queryHistory)))
	} else if len(m.queryHistory) > 0 {
		histLabel = "  " + st.Dim.Render(fmt.Sprintf("(history %d)", len(m.queryHistory)))
	}
	fmt.Fprintf(&b, "%s %s%s\n", st.Section.Render("MODE:"), st.Accent.Render(modeLabel), histLabel)

	if !m.queryRestMode {
		b.WriteString(m.renderInputLine(0, "Index:", m.queryIndex))
		b.WriteString(m.renderInputLine(1, "Query:", m.queryInput))
	} else {
		b.WriteString(m.renderInputLine(0, "Method:", m.restMethod))
		b.WriteString(m.renderInputLine(1, "Path:", m.restPath))
		b.WriteString(m.renderInputLine(2, "Body:", m.restBody))
	}

	b.WriteString(st.Divider.Render(strings.Repeat("-", max(0, m.width))) + "\n")

	usedLines := 4
	if m.queryRestMode {
		usedLines = 5
	}
	respHeight := max(1, bodyHeight-usedLines)
	if len(m.queryOutput) == 0 {
		b.WriteString(st.Dim.Render("Press [i] to edit fields and [Ctrl+R] (or Enter in single-line field) to run."))
		return b.String()
	}

	b.WriteString(sliceScrollableLines(m.queryOutput, m.queryRespScroll, respHeight))
	return b.String()
}

func (m Model) renderInputLine(fieldIdx int, label, val string) string {
	st := m.styles
	active := m.queryEditing && m.queryFocus == fieldIdx
	cursor := ""
	if active {
		cursor = "_"
	}
	prefix := "  "
	if active {
		prefix = "> "
	}
	lbl := st.Key.Render(fmt.Sprintf("%-8s", label))
	if active {
		lbl = st.SelectedRow.Render(fmt.Sprintf("%-8s", label))
	}
	return fmt.Sprintf("%s%s %s%s\n", prefix, lbl, redact.SanitizeInline(val), cursor)
}

func (m Model) helpLines() []string {
	st := m.styles
	var b strings.Builder
	b.WriteString(st.Title.Render("Keybindings") + "\n\n")
	b.WriteString(st.Section.Render("GLOBAL") + "\n")
	for _, r := range globalHelpRows {
		fmt.Fprintf(&b, "  %-22s %s\n", st.Key.Render(r.Key), r.Desc)
	}
	b.WriteString("\n" + st.Section.Render("VIEWS") + "\n")
	for _, r := range viewHelpRows {
		fmt.Fprintf(&b, "  %-22s %s\n", st.Key.Render(r.Key), r.Desc)
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

func (m Model) renderHelpOverlay(bodyHeight int) string {
	return sliceScrollableLines(m.helpLines(), m.helpScroll, bodyHeight)
}

func (m Model) renderDetailOverlay(bodyHeight int) string {
	st := m.styles
	var b strings.Builder
	b.WriteString(st.Title.Render(redact.SanitizeInline(m.detailTitle)) + "\n")
	b.WriteString(st.Divider.Render(strings.Repeat("-", max(0, m.width))) + "\n")
	respHeight := max(1, bodyHeight-2)
	b.WriteString(sliceScrollableLines(m.detailLines, m.detailScroll, respHeight))
	return b.String()
}

func (m Model) renderConfirmOverlay(bodyHeight int) string {
	st := m.styles
	s := redact.SanitizeInline
	var b strings.Builder
	b.WriteString(st.Warn.Render("Confirm Write Request") + "\n\n")
	fmt.Fprintf(&b, "  Method: %s\n", s(m.pendingMethod))
	fmt.Fprintf(&b, "  Path:   %s\n", s(m.pendingPath))
	if strings.TrimSpace(m.pendingBody) != "" {
		fmt.Fprintf(&b, "  Body:   %s\n", render.Truncate(s(m.pendingBody), max(20, m.width-14)))
	}
	b.WriteString("\nPress [y] to execute or [n]/[Esc] to cancel.\n")
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	return sliceScrollableLines(lines, 0, bodyHeight)
}

func (m Model) renderProfilesOverlay(bodyHeight int) string {
	st := m.styles
	s := redact.SanitizeInline
	var b strings.Builder
	b.WriteString(st.Title.Render("Profiles / Contexts") + "\n")
	if m.configPath != "" {
		b.WriteString(st.Dim.Render(s(m.configPath)) + "\n")
	}
	b.WriteString(st.Divider.Render(strings.Repeat("-", max(0, m.width))) + "\n")

	if len(m.profileList) == 0 {
		b.WriteString(st.Dim.Render("No saved profiles found. Run 'es9s profile add <name> --url ...' to add one.") + "\n")
		return b.String()
	}

	cols := []Column{
		{Title: "CUR", MinWidth: 3, Weight: 0},
		{Title: "PROFILE", MinWidth: 16, Weight: 2},
		{Title: "URL", MinWidth: 28, Weight: 4},
		{Title: "AUTH", MinWidth: 10, Weight: 1},
	}
	rows := make([][]string, 0, len(m.profileList))
	for _, p := range m.profileList {
		cur := ""
		if p.Active {
			cur = "*"
		}
		rows = append(rows, []string{cur, s(p.Name), s(p.URL), s(p.AuthKind)})
	}
	ts := TableState{Selected: m.profileSel}
	b.WriteString(renderTable(cols, rows, ts, m.width, max(3, bodyHeight-3), st))
	return b.String()
}

func sliceScrollableLines(lines []string, offset, height int) string {
	if height <= 0 || len(lines) == 0 {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(lines) {
		offset = max(0, len(lines)-1)
	}
	end := min(len(lines), offset+height)
	return strings.Join(lines[offset:end], "\n")
}

func severityRank(health string) int {
	switch strings.ToLower(strings.TrimSpace(health)) {
	case "red":
		return 0
	case "yellow":
		return 1
	case "green":
		return 2
	default:
		return 3
	}
}

func matchesFilter(filter string, fields ...string) bool {
	if filter == "" {
		return true
	}
	needle := strings.ToLower(filter)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

func isSystemIndex(name string) bool {
	return client.IsSystemIndex(name)
}
