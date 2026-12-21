package tui

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

func (m Model) clusterLabelPlain() string {
	s := redact.SanitizeInline
	if m.health != nil && m.health.ClusterName != "" {
		return s(m.health.ClusterName)
	}
	if m.info != nil {
		if m.info.ClusterName != "" {
			return s(m.info.ClusterName)
		}
		if m.info.Name != "" {
			return s(m.info.Name)
		}
	}
	if !m.loading && m.errMsg != "" {
		return "disconnected"
	}
	return "connecting…"
}

func (m Model) healthStatusUpper() string {
	if m.health == nil || strings.TrimSpace(m.health.Status) == "" {
		return "UNKNOWN"
	}
	return strings.ToUpper(strings.TrimSpace(redact.SanitizeInline(m.health.Status)))
}

func (m Model) compactEngineTag() string {
	if m.info == nil {
		return ""
	}
	s := redact.SanitizeInline
	ver := strings.TrimSpace(s(m.info.Version))
	// Trim patch suffix on tight widths if needed; keep major.minor.patch when compact.
	parts := strings.Split(ver, ".")
	if len(parts) >= 2 {
		ver = parts[0] + "." + parts[1]
	}
	switch m.info.Flavor {
	case client.FlavorElasticsearch:
		if ver != "" {
			return "ES " + ver
		}
		return "ES"
	case client.FlavorOpenSearch:
		if ver != "" {
			return "OS " + ver
		}
		return "OS"
	default:
		return ver
	}
}

func (m Model) compactEndpointTag() string {
	if m.client == nil {
		return ""
	}
	raw := strings.TrimSpace(m.client.Config().URL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return redact.SanitizeInline(redact.URL(raw))
	}
	host := u.Host
	if strings.HasPrefix(host, "127.0.0.1:") {
		host = "localhost:" + strings.TrimPrefix(host, "127.0.0.1:")
	}
	return redact.SanitizeInline(host)
}

func (m Model) renderMasthead() (string, string) {
	w := max(1, m.width)
	st := m.styles
	s := redact.SanitizeInline

	// --- ROW 1: Safety badge + Identity + Health + Right-pinned Threshold Vitals ---
	modeBadge := st.BadgeRO.Render("[RO]")
	row1Surface := st.Masthead1
	if !m.readOnly {
		if !st.Color {
			modeBadge = "[!RW!]"
		} else {
			modeBadge = st.BadgeRW.Render("[RW]")
		}
		row1Surface = st.Masthead1RW
	}

	cluster := m.clusterLabelPlain()
	if m.profileName != "" {
		cluster = s(m.profileName) + "▸" + cluster
	}

	var left1 []string
	left1 = append(left1, modeBadge, st.Title.Render(render.TruncateMiddle(cluster, max(12, w/3))))
	if eng := m.compactEngineTag(); eng != "" && w >= 56 {
		ep := m.compactEndpointTag()
		if ep != "" && w >= 92 {
			left1 = append(left1, st.Dim.Render(eng+" · "+ep))
		} else {
			left1 = append(left1, st.Dim.Render(eng))
		}
	}
	status := "unknown"
	if m.health != nil {
		status = m.health.Status
	}
	left1 = append(left1, st.HealthBadge(status))
	if m.client != nil {
		cfg := m.client.Config()
		if cfg.Insecure && strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.URL)), "https://") {
			left1 = append(left1, st.Warn.Render("[TLS-INSECURE]"))
		}
	}
	left1Str := strings.Join(left1, " ")

	right1Str := m.buildMastheadVitals(w - lipgloss.Width(left1Str) - 3)
	row1 := composeBarBetween(left1Str, right1Str, w, row1Surface, st.Color)

	// --- ROW 2: Causal Workspace Strip + Pinned Scope/Filter Chips & Cursor Position ---
	right2Str := m.buildScopeAndPositionTrail(max(14, (w*45)/100))
	navStr := m.renderWorkspaceStrip(false)
	if lipgloss.Width(navStr)+lipgloss.Width(right2Str)+2 > w {
		navStr = m.renderWorkspaceStrip(true)
	}
	row2 := composeBarRightPriority(navStr, right2Str, w, st.Masthead2, st.Color)

	return row1, row2
}

func renderMastheadVitalTone(text string, tone CellTone, rwDark bool, st ui.Styles) string {
	if !st.Color {
		return text
	}
	if tone == ToneFail && rwDark {
		return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Render(text)
	}
	return applyCellTone(text, tone, st)
}

func (m Model) buildMastheadVitals(availW int) string {
	if availW < 12 {
		return ""
	}
	st := m.styles
	rwDark := !m.readOnly && st.Color && st.DarkBg
	sep := st.Dim.Render(" · ")
	var parts []string

	if m.health != nil {
		parts = append(parts, st.Value.Render(fmt.Sprintf("%d/%dd", m.health.NumberOfNodes, m.health.NumberOfDataNodes)))

		priUn, repUn := m.countUnassignedPriRep()
		switch {
		case priUn > 0:
			parts = append(parts, renderMastheadVitalTone(fmt.Sprintf("unassign %d (%dp/%dr)", m.health.UnassignedShards, priUn, repUn), ToneFail, rwDark, st))
		case m.health.UnassignedShards > 0:
			parts = append(parts, st.Warn.Render(fmt.Sprintf("unassign %d", m.health.UnassignedShards)))
		default:
			parts = append(parts, st.Dim.Render(fmt.Sprintf("%d shards", m.health.ActiveShards)))
		}

		if m.health.NumberOfPendingTasks > 0 {
			parts = append(parts, st.Warn.Render(fmt.Sprintf("pend %d", m.health.NumberOfPendingTasks)))
		}
	}

	var clusterRejRate float64
	var clusterRejDelta int64
	for _, np := range m.nodePressure {
		clusterRejRate += np.TotalRejPerSec
		clusterRejDelta += np.TotalRejDelta
	}
	if clusterRejDelta > 0 {
		parts = append(parts, renderMastheadVitalTone(fmt.Sprintf("+%.0f rej/s", max(1.0, clusterRejRate)), ToneFail, rwDark, st))
	}

	if m.doctorRep != nil {
		hp := m.doctorRep.Summary.MaxHeapPercent
		dp := m.doctorRep.Summary.MaxDiskUsedPercent
		parts = append(parts, renderMastheadVitalTone(fmt.Sprintf("heap %.0f%%", hp), percentTone(hp, 85, 92), rwDark, st))
		parts = append(parts, renderMastheadVitalTone(fmt.Sprintf("disk %.1f%%", dp), percentTone(dp, 85, 90), rwDark, st))
	}

	if m.pollingPaused {
		parts = append(parts, st.Warn.Render("PAUSED"))
	} else if !m.lastRefresh.IsZero() && availW >= 50 {
		age := max(0, int(time.Since(m.lastRefresh).Seconds()))
		switch {
		case len(m.partialWarnings) > 0:
			parts = append(parts, st.Warn.Render("partial!"))
		case age >= 15:
			parts = append(parts, st.Warn.Render(fmt.Sprintf("stale %ds", age)))
		default:
			parts = append(parts, st.Dim.Render(fmt.Sprintf("↻%ds (%dms)", age, m.pollMs)))
		}
	}

	// Progressively drop lower-priority right items if narrow.
	for len(parts) > 1 && lipgloss.Width(strings.Join(parts, " · ")) > availW {
		parts = parts[:len(parts)-1]
	}
	res := strings.Join(parts, sep)
	if lipgloss.Width(res) > availW {
		return ""
	}
	return res
}

func (m Model) countUnassignedPriRep() (int, int) {
	d, _ := m.derivedSnapshot()
	return d.unassignedPri, d.unassignedRep
}

func (m Model) renderWorkspaceStrip(short bool) string {
	st := m.styles
	tabs := make([]string, 0, len(orderedViews))

	d, _ := m.derivedSnapshot()
	triageCount := m.unfilteredTriageCount()
	hotNodes := d.hotNodeCount
	unassignedCount := 0
	if m.health != nil {
		unassignedCount = m.health.UnassignedShards
	}
	slowTasks := d.slowTaskCount

	for i, v := range orderedViews {
		name := v.String()
		if short {
			name = v.ShortString()
		}
		badge := ""
		switch v {
		case ViewTriage:
			if triageCount > 0 {
				badge = fmt.Sprintf(" %d!", triageCount)
			}
		case ViewNodes:
			if hotNodes > 0 && !short {
				badge = fmt.Sprintf(" %d!", hotNodes)
			}
		case ViewShards:
			if unassignedCount > 0 {
				badge = fmt.Sprintf(" %du", unassignedCount)
			}
		case ViewTasks:
			if slowTasks > 0 {
				badge = fmt.Sprintf(" %d!", slowTasks)
			}
		}

		label := fmt.Sprintf("%d %s%s", i+1, name, badge)
		if v == m.activeView {
			if !st.Color {
				tabs = append(tabs, "["+label+"]")
			} else {
				tabs = append(tabs, st.TabActive.Render(label))
			}
		} else {
			if badge != "" && st.Color {
				base := st.TabInactive.Render(fmt.Sprintf("%d %s", i+1, name))
				tabs = append(tabs, base+st.Warn.Render(badge))
			} else {
				tabs = append(tabs, st.TabInactive.Render(label))
			}
		}
	}
	return strings.Join(tabs, "  ")
}

func (m Model) buildScopeAndPositionTrail(maxW int) string {
	st := m.styles
	s := redact.SanitizeInline
	var chips []string

	if len(m.navStack) > 0 {
		last := m.navStack[len(m.navStack)-1]
		chips = append(chips, st.Key.Render("← "+render.TruncateMiddle(s(last.label), 16)))
	}
	if f := m.currentFilter(); f != "" {
		chips = append(chips, st.Warn.Render("/"+render.Truncate(s(f), 16)))
	}
	if m.activeView == ViewShards && m.unassignedOnly {
		chips = append(chips, st.Warn.Render("unassigned"))
	}
	if (m.activeView == ViewIndices || m.activeView == ViewShards) && m.showSystem {
		chips = append(chips, st.Accent.Render("+sys"))
	}
	if m.activeView == ViewTasks && m.showMonitorTasks {
		chips = append(chips, st.Accent.Render("+mon"))
	}
	if pos := m.currentPositionString(); pos != "" {
		chips = append(chips, st.Dim.Render(pos))
	}

	res := strings.Join(chips, " ")
	if lipgloss.Width(res) > maxW {
		return render.Truncate(res, maxW)
	}
	return res
}

func (m Model) currentPositionString() string {
	var total int
	ts, hasTS := m.tableStates[m.activeView]
	switch m.activeView {
	case ViewTriage:
		total = len(m.buildTriageItems())
	case ViewNodes:
		total = len(m.filteredNodes())
	case ViewIndices:
		total = len(m.filteredIndices())
	case ViewAliases:
		total = len(m.filteredAliases())
	case ViewShards:
		total = len(m.filteredShards())
	case ViewTasks:
		total = len(m.filteredTasks())
	default:
		return ""
	}
	if !hasTS || total == 0 {
		return "0/0"
	}
	sel := min(max(0, ts.Selected), total-1) + 1
	return fmt.Sprintf("%d/%d", sel, total)
}

func (m Model) renderFooter() string {
	w := max(1, m.width)
	st := m.styles
	s := redact.SanitizeInline

	switch m.overlay {
	case OverlayFilter:
		left := " " + st.Key.Render("/") + m.filterEditor.Render(max(8, w/2), st, true)
		right := st.Dim.Render("Enter apply · Esc cancel · Ctrl+U clear ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayTextSearch:
		left := " " + st.Key.Render("search/") + m.textSearchEditor.Render(max(8, w/2), st, true)
		right := st.Dim.Render("Enter find · n/N next/prev · Esc cancel ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayCommand:
		left := " " + st.Key.Render(":") + m.cmdEditor.Render(max(10, w/2), st, true)
		right := st.Dim.Render("Tab complete · Up/Dn pick · Enter run · Esc close ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayConfirmWrite:
		left := " " + st.Warn.Render("CONFIRM WRITE") + "  " + s(m.pendingMethod) + " " + s(redact.URL(m.pendingPath))
		right := st.Warn.Render("y execute") + "  " + st.Dim.Render("n / Esc cancel ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayProfiles:
		left := " " + st.Title.Render("profiles › switch context")
		right := st.Dim.Render("Enter switch · j/k move · Esc close ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayYank:
		left := " " + st.Title.Render("yank › copy to clipboard")
		right := st.Dim.Render("Enter/key select · j/k move · Esc cancel ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlaySort:
		left := " " + st.Title.Render("sort › select column")
		right := st.Dim.Render("Enter/key select · j/k move · Esc cancel ")
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	case OverlayHelp:
		left := " " + st.Title.Render("help › keybindings")
		right := m.formatHintsForWidth([][2]string{{"j/k", "scroll"}, {"g/G", "top/end"}, {"Esc/?", "close"}}, max(0, w-lipgloss.Width(left)-1))
		return composeBarBetween(left, right, w, st.FooterBar, st.Color)
	}

	var left string
	switch {
	case m.errMsg != "":
		left = " " + st.Fail.Render("Error: "+render.Truncate(s(m.errMsg), max(12, w-20)))
	case m.activeStatusMsg() != "":
		statusCap := max(12, w/2)
		if w < 100 {
			statusCap = max(14, w/3)
		}
		left = " " + st.Pass.Render(render.Truncate(s(m.activeStatusMsg()), statusCap))
	default:
		crumbCap := max(12, w/2-2)
		if w < 100 {
			crumbCap = max(14, w/3)
		}
		left = " " + st.Dim.Render(render.TruncateMiddle(m.selectionBreadcrumb(), crumbCap))
	}

	right := m.formatHintsForWidth(m.restingHints(), max(0, w-lipgloss.Width(left)-1))
	return composeBarBetween(left, right, w, st.FooterBar, st.Color)
}

func (m Model) formatHintPair(p [2]string) string {
	st := m.styles
	if !st.Color {
		return p[0] + " " + p[1]
	}
	return st.Key.Render(p[0]) + " " + st.Dim.Render(p[1])
}

func (m Model) formatHintsForWidth(pairs [][2]string, maxW int) string {
	if maxW <= 0 || len(pairs) == 0 {
		return ""
	}
	kept := make([]string, 0, len(pairs))
	used := 1 // trailing 1-space right margin
	for _, p := range pairs {
		rendered := m.formatHintPair(p)
		pw := lipgloss.Width(rendered)
		sepW := 0
		if len(kept) > 0 {
			sepW = 2
		}
		if used+sepW+pw > maxW {
			break
		}
		kept = append(kept, rendered)
		used += sepW + pw
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "  ") + " "
}

func (m Model) restingHints() [][2]string {
	if m.inspectorOpen && m.inspectorFocused {
		return [][2]string{
			{"j/k", "scroll"},
			{"/", "find"},
			{"w", "wrap"},
			{"z", "zoom"},
			{"Tab", "table"},
			{"y", "yank"},
			{"Esc", "close"},
		}
	}
	switch m.activeView {
	case ViewTriage:
		return [][2]string{{"Enter", "pivot"}, {"y", "yank"}, {"r", "refresh"}, {":", "cmd"}, {"?", "help"}}
	case ViewNodes:
		return [][2]string{{"Space", "pools"}, {"H", "hot"}, {"t", "tasks"}, {"s", "sort"}, {"y", "yank"}, {"?", "help"}}
	case ViewIndices:
		return [][2]string{{"Space", "inspect"}, {"Enter", "shards"}, {"Q", "query"}, {"s", "sort"}, {"y", "yank"}, {"/", "filter"}}
	case ViewAliases:
		return [][2]string{{"Enter", "index"}, {"Q", "query"}, {"Space", "inspect"}, {"y", "yank"}, {"/", "filter"}}
	case ViewShards:
		return [][2]string{{"Space/e", "explain"}, {"u", "unassigned"}, {"n", "node"}, {"s", "sort"}, {"y", "yank"}}
	case ViewTasks:
		return [][2]string{{"Space", "detail"}, {"n", "node"}, {"!", "monitors"}, {"C", "cancel"}, {"y", "yank"}}
	case ViewQuery:
		if m.queryEditing {
			return [][2]string{{"Ctrl+R", "run"}, {"^G", "editor"}, {"Ctrl+F", "fmt"}, {"Tab", "pane"}, {"Esc", "nav"}}
		}
		if m.isQueryTextResultActive() {
			return [][2]string{{"i", "edit"}, {"^E/^G", "editor"}, {"Ctrl+R", "run"}, {"t", "table/json"}, {"w", "wrap"}, {"y", "yank"}}
		}
		return [][2]string{{"i", "edit"}, {"^E/^G", "editor"}, {"m", "mode"}, {"Ctrl+R", "run"}, {"t", "table/json"}, {"y", "yank"}}
	default:
		return [][2]string{{"1-7", "views"}, {":", "cmd"}, {"?", "help"}}
	}
}

func (m Model) selectionBreadcrumb() string {
	s := redact.SanitizeInline
	prefix := strings.ToLower(m.activeView.String())
	switch m.activeView {
	case ViewTriage:
		items := m.buildTriageItems()
		if len(items) > 0 {
			sel := min(max(0, m.tableStates[ViewTriage].Selected), len(items)-1)
			return prefix + " › " + items[sel].Subject
		}
	case ViewNodes:
		if n := m.selectedNodeName(); n != "" {
			return prefix + " › " + s(n)
		}
	case ViewIndices:
		if idx := m.selectedIndexName(); idx != "" {
			return prefix + " › " + s(idx)
		}
	case ViewAliases:
		if al, ok := m.selectedAlias(); ok {
			return prefix + " › " + s(al.Alias) + " → " + s(al.Index)
		}
	case ViewShards:
		if sh, ok := m.selectedShard(); ok {
			return fmt.Sprintf("%s › %s [%d%s]", prefix, s(sh.Index), sh.Shard, s(sh.PriRep))
		}
	case ViewTasks:
		if tk, ok := m.selectedTask(); ok {
			return prefix + " › " + s(tk.TaskID)
		}
	case ViewQuery:
		if m.queryMode == QueryModeREST {
			return "query › " + s(m.methodInput.Text()) + " " + s(m.pathInput.Text())
		}
		return "query › " + s(m.targetInput.Text()) + " (" + m.queryModeLabel(m.queryMode) + ")"
	}
	return prefix
}

func (m Model) renderBodyLines(bodyHeight int) []string {
	if bodyHeight <= 0 {
		return nil
	}
	if m.overlay == OverlayHelp {
		return m.renderHelpLines(bodyHeight)
	}

	var base []string
	switch m.activeView {
	case ViewTriage:
		if m.inspectorOpen {
			base = m.composeAdaptiveSplit(max(1, m.width), bodyHeight, func(w, h int) []string {
				return m.renderTriageViewWidth(w, h)
			})
		} else {
			base = m.renderTriageViewWidth(max(1, m.width), bodyHeight)
		}
	case ViewQuery:
		if m.inspectorOpen && m.inspectorTab == InspCustom {
			base = m.composeAdaptiveSplit(max(1, m.width), bodyHeight, func(w, h int) []string {
				return m.renderQueryWorkbenchWidth(w, h)
			})
		} else {
			base = m.renderQueryWorkbenchWidth(max(1, m.width), bodyHeight)
		}
	default:
		base = m.composeAdaptiveSplit(max(1, m.width), bodyHeight, func(w, h int) []string {
			return m.renderPrimaryTable(w, h)
		})
	}

	// Layer non-destructive contextual drawers or which-key chord popups over base lines.
	switch m.overlay {
	case OverlayYank:
		opts := m.buildYankOptions()
		rows := make([]string, 0, len(opts))
		for _, o := range opts {
			rows = append(rows, fmt.Sprintf(" %s  %s ", m.styles.Key.Render(string(o.Key)), m.styles.Value.Render(o.Label)))
		}
		if len(rows) == 0 {
			rows = []string{m.styles.Dim.Render(" (nothing selected to yank) ")}
		}
		base = m.overlayBottomRightCard(base, "y - Yank", rows)

	case OverlaySort:
		opts := m.buildSortOptions()
		rows := make([]string, 0, len(opts)+1)
		for _, o := range opts {
			rows = append(rows, fmt.Sprintf(" %s  %s ", m.styles.Key.Render(string(o.Key)), m.styles.Value.Render(o.Label)))
		}
		rows = append(rows, fmt.Sprintf(" %s  %s ", m.styles.Key.Render("R"), m.styles.Value.Render("Reverse direction")))
		base = m.overlayBottomRightCard(base, "s - Sort Column", rows)

	case OverlayCommand:
		base = m.overlayBottomDrawer(base, m.renderCommandDrawerLines(min(8, bodyHeight)))

	case OverlayConfirmWrite:
		base = m.overlayBottomDrawer(base, m.renderConfirmDrawerLines(min(6, bodyHeight)))

	case OverlayProfiles:
		drawerH := min(min(9, max(3, len(m.profileList)+2)), bodyHeight)
		base = m.overlayBottomDrawer(base, m.renderProfilesDrawerLines(drawerH))
	}

	return padLinesToHeight(base, bodyHeight)
}

func (m Model) renderPrimaryTable(width, height int) []string {
	switch m.activeView {
	case ViewNodes:
		return m.renderNodesTable(width, height)
	case ViewIndices:
		return m.renderIndicesTable(width, height)
	case ViewAliases:
		return m.renderAliasesTable(width, height)
	case ViewShards:
		return m.renderShardsTable(width, height)
	case ViewTasks:
		return m.renderTasksTable(width, height)
	default:
		return make([]string, height)
	}
}

func (m Model) renderNodesTable(width, height int) []string {
	s := redact.SanitizeInline
	rows := m.filteredNodes()
	cols := []Column{
		{Title: "ST", MinWidth: 2, Weight: 0},
		{Title: "NODE", MinWidth: 14, Weight: 3, TruncMiddle: true},
		{Title: "IP", MinWidth: 11, Weight: 1},
		{Title: "CPU%", MinWidth: 5, Weight: 0, RightAlign: true},
		{Title: "LOAD", MinWidth: 5, Weight: 0, RightAlign: true},
		{Title: "HEAP%", MinWidth: 6, Weight: 0, RightAlign: true},
		{Title: "DISK%", MinWidth: 6, Weight: 0, RightAlign: true},
		{Title: "REJ/Q", MinWidth: 8, Weight: 1, RightAlign: true},
		{Title: "SHARDS", MinWidth: 6, Weight: 0, RightAlign: true},
	}
	ts := m.tableStates[ViewNodes]
	res := renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return rows[i].Name },
		func(target string) int {
			for i := range rows {
				if rows[i].Name == target {
					return i
				}
			}
			return -1
		},
		func(i int) TableRow {
			n := rows[i]
			np := m.nodePressure[n.Name]
			marker, mTone := nodeStatusMarkerStyled(n, np, m.styles.Color)
			rejCell := Cell{Text: "0/s", Tone: ToneDim}
			switch {
			case np.TotalRejDelta > 0:
				rejCell = Cell{Text: fmt.Sprintf("+%.0f/s", max(1.0, np.TotalRejPerSec)), Tone: ToneFail}
			case np.TotalQueue > 0:
				rejCell = Cell{Text: fmt.Sprintf("q:%d", np.TotalQueue), Tone: ToneWarn}
			}
			diskTone := ToneDim
			if doctor.IsDataCapableRole(n.Role) {
				diskTone = percentTone(n.DiskUsedPercent, 85, 90)
			}
			return TableRow{
				Key: n.Name,
				Cells: []Cell{
					{Text: marker, Tone: mTone},
					{Text: s(n.Name), Tone: ToneBright, TruncMiddle: true},
					{Text: s(n.IP), Tone: ToneDim},
					{Text: fmt.Sprintf("%.0f%%", n.CPUPercent), Tone: percentTone(n.CPUPercent, 80, 95)},
					{Text: fmt.Sprintf("%.2f", n.Load1m), Tone: ToneDefault},
					{Text: fmt.Sprintf("%.0f%%", n.HeapPercent), Tone: percentTone(n.HeapPercent, 85, 92)},
					{Text: fmt.Sprintf("%.1f%%", n.DiskUsedPercent), Tone: diskTone},
					rejCell,
					{Text: fmt.Sprintf("%d", n.ShardCount), Tone: ToneDefault},
				},
			}
		},
		&ts,
		width,
		height,
		m.emptyTableHint(ViewNodes),
		m.styles,
	)
	return res
}

func nodeStatusMarker(n client.NodeInfo, np NodePressure) (string, CellTone) {
	return nodeStatusMarkerStyled(n, np, true)
}

func nodeStatusMarkerStyled(n client.NodeInfo, np NodePressure, hasColor bool) (string, CellTone) {
	okGlyph, warnGlyph, failGlyph, masterGlyph := "●", "▲", "✖", "★"
	if !hasColor {
		okGlyph, warnGlyph, failGlyph, masterGlyph = "*", "!", "X", "*"
	}
	marker, mTone := okGlyph, TonePass
	if n.Master {
		marker, mTone = masterGlyph, ToneAccent
	}
	isData := doctor.IsDataCapableRole(n.Role)
	if np.TotalRejDelta > 0 || n.HeapPercent >= 92 || (isData && n.DiskUsedPercent >= 90) {
		return failGlyph, ToneFail
	}
	if n.HeapPercent >= 85 || (isData && n.DiskUsedPercent >= 85) || np.TotalQueue > 0 {
		if !n.Master {
			marker = warnGlyph
		}
		return marker, ToneWarn
	}
	return marker, mTone
}

func (m Model) renderIndicesTable(width, height int) []string {
	s := redact.SanitizeInline
	rows := m.filteredIndices()
	cols := []Column{
		{Title: "ST", MinWidth: 2, Weight: 0},
		{Title: "INDEX", MinWidth: 18, Weight: 4, TruncMiddle: true},
		{Title: "ALIASES / STREAM", MinWidth: 14, Weight: 3, TruncMiddle: true},
		{Title: "SHD", MinWidth: 6, Weight: 0, RightAlign: true},
		{Title: "DOCS", MinWidth: 8, Weight: 1, RightAlign: true},
		{Title: "DEL%", MinWidth: 6, Weight: 0, RightAlign: true},
		{Title: "SIZE", MinWidth: 9, Weight: 1, RightAlign: true},
	}
	ts := m.tableStates[ViewIndices]
	res := renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return rows[i].Index },
		func(target string) int {
			for i := range rows {
				if rows[i].Index == target {
					return i
				}
			}
			return -1
		},
		func(i int) TableRow {
			idx := rows[i]
			glyph, gTone := indexStatusGlyphStyled(idx.Health, idx.Status, m.styles.Color)
			aliasSummary, aliasTone := m.formatIndexAliasesCell(idx.Index)
			delPct := deletedDocsPercent(idx.DocsCount, idx.DocsDeleted)
			delTone := ToneDim
			if delPct >= 30 {
				delTone = ToneFail
			} else if delPct >= 10 {
				delTone = ToneWarn
			} else if delPct > 0 {
				delTone = ToneDefault
			}
			nameTone := ToneBright
			switch idx.Health {
			case "red":
				nameTone = ToneFail
			case "yellow":
				nameTone = ToneWarn
			}
			return TableRow{
				Key: idx.Index,
				Cells: []Cell{
					{Text: glyph, Tone: gTone},
					{Text: s(idx.Index), Tone: nameTone, TruncMiddle: true},
					{Text: aliasSummary, Tone: aliasTone, TruncMiddle: true},
					{Text: fmt.Sprintf("%dp/%dr", idx.Primary, idx.Replica), Tone: ToneDefault},
					{Text: render.FormatCount(idx.DocsCount), Tone: ToneDefault},
					{Text: fmt.Sprintf("%.1f%%", delPct), Tone: delTone},
					{Text: render.FormatBytes(idx.StoreBytes), Tone: ToneDefault},
				},
			}
		},
		&ts,
		width,
		height,
		m.emptyTableHint(ViewIndices),
		m.styles,
	)
	return res
}

func (m Model) renderAliasesTable(width, height int) []string {
	s := redact.SanitizeInline
	rows := m.filteredAliases()
	d, _ := m.derivedSnapshot()
	writeCounts := d.writeAliasCounts
	cols := []Column{
		{Title: "ALIAS", MinWidth: 16, Weight: 3, TruncMiddle: true},
		{Title: "TARGET INDEX", MinWidth: 18, Weight: 3, TruncMiddle: true},
		{Title: "WRITE", MinWidth: 9, Weight: 0},
		{Title: "FILTER", MinWidth: 8, Weight: 0},
		{Title: "ROUTING", MinWidth: 10, Weight: 1},
	}
	ts := m.tableStates[ViewAliases]
	res := renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return rows[i].Alias + "->" + rows[i].Index },
		func(target string) int {
			for i := range rows {
				if matchAliasKey(rows[i], target) {
					return i
				}
			}
			return -1
		},
		func(i int) TableRow {
			a := rows[i]
			wrText, wrTone := "read", ToneDim
			if a.IsWriteIndex {
				if writeCounts[a.Alias] > 1 {
					if m.styles.Color {
						wrText, wrTone = "✖ multi!", ToneFail
					} else {
						wrText, wrTone = "X multi!", ToneFail
					}
				} else {
					wrText, wrTone = "★ write", ToneAccent
				}
			}
			fltText, fltTone := "-", ToneDim
			if a.HasFilter {
				fltText, fltTone = "filtered", ToneWarn
			}
			route := s(a.RoutingSearch)
			if a.RoutingIndex != "" && a.RoutingIndex != a.RoutingSearch {
				route = s(a.RoutingIndex) + "/" + route
			}
			if route == "" {
				route = "-"
			}
			return TableRow{
				Key: a.Alias + "->" + a.Index,
				Cells: []Cell{
					{Text: s(a.Alias), Tone: ToneBright, TruncMiddle: true},
					{Text: s(a.Index), Tone: ToneDefault, TruncMiddle: true},
					{Text: wrText, Tone: wrTone},
					{Text: fltText, Tone: fltTone},
					{Text: route, Tone: ToneDim},
				},
			}
		},
		&ts,
		width,
		height,
		m.emptyTableHint(ViewAliases),
		m.styles,
	)
	return res
}

func (m Model) renderShardsTable(width, height int) []string {
	s := redact.SanitizeInline
	rows := m.filteredShards()
	cols := []Column{
		{Title: "INDEX", MinWidth: 14, Weight: 3, TruncMiddle: true},
		{Title: "SHD", MinWidth: 4, Weight: 0, RightAlign: true},
		{Title: "STATE", MinWidth: 10, Weight: 1},
		{Title: "DOCS", MinWidth: 6, Weight: 1, RightAlign: true},
		{Title: "SIZE", MinWidth: 9, Weight: 1, RightAlign: true},
		{Title: "NODE", MinWidth: 10, Weight: 2, TruncMiddle: true},
		{Title: "REASON", MinWidth: 10, Weight: 2},
	}
	ts := m.tableStates[ViewShards]
	res := renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return formatShardKey(rows[i]) },
		func(target string) int {
			for i := range rows {
				if matchShardKey(rows[i], target) {
					return i
				}
			}
			return -1
		},
		func(i int) TableRow {
			sh := rows[i]
			stTone := shardStateTone(sh)
			nodeStr := s(sh.Node)
			if nodeStr == "" {
				nodeStr = "-"
			}
			reason := s(sh.UnassignedReason)
			rTone := ToneDim
			if reason != "" {
				rTone = stTone
			}
			return TableRow{
				Key: formatShardKey(sh),
				Cells: []Cell{
					{Text: s(sh.Index), Tone: ToneBright, TruncMiddle: true},
					{Text: fmt.Sprintf("%d%s", sh.Shard, s(sh.PriRep)), Tone: stTone},
					{Text: s(sh.State), Tone: stTone},
					{Text: render.FormatCount(sh.Docs), Tone: ToneDefault},
					{Text: render.FormatBytes(sh.StoreBytes), Tone: ToneDefault},
					{Text: nodeStr, Tone: ToneDefault, TruncMiddle: true},
					{Text: reason, Tone: rTone},
				},
			}
		},
		&ts,
		width,
		height,
		m.emptyTableHint(ViewShards),
		m.styles,
	)
	return res
}

func (m Model) renderTasksTable(width, height int) []string {
	s := redact.SanitizeInline
	rows := m.filteredTasks()
	cols := []Column{
		{Title: "NODE", MinWidth: 12, Weight: 2, TruncMiddle: true},
		{Title: "ACTION", MinWidth: 20, Weight: 3},
		{Title: "TYPE", MinWidth: 9, Weight: 1},
		{Title: "RUNNING", MinWidth: 9, Weight: 0, RightAlign: true},
		{Title: "TASK_ID", MinWidth: 15, Weight: 2, TruncMiddle: true},
		{Title: "DESCRIPTION", MinWidth: 16, Weight: 3},
	}
	ts := m.tableStates[ViewTasks]
	res := renderVirtualStyledTable(
		cols,
		len(rows),
		func(i int) string { return rows[i].TaskID },
		func(target string) int {
			for i := range rows {
				if rows[i].TaskID == target {
					return i
				}
			}
			return -1
		},
		func(i int) TableRow {
			tk := rows[i]
			rtTone := ToneDefault
			if tk.RunningTimeNs >= int64(60*time.Second) {
				rtTone = ToneFail
			} else if tk.RunningTimeNs >= int64(10*time.Second) {
				rtTone = ToneWarn
			}
			return TableRow{
				Key: tk.TaskID,
				Cells: []Cell{
					{Text: s(tk.Node), Tone: ToneDefault, TruncMiddle: true},
					{Text: s(tk.Action), Tone: ToneBright},
					{Text: s(tk.Type), Tone: ToneDim},
					{Text: s(tk.RunningTime), Tone: rtTone},
					{Text: s(tk.TaskID), Tone: ToneAccent, TruncMiddle: true},
					{Text: s(tk.Description), Tone: ToneDefault},
				},
			}
		},
		&ts,
		width,
		height,
		m.emptyTableHint(ViewTasks),
		m.styles,
	)
	return res
}

func (m Model) emptyTableHint(v ViewID) string {
	s := redact.SanitizeInline
	f := m.currentFilter()
	d, _ := m.derivedSnapshot()
	switch v {
	case ViewIndices:
		sysHidden := 0
		if !m.showSystem {
			sysHidden = d.systemIndexCount
		}
		if f != "" {
			return fmt.Sprintf("No indices match /%s (%d system hidden - press . for system, Esc/X to clear)", s(f), sysHidden)
		}
		if sysHidden > 0 {
			return fmt.Sprintf("No user indices (%d system indices hidden - press . to show)", sysHidden)
		}
	case ViewShards:
		if m.unassignedOnly && f == "" {
			return "0 unassigned shards (press u to show all started shards)"
		}
		if f != "" {
			return fmt.Sprintf("No shards match /%s (press Esc or X to clear filter)", s(f))
		}
	case ViewTasks:
		monHidden := 0
		if !m.showMonitorTasks {
			monHidden = d.monitorTaskCount
		}
		if f != "" {
			return fmt.Sprintf("No tasks match /%s (%d monitor tasks hidden - press ! to toggle)", s(f), monHidden)
		}
		if monHidden > 0 {
			return fmt.Sprintf("No active workload tasks (%d <2s monitor tasks hidden - press ! to show)", monHidden)
		}
	}
	if f != "" {
		return fmt.Sprintf("No items match /%s (press Esc or X to clear)", s(f))
	}
	return "(no items)"
}

func indexStatusGlyphStyled(health, status string, hasColor bool) (string, CellTone) {
	if !hasColor {
		if strings.EqualFold(status, "close") || strings.EqualFold(status, "closed") {
			return "-", ToneDim
		}
		switch strings.ToLower(strings.TrimSpace(health)) {
		case "red":
			return "X", ToneFail
		case "yellow":
			return "!", ToneWarn
		case "green":
			return "*", TonePass
		default:
			return ".", ToneDim
		}
	}
	if strings.EqualFold(status, "close") || strings.EqualFold(status, "closed") {
		return "◌", ToneDim
	}
	switch strings.ToLower(strings.TrimSpace(health)) {
	case "red":
		return "✖", ToneFail
	case "yellow":
		return "▲", ToneWarn
	case "green":
		return "●", TonePass
	default:
		return "·", ToneDim
	}
}

func shardStateTone(sh client.ShardInfo) CellTone {
	switch strings.ToUpper(strings.TrimSpace(sh.State)) {
	case "UNASSIGNED":
		if sh.Primary {
			return ToneFail
		}
		return ToneWarn
	case "INITIALIZING", "RELOCATING":
		return ToneWarn
	case "STARTED":
		return TonePass
	default:
		return ToneDefault
	}
}

func deletedDocsPercent(docs, deleted int64) float64 {
	if deleted <= 0 {
		return 0
	}
	total := docs + deleted
	if total <= 0 {
		return 0
	}
	return (float64(deleted) * 100.0) / float64(total)
}

func (m Model) formatIndexAliasesCell(indexName string) (string, CellTone) {
	d, _ := m.derivedSnapshot()
	if sum, ok := d.byIndex[indexName]; ok && sum.cellText != "" {
		return sum.cellText, sum.cellTone
	}
	if strings.HasPrefix(indexName, ".ds-") {
		return "[DS] data stream", ToneDim
	}
	return "-", ToneDim
}

// writeAliasForIndex returns a non-colliding write alias pointing to indexName, or "" if none.
func (m Model) writeAliasForIndex(indexName string) string {
	d, _ := m.derivedSnapshot()
	if sum, ok := d.byIndex[indexName]; ok {
		return sum.nonCollidingWriteAlias
	}
	return ""
}

func (m Model) primaryAliasForIndex(indexName string) string {
	d, _ := m.derivedSnapshot()
	if sum, ok := d.byIndex[indexName]; ok {
		return sum.primaryAlias
	}
	return ""
}

func (m Model) renderCommandDrawerLines(maxH int) []string {
	st := m.styles
	s := redact.SanitizeInline
	w := max(1, m.width)
	items := m.filteredPaletteItems()
	hdr := renderBandBetween("COMMAND PALETTE", "Enter execute · Tab complete · Esc close", w, st)
	lines := []string{hdr}
	if len(items) == 0 {
		lines = append(lines, renderSurfaceLine("  (custom command - press Enter to run)", w, st.Masthead2, st.Color))
		return lines
	}
	sel := min(max(0, m.paletteSel), len(items)-1)
	limit := max(1, maxH-1)
	offset := 0
	if sel >= limit {
		offset = sel - limit + 1
	}
	for i := offset; i < min(len(items), offset+limit); i++ {
		it := items[i]
		hk := ""
		if it.Hotkey != "" {
			hk = "[" + s(it.Hotkey) + "]"
		}
		cleanCmd := s(it.Command)
		cleanDesc := s(it.Desc)
		prefix := " "
		if !st.Color {
			if i == sel {
				prefix = "> "
			} else {
				prefix = "  "
			}
		}
		cmdCell := render.PadRight(":"+render.Truncate(cleanCmd, 18), 19)
		descW := max(12, min(48, w-len(prefix)-19-10))
		descCell := render.PadRight(render.Truncate(cleanDesc, descW), descW)
		rowPlain := fmt.Sprintf("%s%s %s %8s", prefix, cmdCell, descCell, hk)
		if i == sel {
			lines = append(lines, renderSurfaceLine(rowPlain, w, st.SelectedRow, st.Color))
		} else {
			lines = append(lines, renderSurfaceLine(rowPlain, w, st.Masthead2, st.Color))
		}
	}
	return lines
}

func (m Model) renderConfirmDrawerLines(maxH int) []string {
	st := m.styles
	s := redact.SanitizeInline
	w := max(1, m.width)
	_ = maxH
	confirmTitle := "▲ CONFIRM MUTATING CLUSTER REQUEST ([RW] UNLOCKED)"
	if !st.Color {
		confirmTitle = "! CONFIRM MUTATING CLUSTER REQUEST ([RW] UNLOCKED)"
	}
	lines := []string{
		renderBandBetween(confirmTitle, "Press y to execute · n or Esc to cancel", w, st),
		renderSurfaceLine(fmt.Sprintf("  Method: %s    Path: %s", s(m.pendingMethod), s(redact.URL(m.pendingPath))), w, st.Masthead1RW, st.Color),
	}
	if strings.TrimSpace(m.pendingBody) != "" {
		lines = append(lines, renderSurfaceLine("  Body:   "+render.Truncate(s(m.pendingBody), max(16, w-12)), w, st.Masthead1RW, st.Color))
	}
	return lines
}

func (m Model) renderProfilesDrawerLines(maxH int) []string {
	st := m.styles
	s := redact.SanitizeInline
	w := max(1, m.width)
	hdr := renderBandBetween("PROFILES (switches to [RO])", s(m.configPath), w, st)
	if len(m.profileList) == 0 {
		return []string{
			hdr,
			renderSurfaceLine("  No saved profiles. Run: es9s profile add <name> --url https://...", w, st.Masthead2, st.Color),
		}
	}
	cols := []Column{
		{Title: "CUR", MinWidth: 3, Weight: 0},
		{Title: "PROFILE", MinWidth: 16, Weight: 2},
		{Title: "URL", MinWidth: 28, Weight: 4},
		{Title: "AUTH", MinWidth: 10, Weight: 1},
	}
	tRows := make([]TableRow, 0, len(m.profileList))
	for _, p := range m.profileList {
		cur := ""
		if p.Active {
			cur = "★"
		}
		tRows = append(tRows, TableRow{
			Key: p.Name,
			Cells: []Cell{
				{Text: cur, Tone: ToneAccent},
				{Text: s(p.Name), Tone: ToneBright},
				{Text: s(p.URL), Tone: ToneDefault},
				{Text: s(p.AuthKind), Tone: ToneDim},
			},
		})
	}
	ts := TableState{Selected: m.profileSel}
	bodyH := min(max(2, maxH-1), len(tRows)+1)
	body := renderStyledTable(cols, tRows, &ts, w, bodyH, "No profiles", st)
	selRel := ts.Selected - ts.Offset
	for idx := 1; idx < len(body); idx++ {
		if idx-1 == selRel {
			continue
		}
		body[idx] = renderSurfaceLine(body[idx], w, st.Masthead2, st.Color)
	}
	return append([]string{hdr}, body...)
}

func (m Model) helpLines() []string {
	st := m.styles
	descW := max(20, m.width-32)
	indent := strings.Repeat(" ", 31)
	var out []string
	out = append(out, " "+st.Title.Render("es9s - Keybindings & Workflow Reference"), "")
	for _, sec := range helpSections {
		out = append(out, " "+st.Section.Render(sec.Title))
		for _, r := range sec.Rows {
			keyCol := st.Key.Render(render.PadRight(r.Key, 28))
			wrapped := render.WrapLine(r.Desc, descW)
			if len(wrapped) == 0 {
				out = append(out, "  "+keyCol)
				continue
			}
			out = append(out, "  "+keyCol+" "+wrapped[0])
			for _, cont := range wrapped[1:] {
				out = append(out, indent+cont)
			}
		}
		out = append(out, "")
	}
	return out
}

func (m Model) renderHelpLines(bodyHeight int) []string {
	return sliceAndClampLines(m.helpLines(), m.helpScroll, bodyHeight, max(1, m.width), -1, m.styles)
}

func renderBandBetween(left, right string, width int, st ui.Styles) string {
	return composeBarBetween(" "+left, right+" ", width, st.BandHeader, st.Color)
}

func composeBarBetween(left, right string, width int, barStyle lipgloss.Style, hasColor bool) string {
	if width <= 0 {
		return ""
	}
	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+rw+1 > width {
		availRight := max(0, width-lw-1)
		if availRight < 4 {
			return renderSurfaceLine(left, width, barStyle, hasColor)
		}
		right = render.Truncate(right, availRight)
		rw = lipgloss.Width(right)
	}
	gap := max(1, width-lw-rw)
	return renderSurfaceLine(left+strings.Repeat(" ", gap)+right, width, barStyle, hasColor)
}

// composeBarRightPriority preserves right-pinned scope/filter/position telemetry (1/12)
// on narrow 84-col terminals by truncating left navigation if needed rather than right.
func composeBarRightPriority(left, right string, width int, barStyle lipgloss.Style, hasColor bool) string {
	if width <= 0 {
		return ""
	}
	if right == "" {
		return renderSurfaceLine(left, width, barStyle, hasColor)
	}
	rw := lipgloss.Width(right)
	if rw >= width-4 {
		return composeBarBetween(left, right, width, barStyle, hasColor)
	}
	lw := lipgloss.Width(left)
	if lw+rw+1 > width {
		left = render.Truncate(left, max(1, width-rw-1))
		lw = lipgloss.Width(left)
	}
	gap := max(1, width-lw-rw)
	return renderSurfaceLine(left+strings.Repeat(" ", gap)+right, width, barStyle, hasColor)
}

func padLinesToHeight(lines []string, height int) []string {
	if height <= 0 {
		return nil
	}
	if len(lines) >= height {
		return lines[:height]
	}
	out := make([]string, height)
	copy(out, lines)
	return out
}
