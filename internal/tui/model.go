package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

const (
	refreshInterval = 5 * time.Second
	maxQueryHistory = 50
)

// Options configures optional TUI display and profile switching context.
type Options struct {
	ConfigPath  string
	ProfileName string
}

// QueryHistoryEntry records an executed Search or REST request in the current session.
type QueryHistoryEntry struct {
	RestMode bool
	Index    string
	Query    string
	Method   string
	Path     string
	Body     string
}

type profileEntry struct {
	Name     string
	URL      string
	Active   bool
	AuthKind string
}

type tickMsg struct{}

type clusterSnapshotMsg struct {
	seq        int
	info       *client.ClusterInfo
	health     *client.ClusterHealth
	doctor     *doctor.Report
	indices    []client.IndexInfo
	indicesErr error
	shards     []client.ShardInfo
	shardsErr  error
	nodes      []client.NodeInfo
	nodesErr   error
	tasks      []client.TaskInfo
	tasksErr   error
	aliases    []client.AliasInfo
	aliasesErr error
	err        error
}

type detailResultMsg struct {
	profileGen int
	title      string
	lines      []string
	err        error
}

type queryResultMsg struct {
	profileGen int
	lines      []string
	status     string
	err        error
}

// Model implements Bubble Tea v2 tea.Model for es9s.
type Model struct {
	client      *client.Client
	styles      ui.Styles
	readOnly    bool
	configPath  string
	profileName string

	width  int
	height int

	activeView ViewID
	overlay    OverlayID

	info      *client.ClusterInfo
	health    *client.ClusterHealth
	doctorRep *doctor.Report
	indices   []client.IndexInfo
	shards    []client.ShardInfo
	nodes     []client.NodeInfo
	tasks     []client.TaskInfo
	aliases   []client.AliasInfo

	loading     bool
	fetchSeq    int
	profileGen  int
	lastRefresh time.Time
	statusMsg   string
	errMsg      string

	tableStates    map[ViewID]TableState
	filters        map[ViewID]string
	doctorScroll   int
	helpScroll     int
	showSystem     bool
	unassignedOnly bool

	commandInput string
	filterInput  string

	detailTitle  string
	detailLines  []string
	detailScroll int

	queryRestMode   bool
	queryEditing    bool
	queryFocus      int
	queryIndex      string
	queryInput      string
	restMethod      string
	restPath        string
	restBody        string
	queryOutput     []string
	queryRespScroll int
	queryHistory    []QueryHistoryEntry
	queryHistoryIdx int

	profileList []profileEntry
	profileSel  int

	pendingMethod string
	pendingPath   string
	pendingBody   string
}

// NewModel constructs the root TUI Model connected to c with optional config/profile settings.
func NewModel(c *client.Client, st ui.Styles, opts ...Options) Model {
	var cfg Options
	if len(opts) > 0 {
		cfg = opts[0]
	}
	return Model{
		client:      c,
		styles:      st,
		readOnly:    c == nil || !c.AllowWrite(),
		configPath:  cfg.ConfigPath,
		profileName: cfg.ProfileName,
		width:       100,
		height:      30,
		tableStates: map[ViewID]TableState{
			ViewIndices: {SortCol: 2},
			ViewShards:  {SortCol: 0},
			ViewNodes:   {SortCol: 0},
			ViewTasks:   {SortCol: 3, SortDesc: true},
			ViewAliases: {SortCol: 0},
		},
		filters:         map[ViewID]string{},
		queryIndex:      "_all",
		queryInput:      "*",
		restMethod:      "GET",
		restPath:        "/_cluster/health",
		queryHistoryIdx: -1,
		loading:         true,
		fetchSeq:        1,
	}
}

// Init schedules initial cluster polling and periodic refresh ticks.
func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetchClusterCmd(m.fetchSeq), scheduleTickCmd())
}

func scheduleTickCmd() tea.Cmd {
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}

func cmdTimeout(c *client.Client, minDur time.Duration) time.Duration {
	if c == nil {
		return minDur
	}
	return max(minDur, c.Timeout())
}

func (m Model) fetchClusterCmd(seq int) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return clusterSnapshotMsg{seq: seq, err: errors.New("no cluster client configured")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 10*time.Second))
		defer cancel()

		info, err := c.Info(ctx)
		if err != nil {
			if client.IsHTTPForbidden(err) {
				info = &client.ClusterInfo{Flavor: client.FlavorUnknown}
			} else {
				return clusterSnapshotMsg{seq: seq, err: err}
			}
		}
		health, err := c.Health(ctx)
		if err != nil {
			return clusterSnapshotMsg{seq: seq, info: info, err: err}
		}

		var (
			indices    []client.IndexInfo
			indicesErr error
			shards     []client.ShardInfo
			shardsErr  error
			nodes      []client.NodeInfo
			nodesErr   error
			tasks      []client.TaskInfo
			tasksErr   error
			aliases    []client.AliasInfo
			aliasesErr error
			wg         sync.WaitGroup
		)
		wg.Add(5)
		go func() { defer wg.Done(); indices, indicesErr = c.CatIndices(ctx, "") }()
		go func() { defer wg.Done(); shards, shardsErr = c.CatShards(ctx, "") }()
		go func() { defer wg.Done(); nodes, nodesErr = c.CatNodes(ctx) }()
		go func() { defer wg.Done(); tasks, tasksErr = c.CatTasks(ctx) }()
		go func() { defer wg.Done(); aliases, aliasesErr = c.CatAliases(ctx, "") }()
		wg.Wait()

		if nodesErr == nil && shardsErr == nil {
			shardCounts := client.CountShardsByNode(shards)
			for i := range nodes {
				nodes[i].ShardCount = shardCounts[nodes[i].Name]
			}
		}

		rep, derr := doctor.DiagnoseSnapshot(ctx, c, doctor.Snapshot{
			Info:      info,
			Health:    health,
			Nodes:     nodes,
			NodesErr:  nodesErr,
			Shards:    shards,
			ShardsErr: shardsErr,
		})

		return clusterSnapshotMsg{
			seq:        seq,
			info:       info,
			health:     health,
			doctor:     rep,
			indices:    indices,
			indicesErr: indicesErr,
			shards:     shards,
			shardsErr:  shardsErr,
			nodes:      nodes,
			nodesErr:   nodesErr,
			tasks:      tasks,
			tasksErr:   tasksErr,
			aliases:    aliases,
			aliasesErr: aliasesErr,
			err:        derr,
		}
	}
}

// Update handles messages and updates model state.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(1, msg.Width)
		m.height = max(1, msg.Height)
		return m, nil

	case tickMsg:
		if m.loading || m.overlay == OverlayCommand || m.overlay == OverlayFilter || m.overlay == OverlayConfirmWrite || m.overlay == OverlayProfiles || (m.activeView == ViewQuery && m.queryEditing) {
			return m, scheduleTickCmd()
		}
		m.fetchSeq++
		m.loading = true
		return m, tea.Batch(m.fetchClusterCmd(m.fetchSeq), scheduleTickCmd())

	case clusterSnapshotMsg:
		if msg.seq != m.fetchSeq {
			return m, nil
		}
		m.loading = false
		if msg.info != nil {
			m.info = msg.info
		}
		if msg.health != nil {
			m.health = msg.health
		}
		if msg.doctor != nil {
			m.doctorRep = msg.doctor
		}
		if msg.indicesErr == nil {
			m.indices = msg.indices
		}
		if msg.shardsErr == nil {
			m.shards = msg.shards
		}
		if msg.nodesErr == nil {
			m.nodes = msg.nodes
		}
		if msg.tasksErr == nil {
			m.tasks = msg.tasks
		}
		if msg.aliasesErr == nil {
			m.aliases = msg.aliases
		}
		m.clampAllTableStates()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.lastRefresh = time.Now()
		return m, nil

	case detailResultMsg:
		if msg.profileGen != m.profileGen {
			return m, nil
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.detailTitle = msg.title
		m.detailLines = msg.lines
		m.detailScroll = 0
		m.overlay = OverlayDetail
		return m, nil

	case queryResultMsg:
		if msg.profileGen != m.profileGen {
			return m, nil
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			if len(msg.lines) > 0 {
				m.queryOutput = msg.lines
				m.queryRespScroll = 0
			}
			return m, nil
		}
		m.errMsg = ""
		m.statusMsg = msg.status
		m.queryOutput = msg.lines
		m.queryRespScroll = 0
		return m, nil

	case tea.PasteMsg:
		return m.handlePaste(msg.Content), nil

	case tea.KeyPressMsg:
		return m.handleKeyPress(msg)
	}

	return m, nil
}

// View renders the full Bubble Tea v2 terminal view using AltScreen.
func (m Model) View() tea.View {
	bodyHeight := max(1, m.height-4)
	body := strings.TrimRight(m.renderBody(bodyHeight), "\n")
	content := m.renderHeader() + "\n" + body + "\n" + m.renderFooter()
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}

func (m Model) handlePaste(raw string) Model {
	clean := redact.SanitizeInline(raw)
	if clean == "" {
		return m
	}
	switch m.overlay {
	case OverlayCommand:
		m.commandInput += clean
	case OverlayFilter:
		m.filterInput += clean
		m.filters[m.activeView] = m.filterInput
		m.clampActiveTableState()
	case OverlayNone:
		if m.activeView == ViewQuery && m.queryEditing {
			m.setQueryField(m.queryFocus, m.getQueryField(m.queryFocus)+clean)
		}
	}
	return m
}

func (m *Model) clampActiveTableState() {
	bodyH := max(1, m.height-6)
	if st, ok := m.tableStates[m.activeView]; ok {
		st.Clamp(m.currentRowCount(), bodyH)
		m.tableStates[m.activeView] = st
	}
}

func (m *Model) clampAllTableStates() {
	bodyH := max(1, m.height-6)
	counts := map[ViewID]int{
		ViewIndices: len(m.filteredIndices()),
		ViewShards:  len(m.filteredShards()),
		ViewNodes:   len(m.filteredNodes()),
		ViewTasks:   len(m.filteredTasks()),
		ViewAliases: len(m.filteredAliases()),
	}
	for v, cnt := range counts {
		st := m.tableStates[v]
		st.Clamp(cnt, bodyH)
		m.tableStates[v] = st
	}
}

func (m Model) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}

	if m.overlay != OverlayNone {
		return m.handleOverlayKey(msg, key)
	}

	// Query view input mode captures typing keys.
	if m.activeView == ViewQuery && m.queryEditing {
		return m.handleQueryEditingKey(msg, key)
	}

	// Global navigation keys.
	switch key {
	case "q":
		return m, tea.Quit
	case "?":
		m.helpScroll = 0
		m.overlay = OverlayHelp
		return m, nil
	case ":":
		m.overlay = OverlayCommand
		m.commandInput = ""
		return m, nil
	case "/":
		m.overlay = OverlayFilter
		m.filterInput = m.filters[m.activeView]
		return m, nil
	case "c":
		return m.openProfilesOverlay(), nil
	case "esc":
		m.errMsg = ""
		if m.filters[m.activeView] != "" {
			m.filters[m.activeView] = ""
			m.clampActiveTableState()
		}
		return m, nil
	case "r":
		m.fetchSeq++
		m.loading = true
		m.errMsg = ""
		m.statusMsg = "refreshing..."
		return m, m.fetchClusterCmd(m.fetchSeq)
	case "1":
		m.errMsg = ""
		m.activeView = ViewDoctor
		return m, nil
	case "2":
		m.errMsg = ""
		m.activeView = ViewIndices
		return m, nil
	case "3":
		m.errMsg = ""
		m.activeView = ViewShards
		return m, nil
	case "4":
		m.errMsg = ""
		m.activeView = ViewNodes
		return m, nil
	case "5":
		m.errMsg = ""
		m.activeView = ViewTasks
		return m, nil
	case "6":
		m.errMsg = ""
		m.activeView = ViewQuery
		return m, nil
	case "7":
		m.errMsg = ""
		m.activeView = ViewAliases
		return m, nil
	}

	return m.handleViewKey(key)
}

func (m Model) handleOverlayKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	bodyH := max(1, m.height-4)
	switch m.overlay {
	case OverlayConfirmWrite:
		switch key {
		case "y", "Y":
			m.overlay = OverlayNone
			method, path, body := m.pendingMethod, m.pendingPath, m.pendingBody
			m.pendingMethod, m.pendingPath, m.pendingBody = "", "", ""
			return m, m.runRawRequestCmd(method, path, body)
		case "n", "N", "esc":
			m.overlay = OverlayNone
			m.statusMsg = "write request canceled"
		}
		return m, nil

	case OverlayProfiles:
		switch key {
		case "esc", "q":
			m.overlay = OverlayNone
		case "j", "down":
			if len(m.profileList) > 0 {
				m.profileSel = min(len(m.profileList)-1, m.profileSel+1)
			}
		case "k", "up":
			m.profileSel = max(0, m.profileSel-1)
		case "enter":
			if len(m.profileList) > 0 && m.profileSel >= 0 && m.profileSel < len(m.profileList) {
				return m.switchProfile(m.profileList[m.profileSel].Name)
			}
		}
		return m, nil

	case OverlayHelp:
		maxHelpScroll := max(0, len(m.helpLines())-bodyH)
		switch key {
		case "?", "esc", "q", "enter":
			m.overlay = OverlayNone
		case "j", "down":
			m.helpScroll = min(maxHelpScroll, m.helpScroll+1)
		case "k", "up":
			m.helpScroll = max(0, m.helpScroll-1)
		case "pgdown":
			m.helpScroll = min(maxHelpScroll, m.helpScroll+bodyH)
		case "pgup":
			m.helpScroll = max(0, m.helpScroll-bodyH)
		case "g", "home":
			m.helpScroll = 0
		case "G", "end":
			m.helpScroll = maxHelpScroll
		}
		return m, nil

	case OverlayDetail:
		detailH := max(1, m.height-6)
		maxDetailScroll := max(0, len(m.detailLines)-detailH)
		switch key {
		case "esc", "q":
			m.overlay = OverlayNone
		case "j", "down":
			m.detailScroll = min(maxDetailScroll, m.detailScroll+1)
		case "k", "up":
			m.detailScroll = max(0, m.detailScroll-1)
		case "pgdown":
			m.detailScroll = min(maxDetailScroll, m.detailScroll+detailH)
		case "pgup":
			m.detailScroll = max(0, m.detailScroll-detailH)
		case "g", "home":
			m.detailScroll = 0
		case "G", "end":
			m.detailScroll = maxDetailScroll
		}
		return m, nil

	case OverlayCommand:
		switch key {
		case "esc":
			m.overlay = OverlayNone
			m.commandInput = ""
		case "enter":
			cmdText := strings.TrimSpace(m.commandInput)
			m.overlay = OverlayNone
			m.commandInput = ""
			return m.executeCommand(cmdText)
		case "ctrl+u":
			m.commandInput = ""
		case "backspace":
			m.commandInput = trimLastRune(m.commandInput)
		default:
			if txt := printableText(msg); txt != "" {
				m.commandInput += txt
			}
		}
		return m, nil

	case OverlayFilter:
		switch key {
		case "esc":
			m.overlay = OverlayNone
			m.filterInput = ""
			m.filters[m.activeView] = ""
			m.clampActiveTableState()
		case "enter":
			m.overlay = OverlayNone
			m.filters[m.activeView] = m.filterInput
			m.clampActiveTableState()
		case "ctrl+u":
			m.filterInput = ""
			m.filters[m.activeView] = ""
			m.clampActiveTableState()
		case "backspace":
			m.filterInput = trimLastRune(m.filterInput)
			m.filters[m.activeView] = m.filterInput
			m.clampActiveTableState()
		default:
			if txt := printableText(msg); txt != "" {
				m.filterInput += txt
				m.filters[m.activeView] = m.filterInput
				m.clampActiveTableState()
			}
		}
		return m, nil
	}
	return m, nil
}

func (m Model) handleQueryEditingKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	maxFields := 2
	if m.queryRestMode {
		maxFields = 3
	}
	switch key {
	case "esc":
		m.queryEditing = false
		return m, nil
	case "tab":
		m.queryFocus = (m.queryFocus + 1) % maxFields
		return m, nil
	case "shift+tab":
		m.queryFocus = (m.queryFocus - 1 + maxFields) % maxFields
		return m, nil
	case "alt+up":
		m.cycleQueryHistory(-1)
		return m, nil
	case "alt+down":
		m.cycleQueryHistory(1)
		return m, nil
	case "ctrl+r":
		return m.triggerQueryExecute()
	case "enter":
		if m.queryRestMode && m.queryFocus == 2 {
			return m, nil
		}
		return m.triggerQueryExecute()
	case "ctrl+u":
		m.setQueryField(m.queryFocus, "")
		return m, nil
	case "backspace":
		m.setQueryField(m.queryFocus, trimLastRune(m.getQueryField(m.queryFocus)))
		return m, nil
	default:
		if txt := printableText(msg); txt != "" {
			m.setQueryField(m.queryFocus, m.getQueryField(m.queryFocus)+txt)
		}
		return m, nil
	}
}

func (m Model) handleDoctorViewKey(key string) (tea.Model, tea.Cmd) {
	viewH := max(1, m.height-4)
	maxScroll := max(0, len(m.doctorLines())-viewH)
	switch key {
	case "j", "down":
		m.doctorScroll = min(maxScroll, m.doctorScroll+1)
	case "k", "up":
		m.doctorScroll = max(0, m.doctorScroll-1)
	case "pgdown":
		m.doctorScroll = min(maxScroll, m.doctorScroll+viewH)
	case "pgup":
		m.doctorScroll = max(0, m.doctorScroll-viewH)
	case "g", "home":
		m.doctorScroll = 0
	case "G", "end":
		m.doctorScroll = maxScroll
	}
	return m, nil
}

func (m Model) handleQueryViewKey(key string) (tea.Model, tea.Cmd) {
	respH := max(1, m.height-8)
	if m.queryRestMode {
		respH = max(1, m.height-9)
	}
	maxRespScroll := max(0, len(m.queryOutput)-respH)
	switch key {
	case "i", "enter":
		m.queryEditing = true
		return m, nil
	case "m", "tab":
		m.queryRestMode = !m.queryRestMode
		m.queryFocus = 0
		return m, nil
	case "ctrl+r":
		return m.triggerQueryExecute()
	case "alt+up", "[":
		m.cycleQueryHistory(-1)
		return m, nil
	case "alt+down", "]":
		m.cycleQueryHistory(1)
		return m, nil
	case "j", "down":
		m.queryRespScroll = min(maxRespScroll, m.queryRespScroll+1)
	case "k", "up":
		m.queryRespScroll = max(0, m.queryRespScroll-1)
	case "pgdown":
		m.queryRespScroll = min(maxRespScroll, m.queryRespScroll+respH)
	case "pgup":
		m.queryRespScroll = max(0, m.queryRespScroll-respH)
	case "g", "home":
		m.queryRespScroll = 0
	case "G", "end":
		m.queryRespScroll = maxRespScroll
	}
	return m, nil
}

func (m Model) handleViewKey(key string) (tea.Model, tea.Cmd) {
	switch m.activeView {
	case ViewDoctor:
		return m.handleDoctorViewKey(key)
	case ViewQuery:
		return m.handleQueryViewKey(key)
	}

	bodyH := max(1, m.height-6)

	// Table views: Indices, Shards, Nodes, Tasks.
	rowCount := m.currentRowCount()
	st := m.tableStates[m.activeView]
	st.Clamp(rowCount, bodyH)
	switch key {
	case "j", "down":
		st.Move(1, rowCount, bodyH)
	case "k", "up":
		st.Move(-1, rowCount, bodyH)
	case "pgdown":
		st.Move(bodyH, rowCount, bodyH)
	case "pgup":
		st.Move(-bodyH, rowCount, bodyH)
	case "g", "home":
		st.Selected = 0
		st.Clamp(rowCount, bodyH)
	case "G", "end":
		st.Selected = max(0, rowCount-1)
		st.Clamp(rowCount, bodyH)
	case "o":
		cols := m.columnCount(m.activeView)
		st.SortCol = (st.SortCol + 1) % max(1, cols)
	case "O":
		st.SortDesc = !st.SortDesc
	}
	m.tableStates[m.activeView] = st

	if m.activeView == ViewIndices {
		if key == "." {
			m.showSystem = !m.showSystem
			m.clampActiveTableState()
			return m, nil
		}
		rows := m.filteredIndices()
		if len(rows) > 0 && st.Selected >= 0 && st.Selected < len(rows) {
			sel := rows[st.Selected].Index
			switch key {
			case "m":
				return m, m.fetchIndexDetailCmd(sel, "mappings")
			case "s":
				return m, m.fetchIndexDetailCmd(sel, "settings")
			case "d", "enter":
				return m, m.fetchIndexDetailCmd(sel, "docs")
			case "h":
				if isSystemIndex(sel) {
					m.showSystem = true
				}
				m.filters[ViewShards] = sel
				shSt := m.tableStates[ViewShards]
				shSt.Selected, shSt.Offset = 0, 0
				m.tableStates[ViewShards] = shSt
				m.activeView = ViewShards
				return m, nil
			}
		}
	}

	if m.activeView == ViewShards {
		switch key {
		case "u":
			m.unassignedOnly = !m.unassignedOnly
			m.clampActiveTableState()
			return m, nil
		case ".":
			m.showSystem = !m.showSystem
			m.clampActiveTableState()
			return m, nil
		}
		rows := m.filteredShards()
		if (key == "e" || key == "enter") && len(rows) > 0 && st.Selected >= 0 && st.Selected < len(rows) {
			sh := rows[st.Selected]
			return m, m.fetchShardExplainCmd(sh)
		}
	}

	if m.activeView == ViewTasks {
		rows := m.filteredTasks()
		if (key == "enter" || key == "d") && len(rows) > 0 && st.Selected >= 0 && st.Selected < len(rows) {
			return m.openTaskDetailOverlay(rows[st.Selected]), nil
		}
	}

	if m.activeView == ViewNodes {
		rows := m.filteredNodes()
		if len(rows) > 0 && st.Selected >= 0 && st.Selected < len(rows) {
			selNode := rows[st.Selected].Name
			switch key {
			case "p", "enter":
				return m, m.fetchNodeThreadPoolsCmd(selNode)
			case "t":
				return m, m.fetchNodeHotThreadsCmd(selNode)
			}
		}
	}

	if m.activeView == ViewAliases {
		rows := m.filteredAliases()
		if len(rows) > 0 && st.Selected >= 0 && st.Selected < len(rows) {
			targetIdx := rows[st.Selected].Index
			switch key {
			case "enter":
				if isSystemIndex(targetIdx) {
					m.showSystem = true
				}
				m.filters[ViewIndices] = targetIdx
				idxSt := m.tableStates[ViewIndices]
				idxSt.Selected, idxSt.Offset = 0, 0
				m.tableStates[ViewIndices] = idxSt
				m.activeView = ViewIndices
				return m, nil
			case "d":
				return m, m.fetchIndexDetailCmd(targetIdx, "docs")
			case "m":
				return m, m.fetchIndexDetailCmd(targetIdx, "mappings")
			}
		}
	}

	return m, nil
}

func (m Model) openTaskDetailOverlay(t client.TaskInfo) Model {
	s := redact.SanitizeInline
	parent := s(t.ParentTaskID)
	if parent == "" {
		parent = "-"
	}
	desc := redact.SanitizeTerminal(t.Description)
	if strings.TrimSpace(desc) == "" {
		desc = "(none)"
	}
	descLines := strings.Split(desc, "\n")
	lines := make([]string, 0, 9+len(descLines))
	lines = append(lines,
		fmt.Sprintf("Task ID:     %s", s(t.TaskID)),
		fmt.Sprintf("Parent Task: %s", parent),
		fmt.Sprintf("Node:        %s", s(t.Node)),
		fmt.Sprintf("Action:      %s", s(t.Action)),
		fmt.Sprintf("Type:        %s", s(t.Type)),
		fmt.Sprintf("Start Time:  %s", s(t.StartTime)),
		fmt.Sprintf("Running:     %s", s(t.RunningTime)),
		"",
		"Description:",
	)
	for _, ln := range descLines {
		lines = append(lines, "  "+ln)
	}
	m.errMsg = ""
	m.detailTitle = "Task: " + s(t.TaskID)
	m.detailLines = lines
	m.detailScroll = 0
	m.overlay = OverlayDetail
	return m
}

func (m Model) executeCommand(cmd string) (tea.Model, tea.Cmd) {
	c := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd), ":"))
	m.errMsg = ""
	switch c {
	case "", "none":
		return m, nil
	case "q", "quit", "exit":
		return m, tea.Quit
	case "health", "doctor", "doc", "1":
		m.activeView = ViewDoctor
	case "indices", "index", "idx", "2":
		m.activeView = ViewIndices
	case "shards", "shard", "sh", "3":
		m.activeView = ViewShards
	case "nodes", "node", "no", "4":
		m.activeView = ViewNodes
	case "tasks", "task", "5":
		m.activeView = ViewTasks
	case "query", "rest", "q6", "6":
		m.activeView = ViewQuery
	case "aliases", "alias", "al", "7":
		m.activeView = ViewAliases
	case "ctx", "context", "profile", "profiles":
		return m.openProfilesOverlay(), nil
	case "refresh", "r":
		m.fetchSeq++
		m.loading = true
		return m, m.fetchClusterCmd(m.fetchSeq)
	case "system", "sys":
		m.showSystem = !m.showSystem
	case "unassigned", "u":
		m.unassignedOnly = !m.unassignedOnly
		m.activeView = ViewShards
	case "help", "?":
		m.helpScroll = 0
		m.overlay = OverlayHelp
	default:
		m.errMsg = fmt.Sprintf("unknown command %q (try :doctor, :indices, :shards, :nodes, :tasks, :query, :aliases, :ctx, :q)", cmd)
	}
	return m, nil
}

func (m Model) triggerQueryExecute() (tea.Model, tea.Cmd) {
	m.queryEditing = false
	if !m.queryRestMode {
		idx := strings.TrimSpace(m.queryIndex)
		if idx == "" {
			idx = "_all"
		}
		q := strings.TrimSpace(m.queryInput)
		m.recordQueryHistory(QueryHistoryEntry{
			RestMode: false,
			Index:    idx,
			Query:    q,
		})
		return m, m.runSearchCmd(idx, q)
	}

	method := strings.ToUpper(strings.TrimSpace(m.restMethod))
	if method == "" {
		method = "GET"
	}
	path := strings.TrimSpace(m.restPath)
	if path == "" {
		path = "/"
	}
	body := m.restBody

	if err := client.CheckWriteGuard(method, path, !m.readOnly); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	m.recordQueryHistory(QueryHistoryEntry{
		RestMode: true,
		Method:   method,
		Path:     path,
		Body:     body,
	})
	if !client.IsReadOnlyRequest(method, path) && !m.readOnly {
		m.pendingMethod = method
		m.pendingPath = path
		m.pendingBody = body
		m.overlay = OverlayConfirmWrite
		return m, nil
	}
	return m, m.runRawRequestCmd(method, path, body)
}

func (m Model) fetchIndexDetailCmd(index, kind string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 10*time.Second))
		defer cancel()

		safeIndex := redact.SanitizeInline(index)
		switch kind {
		case "mappings":
			mp, err := c.IndexMappings(ctx, index)
			if err != nil {
				return detailResultMsg{profileGen: gen, err: err}
			}
			flat := render.FlattenMappings(mp)
			raw, _ := json.Marshal(mp)
			lines := make([]string, 0, len(flat)+4)
			lines = append(lines, fmt.Sprintf("Flattened fields (%d):", len(flat)))
			for _, f := range flat {
				sf := ""
				if len(f.Subfields) > 0 {
					safeSubs := make([]string, len(f.Subfields))
					for i, sub := range f.Subfields {
						safeSubs[i] = redact.SanitizeInline(sub)
					}
					sf = " (" + strings.Join(safeSubs, ", ") + ")"
				}
				lines = append(lines, fmt.Sprintf("  %-34s %s%s", redact.SanitizeInline(f.Path), redact.SanitizeInline(f.Type), sf))
			}
			lines = append(lines, "", "Raw JSON:")
			lines = append(lines, strings.Split(render.FormatJSON(raw, st), "\n")...)
			return detailResultMsg{profileGen: gen, title: "Mappings: " + safeIndex, lines: lines}

		case "settings":
			cfg, err := c.IndexSettings(ctx, index)
			if err != nil {
				return detailResultMsg{profileGen: gen, err: err}
			}
			raw, _ := json.Marshal(cfg)
			return detailResultMsg{
				profileGen: gen,
				title:      "Settings: " + safeIndex,
				lines:      strings.Split(render.FormatJSON(raw, st), "\n"),
			}

		default:
			sr, err := c.Search(ctx, index, "", nil, 10, "", nil)
			if err != nil {
				return detailResultMsg{profileGen: gen, err: err}
			}
			srCopy := *sr
			srCopy.Hits = render.CompactSearchHits(sr.Hits)
			text := render.SearchText(&srCopy, st)
			return detailResultMsg{
				profileGen: gen,
				title:      "Sample Docs: " + safeIndex,
				lines:      strings.Split(strings.TrimRight(text, "\n"), "\n"),
			}
		}
	}
}

func (m Model) fetchShardExplainCmd(sh client.ShardInfo) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	dataNodes := 0
	if m.health != nil {
		dataNodes = m.health.NumberOfDataNodes
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 10*time.Second))
		defer cancel()

		exp, err := c.AllocationExplain(ctx, &client.ExplainRequest{
			Index:   sh.Index,
			Shard:   sh.Shard,
			Primary: sh.Primary,
		})
		if err != nil {
			return detailResultMsg{profileGen: gen, err: err}
		}
		pruned := render.PruneExplain(exp)
		finding := doctor.TranslateExplain(exp, dataNodes, 1, []string{sh.Index})
		res := &render.ExplainResult{
			Raw:       pruned,
			Diagnosis: &finding,
		}
		if m.info != nil {
			res.Flavor = m.info.Flavor
		}
		text := render.ExplainText(res, st)
		raw, _ := json.Marshal(pruned)
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		lines = append(lines, "", "Raw Explain JSON:")
		lines = append(lines, strings.Split(render.FormatJSON(raw, st), "\n")...)
		return detailResultMsg{
			profileGen: gen,
			title:      fmt.Sprintf("Allocation Explain: %s[%d]", redact.SanitizeInline(sh.Index), sh.Shard),
			lines:      lines,
		}
	}
}

func (m Model) fetchNodeThreadPoolsCmd(node string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 10*time.Second))
		defer cancel()

		pools, err := c.CatThreadPool(ctx, node)
		if err != nil {
			return detailResultMsg{profileGen: gen, err: err}
		}
		text := render.ThreadPoolsText(pools, st)
		return detailResultMsg{
			profileGen: gen,
			title:      "Thread Pools: " + redact.SanitizeInline(node),
			lines:      strings.Split(strings.TrimRight(text, "\n"), "\n"),
		}
	}
}

func (m Model) fetchNodeHotThreadsCmd(node string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 10*time.Second))
		defer cancel()

		res, err := c.NodeHotThreads(ctx, node)
		if err != nil {
			return detailResultMsg{profileGen: gen, err: err}
		}
		text := render.HotThreadsText(res, st)
		return detailResultMsg{
			profileGen: gen,
			title:      "Hot Threads: " + redact.SanitizeInline(node),
			lines:      strings.Split(strings.TrimRight(text, "\n"), "\n"),
		}
	}
}

func (m Model) openProfilesOverlay() Model {
	cfgPath := strings.TrimSpace(m.configPath)
	if cfgPath == "" {
		if p, err := config.DefaultPath(); err == nil {
			cfgPath = p
		}
	}
	m.configPath = cfgPath

	file, err := config.Load(cfgPath)
	if err != nil {
		m.errMsg = err.Error()
		return m
	}

	names := make([]string, 0, len(file.Profiles))
	for name := range file.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	active := m.profileName
	if active == "" {
		active = file.ActiveProfile
	}

	entries := make([]profileEntry, 0, len(names))
	sel := 0
	for i, name := range names {
		p := file.Profiles[name]
		auth := "none"
		switch {
		case p.APIKey != "":
			auth = "apikey"
		case p.Bearer != "":
			auth = "bearer"
		case p.User != "" || p.Password != "":
			auth = "basic"
		}
		if name == active {
			sel = i
		}
		entries = append(entries, profileEntry{
			Name:     name,
			URL:      redact.URL(p.URL),
			Active:   name == active,
			AuthKind: auth,
		})
	}
	m.profileList = entries
	m.profileSel = sel
	m.overlay = OverlayProfiles
	return m
}

func (m Model) switchProfile(name string) (tea.Model, tea.Cmd) {
	cfgPath := strings.TrimSpace(m.configPath)
	if cfgPath == "" {
		var err error
		cfgPath, err = config.DefaultPath()
		if err != nil {
			m.errMsg = err.Error()
			m.overlay = OverlayNone
			return m, nil
		}
	}
	file, err := config.Load(cfgPath)
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}
	resolved, err := config.Resolve(file, nil, config.Overrides{
		Profile:       name,
		AllowWrite:    false,
		AllowWriteSet: true,
	})
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}
	c, err := client.New(resolved)
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}

	if m.client != nil {
		m.client.Close()
	}
	m.client = c
	m.readOnly = true
	m.profileName = name
	m.overlay = OverlayNone
	m.errMsg = ""
	m.statusMsg = "switched to profile " + redact.SanitizeInline(name)
	m.fetchSeq++
	m.profileGen++
	m.loading = true
	m.doctorScroll = 0
	m.filters = map[ViewID]string{}
	for k, st := range m.tableStates {
		st.Selected = 0
		st.Offset = 0
		m.tableStates[k] = st
	}
	m.info = nil
	m.health = nil
	m.doctorRep = nil
	m.indices = nil
	m.shards = nil
	m.nodes = nil
	m.tasks = nil
	m.aliases = nil
	return m, m.fetchClusterCmd(m.fetchSeq)
}

func (m *Model) recordQueryHistory(entry QueryHistoryEntry) {
	if n := len(m.queryHistory); n > 0 && m.queryHistory[n-1] == entry {
		m.queryHistoryIdx = n - 1
		return
	}
	m.queryHistory = append(m.queryHistory, entry)
	if len(m.queryHistory) > maxQueryHistory {
		m.queryHistory = append([]QueryHistoryEntry(nil), m.queryHistory[len(m.queryHistory)-maxQueryHistory:]...)
	}
	m.queryHistoryIdx = len(m.queryHistory) - 1
}

func (m *Model) cycleQueryHistory(delta int) {
	n := len(m.queryHistory)
	if n == 0 {
		return
	}
	if m.queryHistoryIdx < 0 || m.queryHistoryIdx >= n {
		if delta < 0 {
			m.queryHistoryIdx = n - 1
		} else {
			m.queryHistoryIdx = 0
		}
	} else {
		m.queryHistoryIdx += delta
		if m.queryHistoryIdx < 0 {
			m.queryHistoryIdx = 0
		} else if m.queryHistoryIdx >= n {
			m.queryHistoryIdx = n - 1
		}
	}

	e := m.queryHistory[m.queryHistoryIdx]
	m.queryRestMode = e.RestMode
	if e.RestMode {
		m.restMethod = e.Method
		m.restPath = e.Path
		m.restBody = e.Body
	} else {
		m.queryIndex = e.Index
		m.queryInput = e.Query
	}
	m.queryFocus = 0
}

func (m Model) runSearchCmd(index, q string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 15*time.Second))
		defer cancel()

		var dsl []byte
		lucene := q
		if strings.HasPrefix(strings.TrimSpace(q), "{") {
			dsl = []byte(q)
			lucene = ""
		}
		sr, err := c.Search(ctx, index, lucene, dsl, 20, "", nil)
		if err != nil {
			return queryResultMsg{profileGen: gen, err: err}
		}
		formatted := render.FormatJSON(sr.RawResponse, st)
		return queryResultMsg{
			profileGen: gen,
			lines:      strings.Split(formatted, "\n"),
			status:     fmt.Sprintf("%d hits (%dms)", sr.TotalHits, sr.Took),
		}
	}
}

func (m Model) runRawRequestCmd(method, path, body string) tea.Cmd {
	c := m.client
	st := m.styles
	gen := m.profileGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout(c, 15*time.Second))
		defer cancel()

		resp, err := c.RawRequest(ctx, method, path, []byte(body))
		var lines []string
		if resp != nil && len(resp.Body) > 0 {
			lines = strings.Split(render.FormatJSON(resp.Body, st), "\n")
		}
		if err != nil {
			return queryResultMsg{profileGen: gen, lines: lines, err: err}
		}
		return queryResultMsg{
			profileGen: gen,
			lines:      lines,
			status:     fmt.Sprintf("%s %s -> HTTP %d (%dms)", resp.Method, redact.SanitizeInline(resp.Path), resp.StatusCode, resp.DurationMs),
		}
	}
}

func (m Model) currentFilter() string {
	return m.filters[m.activeView]
}

func (m Model) currentRowCount() int {
	switch m.activeView {
	case ViewIndices:
		return len(m.filteredIndices())
	case ViewShards:
		return len(m.filteredShards())
	case ViewNodes:
		return len(m.filteredNodes())
	case ViewTasks:
		return len(m.filteredTasks())
	case ViewAliases:
		return len(m.filteredAliases())
	default:
		return 0
	}
}

func (m Model) columnCount(v ViewID) int {
	switch v {
	case ViewIndices:
		return 7
	case ViewShards:
		return 8
	case ViewNodes:
		return 10
	case ViewTasks:
		return 6
	case ViewAliases:
		return 6
	default:
		return 1
	}
}

func (m Model) filteredIndices() []client.IndexInfo {
	f := m.filters[ViewIndices]
	out := make([]client.IndexInfo, 0, len(m.indices))
	for _, idx := range m.indices {
		if !m.showSystem && isSystemIndex(idx.Index) {
			continue
		}
		if !matchesFilter(f, idx.Index, idx.Health, idx.Status) {
			continue
		}
		out = append(out, idx)
	}
	st := m.tableStates[ViewIndices]
	sort.SliceStable(out, func(i, j int) bool {
		var less bool
		switch st.SortCol {
		case 0:
			less = severityRank(out[i].Health) < severityRank(out[j].Health)
		case 1:
			less = out[i].Status < out[j].Status
		case 3:
			less = out[i].Primary < out[j].Primary
		case 4:
			less = out[i].Replica < out[j].Replica
		case 5:
			less = out[i].DocsCount < out[j].DocsCount
		case 6:
			less = out[i].StoreBytes < out[j].StoreBytes
		default:
			less = out[i].Index < out[j].Index
		}
		if st.SortDesc {
			return !less
		}
		return less
	})
	return out
}

func (m Model) filteredShards() []client.ShardInfo {
	f := m.filters[ViewShards]
	explicitDot := strings.HasPrefix(strings.TrimSpace(f), ".")
	out := make([]client.ShardInfo, 0, len(m.shards))
	for _, sh := range m.shards {
		if !m.showSystem && !explicitDot && isSystemIndex(sh.Index) {
			continue
		}
		if m.unassignedOnly && sh.State != "UNASSIGNED" {
			continue
		}
		if !matchesFilter(f, sh.Index, sh.State, sh.Node, sh.UnassignedReason) {
			continue
		}
		out = append(out, sh)
	}
	st := m.tableStates[ViewShards]
	sort.SliceStable(out, func(i, j int) bool {
		var less bool
		switch st.SortCol {
		case 1:
			less = out[i].Shard < out[j].Shard
		case 2:
			less = out[i].PriRep < out[j].PriRep
		case 3:
			less = out[i].State < out[j].State
		case 4:
			less = out[i].Docs < out[j].Docs
		case 5:
			less = out[i].StoreBytes < out[j].StoreBytes
		case 6:
			less = out[i].Node < out[j].Node
		case 7:
			less = out[i].UnassignedReason < out[j].UnassignedReason
		default:
			if out[i].Index != out[j].Index {
				less = out[i].Index < out[j].Index
			} else {
				less = out[i].Shard < out[j].Shard
			}
		}
		if st.SortDesc {
			return !less
		}
		return less
	})
	return out
}

func (m Model) filteredNodes() []client.NodeInfo {
	f := m.filters[ViewNodes]
	out := make([]client.NodeInfo, 0, len(m.nodes))
	for _, n := range m.nodes {
		if !matchesFilter(f, n.Name, n.IP, n.Role) {
			continue
		}
		out = append(out, n)
	}
	st := m.tableStates[ViewNodes]
	sort.SliceStable(out, func(i, j int) bool {
		var less bool
		switch st.SortCol {
		case 1:
			less = out[i].IP < out[j].IP
		case 2:
			less = out[i].Role < out[j].Role
		case 4:
			less = out[i].CPUPercent < out[j].CPUPercent
		case 5:
			less = out[i].Load1m < out[j].Load1m
		case 6:
			less = out[i].HeapPercent < out[j].HeapPercent
		case 7:
			less = out[i].RAMPercent < out[j].RAMPercent
		case 8:
			less = out[i].DiskUsedPercent < out[j].DiskUsedPercent
		case 9:
			less = out[i].ShardCount < out[j].ShardCount
		default:
			less = out[i].Name < out[j].Name
		}
		if st.SortDesc {
			return !less
		}
		return less
	})
	return out
}

func (m Model) filteredTasks() []client.TaskInfo {
	f := m.filters[ViewTasks]
	out := make([]client.TaskInfo, 0, len(m.tasks))
	for _, t := range m.tasks {
		if !matchesFilter(f, t.Node, t.Action, t.Type, t.TaskID, t.Description) {
			continue
		}
		out = append(out, t)
	}
	st := m.tableStates[ViewTasks]
	sort.SliceStable(out, func(i, j int) bool {
		var less bool
		switch st.SortCol {
		case 0:
			less = out[i].Node < out[j].Node
		case 1:
			less = out[i].Action < out[j].Action
		case 2:
			less = out[i].Type < out[j].Type
		case 4:
			less = out[i].TaskID < out[j].TaskID
		case 5:
			less = out[i].Description < out[j].Description
		default:
			less = out[i].RunningTimeNs < out[j].RunningTimeNs
		}
		if st.SortDesc {
			return !less
		}
		return less
	})
	return out
}

func (m Model) filteredAliases() []client.AliasInfo {
	f := m.filters[ViewAliases]
	out := make([]client.AliasInfo, 0, len(m.aliases))
	for _, a := range m.aliases {
		if !matchesFilter(f, a.Alias, a.Index, a.RoutingIndex, a.RoutingSearch) {
			continue
		}
		out = append(out, a)
	}
	st := m.tableStates[ViewAliases]
	sort.SliceStable(out, func(i, j int) bool {
		var less bool
		switch st.SortCol {
		case 1:
			less = out[i].Index < out[j].Index
		case 2:
			less = out[i].IsWriteIndex && !out[j].IsWriteIndex
		case 3:
			less = out[i].HasFilter && !out[j].HasFilter
		case 4:
			less = out[i].RoutingIndex < out[j].RoutingIndex
		case 5:
			less = out[i].RoutingSearch < out[j].RoutingSearch
		default:
			if out[i].Alias != out[j].Alias {
				less = out[i].Alias < out[j].Alias
			} else {
				less = out[i].Index < out[j].Index
			}
		}
		if st.SortDesc {
			return !less
		}
		return less
	})
	return out
}

func (m Model) getQueryField(idx int) string {
	if !m.queryRestMode {
		if idx == 0 {
			return m.queryIndex
		}
		return m.queryInput
	}
	switch idx {
	case 0:
		return m.restMethod
	case 1:
		return m.restPath
	default:
		return m.restBody
	}
}

func (m *Model) setQueryField(idx int, val string) {
	if !m.queryRestMode {
		if idx == 0 {
			m.queryIndex = val
		} else {
			m.queryInput = val
		}
		return
	}
	switch idx {
	case 0:
		m.restMethod = val
	case 1:
		m.restPath = val
	default:
		m.restBody = val
	}
}

func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return ""
	}
	return string(r[:len(r)-1])
}
