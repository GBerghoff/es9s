package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// InspectorTab identifies the active sub-tab inside the synchronized Split Inspector.
type InspectorTab string

const (
	InspIndexMappings InspectorTab = "mappings"
	InspIndexDocs     InspectorTab = "docs"
	InspIndexSettings InspectorTab = "settings"
	InspNodePools     InspectorTab = "pools"
	InspNodeHot       InspectorTab = "hot"
	InspShardExplain  InspectorTab = "explain"
	InspTaskDetail    InspectorTab = "task"
	InspCustom        InspectorTab = "custom"
)

type inspectorCacheEntry struct {
	title    string
	lines    []string
	rawJSON  string
	mappings []render.FieldMapping
}

type detailResultMsg struct {
	profileGen int
	cacheKey   string
	tab        InspectorTab
	targetKey  string
	title      string
	lines      []string
	rawJSON    string
	mappings   []render.FieldMapping
	err        error
}

func defaultInspectorTabForView(v ViewID) InspectorTab {
	switch v {
	case ViewIndices, ViewAliases:
		return InspIndexMappings
	case ViewNodes:
		return InspNodePools
	case ViewShards:
		return InspShardExplain
	case ViewTasks:
		return InspTaskDetail
	default:
		return InspCustom
	}
}

type inspectorSubTab struct {
	key   string
	tab   InspectorTab
	label string
	short string
}

func inspectorSubTabsForView(v ViewID, active InspectorTab) []inspectorSubTab {
	if active == InspCustom {
		return nil
	}
	switch v {
	case ViewIndices, ViewAliases:
		return []inspectorSubTab{
			{"m", InspIndexMappings, "Mappings", "Map"},
			{"d", InspIndexDocs, "Sample Docs", "Docs"},
			{"i", InspIndexSettings, "Settings", "Set"},
		}
	case ViewNodes:
		return []inspectorSubTab{
			{"p", InspNodePools, "Thread Pools", "Pools"},
			{"H", InspNodeHot, "Hot Threads", "Hot"},
		}
	case ViewShards:
		return []inspectorSubTab{
			{"e", InspShardExplain, "Allocation Explain", "Explain"},
		}
	case ViewTasks:
		return []inspectorSubTab{
			{"d", InspTaskDetail, "Task Detail", "Task"},
		}
	default:
		return nil
	}
}

func (m *Model) closeInspector() {
	m.inspectorOpen = false
	m.inspectorZoom = false
	m.inspectorFocused = false
	m.inspectorLoading = false
	m.inspectorWrapSet = false
	m.inspectorWrap = false
	m.inspectorSearch = ""
	m.inspectorMatches = nil
	m.inspectorMatchIdx = 0
	m.inspectorCustomCmd = nil
}

// syncInspectorForSelection updates the open Split Inspector whenever the active row or sub-tab changes.
func (m *Model) syncInspectorForSelection(forceNetwork bool) tea.Cmd {
	if !m.inspectorOpen {
		return nil
	}
	if m.inspectorTab == InspCustom {
		if forceNetwork && m.inspectorCustomCmd != nil {
			m.inspectorLoading = true
			return m.inspectorCustomCmd
		}
		return nil
	}

	switch m.activeView {
	case ViewIndices, ViewAliases:
		if m.inspectorTab != InspIndexMappings && m.inspectorTab != InspIndexDocs && m.inspectorTab != InspIndexSettings {
			m.inspectorTab = InspIndexMappings
		}
	case ViewNodes:
		if m.inspectorTab != InspNodePools && m.inspectorTab != InspNodeHot {
			m.inspectorTab = InspNodePools
		}
	case ViewShards:
		m.inspectorTab = InspShardExplain
	case ViewTasks:
		m.inspectorTab = InspTaskDetail
	default:
		return nil
	}

	targetKey, cmdBuilder := m.resolveInspectorTarget(forceNetwork)
	if targetKey == "" {
		m.inspectorTitle = "No item selected"
		m.inspectorLines = []string{m.styles.Dim.Render(" (select a row to inspect)")}
		m.inspectorRawJSON = ""
		m.inspectorLoading = false
		return nil
	}

	cacheKey := fmt.Sprintf("%d:%s:%s", m.profileGen, m.inspectorTab, targetKey)
	if !forceNetwork && m.inspectorCache != nil {
		if entry, ok := m.inspectorCache[cacheKey]; ok {
			if m.inspectorCacheKey != cacheKey {
				m.inspectorScroll = 0
			}
			m.inspectorCacheKey = cacheKey
			m.inspectorTitle = entry.title
			m.inspectorLines = entry.lines
			m.inspectorRawJSON = entry.rawJSON
			m.inspectorLoading = false
			m.recomputeInspectorMatches()
			return nil
		}
	}

	if cmdBuilder == nil {
		return nil
	}
	m.inspectorCacheKey = cacheKey
	m.inspectorLoading = true
	m.inspectorScroll = 0
	return cmdBuilder(cacheKey)
}

func (m *Model) resolveInspectorTarget(forceNetwork bool) (string, func(cacheKey string) tea.Cmd) {
	switch m.activeView {
	case ViewIndices:
		idx := m.selectedIndexName()
		if idx == "" {
			return "", nil
		}
		return idx, func(ck string) tea.Cmd {
			return m.fetchIndexInspectorCmd(ck, idx, m.inspectorTab)
		}

	case ViewAliases:
		al, ok := m.selectedAlias()
		if !ok {
			return "", nil
		}
		return al.Index, func(ck string) tea.Cmd {
			return m.fetchIndexInspectorCmd(ck, al.Index, m.inspectorTab)
		}

	case ViewNodes:
		nodeName := m.selectedNodeName()
		if nodeName == "" {
			return "", nil
		}
		// Render live in-memory thread pools and rej/s immediately on snapshot ticks unless forceNetwork is set.
		if m.inspectorTab == InspNodePools && !forceNetwork && len(m.threadPools) > 0 {
			var nodePools []client.ThreadPoolInfo
			for _, tp := range m.threadPools {
				if tp.NodeName == nodeName {
					nodePools = append(nodePools, tp)
				}
			}
			if len(nodePools) > 0 {
				entry := inspectorCacheEntry{
					title:   "Thread Pools · " + redact.SanitizeInline(nodeName),
					lines:   formatThreadPoolsWithRates(nodePools, m.poolRates, m.styles),
					rawJSON: marshalPrettySafe(nodePools),
				}
				ck := fmt.Sprintf("%d:%s:%s", m.profileGen, InspNodePools, nodeName)
				if m.inspectorCache == nil {
					m.inspectorCache = make(map[string]inspectorCacheEntry)
				}
				m.inspectorCache[ck] = entry
				return nodeName, nil
			}
		}
		return nodeName, func(ck string) tea.Cmd {
			return m.fetchNodeInspectorCmd(ck, nodeName, m.inspectorTab)
		}

	case ViewShards:
		sh, ok := m.selectedShard()
		if !ok {
			return "", nil
		}
		tKey := fmt.Sprintf("%s#%d#%s#%s", sh.Index, sh.Shard, sh.PriRep, sh.State)
		return tKey, func(ck string) tea.Cmd {
			return m.fetchShardExplainInspectorCmd(ck, sh)
		}

	case ViewTasks:
		tk, ok := m.selectedTask()
		if !ok {
			return "", nil
		}
		entry := m.buildTaskInspectorEntry(tk)
		if m.inspectorCache == nil {
			m.inspectorCache = make(map[string]inspectorCacheEntry)
		}
		ck := fmt.Sprintf("%d:%s:%s", m.profileGen, InspTaskDetail, tk.TaskID)
		m.inspectorCache[ck] = entry
		m.inspectorCacheKey = ck
		m.inspectorTitle = entry.title
		m.inspectorLines = entry.lines
		m.inspectorRawJSON = entry.rawJSON
		m.inspectorLoading = false
		m.recomputeInspectorMatches()
		return tk.TaskID, nil
	}
	return "", nil
}

func (m Model) buildTaskInspectorEntry(t client.TaskInfo) inspectorCacheEntry {
	st := m.styles
	s := redact.SanitizeInline
	rawJSON := marshalPrettySafe(t)
	cancelCmd := fmt.Sprintf("es9s req POST '/_tasks/%s/_cancel' --allow-write", safeTaskPathID(t.TaskID))

	lines := []string{
		fmt.Sprintf(" %s %s", st.Key.Render("Task ID:    "), st.Title.Render(s(t.TaskID))),
		fmt.Sprintf(" %s %s", st.Key.Render("Node:       "), s(t.Node)),
		fmt.Sprintf(" %s %s", st.Key.Render("Action:     "), s(t.Action)),
		fmt.Sprintf(" %s %s", st.Key.Render("Type:       "), s(t.Type)),
		fmt.Sprintf(" %s %s", st.Key.Render("Running:    "), st.Warn.Render(s(t.RunningTime))),
	}
	if t.ParentTaskID != "" {
		lines = append(lines, fmt.Sprintf(" %s %s", st.Key.Render("Parent Task:"), s(t.ParentTaskID)))
	}
	if t.StartTime != "" {
		lines = append(lines, fmt.Sprintf(" %s %s", st.Key.Render("Started:    "), s(t.StartTime)))
	}
	lines = append(lines,
		"",
		" "+st.Section.Render("DESCRIPTION"),
		" "+s(t.Description),
		"",
		" "+st.Section.Render("CANCEL TASK"),
		" "+st.Accent.Render(cancelCmd),
	)
	return inspectorCacheEntry{
		title:   "Task " + s(t.TaskID),
		lines:   lines,
		rawJSON: rawJSON,
	}
}

func (m Model) fetchIndexInspectorCmd(cacheKey, index string, tab InspectorTab) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	knownDateField := m.detectCachedDateField(index)

	return func() tea.Msg {
		if c == nil {
			return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: index, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 10*time.Second))
		defer cancel()

		switch tab {
		case InspIndexMappings:
			raw, err := c.IndexMappings(ctx, index)
			if err != nil {
				return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: index, err: err}
			}
			flat := render.FlattenMappings(raw)
			rawJSON := marshalPrettySafe(raw)
			lines := formatMappingsInspectorLines(flat, rawJSON, st)
			return detailResultMsg{
				profileGen: gen,
				cacheKey:   cacheKey,
				tab:        tab,
				targetKey:  index,
				title:      fmt.Sprintf("Mappings · %s (%d fields)", redact.SanitizeInline(index), len(flat)),
				lines:      lines,
				rawJSON:    rawJSON,
				mappings:   flat,
			}

		case InspIndexSettings:
			raw, err := c.IndexSettings(ctx, index)
			if err != nil {
				return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: index, err: err}
			}
			rawJSON := marshalPrettySafe(raw)
			formatted := render.FormatJSON([]byte(rawJSON), st)
			return detailResultMsg{
				profileGen: gen,
				cacheKey:   cacheKey,
				tab:        tab,
				targetKey:  index,
				title:      "Settings · " + redact.SanitizeInline(index),
				lines:      strings.Split(strings.TrimRight(formatted, "\n"), "\n"),
				rawJSON:    rawJSON,
			}

		default: // InspIndexDocs
			sortExpr := ""
			if knownDateField != "" {
				sortExpr = knownDateField + ":desc"
			}
			sr, err := c.Search(ctx, index, "", nil, 10, sortExpr, nil)
			if err != nil && sortExpr != "" {
				sr, err = c.Search(ctx, index, "", nil, 10, "", nil)
				sortExpr = ""
			}
			if err != nil {
				return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: index, err: err}
			}
			compacted := render.CompactSearchHits(sr.Hits)
			rawJSON := marshalPrettySafe(compacted)
			formatted := render.FormatJSON([]byte(rawJSON), st)
			sortNote := "shard order"
			if sortExpr != "" {
				sortNote = "newest by " + redact.SanitizeInline(knownDateField)
			}
			hdr := st.Dim.Render(fmt.Sprintf(" %d total hits · showing %d (%s · vectors compacted)", sr.TotalHits, len(compacted), sortNote))
			lines := append([]string{hdr}, strings.Split(strings.TrimRight(formatted, "\n"), "\n")...)
			return detailResultMsg{
				profileGen: gen,
				cacheKey:   cacheKey,
				tab:        tab,
				targetKey:  index,
				title:      "Sample Docs · " + redact.SanitizeInline(index),
				lines:      lines,
				rawJSON:    rawJSON,
			}
		}
	}
}

func formatMappingsInspectorLines(flat []render.FieldMapping, rawJSON string, st ui.Styles) []string {
	s := redact.SanitizeInline
	if len(flat) == 0 {
		return []string{st.Dim.Render(" (no explicit field mappings defined)")}
	}
	lines := make([]string, 0, len(flat)+8)
	for _, f := range flat {
		pathStr := s(f.Path)
		typStr := s(f.Type)
		var badges []string
		if f.NestedParent != "" {
			badges = append(badges, st.Warn.Render(fmt.Sprintf("nested!(%s)", s(f.NestedParent))))
		} else if typStr == "nested" {
			badges = append(badges, st.Warn.Render("nested!"))
		}
		if len(f.Subfields) > 0 {
			cleanSubs := make([]string, len(f.Subfields))
			for i, sf := range f.Subfields {
				cleanSubs[i] = s(sf)
			}
			badges = append(badges, st.Dim.Render("."+strings.Join(cleanSubs, ", .")))
		}
		if f.Meta != "" {
			badges = append(badges, st.Dim.Render(s(f.Meta)))
		}
		typeStyled := st.Accent.Render(fmt.Sprintf("%-15s", typStr))
		if f.NestedParent != "" || typStr == "nested" {
			typeStyled = st.Warn.Render(fmt.Sprintf("%-15s", typStr))
		}
		meta := ""
		if len(badges) > 0 {
			meta = " " + strings.Join(badges, " ")
		}
		lines = append(lines, fmt.Sprintf(" %-22s %s%s", pathStr, typeStyled, meta))
	}
	if rawJSON != "" {
		lines = append(lines, "", " "+st.Section.Render("RAW MAPPING JSON"))
		if len(flat) > 1000 {
			lines = append(lines, st.Dim.Render(" (raw mapping JSON omitted for >1,000 fields - press y j to copy full JSON)"))
		} else {
			formatted := render.FormatJSON([]byte(rawJSON), st)
			lines = append(lines, strings.Split(strings.TrimRight(formatted, "\n"), "\n")...)
		}
	}
	return lines
}

func (m Model) detectCachedDateField(index string) string {
	fields := m.schemaCache[index]
	if len(fields) == 0 {
		return ""
	}
	preferred := []string{"@timestamp", "timestamp", "updated_at", "created_at", "time", "date"}
	for _, p := range preferred {
		for _, f := range fields {
			if strings.EqualFold(f.Path, p) && strings.Contains(f.Type, "date") && f.NestedParent == "" {
				return f.Path
			}
		}
	}
	for _, f := range fields {
		if f.Type == "date" && f.NestedParent == "" {
			return f.Path
		}
	}
	return ""
}

func (m Model) fetchNodeInspectorCmd(cacheKey, nodeName string, tab InspectorTab) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	ratesSnapshot := make(map[string]PoolRate, len(m.poolRates))
	for k, v := range m.poolRates {
		ratesSnapshot[k] = v
	}

	return func() tea.Msg {
		if c == nil {
			return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: nodeName, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 15*time.Second))
		defer cancel()

		if tab == InspNodeHot {
			ht, err := c.NodeHotThreads(ctx, nodeName)
			if err != nil {
				return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: nodeName, err: err}
			}
			txt := strings.TrimRight(render.HotThreadsText(ht, st), "\n")
			return detailResultMsg{
				profileGen: gen,
				cacheKey:   cacheKey,
				tab:        tab,
				targetKey:  nodeName,
				title:      "Hot Threads · " + redact.SanitizeInline(nodeName),
				lines:      strings.Split(txt, "\n"),
				rawJSON:    redact.SanitizeTerminal(ht.Raw),
			}
		}

		pools, err := c.CatThreadPool(ctx, nodeName)
		if err != nil {
			return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: tab, targetKey: nodeName, err: err}
		}
		rawJSON := marshalPrettySafe(pools)
		lines := formatThreadPoolsWithRates(pools, ratesSnapshot, st)
		return detailResultMsg{
			profileGen: gen,
			cacheKey:   cacheKey,
			tab:        tab,
			targetKey:  nodeName,
			title:      "Thread Pools · " + redact.SanitizeInline(nodeName),
			lines:      lines,
			rawJSON:    rawJSON,
		}
	}
}

// formatThreadPoolsWithRates formats a compact 51-col table (omitting redundant NODE column)
// so LIVE REJ/S and BOOT REJ stay visible inside 57-col side-by-side split panes.
func formatThreadPoolsWithRates(pools []client.ThreadPoolInfo, rates map[string]PoolRate, st ui.Styles) []string {
	s := redact.SanitizeInline
	if len(pools) == 0 {
		return []string{st.Dim.Render(" (no thread pools returned)")}
	}
	hdr := fmt.Sprintf(" %-17s %5s %6s %10s %9s",
		"POOL", "ACT", "QUEUE", "LIVE REJ/S", "BOOT REJ")
	lines := []string{st.Section.Render(hdr)}

	for _, p := range pools {
		rt := rates[poolMapKey(p.NodeName, p.Name)]
		rateStr := "0/s"
		if rt.RejDelta > 0 {
			rateStr = fmt.Sprintf("+%.1f/s", rt.RejPerSec)
		}
		plain := fmt.Sprintf(" %-17s %5d %6d %10s %9d",
			render.Truncate(s(p.Name), 17),
			p.Active,
			p.Queue,
			rateStr,
			p.Rejected,
		)
		switch {
		case rt.RejDelta > 0:
			lines = append(lines, st.Fail.Render(plain))
		case p.Queue > 0 || p.Rejected > 0:
			lines = append(lines, st.Warn.Render(plain))
		case p.Active > 0:
			lines = append(lines, st.Value.Render(plain))
		default:
			lines = append(lines, st.Dim.Render(plain))
		}
	}
	return lines
}

func (m Model) fetchShardExplainInspectorCmd(cacheKey string, sh client.ShardInfo) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	flavor := client.FlavorUnknown
	if m.info != nil && m.info.Flavor != "" {
		flavor = m.info.Flavor
	}
	dataNodes := 0
	if m.health != nil {
		dataNodes = m.health.NumberOfDataNodes
	}

	return func() tea.Msg {
		if c == nil {
			return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: InspShardExplain, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 10*time.Second))
		defer cancel()

		exp, err := c.AllocationExplain(ctx, &client.ExplainRequest{
			Index:   sh.Index,
			Shard:   sh.Shard,
			Primary: sh.Primary,
		})
		if err != nil {
			return detailResultMsg{profileGen: gen, cacheKey: cacheKey, tab: InspShardExplain, err: err}
		}
		diag := doctor.TranslateExplain(exp, dataNodes, 1, []string{sh.Index})
		pruned := render.PruneExplain(exp)
		res := &render.ExplainResult{
			Flavor:    flavor,
			Raw:       pruned,
			Diagnosis: &diag,
		}
		txt := strings.TrimRight(render.ExplainText(res, st), "\n")
		pr := "r"
		if sh.Primary {
			pr = "p"
		}
		return detailResultMsg{
			profileGen: gen,
			cacheKey:   cacheKey,
			tab:        InspShardExplain,
			targetKey:  sh.Index,
			title:      fmt.Sprintf("Explain · %s [%d%s]", redact.SanitizeInline(sh.Index), sh.Shard, pr),
			lines:      indentNonEmptyLines(strings.Split(txt, "\n")),
			rawJSON:    marshalPrettySafe(res),
		}
	}
}

func formatPointDocSearchMsg(gen int, ck, index, docID string, sr *client.SearchResponse, st ui.Styles) detailResultMsg {
	compacted := render.CompactJSONBytes(sr.RawResponse)
	formatted := render.FormatJSON(compacted, st)
	return detailResultMsg{
		profileGen: gen,
		cacheKey:   ck,
		tab:        InspCustom,
		targetKey:  index,
		title:      fmt.Sprintf("Doc Lookup · %s id=%s (%d hits)", redact.SanitizeInline(index), redact.SanitizeInline(docID), sr.TotalHits),
		lines:      strings.Split(strings.TrimRight(formatted, "\n"), "\n"),
		rawJSON:    string(redact.EscapeJSONControls(compacted)),
	}
}

func (m Model) fetchPointDocCmd(index, docID string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	ck := fmt.Sprintf("%d:doc:%s:%s", gen, index, docID)

	return func() tea.Msg {
		if c == nil {
			return detailResultMsg{profileGen: gen, cacheKey: ck, tab: InspCustom, targetKey: index, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 10*time.Second))
		defer cancel()

		cleanIdx := strings.TrimLeft(strings.TrimSpace(index), "/")
		searchByID := func() (*client.SearchResponse, error) {
			dsl, _ := json.Marshal(map[string]any{
				"size":  10,
				"query": map[string]any{"ids": map[string]any{"values": []string{docID}}},
			})
			return c.Search(ctx, cleanIdx, "", dsl, 10, "", nil)
		}

		if strings.Contains(docID, "/") || strings.ContainsAny(cleanIdx, "*,") {
			sr, serr := searchByID()
			if serr != nil {
				return detailResultMsg{profileGen: gen, cacheKey: ck, tab: InspCustom, targetKey: index, err: serr}
			}
			return formatPointDocSearchMsg(gen, ck, index, docID, sr, st)
		}

		seg, _ := doctor.SafeIndexTarget(cleanIdx)
		reqPath := "/" + seg + "/_doc/" + url.PathEscape(docID)
		res, err := c.RawRequest(ctx, "GET", reqPath, nil)
		if err != nil && res != nil && (res.StatusCode == 400 || res.StatusCode == 404) {
			if sr, serr := searchByID(); serr == nil {
				if res.StatusCode == 400 || len(sr.Hits) > 0 || sr.TotalHits > 0 {
					return formatPointDocSearchMsg(gen, ck, index, docID, sr, st)
				}
			}
		}
		if err != nil && (res == nil || len(res.Body) == 0) {
			return detailResultMsg{profileGen: gen, cacheKey: ck, tab: InspCustom, targetKey: index, err: err}
		}
		compacted := render.CompactJSONBytes(res.Body)
		formatted := render.FormatJSON(compacted, st)
		return detailResultMsg{
			profileGen: gen,
			cacheKey:   ck,
			tab:        InspCustom,
			targetKey:  index,
			title:      fmt.Sprintf("GET /%s/_doc/%s (HTTP %d)", redact.SanitizeInline(index), redact.SanitizeInline(docID), res.StatusCode),
			lines:      strings.Split(strings.TrimRight(formatted, "\n"), "\n"),
			rawJSON:    string(redact.EscapeJSONControls(compacted)),
		}
	}
}

func isClosedIndexStatus(status string) bool {
	return strings.EqualFold(status, "close") || strings.EqualFold(status, "closed")
}

func (m Model) resolveMultiIndexAliasTarget(target string) string {
	if target == "" || target == "_all" || len(m.aliases) == 0 {
		return target
	}
	var matching []client.AliasInfo
	for _, a := range m.aliases {
		if a.Alias == target {
			matching = append(matching, a)
		}
	}
	if len(matching) <= 1 {
		return target
	}
	closed := make(map[string]bool)
	for _, idx := range m.indices {
		if isClosedIndexStatus(idx.Status) {
			closed[idx.Index] = true
		}
	}
	bestOpenWrite := ""
	bestOpenAny := ""
	bestFallback := ""
	for _, a := range matching {
		if bestFallback == "" || a.IsWriteIndex || a.Index > bestFallback {
			if a.IsWriteIndex || bestFallback == "" {
				bestFallback = a.Index
			}
		}
		if closed[a.Index] {
			continue
		}
		if a.IsWriteIndex && a.Index > bestOpenWrite {
			bestOpenWrite = a.Index
		}
		if a.Index > bestOpenAny {
			bestOpenAny = a.Index
		}
	}
	switch {
	case bestOpenWrite != "":
		return bestOpenWrite
	case bestOpenAny != "":
		return bestOpenAny
	case bestFallback != "":
		return bestFallback
	default:
		return target
	}
}

func isMultiIndexAnalyzeErr(body []byte, err error) bool {
	combined := strings.ToLower(string(body))
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "more than one index") ||
		strings.Contains(combined, "data stream") ||
		strings.Contains(combined, "single index") ||
		strings.Contains(combined, "concrete index")
}

func pickOpenConcreteCatIndex(list []client.IndexInfo) string {
	bestOpen := ""
	bestAny := ""
	for _, ci := range list {
		if ci.Index == "" {
			continue
		}
		if ci.Index > bestAny {
			bestAny = ci.Index
		}
		if !isClosedIndexStatus(ci.Status) && ci.Index > bestOpen {
			bestOpen = ci.Index
		}
	}
	if bestOpen != "" {
		return bestOpen
	}
	return bestAny
}

func (m Model) fetchAnalyzeCmd(index, fieldOrAnalyzer string, isAnalyzer bool, text string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	ck := fmt.Sprintf("%d:analyze:%s:%s:%v:%s", gen, index, fieldOrAnalyzer, isAnalyzer, text)
	cleanOrig := strings.TrimLeft(strings.TrimSpace(index), "/")
	resolvedTarget := m.resolveMultiIndexAliasTarget(cleanOrig)

	return func() tea.Msg {
		if c == nil {
			return detailResultMsg{profileGen: gen, cacheKey: ck, tab: InspCustom, targetKey: index, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 10*time.Second))
		defer cancel()

		bodyMap := map[string]string{"text": text}
		targetTag := "default"
		if fieldOrAnalyzer != "" {
			if isAnalyzer {
				bodyMap["analyzer"] = fieldOrAnalyzer
				targetTag = "analyzer=" + fieldOrAnalyzer
			} else {
				bodyMap["field"] = fieldOrAnalyzer
				targetTag = "field=" + fieldOrAnalyzer
			}
		}
		payload, _ := json.Marshal(bodyMap)
		reqPath := "/_analyze"
		if resolvedTarget != "" && resolvedTarget != "_all" {
			seg, _ := doctor.SafeIndexTarget(resolvedTarget)
			reqPath = "/" + seg + "/_analyze"
		}
		res, err := c.RawRequest(ctx, "POST", reqPath, payload)
		if err != nil && res != nil && res.StatusCode == 400 && cleanOrig != "" && cleanOrig != "_all" && isMultiIndexAnalyzeErr(res.Body, err) {
			if catList, cerr := c.CatIndices(ctx, cleanOrig); cerr == nil && len(catList) > 0 {
				if concrete := pickOpenConcreteCatIndex(catList); concrete != "" && concrete != resolvedTarget {
					seg, _ := doctor.SafeIndexTarget(concrete)
					reqPath = "/" + seg + "/_analyze"
					res, err = c.RawRequest(ctx, "POST", reqPath, payload)
				}
			}
		}
		if err != nil && (res == nil || len(res.Body) == 0) {
			return detailResultMsg{profileGen: gen, cacheKey: ck, tab: InspCustom, targetKey: index, err: err}
		}
		formatted := render.FormatJSON(res.Body, st)
		return detailResultMsg{
			profileGen: gen,
			cacheKey:   ck,
			tab:        InspCustom,
			targetKey:  index,
			title:      fmt.Sprintf("Analyze · %s [%s] (HTTP %d)", redact.SanitizeInline(reqPath), redact.SanitizeInline(targetTag), res.StatusCode),
			lines:      strings.Split(strings.TrimRight(formatted, "\n"), "\n"),
			rawJSON:    string(redact.EscapeJSONControls(res.Body)),
		}
	}
}

func indentNonEmptyLines(raw []string) []string {
	out := make([]string, len(raw))
	for i, l := range raw {
		if l != "" {
			out[i] = " " + l
		}
	}
	return out
}

func (m *Model) storeRestyledInspectorLines(lines []string, prev inspectorCacheEntry, cache bool) {
	m.inspectorLines = lines
	if cache && m.inspectorCacheKey != "" {
		prev.title = m.inspectorTitle
		prev.lines = lines
		prev.rawJSON = m.inspectorRawJSON
		m.inspectorCache[m.inspectorCacheKey] = prev
	}
	m.recomputeInspectorMatches()
}

func (m *Model) restyleInspectorForTheme() tea.Cmd {
	prevEntry, hadPrev := m.inspectorCache[m.inspectorCacheKey]
	m.inspectorCache = map[string]inspectorCacheEntry{}
	if !m.inspectorOpen && len(m.inspectorLines) == 0 {
		return nil
	}
	switch {
	case m.inspectorTab == InspIndexMappings && hadPrev && len(prevEntry.mappings) > 0:
		lines := formatMappingsInspectorLines(prevEntry.mappings, prevEntry.rawJSON, m.styles)
		m.storeRestyledInspectorLines(lines, prevEntry, true)
		return nil
	case m.inspectorTab == InspShardExplain && m.inspectorRawJSON != "":
		var expRes render.ExplainResult
		if json.Unmarshal([]byte(m.inspectorRawJSON), &expRes) == nil && expRes.Raw != nil {
			txt := strings.TrimRight(render.ExplainText(&expRes, m.styles), "\n")
			m.storeRestyledInspectorLines(indentNonEmptyLines(strings.Split(txt, "\n")), prevEntry, true)
			return nil
		}
	case m.inspectorTab == InspIndexDocs && m.inspectorRawJSON != "":
		formatted := render.FormatJSON([]byte(m.inspectorRawJSON), m.styles)
		body := strings.Split(strings.TrimRight(formatted, "\n"), "\n")
		if len(m.inspectorLines) > 0 {
			hdr := m.styles.Dim.Render(ansi.Strip(m.inspectorLines[0]))
			body = append([]string{hdr}, body...)
		}
		m.storeRestyledInspectorLines(body, prevEntry, true)
		return nil
	case (m.inspectorTab == InspIndexSettings || m.inspectorTab == InspCustom) && m.inspectorRawJSON != "":
		formatted := render.FormatJSON([]byte(m.inspectorRawJSON), m.styles)
		lines := strings.Split(strings.TrimRight(formatted, "\n"), "\n")
		m.storeRestyledInspectorLines(lines, prevEntry, m.inspectorTab != InspCustom)
		return nil
	case m.inspectorOpen && (m.inspectorTab == InspNodePools || m.inspectorTab == InspTaskDetail):
		return m.syncInspectorForSelection(false)
	case m.inspectorRawJSON != "" && json.Valid([]byte(m.inspectorRawJSON)):
		formatted := render.FormatJSON([]byte(m.inspectorRawJSON), m.styles)
		m.storeRestyledInspectorLines(strings.Split(strings.TrimRight(formatted, "\n"), "\n"), prevEntry, false)
		return nil
	}
	if m.inspectorOpen && m.client != nil {
		return m.syncInspectorForSelection(true)
	}
	return nil
}

func marshalPrettySafe(v any) string {
	var buf bytes.Buffer
	if err := render.WriteJSON(&buf, v); err != nil {
		return ""
	}
	return strings.TrimRight(buf.String(), "\n")
}

func (m *Model) recomputeInspectorMatches() {
	m.inspectorMatches = computeTextMatches(m.inspectorLines, m.inspectorSearch)
	if len(m.inspectorMatches) == 0 {
		m.inspectorMatchIdx = 0
		return
	}
	if m.inspectorMatchIdx >= len(m.inspectorMatches) {
		m.inspectorMatchIdx = 0
	}
}

func computeTextMatches(lines []string, needle string) []int {
	q := strings.ToLower(strings.TrimSpace(needle))
	if q == "" {
		return nil
	}
	var matches []int
	for i, l := range lines {
		plain := strings.ToLower(ansi.Strip(l))
		if strings.Contains(plain, q) {
			matches = append(matches, i)
		}
	}
	return matches
}

func (m Model) activeInspectorMatchLine() int {
	if len(m.inspectorMatches) > 0 && m.inspectorMatchIdx < len(m.inspectorMatches) {
		return m.inspectorMatches[m.inspectorMatchIdx]
	}
	return -1
}

func (m Model) cachedSoftWrapInspectorLines(width, activeMatchLine int) []string {
	if width <= 0 || len(m.inspectorLines) == 0 {
		return nil
	}
	rc := m.activeRuntimeCache()
	key := inspectorWrapCacheKey{
		cacheKey:        m.inspectorCacheKey,
		firstLinePtr:    sliceFirstPtr(m.inspectorLines),
		linesLen:        len(m.inspectorLines),
		width:           width,
		activeMatchLine: activeMatchLine,
		hasColor:        m.styles.Color,
		darkBg:          m.styles.DarkBg,
	}
	rc.mu.Lock()
	if rc.inspWrapValid && rc.inspWrapKey == key {
		wrapped := rc.inspWrapped
		rc.mu.Unlock()
		return wrapped
	}
	rc.mu.Unlock()

	wrapped := softWrapStyledLines(m.inspectorLines, width, activeMatchLine, m.styles)

	rc.mu.Lock()
	rc.inspWrapKey = key
	rc.inspWrapped = wrapped
	rc.inspWrapValid = true
	rc.mu.Unlock()
	return wrapped
}

func (m Model) shouldSoftWrapInspector() bool {
	if m.inspectorWrapSet {
		return m.inspectorWrap
	}
	if m.wrapLines || m.inspectorZoom {
		return true
	}
	switch m.inspectorTab {
	case InspShardExplain, InspTaskDetail, InspCustom:
		return true
	default:
		return false
	}
}

func stripRedundantInspectorTitlePrefix(title string, tab InspectorTab) string {
	if tab == InspTaskDetail && strings.HasPrefix(title, "Task ") {
		return strings.TrimSpace(strings.TrimPrefix(title, "Task "))
	}
	sep := strings.Index(title, " · ")
	if sep <= 0 {
		return title
	}
	switch strings.ToLower(strings.TrimSpace(title[:sep])) {
	case "mappings", "sample docs", "settings", "thread pools", "hot threads", "allocation explain", "explain", "task detail":
		return strings.TrimSpace(title[sep+len(" · "):])
	default:
		return title
	}
}

func (m Model) formatInspectorHeaderLeft(subTabs []inspectorSubTab, shortTabs bool) (string, int) {
	st := m.styles
	s := redact.SanitizeInline
	if len(subTabs) == 0 {
		parts := []string{st.Title.Render(s(m.inspectorTitle))}
		if m.inspectorLoading {
			parts = append(parts, st.Warn.Render("↻ loading…"))
		}
		joined := strings.Join(parts, "  ")
		return joined, lipgloss.Width(joined)
	}

	tabParts := make([]string, 0, len(subTabs))
	for _, tb := range subTabs {
		name := tb.label
		if shortTabs {
			name = tb.short
		}
		lbl := fmt.Sprintf("%s %s", tb.key, name)
		if tb.tab == m.inspectorTab {
			tabParts = append(tabParts, st.Title.Render("["+lbl+"]"))
		} else {
			tabParts = append(tabParts, st.Dim.Render(lbl))
		}
	}
	tabGap := "  "
	if shortTabs {
		tabGap = " "
	}
	tabsJoined := strings.Join(tabParts, tabGap)
	tabsW := lipgloss.Width(tabsJoined)

	parts := []string{tabsJoined}
	if m.inspectorLoading {
		parts = append(parts, st.Warn.Render("↻ loading…"))
	} else if clean := stripRedundantInspectorTitlePrefix(s(m.inspectorTitle), m.inspectorTab); clean != "" {
		parts = append(parts, st.Dim.Render("· "+clean))
	}
	return strings.Join(parts, tabGap), tabsW
}

func (m Model) buildInspectorHeaderBar(width int) string {
	st := m.styles
	s := redact.SanitizeInline
	subTabs := inspectorSubTabsForView(m.activeView, m.inspectorTab)

	var searchChip string
	if m.inspectorSearch != "" {
		if len(m.inspectorMatches) > 0 {
			searchChip = st.Accent.Render(fmt.Sprintf("/%s %d/%d", s(m.inspectorSearch), m.inspectorMatchIdx+1, len(m.inspectorMatches)))
		} else {
			searchChip = st.Fail.Render(fmt.Sprintf("/%s 0/0", s(m.inspectorSearch)))
		}
	}

	var rightFullParts []string
	var rightCompactParts []string
	if searchChip != "" {
		rightFullParts = append(rightFullParts, searchChip)
		rightCompactParts = append(rightCompactParts, searchChip)
	}
	zoomHint := "z zoom"
	if m.inspectorZoom {
		zoomHint = "z split"
	}
	if m.inspectorFocused {
		rightFullParts = append(rightFullParts, st.Key.Render("FOCUSED"), st.Dim.Render(zoomHint))
		rightCompactParts = append(rightCompactParts, st.Key.Render("FOCUSED"), st.Dim.Render("z"))
	} else {
		rightFullParts = append(rightFullParts, st.Dim.Render("Tab focus"), st.Dim.Render(zoomHint))
		rightCompactParts = append(rightCompactParts, st.Dim.Render("Tab·z"))
	}
	rightFull := strings.Join(rightFullParts, " · ")
	rightCompact := strings.Join(rightCompactParts, " · ")

	leftFull, tabsFullW := m.formatInspectorHeaderLeft(subTabs, false)
	if 1+lipgloss.Width(leftFull)+2+lipgloss.Width(rightFull)+1 <= width {
		return composeBarRightPriority(" "+leftFull, rightFull+" ", width, st.BandHeader, st.Color)
	}

	leftChosen := leftFull
	availLeft := width - lipgloss.Width(rightCompact) - 3
	if len(subTabs) > 0 && tabsFullW > availLeft {
		leftChosen, _ = m.formatInspectorHeaderLeft(subTabs, true)
	}
	return composeBarRightPriority(" "+leftChosen, rightCompact+" ", width, st.BandHeader, st.Color)
}

func (m Model) renderInspectorPane(width, height int) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	st := m.styles
	bar := m.buildInspectorHeaderBar(width)
	if height == 1 {
		return []string{bar}
	}

	contentH := height - 1
	if len(m.inspectorLines) == 0 {
		msg := st.Dim.Render(" Loading inspector details…")
		if !m.inspectorLoading {
			msg = st.Dim.Render(" (empty)")
		}
		return padLinesToHeight([]string{bar, render.Truncate(msg, width)}, height)
	}

	activeMatchLine := m.activeInspectorMatchLine()

	var visible []string
	if m.shouldSoftWrapInspector() {
		displayLines := m.cachedSoftWrapInspectorLines(width, activeMatchLine)
		visible = sliceLinesFixed(displayLines, m.inspectorScroll, contentH)
	} else {
		visible = sliceAndClampLines(m.inspectorLines, m.inspectorScroll, contentH, width, activeMatchLine, st)
	}
	out := make([]string, 0, height)
	out = append(out, bar)
	out = append(out, visible...)
	return padLinesToHeight(out, height)
}

func markPlainActiveMatch(plain string, width int, hasColor bool) string {
	if hasColor || width <= 0 {
		return render.Truncate(plain, width)
	}
	if strings.HasPrefix(plain, " ") {
		return render.Truncate(">"+plain[1:], width)
	}
	return render.Truncate("> "+plain, width)
}

func softWrapStyledLines(lines []string, width, highlightIdx int, st ui.Styles) []string {
	if width <= 0 {
		return nil
	}
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		segments := render.WrapLine(line, width)
		if len(segments) == 0 {
			segments = []string{""}
		}
		for segIdx, seg := range segments {
			if i == highlightIdx {
				plain := render.Truncate(ansi.Strip(seg), width)
				if segIdx == 0 {
					plain = markPlainActiveMatch(ansi.Strip(seg), width, st.Color)
				}
				out = append(out, renderSurfaceLine(plain, width, st.SelectedRow, st.Color))
			} else {
				out = append(out, render.Truncate(seg, width))
			}
		}
	}
	return out
}

func (m Model) composeAdaptiveSplit(
	width, height int,
	renderPrimary func(w, h int) []string,
) []string {
	if !m.inspectorOpen {
		return renderPrimary(width, height)
	}
	if m.inspectorZoom || height < 6 {
		return m.renderInspectorPane(width, height)
	}

	if width >= 120 {
		leftW := max(40, (width*52)/100)
		rightW := max(30, width-leftW-1)
		leftLines := renderPrimary(leftW, height)
		rightLines := m.renderInspectorPane(rightW, height)
		sep := m.styles.Divider.Render("│")
		out := make([]string, height)
		for i := 0; i < height; i++ {
			l := ""
			if i < len(leftLines) {
				l = leftLines[i]
			}
			r := ""
			if i < len(rightLines) {
				r = rightLines[i]
			}
			lw := lipgloss.Width(l)
			if lw < leftW {
				l += strings.Repeat(" ", leftW-lw)
			} else if lw > leftW {
				l = render.Truncate(l, leftW)
			}
			out[i] = l + sep + render.Truncate(r, rightW)
		}
		return out
	}

	topH := max(4, (height*54)/100)
	botH := max(3, height-topH)
	topH = height - botH
	topLines := renderPrimary(width, topH)
	botLines := m.renderInspectorPane(width, botH)
	out := make([]string, 0, height)
	out = append(out, topLines...)
	out = append(out, botLines...)
	return padLinesToHeight(out, height)
}

// sliceAndClampLines slices the visible [offset : offset+height] viewport window FIRST
// before truncating/highlighting lines, reducing 100k-line inspector/JSON scroll to O(height).
func sliceAndClampLines(lines []string, offset, height, width, highlightIdx int, st ui.Styles) []string {
	if height <= 0 {
		return nil
	}
	if len(lines) == 0 || width <= 0 {
		return make([]string, height)
	}
	maxOff := max(0, len(lines)-height)
	if offset > maxOff {
		offset = maxOff
	}
	if offset < 0 {
		offset = 0
	}
	end := min(len(lines), offset+height)
	relHighlight := -1
	if highlightIdx >= offset && highlightIdx < end {
		relHighlight = highlightIdx - offset
	}
	clamped := wrapOrClampLines(lines[offset:end], width, relHighlight, st)
	return padLinesToHeight(clamped, height)
}

func wrapOrClampLines(lines []string, width, highlightIdx int, st ui.Styles) []string {
	if width <= 0 {
		return nil
	}
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		clipped := render.Truncate(line, width)
		if i == highlightIdx {
			plain := markPlainActiveMatch(ansi.Strip(line), width, st.Color)
			clipped = renderSurfaceLine(plain, width, st.SelectedRow, st.Color)
		}
		out = append(out, clipped)
	}
	return out
}

func sliceLinesFixed(lines []string, offset, height int) []string {
	if height <= 0 {
		return nil
	}
	if len(lines) == 0 {
		return make([]string, height)
	}
	maxOff := max(0, len(lines)-height)
	if offset > maxOff {
		offset = maxOff
	}
	if offset < 0 {
		offset = 0
	}
	end := min(len(lines), offset+height)
	out := make([]string, 0, height)
	out = append(out, lines[offset:end]...)
	for len(out) < height {
		out = append(out, "")
	}
	return out
}
