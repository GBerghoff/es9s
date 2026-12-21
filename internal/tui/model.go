package tui

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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

// Options configures optional TUI display, history persistence, and profile context.
type Options struct {
	ConfigPath         string
	ProfileName        string
	HistoryPath        string
	DisableOSClipboard bool
}

type profileEntry struct {
	Name     string
	URL      string
	Active   bool
	AuthKind string
}

type tickMsg struct{}

// Model implements Bubble Tea v2 tea.Model for es9s.
type Model struct {
	client             *client.Client
	styles             ui.Styles
	readOnly           bool
	configPath         string
	profileName        string
	historyPath        string
	disableOSClipboard bool

	width  int
	height int

	activeView ViewID
	overlay    OverlayID
	navStack   []navCrumb

	info               *client.ClusterInfo
	health             *client.ClusterHealth
	lastShardHealth    client.ClusterHealth
	hasLastShardHealth bool
	doctorRep          *doctor.Report
	lastExplainFP      string
	indices            []client.IndexInfo
	shards             []client.ShardInfo
	nodes              []client.NodeInfo
	tasks              []client.TaskInfo
	aliases            []client.AliasInfo
	threadPools        []client.ThreadPoolInfo
	prevPoolTotals     map[string]int64
	poolRates          map[string]PoolRate
	nodePressure       map[string]NodePressure
	partialWarnings    []string

	loading         bool
	pollingPaused   bool
	fetchSeq        int
	profileGen      int
	profileCtx      context.Context
	profileCancel   context.CancelFunc
	lastRefresh     time.Time
	pollMs          int64
	statusMsg       string
	statusExpiresAt time.Time
	errMsg          string
	quitArmedUntil  time.Time
	lastYanked      string

	tableStates      map[ViewID]TableState
	filters          map[ViewID]string
	helpScroll       int
	showSystem       bool
	unassignedOnly   bool
	showMonitorTasks bool

	cmdEditor        LineEditor
	paletteSel       int
	popupSel         int
	filterEditor     LineEditor
	filterRevert     string
	textSearchEditor LineEditor
	textSearchRevert string
	textSearchInInsp bool

	// Synchronized Split Inspector state
	wrapLines          bool
	inspectorOpen      bool
	inspectorZoom      bool
	inspectorFocused   bool
	inspectorLoading   bool
	inspectorWrapSet   bool
	inspectorWrap      bool
	inspectorTab       InspectorTab
	inspectorCacheKey  string
	inspectorTitle     string
	inspectorLines     []string
	inspectorRawJSON   string
	inspectorScroll    int
	inspectorSearch    string
	inspectorMatches   []int
	inspectorMatchIdx  int
	inspectorCustomCmd tea.Cmd
	inspectorCache     map[string]inspectorCacheEntry
	schemaCache        map[string][]render.FieldMapping

	// 7 Query Workbench state
	queryMode               QueryMode
	queryRestMode           bool
	queryEditing            bool
	queryLoading            bool
	queryPane               QueryPane
	querySchemaOpen         bool
	querySchemaPinned       bool
	schemaFiltering         bool
	schemaFilter            LineEditor
	schemaSel               int
	targetInput             LineEditor
	methodInput             LineEditor
	pathInput               LineEditor
	queryBuf                TextBuffer
	restBodyBuf             TextBuffer
	queryEnvelope           string
	queryEnvelopeTone       CellTone
	queryRawBytes           []byte
	querySearchResp         *client.SearchResponse
	queryPipeCols           []string
	queryPipeRows           [][]string
	queryResultView         ResultViewMode
	queryRawVectors         bool
	queryFolded             bool
	queryOutput             []string
	queryRespScroll         int
	queryHitTableState      TableState
	queryHitDetailOpen      bool
	queryHitDetailUnwrapped bool
	queryHitDetailIdx       int
	queryHitDetailLines     []string
	querySearch             string
	queryMatches            []int
	queryMatchIdx           int
	queryHistory            []QueryHistoryEntry
	queryHistoryIdx         int

	profileList []profileEntry
	profileSel  int

	pendingMethod string
	pendingPath   string
	pendingBody   string

	runtimeCache *tuiRuntimeCache
}

// NewModel constructs the root TUI Model connected to c with optional config/profile settings.
func NewModel(c *client.Client, st ui.Styles, opts ...Options) Model {
	var cfg Options
	if len(opts) > 0 {
		cfg = opts[0]
	}
	histPath := resolveDefaultHistoryPath(cfg.ConfigPath, cfg.HistoryPath)
	loadedHist := loadQueryHistoryFromDisk(histPath)
	preloadedProfiles, preloadedSel, _ := loadProfileEntries(cfg.ConfigPath, cfg.ProfileName)
	profCtx, profCancel := context.WithCancel(context.Background())

	return Model{
		client:             c,
		styles:             st,
		readOnly:           c == nil || !c.AllowWrite(),
		configPath:         cfg.ConfigPath,
		profileName:        cfg.ProfileName,
		historyPath:        histPath,
		disableOSClipboard: cfg.DisableOSClipboard,
		profileCtx:         profCtx,
		profileCancel:      profCancel,
		width:              110,
		height:             32,
		activeView:         ViewTriage,
		tableStates: map[ViewID]TableState{
			ViewTriage:  {SortCol: -1},
			ViewNodes:   {SortCol: 0, SortDesc: true},
			ViewIndices: {SortCol: 0, SortDesc: false},
			ViewAliases: {SortCol: 2, SortDesc: false},
			ViewShards:  {SortCol: 2, SortDesc: false},
			ViewTasks:   {SortCol: 3, SortDesc: true},
		},
		filters:            map[ViewID]string{},
		inspectorCache:     map[string]inspectorCacheEntry{},
		schemaCache:        map[string][]render.FieldMapping{},
		poolRates:          map[string]PoolRate{},
		nodePressure:       map[string]NodePressure{},
		queryMode:          QueryModeDSL,
		queryPane:          QPaneEditor,
		querySchemaOpen:    true,
		targetInput:        NewLineEditor("_all"),
		methodInput:        NewLineEditor("GET"),
		pathInput:          NewLineEditor("/_cluster/health"),
		queryBuf:           NewTextBuffer(defaultDSLTemplate),
		restBodyBuf:        NewTextBuffer(""),
		queryHitTableState: TableState{SortCol: -1},
		queryHitDetailIdx:  -1,
		queryHistory:       loadedHist,
		queryHistoryIdx:    -1,
		profileList:        preloadedProfiles,
		profileSel:         preloadedSel,
		loading:            true,
		fetchSeq:           1,
		runtimeCache:       &tuiRuntimeCache{},
	}
}

// Init schedules initial cluster polling, periodic refresh ticks, and terminal background color detection.
func (m Model) Init() tea.Cmd {
	if m.styles.Color {
		return tea.Batch(m.fetchClusterCmd(m.fetchSeq), scheduleTickCmd(), tea.RequestBackgroundColor)
	}
	return tea.Batch(m.fetchClusterCmd(m.fetchSeq), scheduleTickCmd())
}

func scheduleTickCmd() tea.Cmd {
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}

func (m Model) activeProfileContext() context.Context {
	if m.profileCtx != nil {
		return m.profileCtx
	}
	return context.Background()
}

func (m *Model) cancelProfileContext() {
	if m.profileCancel != nil {
		m.profileCancel()
	}
}

func (m *Model) toggleQuerySchemaSidebar() {
	if m.shouldShowQuerySchemaRail(m.width) {
		m.querySchemaOpen = false
		if m.queryPane == QPaneSchema {
			m.queryPane = QPaneEditor
		}
	} else {
		m.querySchemaOpen = true
	}
	m.querySchemaPinned = true
}

func cmdTimeout(c *client.Client, minDur time.Duration) time.Duration {
	if c == nil {
		return minDur
	}
	return max(minDur, c.Timeout())
}

func (m *Model) setTimedStatus(msg string, ttl time.Duration) {
	m.statusMsg = msg
	if ttl > 0 {
		m.statusExpiresAt = time.Now().Add(ttl)
	} else {
		m.statusExpiresAt = time.Time{}
	}
}

func (m Model) activeStatusMsg() string {
	if m.statusMsg == "" {
		return ""
	}
	if !m.statusExpiresAt.IsZero() && time.Now().After(m.statusExpiresAt) {
		return ""
	}
	return m.statusMsg
}

// Update handles messages and updates model state.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(1, msg.Width)
		m.height = max(1, msg.Height)
		m.syncTableSelection(m.activeView)
		return m, nil

	case tea.BackgroundColorMsg:
		return m.handleBackgroundColor(msg.IsDark())

	case tickMsg:
		if m.shouldPauseAutoRefresh() {
			return m, scheduleTickCmd()
		}
		m.fetchSeq++
		m.loading = true
		opts := m.buildFetchOptions(m.fetchSeq, false)
		return m, tea.Batch(m.fetchClusterWithOptsCmd(opts), scheduleTickCmd())

	case clusterSnapshotMsg:
		return m.handleClusterSnapshot(msg)

	case detailResultMsg:
		return m.handleDetailResult(msg), nil

	case schemaLoadedMsg:
		if msg.profileGen == m.profileGen && msg.err == nil && len(msg.fields) > 0 {
			m.schemaCache[msg.target] = msg.fields
		}
		return m, nil

	case editorFinishedMsg:
		return m.handleEditorFinished(msg), nil

	case queryResultMsg:
		if msg.profileGen != m.profileGen {
			return m, nil
		}
		m.applyQueryResult(msg)
		if msg.wasWrite && msg.err == nil {
			m.fetchSeq++
			m.loading = true
			return m, m.fetchClusterCmd(m.fetchSeq)
		}
		return m, nil

	case tea.PasteMsg:
		return m.handlePaste(msg.Content), nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m Model) handleBackgroundColor(isDark bool) (tea.Model, tea.Cmd) {
	m.styles = ui.NewStylesWithBg(m.styles.Color, isDark)
	if rc := m.activeRuntimeCache(); rc != nil {
		rc.mu.Lock()
		rc.inspWrapValid = false
		rc.queryWrapValid = false
		rc.mu.Unlock()
	}
	cmd := m.restyleInspectorForTheme()
	m.restyleQueryOutputForTheme()
	return m, cmd
}

func (m Model) shouldPauseAutoRefresh() bool {
	if m.loading || m.pollingPaused {
		return true
	}
	switch m.overlay {
	case OverlayCommand, OverlayFilter, OverlayConfirmWrite, OverlayProfiles, OverlayYank, OverlaySort, OverlayTextSearch:
		return true
	}
	if m.activeView == ViewQuery && (m.queryEditing || m.schemaFiltering) {
		return true
	}
	return false
}

func (m Model) handleClusterSnapshot(msg clusterSnapshotMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.fetchSeq {
		return m, nil
	}
	m.loading = false
	m.pollMs = msg.pollMs
	if m.statusMsg == "refreshing…" {
		m.statusMsg = ""
	}
	if msg.info != nil {
		m.info = msg.info
	}
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.errMsg = ""

	var elapsed time.Duration
	if !m.lastRefresh.IsZero() && !msg.fetchedAt.IsZero() {
		elapsed = msg.fetchedAt.Sub(m.lastRefresh)
	}
	m.lastRefresh = msg.fetchedAt
	if m.lastRefresh.IsZero() {
		m.lastRefresh = time.Now()
	}

	m.health = msg.health
	m.doctorRep = msg.doctor
	m.lastExplainFP = msg.explainFP
	m.partialWarnings = msg.partialWarnings

	if msg.indicesErr == nil {
		m.indices = msg.indices
	}
	if msg.shardsErr == nil && !msg.shardsSkipped {
		m.shards = msg.shards
		if msg.health != nil {
			m.lastShardHealth = *msg.health
			m.hasLastShardHealth = true
		}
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
	if msg.threadPoolsErr == nil {
		m.threadPools = msg.threadPools
		m.prevPoolTotals, m.poolRates, m.nodePressure = computeThreadPoolDeltas(m.prevPoolTotals, elapsed, msg.threadPools)
	}

	_, _ = m.derivedSnapshot()
	m.syncTableSelection(m.activeView)

	// Keep open in-memory inspectors (Node Thread Pools live rej/s and Task Detail) fresh on every tick.
	if m.inspectorOpen && (m.inspectorTab == InspNodePools || m.inspectorTab == InspTaskDetail) {
		return m, m.syncInspectorForSelection(false)
	}
	return m, nil
}

func (m Model) handleDetailResult(msg detailResultMsg) Model {
	if msg.profileGen != m.profileGen {
		return m
	}
	if len(msg.mappings) > 0 && msg.targetKey != "" {
		m.schemaCache[msg.targetKey] = msg.mappings
	}
	if msg.err != nil {
		if msg.cacheKey == "" || msg.cacheKey == m.inspectorCacheKey {
			m.inspectorLoading = false
			errStr := redact.SanitizeInline(msg.err.Error())
			m.errMsg = errStr
			m.inspectorRawJSON = ""
			m.inspectorScroll = 0
			targetLbl := redact.SanitizeInline(msg.targetKey)
			if strings.Contains(strings.ToLower(errStr), "index_closed_exception") {
				if targetLbl != "" {
					m.inspectorTitle = "Closed Index · " + targetLbl
				} else {
					m.inspectorTitle = "Closed Index"
				}
				warnGlyph := "▲"
				if !m.styles.Color {
					warnGlyph = "!"
				}
				m.inspectorLines = []string{
					m.styles.Warn.Render(" " + warnGlyph + " Index is closed (index_closed_exception) - sample documents and search are unavailable while closed."),
					m.styles.Dim.Render("   Switch to m Mappings or i Settings, or open the index before querying."),
					m.styles.Dim.Render("   Detail: " + errStr),
				}
			} else {
				if targetLbl != "" {
					m.inspectorTitle = "Error · " + targetLbl
				} else {
					m.inspectorTitle = "Inspector Error"
				}
				failGlyph := "✖"
				if !m.styles.Color {
					failGlyph = "X"
				}
				m.inspectorLines = []string{
					m.styles.Fail.Render(" " + failGlyph + " " + errStr),
				}
			}
			m.recomputeInspectorMatches()
		}
		return m
	}
	entry := inspectorCacheEntry{
		title:    msg.title,
		lines:    msg.lines,
		rawJSON:  msg.rawJSON,
		mappings: msg.mappings,
	}
	if m.inspectorCache == nil {
		m.inspectorCache = make(map[string]inspectorCacheEntry)
	}
	if msg.cacheKey != "" {
		m.inspectorCache[msg.cacheKey] = entry
	}
	if msg.cacheKey == "" || msg.cacheKey == m.inspectorCacheKey {
		m.errMsg = ""
		m.inspectorLoading = false
		m.inspectorTitle = entry.title
		m.inspectorLines = entry.lines
		m.inspectorRawJSON = entry.rawJSON
		m.inspectorScroll = 0
		m.recomputeInspectorMatches()
	}
	return m
}

const maxEditorFileBytes = 4 << 20

func cleanupEditorTempPath(tempPath string) {
	if tempPath == "" {
		return
	}
	dir := filepath.Dir(tempPath)
	if strings.HasPrefix(filepath.Base(dir), "es9s-edit-") {
		_ = os.RemoveAll(dir)
		return
	}
	_ = os.Remove(tempPath)
}

func (m Model) handleEditorFinished(msg editorFinishedMsg) Model {
	if msg.tempPath != "" {
		defer cleanupEditorTempPath(msg.tempPath)
	}
	if msg.err != nil {
		m.errMsg = "External editor failed: " + redact.SanitizeInline(msg.err.Error())
		return m
	}
	if msg.tempPath == "" {
		return m
	}
	//nolint:gosec // tempPath was created in our isolated 0700 es9s-edit-* temp directory.
	f, err := os.Open(msg.tempPath)
	if err != nil {
		m.errMsg = "Read edited query: " + redact.SanitizeInline(err.Error())
		return m
	}
	data, rerr := io.ReadAll(io.LimitReader(f, maxEditorFileBytes+1))
	_ = f.Close()
	if rerr != nil {
		m.errMsg = "Read edited query: " + redact.SanitizeInline(rerr.Error())
		return m
	}
	if len(data) > maxEditorFileBytes {
		m.errMsg = "Read edited query: edited file exceeds 4 MiB limit"
		return m
	}
	updated := string(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if m.queryMode == QueryModeREST {
		if updated != m.restBodyBuf.Text() {
			m.restBodyBuf.SetText(updated)
			m.restBodyBuf.dirty = true
		}
	} else {
		if updated != m.queryBuf.Text() {
			m.queryBuf.SetText(updated)
			m.queryBuf.dirty = true
		}
	}
	m.setTimedStatus("Loaded query from external editor", 3*time.Second)
	return m
}

// View renders the fixed W × H terminal canvas (2-row masthead + padded body + anchored footer).
// Every line is strictly clamped to m.width so soft-wrapping can never push Row 1 off AltScreen.
func (m Model) View() tea.View {
	w := max(1, m.width)
	h := max(4, m.height)
	bodyHeight := max(1, h-3)

	row1, row2 := m.renderMasthead()
	bodyLines := m.renderBodyLines(bodyHeight)
	footer := m.renderFooter()

	all := make([]string, 0, h)
	all = append(all, render.Truncate(row1, w), render.Truncate(row2, w))
	for _, bl := range bodyLines {
		all = append(all, render.Truncate(bl, w))
	}
	all = append(all, render.Truncate(footer, w))

	v := tea.NewView(strings.Join(all, "\n"))
	v.AltScreen = true
	return v
}

func (m Model) handlePaste(raw string) Model {
	if raw == "" {
		return m
	}
	switch m.overlay {
	case OverlayCommand:
		m.cmdEditor.InsertText(raw)
		m.paletteSel = 0
		return m
	case OverlayFilter:
		m.filterEditor.InsertText(raw)
		m.applyLiveFilterText(m.filterEditor.Text())
		return m
	case OverlayTextSearch:
		m.textSearchEditor.InsertText(raw)
		m.applyLiveTextSearch(m.textSearchEditor.Text())
		return m
	}
	if m.activeView == ViewQuery {
		if m.queryPane == QPaneSchema && m.schemaFiltering {
			m.schemaFilter.InsertText(raw)
			m.schemaSel = 0
			return m
		}
		if !m.queryEditing {
			m.queryEditing = true
			m.queryPane = QPaneEditor
		}
		switch m.queryPane {
		case QPaneTarget:
			if m.queryMode == QueryModeREST {
				m.pathInput.InsertText(raw)
			} else {
				m.targetInput.InsertText(raw)
			}
		case QPaneMethod:
			m.methodInput.InsertText(raw)
		default:
			if m.queryMode == QueryModeREST {
				m.restBodyBuf.InsertText(raw)
			} else {
				m.queryBuf.InsertText(raw)
			}
		}
	}
	return m
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	if ks == "ctrl+c" {
		m.cancelProfileContext()
		return m, tea.Quit
	}

	if m.overlay != OverlayNone {
		return m.handleOverlayKey(msg)
	}

	if m.activeView == ViewQuery {
		if m.queryPane == QPaneSchema && m.schemaFiltering {
			return m.handleSchemaFilteringKey(msg), nil
		}
		if m.queryEditing {
			return m.handleQueryEditingKey(msg)
		}
	}

	return m.handleNormalKey(msg)
}

func (m Model) handleSchemaFilteringKey(msg tea.KeyPressMsg) Model {
	switch msg.Key().Code {
	case tea.KeyEscape, tea.KeyEnter:
		m.schemaFiltering = false
	default:
		if m.schemaFilter.HandleKey(msg) {
			m.schemaSel = 0
		}
	}
	return m
}

func (m Model) handleNormalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()

	switch {
	case ks == "q":
		if m.hasDirtyQueryDraft() && time.Now().After(m.quitArmedUntil) {
			m.quitArmedUntil = time.Now().Add(4 * time.Second)
			m.setTimedStatus("Unsaved query draft - press q again or :q to quit", 4*time.Second)
			return m, nil
		}
		m.cancelProfileContext()
		return m, tea.Quit
	case ks == "?":
		m.overlay = OverlayHelp
		m.helpScroll = 0
		return m, nil
	case ks == ":":
		m.overlay = OverlayCommand
		m.cmdEditor.Clear()
		m.paletteSel = 0
		return m, nil
	case ks == "c":
		return m.openProfilesOverlay(), nil
	case ks == "P":
		m.pollingPaused = !m.pollingPaused
		if m.pollingPaused {
			m.setTimedStatus("Background polling paused (press P to resume)", 4*time.Second)
		} else {
			m.setTimedStatus("Background polling resumed", 3*time.Second)
		}
		return m, nil
	case ks == "/":
		if m.activeView == ViewQuery && m.queryPane == QPaneSchema && m.shouldShowQuerySchemaRail(m.width) && !m.inspectorFocused {
			m.schemaFiltering = true
			return m, nil
		}
		return m.openSearchOrFilterOverlay(), nil
	case ks == "X":
		if m.inspectorOpen && m.inspectorFocused && m.inspectorSearch != "" {
			m.inspectorSearch = ""
			m.inspectorMatches = nil
			return m, nil
		}
		if m.activeView == ViewQuery && m.querySearch != "" {
			m.querySearch = ""
			m.queryMatches = nil
			return m, nil
		}
		if m.currentFilter() != "" {
			m.filters[m.activeView] = ""
			m.resetTableSelection(m.activeView)
			return m, m.syncInspectorForSelection(false)
		}
		return m, nil
	case ks == "y":
		m.overlay = OverlayYank
		m.popupSel = 0
		return m, nil
	case ks == "r":
		if m.inspectorOpen {
			m.setTimedStatus("refreshing inspector…", 3*time.Second)
			return m, m.syncInspectorForSelection(true)
		}
		m.fetchSeq++
		m.loading = true
		m.setTimedStatus("refreshing…", 5*time.Second)
		cmd := m.fetchClusterCmd(m.fetchSeq)
		if m.activeView == ViewQuery {
			return m, tea.Batch(cmd, m.ensureQuerySchemaCmd())
		}
		return m, cmd
	case k.Code == tea.KeyEscape || k.Code == tea.KeyBackspace:
		return m.handleEscapeOrBack()
	case ks >= "1" && ks <= "7":
		idx := int(ks[0] - '1')
		return m.switchWorkspace(orderedViews[idx])
	}

	// Global Inspector focus/zoom/wrap controls across all views including Triage and Query (:doc / :analyze).
	if m.inspectorOpen {
		if k.Code == tea.KeyTab {
			m.inspectorFocused = !m.inspectorFocused
			return m, nil
		}
		if ks == "z" {
			m.inspectorZoom = !m.inspectorZoom
			m.syncTableSelection(m.activeView)
			return m, nil
		}
		if ks == "w" && (m.inspectorFocused || m.inspectorZoom) {
			m.toggleInspectorSoftWrap()
			return m, nil
		}
		if m.inspectorFocused {
			return m.handleFocusedInspectorKey(msg)
		}
	}

	return m.handleViewKey(msg)
}

func (m Model) hasDirtyQueryDraft() bool {
	return m.queryBuf.Dirty() || m.restBodyBuf.Dirty()
}

func (m Model) switchWorkspace(target ViewID) (tea.Model, tea.Cmd) {
	if target == m.activeView {
		return m, nil
	}
	m.activeView = target
	m.errMsg = ""
	m.inspectorFocused = false
	m.inspectorZoom = false
	if target != ViewQuery {
		m.syncTableSelection(target)
	}
	if target == ViewTriage || target == ViewQuery {
		m.closeInspector()
	} else if m.inspectorOpen {
		m.inspectorTab = defaultInspectorTabForView(target)
		return m, m.syncInspectorForSelection(false)
	}
	if target == ViewQuery {
		return m, m.ensureQuerySchemaCmd()
	}
	return m, nil
}

func (m Model) handleEscapeOrBack() (tea.Model, tea.Cmd) {
	if m.inspectorOpen {
		if m.inspectorZoom {
			m.inspectorZoom = false
			return m, nil
		}
		if m.inspectorFocused {
			// If custom (:doc / :analyze) inspector, Esc closes it cleanly in one press.
			if m.inspectorTab == InspCustom {
				m.closeInspector()
				return m, nil
			}
			m.inspectorFocused = false
			return m, nil
		}
		m.closeInspector()
		m.syncTableSelection(m.activeView)
		return m, nil
	}
	if m.activeView == ViewQuery {
		if m.queryHitDetailOpen {
			m.queryHitDetailOpen = false
			m.queryHitDetailUnwrapped = false
			m.queryHitDetailIdx = -1
			m.queryRespScroll = 0
			m.recomputeQueryMatches()
			return m, nil
		}
		if m.querySearch != "" {
			m.querySearch = ""
			m.queryMatches = nil
			return m, nil
		}
	}
	if m.errMsg != "" {
		m.errMsg = ""
		return m, nil
	}
	// If the user typed a manual ad-hoc '/' filter on top of the current view, clear that filter first
	// before popping the breadcrumb back-stack.
	curFlt := m.currentFilter()
	isPivotScope := len(m.navStack) > 0 &&
		m.navStack[len(m.navStack)-1].targetView == m.activeView &&
		curFlt == m.navStack[len(m.navStack)-1].appliedPivotScope
	if curFlt != "" && !isPivotScope {
		m.filters[m.activeView] = ""
		m.resetTableSelection(m.activeView)
		return m, nil
	}
	if len(m.navStack) > 0 {
		crumb := m.navStack[len(m.navStack)-1]
		m.navStack = m.navStack[:len(m.navStack)-1]
		// Clean up the temporary pivot filter placed on the target view.
		if m.filters[crumb.targetView] == crumb.appliedPivotScope {
			m.filters[crumb.targetView] = crumb.targetPrevFilter
		}
		m.activeView = crumb.view
		m.filters[crumb.view] = crumb.filter
		m.unassignedOnly = crumb.unassignedOnly
		m.showSystem = crumb.showSystem
		ts := m.tableStates[crumb.view]
		ts.SelectedKey = crumb.selectedKey
		m.tableStates[crumb.view] = ts
		m.syncTableSelection(crumb.view)
		m.errMsg = ""
		return m, nil
	}
	return m, nil
}

func (m *Model) pushPivot(targetDesc, appliedScope string) {
	m.pushPivotTo(m.activeView, targetDesc, appliedScope)
}

func (m *Model) pushPivotTo(targetView ViewID, targetDesc, appliedScope string) {
	selKey := ""
	if ts, ok := m.tableStates[m.activeView]; ok {
		selKey = ts.SelectedKey
	}
	lbl := strings.ToLower(m.activeView.String())
	if targetDesc != "" {
		lbl += ":" + targetDesc
	}
	m.navStack = append(m.navStack, navCrumb{
		view:              m.activeView,
		filter:            m.filters[m.activeView],
		selectedKey:       selKey,
		unassignedOnly:    m.unassignedOnly,
		showSystem:        m.showSystem,
		targetView:        targetView,
		targetPrevFilter:  m.filters[targetView],
		appliedPivotScope: appliedScope,
		label:             lbl,
	})
	if len(m.navStack) > 16 {
		m.navStack = m.navStack[len(m.navStack)-16:]
	}
}

func (m Model) openSearchOrFilterOverlay() Model {
	if m.activeView == ViewQuery || (m.inspectorOpen && m.inspectorFocused) {
		m.overlay = OverlayTextSearch
		m.textSearchInInsp = m.inspectorOpen && m.inspectorFocused
		cur := m.querySearch
		if m.textSearchInInsp {
			cur = m.inspectorSearch
		}
		m.textSearchRevert = cur
		m.textSearchEditor = NewLineEditor(cur)
		return m
	}
	m.overlay = OverlayFilter
	cur := m.filters[m.activeView]
	m.filterRevert = cur
	m.filterEditor = NewLineEditor(cur)
	return m
}

func (m *Model) applyLiveFilterText(val string) {
	m.filters[m.activeView] = val
	ts := m.tableStates[m.activeView]
	ts.Selected = 0
	ts.Offset = 0
	ts.SelectedKey = ""
	m.tableStates[m.activeView] = ts
	m.syncTableSelection(m.activeView)
}

func (m *Model) applyLiveTextSearch(val string) {
	if m.textSearchInInsp {
		m.inspectorSearch = val
		m.recomputeInspectorMatches()
		if len(m.inspectorMatches) > 0 {
			m.inspectorScroll = m.inspectorMatches[0]
		}
		return
	}
	m.querySearch = val
	m.recomputeQueryMatches()
	if len(m.queryMatches) > 0 {
		m.queryRespScroll = m.queryMatches[0]
	}
}

func (m Model) handleOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.overlay {
	case OverlayHelp:
		return m.handleHelpOverlayKey(msg), nil
	case OverlayYank:
		return m.handleYankOverlayKey(msg)
	case OverlaySort:
		return m.handleSortOverlayKey(msg)
	case OverlayFilter:
		return m.handleFilterOverlayKey(msg)
	case OverlayTextSearch:
		return m.handleTextSearchOverlayKey(msg), nil
	case OverlayCommand:
		return m.handleCommandOverlayKey(msg)
	case OverlayConfirmWrite:
		return m.handleConfirmOverlayKey(msg)
	case OverlayProfiles:
		return m.handleProfilesOverlayKey(msg)
	}
	m.overlay = OverlayNone
	return m, nil
}

func (m Model) handleHelpOverlayKey(msg tea.KeyPressMsg) Model {
	ks := msg.String()
	k := msg.Key()
	contentH := m.bodyHeight()
	maxOff := max(0, len(m.helpLines())-contentH)
	switch {
	case k.Code == tea.KeyEscape || ks == "q" || ks == "?":
		m.overlay = OverlayNone
	case ks == "j" || k.Code == tea.KeyDown:
		m.helpScroll = min(maxOff, m.helpScroll+1)
	case ks == "k" || k.Code == tea.KeyUp:
		m.helpScroll = max(0, m.helpScroll-1)
	case k.Code == tea.KeyPgDown || ks == "ctrl+d":
		m.helpScroll = min(maxOff, m.helpScroll+contentH)
	case k.Code == tea.KeyPgUp || ks == "ctrl+u":
		m.helpScroll = max(0, m.helpScroll-contentH)
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		m.helpScroll = 0
	case ks == "G" || k.Code == tea.KeyEnd:
		m.helpScroll = maxOff
	}
	return m
}

func (m Model) handleYankOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.Key()
	ks := msg.String()
	if k.Code == tea.KeyEscape || ks == "q" {
		m.overlay = OverlayNone
		return m, nil
	}
	opts := m.buildYankOptions()
	if k.Code == tea.KeyEnter {
		if len(opts) > 0 {
			sel := min(max(0, m.popupSel), len(opts)-1)
			cmd := m.executeYank(opts[sel])
			return m, cmd
		}
		m.overlay = OverlayNone
		return m, nil
	}
	if k.Code == tea.KeyDown {
		if m.popupSel < len(opts)-1 {
			m.popupSel++
		}
		return m, nil
	}
	if k.Code == tea.KeyUp || ks == "k" {
		if m.popupSel > 0 {
			m.popupSel--
		}
		return m, nil
	}
	txt := printableText(msg)
	if len(txt) == 1 {
		r := []rune(txt)[0]
		for _, opt := range opts {
			if opt.Key == r {
				cmd := m.executeYank(opt)
				return m, cmd
			}
		}
		if r == 'j' {
			if m.popupSel < len(opts)-1 {
				m.popupSel++
			}
			return m, nil
		}
		m.overlay = OverlayNone
		m.setTimedStatus(fmt.Sprintf("No '%c' yank option in this view", r), 2500*time.Millisecond)
		return m, nil
	}
	m.overlay = OverlayNone
	return m, nil
}

func (m Model) applySortChoice(opt SortOption) (tea.Model, tea.Cmd) {
	ts, ok := m.tableStates[m.activeView]
	if !ok {
		m.overlay = OverlayNone
		return m, nil
	}
	if ts.SortCol == opt.Col {
		ts.SortDesc = !ts.SortDesc
	} else {
		ts.SortCol = opt.Col
		ts.SortDesc = opt.DefaultDesc
	}
	ts.Selected = 0
	ts.Offset = 0
	ts.SelectedKey = ""
	m.tableStates[m.activeView] = ts
	m.syncTableSelection(m.activeView)
	m.overlay = OverlayNone
	return m, m.syncInspectorForSelection(false)
}

func (m Model) reverseActiveSort() (tea.Model, tea.Cmd) {
	ts, ok := m.tableStates[m.activeView]
	if !ok {
		m.overlay = OverlayNone
		return m, nil
	}
	ts.SortDesc = !ts.SortDesc
	m.tableStates[m.activeView] = ts
	m.syncTableSelection(m.activeView)
	m.overlay = OverlayNone
	return m, m.syncInspectorForSelection(false)
}

func (m Model) handleSortOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.Key()
	ks := msg.String()
	if k.Code == tea.KeyEscape || ks == "q" {
		m.overlay = OverlayNone
		return m, nil
	}
	opts := m.buildSortOptions()
	totalRows := len(opts) + 1
	if k.Code == tea.KeyEnter {
		sel := min(max(0, m.popupSel), totalRows-1)
		if sel < len(opts) {
			return m.applySortChoice(opts[sel])
		}
		return m.reverseActiveSort()
	}
	if k.Code == tea.KeyDown || ks == "j" {
		if m.popupSel < totalRows-1 {
			m.popupSel++
		}
		return m, nil
	}
	if k.Code == tea.KeyUp || ks == "k" {
		if m.popupSel > 0 {
			m.popupSel--
		}
		return m, nil
	}
	txt := printableText(msg)
	if len(txt) == 1 {
		r := []rune(txt)[0]
		if r == 'R' {
			return m.reverseActiveSort()
		}
		for _, opt := range opts {
			if opt.Key == r {
				return m.applySortChoice(opt)
			}
		}
	}
	m.overlay = OverlayNone
	return m, nil
}

func (m Model) handleFilterOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.Key()
	switch k.Code {
	case tea.KeyEscape:
		m.applyLiveFilterText(m.filterRevert)
		m.overlay = OverlayNone
		return m, m.syncInspectorForSelection(false)
	case tea.KeyEnter:
		m.overlay = OverlayNone
		return m, m.syncInspectorForSelection(false)
	}
	if m.filterEditor.HandleKey(msg) {
		m.applyLiveFilterText(m.filterEditor.Text())
	}
	return m, nil
}

func (m Model) handleTextSearchOverlayKey(msg tea.KeyPressMsg) Model {
	k := msg.Key()
	switch k.Code {
	case tea.KeyEscape:
		m.applyLiveTextSearch(m.textSearchRevert)
		m.overlay = OverlayNone
		return m
	case tea.KeyEnter:
		m.overlay = OverlayNone
		return m
	}
	if m.textSearchEditor.HandleKey(msg) {
		m.applyLiveTextSearch(m.textSearchEditor.Text())
	}
	return m
}

func (m Model) handleCommandOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.Key()
	items := m.filteredPaletteItems()
	switch k.Code {
	case tea.KeyEscape:
		m.overlay = OverlayNone
		m.cmdEditor.Clear()
		return m, nil
	case tea.KeyUp:
		if m.paletteSel > 0 {
			m.paletteSel--
		}
		return m, nil
	case tea.KeyDown:
		if m.paletteSel < len(items)-1 {
			m.paletteSel++
		}
		return m, nil
	case tea.KeyTab:
		if len(items) > 0 {
			sel := min(max(0, m.paletteSel), len(items)-1)
			m.cmdEditor.SetText(items[sel].Command)
		}
		return m, nil
	case tea.KeyEnter:
		rawCmd := strings.TrimSpace(m.cmdEditor.Text())
		if rawCmd == "" && len(items) > 0 {
			sel := min(max(0, m.paletteSel), len(items)-1)
			rawCmd = strings.TrimSpace(items[sel].Command)
		}
		m.overlay = OverlayNone
		m.cmdEditor.Clear()
		return m.executeCommand(rawCmd)
	}
	if m.cmdEditor.HandleKey(msg) {
		m.paletteSel = 0
	}
	return m, nil
}

func (m Model) handleConfirmOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()
	switch {
	case ks == "y" || ks == "Y":
		method := m.pendingMethod
		path := m.pendingPath
		body := m.pendingBody
		m.pendingMethod, m.pendingPath, m.pendingBody = "", "", ""
		m.overlay = OverlayNone
		m.recordQueryHistory(QueryHistoryEntry{
			Profile: m.profileName,
			Mode:    QueryModeREST,
			Method:  method,
			Path:    path,
			Body:    body,
		})
		m.restBodyBuf.MarkClean()
		m.queryLoading = true
		return m, m.runRestWorkbenchCmd(method, path, body, true)
	case ks == "n" || ks == "N" || k.Code == tea.KeyEscape:
		m.pendingMethod, m.pendingPath, m.pendingBody = "", "", ""
		m.overlay = OverlayNone
		m.setTimedStatus("write cancelled", 3*time.Second)
	}
	return m, nil
}

func (m Model) handleProfilesOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()
	switch {
	case k.Code == tea.KeyEscape || ks == "q":
		m.overlay = OverlayNone
	case ks == "j" || k.Code == tea.KeyDown:
		if m.profileSel < len(m.profileList)-1 {
			m.profileSel++
		}
	case ks == "k" || k.Code == tea.KeyUp:
		if m.profileSel > 0 {
			m.profileSel--
		}
	case k.Code == tea.KeyEnter:
		if len(m.profileList) == 0 || m.profileSel < 0 || m.profileSel >= len(m.profileList) {
			m.overlay = OverlayNone
			return m, nil
		}
		return m.switchProfile(m.profileList[m.profileSel].Name)
	}
	return m, nil
}

func (m Model) bodyHeight() int {
	return max(1, max(4, m.height)-3)
}

func (m Model) inspectorViewportDims() (paneW, contentH int) {
	w := max(1, m.width)
	bh := m.bodyHeight()
	if m.inspectorZoom || bh < 6 {
		return w, max(1, bh-1)
	}
	if w >= 120 {
		leftW := max(40, (w*52)/100)
		rightW := max(30, w-leftW-1)
		return rightW, max(1, bh-1)
	}
	topH := max(4, (bh*54)/100)
	botH := max(3, bh-topH)
	return w, max(1, botH-1)
}

func (m Model) inspectorMaxScroll() int {
	paneW, contentH := m.inspectorViewportDims()
	totalLines := len(m.inspectorLines)
	if m.shouldSoftWrapInspector() {
		totalLines = len(m.cachedSoftWrapInspectorLines(paneW, m.activeInspectorMatchLine()))
	}
	return max(0, totalLines-contentH)
}

func (m *Model) toggleInspectorSoftWrap() {
	nextWrap := !m.shouldSoftWrapInspector()
	m.inspectorWrapSet = true
	m.inspectorWrap = nextWrap
	m.wrapLines = nextWrap
	m.inspectorScroll = min(m.inspectorScroll, m.inspectorMaxScroll())
}

func (m Model) handleFocusedInspectorKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()
	_, contentH := m.inspectorViewportDims()
	page := contentH
	maxOff := m.inspectorMaxScroll()

	switch {
	case ks == " ":
		m.closeInspector()
		m.syncTableSelection(m.activeView)
		return m, nil
	case ks == "w":
		m.toggleInspectorSoftWrap()
		return m, nil
	case ks == "j" || k.Code == tea.KeyDown:
		m.inspectorScroll = min(maxOff, m.inspectorScroll+1)
		return m, nil
	case ks == "k" || k.Code == tea.KeyUp:
		m.inspectorScroll = max(0, m.inspectorScroll-1)
		return m, nil
	case k.Code == tea.KeyPgDown || ks == "ctrl+d":
		m.inspectorScroll = min(maxOff, m.inspectorScroll+page)
		return m, nil
	case k.Code == tea.KeyPgUp || ks == "ctrl+u":
		m.inspectorScroll = max(0, m.inspectorScroll-page)
		return m, nil
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		m.inspectorScroll = 0
		return m, nil
	case ks == "G" || k.Code == tea.KeyEnd:
		m.inspectorScroll = maxOff
		return m, nil
	case ks == "n":
		if len(m.inspectorMatches) > 0 {
			m.inspectorMatchIdx = (m.inspectorMatchIdx + 1) % len(m.inspectorMatches)
			m.inspectorScroll = min(maxOff, m.inspectorMatches[m.inspectorMatchIdx])
		}
		return m, nil
	case ks == "N":
		if len(m.inspectorMatches) > 0 {
			m.inspectorMatchIdx = (m.inspectorMatchIdx - 1 + len(m.inspectorMatches)) % len(m.inspectorMatches)
			m.inspectorScroll = min(maxOff, m.inspectorMatches[m.inspectorMatchIdx])
		}
		return m, nil
	}

	for _, tb := range inspectorSubTabsForView(m.activeView, m.inspectorTab) {
		if ks == tb.key {
			m.inspectorTab = tb.tab
			return m, m.syncInspectorForSelection(false)
		}
	}
	return m, nil
}

func (m Model) handleViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.activeView == ViewQuery {
		return m.handleQueryNormalKey(msg)
	}
	if m.activeView == ViewTriage {
		return m.handleTriageKey(msg)
	}

	ks := msg.String()
	k := msg.Key()

	switch ks {
	case " ":
		if m.inspectorOpen {
			m.closeInspector()
			m.syncTableSelection(m.activeView)
			return m, nil
		}
		m.inspectorOpen = true
		m.inspectorTab = defaultInspectorTabForView(m.activeView)
		m.syncTableSelection(m.activeView)
		return m, m.syncInspectorForSelection(false)
	case "s", "S":
		if len(m.buildSortOptions()) > 0 {
			m.overlay = OverlaySort
			m.popupSel = 0
		}
		return m, nil
	case "o":
		m.cycleSort(false)
		return m, m.syncInspectorForSelection(false)
	case "O":
		m.cycleSort(true)
		return m, m.syncInspectorForSelection(false)
	}

	if moved, cmd := m.handleTableCursorMove(msg); moved {
		return m, cmd
	}

	switch m.activeView {
	case ViewNodes:
		return m.handleNodesActionKey(ks, k)
	case ViewIndices:
		return m.handleIndicesActionKey(ks, k)
	case ViewAliases:
		return m.handleAliasesActionKey(ks, k)
	case ViewShards:
		return m.handleShardsActionKey(ks, k)
	case ViewTasks:
		return m.handleTasksActionKey(ks, k)
	}
	return m, nil
}

func (m Model) tableVisibleRows(v ViewID) int {
	bh := m.bodyHeight()
	h := bh
	if m.inspectorOpen && !m.inspectorZoom && m.width < 120 && bh >= 6 {
		topH := max(4, (bh*54)/100)
		botH := max(3, bh-topH)
		h = bh - botH
	}
	if v == ViewTriage {
		wantMatrixRows := 0
		if len(m.nodes) > 0 && len(m.activePrecomputedMatrix().hotIndices) > 0 && h >= 9 {
			unassignedExtra := 0
			if m.health != nil && m.health.UnassignedShards > 0 {
				unassignedExtra = 1
			}
			wantMatrixRows = min(h/2, 1+min(5, len(m.nodes))+unassignedExtra)
		}
		findingsH := max(3, h-wantMatrixRows-1)
		if wantMatrixRows == 0 {
			findingsH = max(2, h-1)
		}
		return max(1, findingsH-1)
	}
	return max(1, h-1)
}

func (m *Model) handleTableCursorMove(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()
	total, keyAt, findKey := m.viewKeyAccessors(m.activeView)
	ts := m.tableStates[m.activeView]
	vis := m.tableVisibleRows(m.activeView)

	switch {
	case ks == "j" || k.Code == tea.KeyDown:
		ts.MoveCount(1, total, vis, keyAt, findKey)
	case ks == "k" || k.Code == tea.KeyUp:
		ts.MoveCount(-1, total, vis, keyAt, findKey)
	case k.Code == tea.KeyPgDown || ks == "ctrl+d":
		ts.MoveCount(vis, total, vis, keyAt, findKey)
	case k.Code == tea.KeyPgUp || ks == "ctrl+u":
		ts.MoveCount(-vis, total, vis, keyAt, findKey)
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		ts.MoveCount(-max(1, total), total, vis, keyAt, findKey)
	case ks == "G" || k.Code == tea.KeyEnd:
		ts.MoveCount(max(1, total), total, vis, keyAt, findKey)
	default:
		return false, nil
	}
	m.tableStates[m.activeView] = ts
	return true, m.syncInspectorForSelection(false)
}

func (m Model) handleTriageKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()
	items := m.buildTriageItems()
	total := len(items)
	keyAt := func(i int) string { return items[i].Key }
	ts := m.tableStates[ViewTriage]
	vis := m.tableVisibleRows(ViewTriage)

	switch {
	case ks == "j" || k.Code == tea.KeyDown:
		ts.MoveCount(1, total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case ks == "k" || k.Code == tea.KeyUp:
		ts.MoveCount(-1, total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case k.Code == tea.KeyPgDown || ks == "ctrl+d":
		ts.MoveCount(vis, total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case k.Code == tea.KeyPgUp || ks == "ctrl+u":
		ts.MoveCount(-vis, total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		ts.MoveCount(-max(1, total), total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case ks == "G" || k.Code == tea.KeyEnd:
		ts.MoveCount(max(1, total), total, vis, keyAt, nil)
		m.tableStates[ViewTriage] = ts
	case k.Code == tea.KeyEnter:
		if total == 0 {
			return m, nil
		}
		sel := min(max(0, ts.Selected), total-1)
		return m.pivotFromTriageItem(items[sel])
	}
	return m, nil
}

func (m Model) pivotFromTriageItem(it TriageItem) (tea.Model, tea.Cmd) {
	switch it.Pivot {
	case PivotNode:
		m.pushPivotTo(ViewNodes, it.Code, "")
		m.activeView = ViewNodes
		m.filters[ViewNodes] = ""
		ts := m.tableStates[ViewNodes]
		ts.SelectedKey = it.TargetNode
		m.tableStates[ViewNodes] = ts
		m.syncTableSelection(ViewNodes)
		m.inspectorOpen = true
		m.inspectorTab = InspNodePools
		return m, m.syncInspectorForSelection(false)

	case PivotShards:
		m.pushPivotTo(ViewShards, it.Code, it.TargetIndex)
		m.activeView = ViewShards
		m.unassignedOnly = true
		m.filters[ViewShards] = it.TargetIndex
		m.resetTableSelection(ViewShards)
		m.syncTableSelection(ViewShards)
		return m, nil

	case PivotTask:
		m.pushPivotTo(ViewTasks, it.Code, "")
		m.activeView = ViewTasks
		m.filters[ViewTasks] = ""
		ts := m.tableStates[ViewTasks]
		ts.SelectedKey = it.TargetTask
		m.tableStates[ViewTasks] = ts
		m.syncTableSelection(ViewTasks)
		m.inspectorOpen = true
		m.inspectorTab = InspTaskDetail
		return m, m.syncInspectorForSelection(false)

	case PivotAliases:
		m.pushPivotTo(ViewAliases, it.Code, it.TargetAlias)
		m.activeView = ViewAliases
		m.filters[ViewAliases] = it.TargetAlias
		m.resetTableSelection(ViewAliases)
		m.syncTableSelection(ViewAliases)
		return m, nil

	case PivotIndices:
		return m.PivotTriageToIndices(it)
	}
	return m, nil
}

func (m Model) handleNodesActionKey(ks string, k tea.Key) (tea.Model, tea.Cmd) {
	node := m.selectedNodeName()
	if node == "" {
		return m, nil
	}
	switch {
	case k.Code == tea.KeyEnter || ks == "p":
		m.inspectorOpen = true
		m.inspectorTab = InspNodePools
		return m, m.syncInspectorForSelection(false)
	case ks == "H":
		m.inspectorOpen = true
		m.inspectorTab = InspNodeHot
		return m, m.syncInspectorForSelection(false)
	case ks == "t":
		m.pushPivotTo(ViewTasks, node, node)
		m.closeInspector()
		m.activeView = ViewTasks
		m.filters[ViewTasks] = node
		m.resetTableSelection(ViewTasks)
		return m, nil
	case ks == "h":
		m.pushPivotTo(ViewShards, node, node)
		m.closeInspector()
		m.activeView = ViewShards
		m.unassignedOnly = false
		m.filters[ViewShards] = node
		m.resetTableSelection(ViewShards)
		return m, nil
	}
	return m, nil
}

func (m Model) handleIndicesActionKey(ks string, k tea.Key) (tea.Model, tea.Cmd) {
	if ks == "." {
		m.showSystem = !m.showSystem
		m.resetTableSelection(ViewIndices)
		return m, m.syncInspectorForSelection(false)
	}
	idx := m.selectedIndexName()
	if idx == "" {
		return m, nil
	}
	switch {
	case ks == "m":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexMappings
		return m, m.syncInspectorForSelection(false)
	case ks == "d":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexDocs
		return m, m.syncInspectorForSelection(false)
	case ks == "i":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexSettings
		return m, m.syncInspectorForSelection(false)
	case k.Code == tea.KeyEnter || ks == "h":
		m.pushPivotTo(ViewShards, idx, idx)
		m.closeInspector()
		m.activeView = ViewShards
		m.unassignedOnly = false
		m.filters[ViewShards] = idx
		m.resetTableSelection(ViewShards)
		return m, nil
	case ks == "t":
		m.pushPivotTo(ViewTasks, idx, idx)
		m.closeInspector()
		m.activeView = ViewTasks
		m.filters[ViewTasks] = idx
		m.resetTableSelection(ViewTasks)
		return m, nil
	case ks == "Q":
		target := idx
		if wa := m.writeAliasForIndex(idx); wa != "" {
			target = wa
		}
		cmd := m.handoffToQueryWorkbench(target)
		return m, cmd
	}
	return m, nil
}

func (m Model) handleAliasesActionKey(ks string, k tea.Key) (tea.Model, tea.Cmd) {
	al, ok := m.selectedAlias()
	if !ok {
		return m, nil
	}
	switch {
	case k.Code == tea.KeyEnter:
		m.pushPivotTo(ViewIndices, al.Alias, al.Index)
		m.closeInspector()
		m.activeView = ViewIndices
		if isSystemIndex(al.Index) {
			m.showSystem = true
		}
		m.filters[ViewIndices] = al.Index
		ts := m.tableStates[ViewIndices]
		ts.SelectedKey = al.Index
		m.tableStates[ViewIndices] = ts
		m.syncTableSelection(ViewIndices)
		return m, nil
	case ks == "m":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexMappings
		return m, m.syncInspectorForSelection(false)
	case ks == "d":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexDocs
		return m, m.syncInspectorForSelection(false)
	case ks == "i":
		m.inspectorOpen = true
		m.inspectorTab = InspIndexSettings
		return m, m.syncInspectorForSelection(false)
	case ks == "Q":
		cmd := m.handoffToQueryWorkbench(al.Alias)
		return m, cmd
	}
	return m, nil
}

func (m Model) handleShardsActionKey(ks string, k tea.Key) (tea.Model, tea.Cmd) {
	switch ks {
	case "u":
		m.unassignedOnly = !m.unassignedOnly
		m.resetTableSelection(ViewShards)
		return m, m.syncInspectorForSelection(false)
	case ".":
		m.showSystem = !m.showSystem
		m.resetTableSelection(ViewShards)
		return m, m.syncInspectorForSelection(false)
	}
	sh, ok := m.selectedShard()
	if !ok {
		return m, nil
	}
	switch {
	case k.Code == tea.KeyEnter || ks == "e":
		m.inspectorOpen = true
		m.inspectorTab = InspShardExplain
		return m, m.syncInspectorForSelection(false)
	case ks == "n":
		node := strings.TrimSpace(sh.Node)
		if arrow := strings.Index(node, " -> "); arrow > 0 {
			node = strings.TrimSpace(node[:arrow])
		}
		if node != "" {
			m.pushPivotTo(ViewNodes, sh.Index, "")
			m.closeInspector()
			m.activeView = ViewNodes
			m.filters[ViewNodes] = ""
			ts := m.tableStates[ViewNodes]
			ts.SelectedKey = node
			m.tableStates[ViewNodes] = ts
			m.syncTableSelection(ViewNodes)
		}
		return m, nil
	case ks == "i":
		m.pushPivotTo(ViewIndices, fmt.Sprintf("%s[%d]", sh.Index, sh.Shard), "")
		m.closeInspector()
		m.activeView = ViewIndices
		m.filters[ViewIndices] = ""
		ts := m.tableStates[ViewIndices]
		ts.SelectedKey = sh.Index
		m.tableStates[ViewIndices] = ts
		m.syncTableSelection(ViewIndices)
		return m, nil
	}
	return m, nil
}

func (m Model) handleTasksActionKey(ks string, k tea.Key) (tea.Model, tea.Cmd) {
	if ks == "!" {
		m.showMonitorTasks = !m.showMonitorTasks
		m.resetTableSelection(ViewTasks)
		return m, m.syncInspectorForSelection(false)
	}
	tk, ok := m.selectedTask()
	if !ok {
		return m, nil
	}
	switch {
	case k.Code == tea.KeyEnter || ks == "d":
		m.inspectorOpen = true
		m.inspectorTab = InspTaskDetail
		return m, m.syncInspectorForSelection(false)
	case ks == "n":
		if tk.Node != "" {
			m.pushPivotTo(ViewNodes, tk.TaskID, "")
			m.closeInspector()
			m.activeView = ViewNodes
			m.filters[ViewNodes] = ""
			ts := m.tableStates[ViewNodes]
			ts.SelectedKey = tk.Node
			m.tableStates[ViewNodes] = ts
			m.syncTableSelection(ViewNodes)
		}
		return m, nil
	case ks == "C":
		m.pushPivotTo(ViewQuery, tk.TaskID, "")
		m.closeInspector()
		m.activeView = ViewQuery
		m.setQueryMode(QueryModeREST)
		m.methodInput.SetText("POST")
		m.pathInput.SetText("/_tasks/" + safeTaskPathID(tk.TaskID) + "/_cancel")
		m.restBodyBuf.SetText("")
		m.queryEditing = false
		if m.readOnly {
			m.setTimedStatus("Staged _cancel in REST ([RO] active - press y e / y c to yank CLI/curl)", 5*time.Second)
		} else {
			m.setTimedStatus("Staged _cancel in REST (press Ctrl+R then y to execute)", 4*time.Second)
		}
		return m, nil
	}
	return m, nil
}

func (m Model) handleQueryNormalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()

	switch {
	case ks == "i":
		m.queryEditing = true
		if m.queryPane == QPaneResults || m.queryPane == QPaneSchema {
			m.queryPane = QPaneEditor
		}
		return m, nil
	case ks == "ctrl+b":
		m.toggleQuerySchemaSidebar()
		return m, m.ensureQuerySchemaCmd()
	case ks == "ctrl+g" || ks == "ctrl+e" || ks == "ctrl+o":
		return m, m.launchExternalEditorCmd()
	case ks == "ctrl+f":
		return m.formatActiveQueryBuffer(), nil
	case ks == "ctrl+r":
		cmd := m.executeWorkbenchRequest()
		return m, cmd
	case ks == "m":
		nextMode := (m.queryMode + 1) % 4
		m.setQueryMode(nextMode)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+1":
		m.setQueryMode(QueryModeDSL)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+2":
		m.setQueryMode(QueryModePipe)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+3":
		m.setQueryMode(QueryModeLucene)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+4":
		m.setQueryMode(QueryModeREST)
		return m, nil
	case k.Code == tea.KeyTab:
		m.cycleQueryPane(k.Mod&tea.ModShift == 0)
		return m, nil
	case ks == "[":
		m.cycleQueryHistory(-1)
		return m, m.ensureQuerySchemaCmd()
	case ks == "]":
		m.cycleQueryHistory(1)
		return m, m.ensureQuerySchemaCmd()
	case ks == "t":
		if m.queryResultView == ResultViewTable && !m.queryHitDetailOpen {
			m.queryResultView = ResultViewJSON
		} else {
			m.queryResultView = ResultViewTable
		}
		m.queryHitDetailOpen = false
		m.queryHitDetailUnwrapped = false
		m.queryHitDetailIdx = -1
		m.recomputeQueryMatches()
		return m, nil
	case ks == "J":
		m.queryResultView = ResultViewJSON
		m.queryHitDetailOpen = false
		m.queryHitDetailUnwrapped = false
		m.queryHitDetailIdx = -1
		m.queryRespScroll = 0
		m.recomputeQueryMatches()
		return m, nil
	case ks == "a":
		if m.querySearchResp != nil && len(m.querySearchResp.Aggregations) > 0 {
			m.queryResultView = ResultViewAggs
			m.queryHitDetailOpen = false
			m.queryHitDetailUnwrapped = false
			m.queryHitDetailIdx = -1
			m.queryRespScroll = 0
			m.recomputeQueryMatches()
		}
		return m, nil
	case ks == "w":
		if m.isQueryTextResultActive() {
			if m.queryHitDetailOpen {
				m.queryHitDetailUnwrapped = !m.queryHitDetailUnwrapped
				m.wrapLines = !m.queryHitDetailUnwrapped
			} else {
				m.wrapLines = !m.wrapLines
			}
			m.queryRespScroll = min(m.queryRespScroll, m.queryResultsMaxScroll())
			return m, nil
		}
	case ks == "v":
		m.queryRawVectors = !m.queryRawVectors
		if m.queryMode == QueryModePipe && len(m.queryRawBytes) > 0 {
			if tabRes, err := render.ParseTabularResult(m.pipeDialectName(), m.queryRawBytes, false, 0); err == nil {
				m.queryPipeCols, m.queryPipeRows = tabularResultToPipeStrings(tabRes, m.queryRawVectors)
			}
		}
		m.rebuildQueryJSONLines()
		m.refreshCachedHitsTable()
		return m, nil
	case ks == "C":
		m.queryFolded = !m.queryFolded
		m.rebuildQueryJSONLines()
		return m, nil
	case ks == "n":
		if len(m.queryMatches) > 0 {
			m.queryMatchIdx = (m.queryMatchIdx + 1) % len(m.queryMatches)
			m.queryRespScroll = m.queryMatches[m.queryMatchIdx]
		}
		return m, nil
	case ks == "N":
		if len(m.queryMatches) > 0 {
			m.queryMatchIdx = (m.queryMatchIdx - 1 + len(m.queryMatches)) % len(m.queryMatches)
			m.queryRespScroll = m.queryMatches[m.queryMatchIdx]
		}
		return m, nil
	}

	if m.queryPane == QPaneSchema && m.shouldShowQuerySchemaRail(m.width) {
		return m.handleSchemaPaneKey(msg), nil
	}
	return m.handleQueryResultsNavKey(msg), nil
}

func (m Model) handleSchemaPaneKey(msg tea.KeyPressMsg) Model {
	ks := msg.String()
	k := msg.Key()
	fields := m.filteredSchemaFields()

	switch {
	case ks == "j" || k.Code == tea.KeyDown:
		if m.schemaSel < len(fields)-1 {
			m.schemaSel++
		}
	case ks == "k" || k.Code == tea.KeyUp:
		if m.schemaSel > 0 {
			m.schemaSel--
		}
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		m.schemaSel = 0
	case ks == "G" || k.Code == tea.KeyEnd:
		if len(fields) > 0 {
			m.schemaSel = len(fields) - 1
		}
	case ks == "f":
		if len(fields) > 0 {
			sel := min(max(0, m.schemaSel), len(fields)-1)
			m.insertSchemaFieldIntoQuery(fields[sel], true)
		}
	case k.Code == tea.KeyEnter:
		if len(fields) > 0 {
			sel := min(max(0, m.schemaSel), len(fields)-1)
			m.insertSchemaFieldIntoQuery(fields[sel], false)
		}
	case ks == "s" || ks == "/":
		m.schemaFiltering = true
	}
	return m
}

func (m Model) queryResultsViewportDims() (paneW, contentH int) {
	w := max(1, m.width)
	bh := m.bodyHeight()
	if m.inspectorOpen && m.inspectorTab == InspCustom {
		if m.inspectorZoom || bh < 6 {
			return w, 1
		}
		if w >= 120 {
			w = max(40, (w*52)/100)
		} else {
			topH := max(4, (bh*54)/100)
			botH := max(3, bh-topH)
			bh -= botH
		}
	}
	if m.shouldShowQuerySchemaRail(w) {
		railW := min(30, max(22, (w*27)/100))
		w = max(20, w-railW-1)
	}
	if bh <= 2 {
		return w, 1
	}
	availBelow := max(2, bh-2)
	editorH := m.queryEditorHeight(availBelow)
	resH := bh - (3 + editorH)
	if resH <= 0 {
		return w, 1
	}
	banner := m.queryShardBannerLines(w, resH)
	remH := resH - len(banner)
	if remH <= 0 {
		return w, 1
	}
	if m.queryHitDetailOpen && len(m.queryHitDetailLines) > 0 {
		return w, max(1, remH-1)
	}
	return w, max(1, remH)
}

func (m Model) queryResultsMaxScroll() int {
	paneW, contentH := m.queryResultsViewportDims()
	lines := m.activeQueryTextLines()
	totalLines := len(lines)
	if m.shouldSoftWrapQueryResults() {
		totalLines = len(m.cachedSoftWrapQueryLines(lines, paneW, m.activeQueryMatchLine()))
	}
	return max(0, totalLines-contentH)
}

func (m Model) handleQueryResultsNavKey(msg tea.KeyPressMsg) Model {
	ks := msg.String()
	k := msg.Key()

	if m.queryResultView == ResultViewTable && !m.queryHitDetailOpen {
		_, rows, _ := m.buildHitsTable()
		if len(rows) > 0 {
			_, contentH := m.queryResultsViewportDims()
			vis := max(1, contentH-1)
			switch {
			case ks == "j" || k.Code == tea.KeyDown:
				m.queryHitTableState.Move(1, rows, vis)
				return m
			case ks == "k" || k.Code == tea.KeyUp:
				m.queryHitTableState.Move(-1, rows, vis)
				return m
			case k.Code == tea.KeyPgDown || ks == "ctrl+d":
				m.queryHitTableState.Move(vis, rows, vis)
				return m
			case k.Code == tea.KeyPgUp || ks == "ctrl+u":
				m.queryHitTableState.Move(-vis, rows, vis)
				return m
			case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
				m.queryHitTableState.Move(-len(rows), rows, vis)
				return m
			case ks == "G" || k.Code == tea.KeyEnd:
				m.queryHitTableState.Move(len(rows), rows, vis)
				return m
			case k.Code == tea.KeyEnter:
				m.openSelectedHitDetail()
				return m
			}
			return m
		}
	}

	if k.Code == tea.KeyEnter && !m.queryHitDetailOpen {
		m.queryEditing = true
		m.queryPane = QPaneEditor
		return m
	}

	_, contentH := m.queryResultsViewportDims()
	page := contentH
	maxOff := m.queryResultsMaxScroll()
	switch {
	case ks == "j" || k.Code == tea.KeyDown:
		m.queryRespScroll = min(maxOff, m.queryRespScroll+1)
	case ks == "k" || k.Code == tea.KeyUp:
		m.queryRespScroll = max(0, m.queryRespScroll-1)
	case k.Code == tea.KeyPgDown || ks == "ctrl+d":
		m.queryRespScroll = min(maxOff, m.queryRespScroll+page)
	case k.Code == tea.KeyPgUp || ks == "ctrl+u":
		m.queryRespScroll = max(0, m.queryRespScroll-page)
	case ks == "g" || ks == "0" || k.Code == tea.KeyHome:
		m.queryRespScroll = 0
	case ks == "G" || k.Code == tea.KeyEnd:
		m.queryRespScroll = maxOff
	}
	return m
}

func (m *Model) openSelectedHitDetail() {
	origIdx := m.selectedFilteredHitIndex()
	if origIdx < 0 {
		return
	}
	m.queryHitDetailIdx = origIdx
	m.rebuildSingleHitDetailLines()
	if len(m.queryHitDetailLines) > 0 {
		m.queryHitDetailOpen = true
		m.queryHitDetailUnwrapped = false
		m.queryRespScroll = 0
		m.recomputeQueryMatches()
	}
}

func (m Model) handleQueryEditingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	k := msg.Key()

	switch {
	case k.Code == tea.KeyEscape:
		m.queryEditing = false
		return m, m.ensureQuerySchemaCmd()
	case ks == "ctrl+r":
		cmd := m.executeWorkbenchRequest()
		return m, cmd
	case ks == "ctrl+g" || ks == "ctrl+o":
		return m, m.launchExternalEditorCmd()
	case ks == "ctrl+f":
		return m.formatActiveQueryBuffer(), nil
	case ks == "ctrl+b":
		m.toggleQuerySchemaSidebar()
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+1":
		m.setQueryMode(QueryModeDSL)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+2":
		m.setQueryMode(QueryModePipe)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+3":
		m.setQueryMode(QueryModeLucene)
		return m, m.ensureQuerySchemaCmd()
	case ks == "alt+4":
		m.setQueryMode(QueryModeREST)
		return m, nil
	case k.Code == tea.KeyUp && k.Mod&tea.ModAlt != 0:
		m.cycleQueryHistory(-1)
		return m, m.ensureQuerySchemaCmd()
	case k.Code == tea.KeyDown && k.Mod&tea.ModAlt != 0:
		m.cycleQueryHistory(1)
		return m, m.ensureQuerySchemaCmd()
	case k.Code == tea.KeyTab:
		m.cycleQueryPane(k.Mod&tea.ModShift == 0)
		return m, m.ensureQuerySchemaCmd()
	}

	switch m.queryPane {
	case QPaneMethod:
		if k.Code == tea.KeyEnter {
			m.queryPane = QPaneTarget
			return m, nil
		}
		m.methodInput.HandleKey(msg)
	case QPaneTarget:
		if k.Code == tea.KeyEnter {
			if m.queryMode == QueryModeREST {
				cmd := m.executeWorkbenchRequest()
				return m, cmd
			}
			m.queryPane = QPaneEditor
			return m, m.ensureQuerySchemaCmd()
		}
		if m.queryMode == QueryModeREST {
			m.pathInput.HandleKey(msg)
		} else {
			m.targetInput.HandleKey(msg)
		}
	case QPaneSchema:
		m.queryEditing = false
		return m.handleSchemaPaneKey(msg), nil
	default:
		if m.queryMode == QueryModeLucene && k.Code == tea.KeyEnter {
			cmd := m.executeWorkbenchRequest()
			return m, cmd
		}
		if m.queryMode == QueryModeREST {
			m.restBodyBuf.HandleKey(msg)
		} else {
			m.queryBuf.HandleKey(msg)
		}
	}
	return m, nil
}

func (m Model) formatActiveQueryBuffer() Model {
	var err error
	switch m.queryMode {
	case QueryModeREST:
		err = m.restBodyBuf.FormatJSON()
	case QueryModeDSL:
		err = m.queryBuf.FormatJSON()
	}
	if err != nil {
		m.errMsg = redact.SanitizeInline(err.Error())
	} else {
		m.errMsg = ""
		m.setTimedStatus("Formatted valid JSON", 2500*time.Millisecond)
	}
	return m
}

func (m *Model) cycleQueryPane(forward bool) {
	var order []QueryPane
	if m.queryMode == QueryModeREST {
		order = []QueryPane{QPaneMethod, QPaneTarget, QPaneEditor, QPaneResults}
	} else if m.shouldShowQuerySchemaRail(m.width) {
		order = []QueryPane{QPaneTarget, QPaneEditor, QPaneSchema, QPaneResults}
	} else {
		order = []QueryPane{QPaneTarget, QPaneEditor, QPaneResults}
	}
	curIdx := 0
	for i, p := range order {
		if p == m.queryPane {
			curIdx = i
			break
		}
	}
	if forward {
		curIdx = (curIdx + 1) % len(order)
	} else {
		curIdx = (curIdx - 1 + len(order)) % len(order)
	}
	m.queryPane = order[curIdx]
	m.queryEditing = m.queryPane == QPaneMethod || m.queryPane == QPaneTarget || m.queryPane == QPaneEditor
}

func (m Model) executeCommand(raw string) (tea.Model, tea.Cmd) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, ":"))
	if trimmed == "" {
		return m, nil
	}
	fields := strings.Fields(trimmed)
	verb := strings.ToLower(fields[0])
	argRest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))

	switch verb {
	case "q", "quit", "exit":
		m.cancelProfileContext()
		return m, tea.Quit
	case "pause":
		m.pollingPaused = !m.pollingPaused
		if m.pollingPaused {
			m.setTimedStatus("Background polling paused", 4*time.Second)
		} else {
			m.setTimedStatus("Background polling resumed", 3*time.Second)
		}
		return m, nil
	case "doctor", "dr", "triage", "tri":
		return m.switchWorkspace(ViewTriage)
	case "nodes", "node", "no":
		if argRest != "" {
			m.filters[ViewNodes] = argRest
			m.resetTableSelection(ViewNodes)
		}
		return m.switchWorkspace(ViewNodes)
	case "indices", "index", "idx":
		if argRest != "" {
			m.filters[ViewIndices] = argRest
			m.resetTableSelection(ViewIndices)
		}
		return m.switchWorkspace(ViewIndices)
	case "aliases", "alias", "al":
		if argRest != "" {
			m.filters[ViewAliases] = argRest
			m.resetTableSelection(ViewAliases)
		}
		return m.switchWorkspace(ViewAliases)
	case "shards", "shard", "sh":
		if argRest != "" {
			m.filters[ViewShards] = argRest
			m.resetTableSelection(ViewShards)
		}
		return m.switchWorkspace(ViewShards)
	case "tasks", "task", "ta":
		if argRest != "" {
			m.filters[ViewTasks] = argRest
			m.resetTableSelection(ViewTasks)
		}
		return m.switchWorkspace(ViewTasks)
	case "query", "search", "qry":
		if argRest != "" {
			cmd := m.handoffToQueryWorkbench(argRest)
			return m, cmd
		}
		return m.switchWorkspace(ViewQuery)
	case "doc":
		if len(fields) < 3 {
			m.errMsg = "Usage: :doc <index> <_id>"
			return m, nil
		}
		idx := fields[1]
		docID := strings.Trim(strings.TrimSpace(strings.TrimPrefix(argRest, idx)), `"'`)
		cmd := m.fetchPointDocCmd(idx, docID)
		m.inspectorOpen = true
		m.inspectorFocused = true
		m.inspectorTab = InspCustom
		m.inspectorLoading = true
		m.inspectorCustomCmd = cmd
		m.inspectorCacheKey = fmt.Sprintf("%d:doc:%s:%s", m.profileGen, idx, docID)
		return m, cmd
	case "analyze":
		idx, fieldOrAn, isAn, text, ok := m.parseAnalyzeArgs(argRest)
		if !ok {
			m.errMsg = "Usage: :analyze <index> [field=<f>|analyzer=<a>] <text>"
			return m, nil
		}
		cmd := m.fetchAnalyzeCmd(idx, fieldOrAn, isAn, text)
		m.inspectorOpen = true
		m.inspectorFocused = true
		m.inspectorTab = InspCustom
		m.inspectorLoading = true
		m.inspectorCustomCmd = cmd
		m.inspectorCacheKey = fmt.Sprintf("%d:analyze:%s:%s:%v:%s", m.profileGen, idx, fieldOrAn, isAn, text)
		return m, cmd
	case "ctx", "context", "profile", "profiles":
		if argRest != "" {
			return m.switchProfile(argRest)
		}
		return m.openProfilesOverlay(), nil
	default:
		m.errMsg = fmt.Sprintf("unknown command :%s (try :triage, :indices, :query <idx>, :doc <idx> <id>, :analyze, :ctx)", redact.SanitizeInline(verb))
		return m, nil
	}
}

func (m Model) parseAnalyzeArgs(argRest string) (index, fieldOrAn string, isAnalyzer bool, text string, ok bool) {
	tokens := strings.Fields(argRest)
	if len(tokens) < 2 {
		return "", "", false, "", false
	}
	index = tokens[0]
	rem := strings.TrimSpace(strings.TrimPrefix(argRest, index))
	remTokens := strings.Fields(rem)
	if len(remTokens) == 0 {
		return "", "", false, "", false
	}

	first := remTokens[0]
	switch {
	case strings.HasPrefix(first, "field=") && len(remTokens) >= 2:
		fieldOrAn = strings.TrimPrefix(first, "field=")
		text = strings.TrimSpace(strings.TrimPrefix(rem, first))
		return index, fieldOrAn, false, text, text != ""
	case strings.HasPrefix(first, "analyzer=") && len(remTokens) >= 2:
		fieldOrAn = strings.TrimPrefix(first, "analyzer=")
		text = strings.TrimSpace(strings.TrimPrefix(rem, first))
		return index, fieldOrAn, true, text, text != ""
	case (first == "--field" || first == "-f") && len(remTokens) >= 3:
		fieldOrAn = remTokens[1]
		afterFlag := strings.TrimSpace(strings.TrimPrefix(rem, first))
		text = strings.TrimSpace(strings.TrimPrefix(afterFlag, fieldOrAn))
		return index, fieldOrAn, false, text, text != ""
	case (first == "--analyzer" || first == "-a") && len(remTokens) >= 3:
		fieldOrAn = remTokens[1]
		afterFlag := strings.TrimSpace(strings.TrimPrefix(rem, first))
		text = strings.TrimSpace(strings.TrimPrefix(afterFlag, fieldOrAn))
		return index, fieldOrAn, true, text, text != ""
	}

	// Auto-detect if token 2 matches a cached field path on <index>.
	if len(remTokens) >= 2 {
		for _, f := range m.schemaCache[index] {
			if f.Path == first {
				text = strings.TrimSpace(strings.TrimPrefix(rem, first))
				return index, first, false, text, text != ""
			}
		}
	}
	return index, "", false, rem, true
}

func loadProfileEntries(configPath, activeName string) ([]profileEntry, int, error) {
	cfgPath := configPath
	if cfgPath == "" {
		resolvedPath, err := config.DefaultPath()
		if err != nil {
			return nil, 0, err
		}
		cfgPath = resolvedPath
	}
	f, err := config.Load(cfgPath)
	if err != nil {
		return nil, 0, err
	}
	entries := make([]profileEntry, 0, len(f.Profiles))
	for name, p := range f.Profiles {
		u := redact.URL(strings.TrimSpace(p.URL))
		if u == "" && strings.TrimSpace(p.CloudID) != "" {
			if parsed, perr := config.ParseCloudID(p.CloudID); perr == nil {
				u = redact.URL(parsed)
			} else {
				u = "cloud:" + redact.SanitizeInline(strings.TrimSpace(p.CloudID))
			}
		}
		if u == "" {
			u = config.DefaultURL
		}
		entries = append(entries, profileEntry{
			Name:     name,
			URL:      u,
			Active:   name == activeName || (activeName == "" && name == f.ActiveProfile),
			AuthKind: profileAuthKind(p),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})
	sel := 0
	for i, e := range entries {
		if e.Active {
			sel = i
			break
		}
	}
	return entries, sel, nil
}

func (m Model) openProfilesOverlay() Model {
	entries, sel, err := loadProfileEntries(m.configPath, m.profileName)
	if err != nil {
		m.errMsg = err.Error()
		return m
	}
	m.profileList = entries
	m.profileSel = sel
	m.overlay = OverlayProfiles
	return m
}

func profileAuthKind(p config.Profile) string {
	switch {
	case p.AWSSigV4:
		return "aws-sigv4"
	case p.APIKey != "":
		return "api_key"
	case strings.TrimSpace(p.APIKeyEnv) != "":
		return "api_key(env)"
	case p.Bearer != "":
		return "bearer"
	case strings.TrimSpace(p.BearerEnv) != "":
		return "bearer(env)"
	case strings.TrimSpace(p.PasswordEnv) != "":
		return "basic(env)"
	case p.User != "" || p.Password != "":
		return "basic"
	case strings.TrimSpace(p.Cert) != "" && strings.TrimSpace(p.Key) != "":
		return "mtls"
	default:
		return "none"
	}
}

var profileSwitchMaskedEnvKeys = map[string]bool{
	"ES9S_URL":                   true,
	"ES_URL":                     true,
	"ELASTICSEARCH_URL":          true,
	"OPENSEARCH_URL":             true,
	"ES9S_CLOUD_ID":              true,
	"ELASTIC_CLOUD_ID":           true,
	"ES9S_PROFILE":               true,
	"ES9S_AWS_SIGV4":             true,
	"ES9S_AWS_PROFILE":           true,
	"AWS_PROFILE":                true,
	"ES9S_AWS_REGION":            true,
	"ES9S_AWS_SERVICE":           true,
	"ES9S_USER":                  true,
	"ES_USER":                    true,
	"ELASTICSEARCH_USER":         true,
	"OPENSEARCH_USER":            true,
	"ES9S_PASSWORD":              true,
	"ES_PASSWORD":                true,
	"ELASTICSEARCH_PASSWORD":     true,
	"OPENSEARCH_PASSWORD":        true,
	"ES9S_API_KEY":               true,
	"ES_API_KEY":                 true,
	"ELASTICSEARCH_API_KEY":      true,
	"OPENSEARCH_API_KEY":         true,
	"ES9S_BEARER_TOKEN":          true,
	"ES_BEARER_TOKEN":            true,
	"ELASTICSEARCH_BEARER_TOKEN": true,
	"OPENSEARCH_BEARER_TOKEN":    true,
	"ES9S_INSECURE":              true,
	"ES_INSECURE":                true,
	"ELASTICSEARCH_INSECURE":     true,
	"OPENSEARCH_INSECURE":        true,
	"ES9S_CACERT":                true,
	"ES_CACERT":                  true,
	"ELASTICSEARCH_CACERT":       true,
	"OPENSEARCH_CACERT":          true,
	"ES9S_CERT":                  true,
	"ES9S_KEY":                   true,
}

func profileSwitchEnv(base func(string) string, targetProf config.Profile) func(string) string {
	if base == nil {
		base = os.Getenv
	}
	allow := make(map[string]bool, 3)
	for _, explicit := range []string{
		strings.TrimSpace(targetProf.PasswordEnv),
		strings.TrimSpace(targetProf.APIKeyEnv),
		strings.TrimSpace(targetProf.BearerEnv),
	} {
		if explicit != "" {
			allow[explicit] = true
		}
	}
	return func(key string) string {
		if allow[key] {
			return base(key)
		}
		if profileSwitchMaskedEnvKeys[key] {
			return ""
		}
		return base(key)
	}
}

func (m Model) switchProfile(name string) (tea.Model, tea.Cmd) {
	cfgPath := m.configPath
	if cfgPath == "" {
		resolvedPath, err := config.DefaultPath()
		if err != nil {
			m.errMsg = err.Error()
			m.overlay = OverlayNone
			return m, nil
		}
		cfgPath = resolvedPath
	}
	f, err := config.Load(cfgPath)
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}
	targetProf := f.Profiles[name]
	env := profileSwitchEnv(os.Getenv, targetProf)
	resolved, err := config.Resolve(f, env, config.Overrides{
		Profile:       name,
		AllowWrite:    false,
		AllowWriteSet: true,
	})
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}
	newClient, err := client.NewWithEnv(resolved, env)
	if err != nil {
		m.errMsg = err.Error()
		m.overlay = OverlayNone
		return m, nil
	}
	oldClient := m.client
	m.cancelProfileContext()
	m.profileCtx, m.profileCancel = context.WithCancel(context.Background())

	m.client = newClient
	m.profileName = name
	m.readOnly = !newClient.AllowWrite()
	m.overlay = OverlayNone
	m.navStack = nil
	m.filters = map[ViewID]string{}
	m.unassignedOnly = false
	m.showSystem = false
	m.showMonitorTasks = false
	m.pollingPaused = false
	m.closeInspector()
	m.inspectorCache = map[string]inspectorCacheEntry{}
	m.schemaCache = map[string][]render.FieldMapping{}
	m.prevPoolTotals = nil
	m.poolRates = map[string]PoolRate{}
	m.nodePressure = map[string]NodePressure{}
	m.partialWarnings = nil
	m.lastRefresh = time.Time{}
	m.pollMs = 0
	m.lastExplainFP = ""
	m.info = nil
	m.health = nil
	m.lastShardHealth = client.ClusterHealth{}
	m.hasLastShardHealth = false
	m.doctorRep = nil
	m.indices = nil
	m.shards = nil
	m.nodes = nil
	m.tasks = nil
	m.aliases = nil
	m.threadPools = nil
	m.queryOutput = nil
	m.queryRawBytes = nil
	m.querySearchResp = nil
	m.queryPipeCols = nil
	m.queryPipeRows = nil
	m.queryEnvelope = ""
	m.queryHitDetailOpen = false
	m.queryHitDetailUnwrapped = false
	m.queryHitDetailIdx = -1
	m.querySearch = ""
	m.queryMatches = nil
	m.queryHistoryIdx = -1
	m.profileList, m.profileSel, _ = loadProfileEntries(m.configPath, name)
	m.errMsg = ""
	m.setTimedStatus("switched to profile "+name+" ([RO])", 4*time.Second)
	m.loading = true
	m.fetchSeq++
	m.profileGen++
	m.runtimeCache = &tuiRuntimeCache{}

	closeOldCmd := func() tea.Msg {
		if oldClient != nil {
			oldClient.Close()
		}
		return nil
	}
	return m, tea.Batch(closeOldCmd, m.fetchClusterCmd(m.fetchSeq))
}

func (m *Model) recordQueryHistory(entry QueryHistoryEntry) {
	safe := QueryHistoryEntry{
		Profile: redact.SanitizeInline(entry.Profile),
		Mode:    entry.Mode,
		Target:  m.scrubForDisk(entry.Target),
		Query:   m.scrubForDisk(entry.Query),
		Method:  redact.SanitizeInline(entry.Method),
		Path:    m.scrubForDisk(entry.Path),
		Body:    m.scrubForDisk(entry.Body),
	}
	if len(m.queryHistory) > 0 && m.queryHistory[len(m.queryHistory)-1] == safe {
		m.queryHistoryIdx = len(m.queryHistory) - 1
		return
	}
	m.queryHistory = append(m.queryHistory, safe)
	if len(m.queryHistory) > maxQueryHistory {
		m.queryHistory = m.queryHistory[len(m.queryHistory)-maxQueryHistory:]
	}
	m.queryHistoryIdx = len(m.queryHistory) - 1
	m.saveQueryHistoryToDisk()
}

func (m Model) profileHistoryIndices() []int {
	var indices []int
	for i, e := range m.queryHistory {
		if m.profileName == "" || e.Profile == "" || e.Profile == m.profileName {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		for i := range m.queryHistory {
			indices = append(indices, i)
		}
	}
	return indices
}

func (m *Model) cycleQueryHistory(delta int) {
	indices := m.profileHistoryIndices()
	if len(indices) == 0 {
		return
	}
	pos := -1
	for i, rawIdx := range indices {
		if rawIdx == m.queryHistoryIdx {
			pos = i
			break
		}
	}
	if pos < 0 {
		pos = len(indices) - 1
	} else {
		pos = min(max(0, pos+delta), len(indices)-1)
	}
	m.queryHistoryIdx = indices[pos]
	e := m.queryHistory[m.queryHistoryIdx]
	m.queryMode = e.Mode
	m.queryRestMode = e.Mode == QueryModeREST
	if m.queryRestMode {
		m.methodInput.SetText(e.Method)
		m.pathInput.SetText(e.Path)
		m.restBodyBuf.SetText(e.Body)
	} else {
		m.targetInput.SetText(e.Target)
		m.queryBuf.SetText(e.Query)
	}
}

func (m Model) currentFilter() string {
	return m.filters[m.activeView]
}

func (m *Model) resetTableSelection(v ViewID) {
	if ts, ok := m.tableStates[v]; ok {
		ts.Selected = 0
		ts.Offset = 0
		ts.SelectedKey = ""
		m.tableStates[v] = ts
	}
	m.syncTableSelection(v)
}

func (m *Model) cycleSort(reverseOnly bool) {
	ts, ok := m.tableStates[m.activeView]
	if !ok {
		return
	}
	colCounts := map[ViewID]int{
		ViewNodes:   9,
		ViewIndices: 7,
		ViewAliases: 5,
		ViewShards:  7,
		ViewTasks:   6,
	}
	nCols := colCounts[m.activeView]
	if nCols <= 0 {
		return
	}
	if reverseOnly {
		ts.SortDesc = !ts.SortDesc
	} else {
		ts.SortCol = (ts.SortCol + 1) % nCols
		ts.SortDesc = isNumericOrPressureCol(m.activeView, ts.SortCol)
	}
	ts.Selected = 0
	ts.Offset = 0
	ts.SelectedKey = ""
	m.tableStates[m.activeView] = ts
	m.syncTableSelection(m.activeView)
}

func isNumericOrPressureCol(v ViewID, col int) bool {
	switch v {
	case ViewNodes:
		return col == 0 || col >= 3
	case ViewIndices:
		return col >= 3
	case ViewShards:
		return col == 3 || col == 4
	case ViewTasks:
		return col == 3
	default:
		return false
	}
}

func (m *Model) syncTableSelection(v ViewID) {
	if v == ViewQuery {
		return
	}
	vis := m.tableVisibleRows(v)
	total, keyAt, findKey := m.viewKeyAccessors(v)
	ts := m.tableStates[v]
	ts.SyncVirtual(total, vis, keyAt, findKey)
	m.tableStates[v] = ts
}

func (m Model) viewKeyAccessors(v ViewID) (int, func(int) string, func(string) int) {
	switch v {
	case ViewTriage:
		items := m.buildTriageItems()
		return len(items),
			func(i int) string { return items[i].Key },
			func(target string) int {
				for i := range items {
					if items[i].Key == target {
						return i
					}
				}
				return -1
			}
	case ViewNodes:
		rows := m.filteredNodes()
		return len(rows),
			func(i int) string { return rows[i].Name },
			func(target string) int {
				for i := range rows {
					if rows[i].Name == target {
						return i
					}
				}
				return -1
			}
	case ViewIndices:
		rows := m.filteredIndices()
		return len(rows),
			func(i int) string { return rows[i].Index },
			func(target string) int {
				for i := range rows {
					if rows[i].Index == target {
						return i
					}
				}
				return -1
			}
	case ViewAliases:
		rows := m.filteredAliases()
		return len(rows),
			func(i int) string { return rows[i].Alias + "->" + rows[i].Index },
			func(target string) int {
				for i := range rows {
					if matchAliasKey(rows[i], target) {
						return i
					}
				}
				return -1
			}
	case ViewShards:
		rows := m.filteredShards()
		return len(rows),
			func(i int) string { return formatShardKey(rows[i]) },
			func(target string) int {
				for i := range rows {
					if matchShardKey(rows[i], target) {
						return i
					}
				}
				return -1
			}
	case ViewTasks:
		rows := m.filteredTasks()
		return len(rows),
			func(i int) string { return rows[i].TaskID },
			func(target string) int {
				for i := range rows {
					if rows[i].TaskID == target {
						return i
					}
				}
				return -1
			}
	default:
		return 0, func(int) string { return "" }, nil
	}
}

func (m Model) filteredIndices() []client.IndexInfo {
	f := m.filters[ViewIndices]
	ts := m.tableStates[ViewIndices]
	d, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := indicesCacheKey{
		base:       tableSliceCacheKey{stamp: stamp, filter: f, sortCol: ts.SortCol, sortDesc: ts.SortDesc},
		showSystem: m.showSystem,
	}

	rc.mu.Lock()
	if rc.indicesValid && rc.indicesKey == key {
		out := rc.indices
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(f)
	byIndex := d.byIndex
	out := make([]client.IndexInfo, 0, len(m.indices))
	for _, idx := range m.indices {
		if !m.showSystem && isSystemIndex(idx.Index) {
			continue
		}
		if !cf.empty {
			var bag string
			if sum, ok := byIndex[idx.Index]; ok {
				bag = sum.filterBag
			}
			if !cf.matches(idx.Index, idx.Health, idx.Status, bag) {
				continue
			}
		}
		out = append(out, idx)
	}

	sortIndicesSlice(out, ts.SortCol, ts.SortDesc, byIndex)

	rc.mu.Lock()
	rc.indicesKey = key
	rc.indices = out
	rc.indicesValid = true
	rc.mu.Unlock()
	return out
}

func sortIndicesSlice(out []client.IndexInfo, sortCol int, sortDesc bool, byIndex map[string]indexAliasSummary) {
	sort.SliceStable(out, func(i, j int) bool {
		var c int
		switch sortCol {
		case 0:
			c = cmp.Compare(severityRank(out[i].Health), severityRank(out[j].Health))
			if c == 0 {
				dsi := strings.HasPrefix(out[i].Index, ".ds-")
				dsj := strings.HasPrefix(out[j].Index, ".ds-")
				if dsi != dsj {
					if !dsi {
						c = -1
					} else {
						c = 1
					}
				}
			}
			if c == 0 {
				c = cmp.Compare(out[j].StoreBytes, out[i].StoreBytes)
			}
		case 2:
			c = cmp.Compare(byIndex[out[i].Index].filterBag, byIndex[out[j].Index].filterBag)
		case 3:
			c = cmp.Compare(out[i].Primary+out[i].Replica, out[j].Primary+out[j].Replica)
		case 4:
			c = cmp.Compare(out[i].DocsCount, out[j].DocsCount)
		case 5:
			c = cmp.Compare(deletedDocsPercent(out[i].DocsCount, out[i].DocsDeleted), deletedDocsPercent(out[j].DocsCount, out[j].DocsDeleted))
		case 6:
			c = cmp.Compare(out[i].StoreBytes, out[j].StoreBytes)
		default:
			c = cmp.Compare(out[i].Index, out[j].Index)
		}
		if c == 0 {
			c = cmp.Compare(out[i].Index, out[j].Index)
		}
		if sortDesc {
			return c > 0
		}
		return c < 0
	})
}

func (m Model) filteredShards() []client.ShardInfo {
	f := m.filters[ViewShards]
	ts := m.tableStates[ViewShards]
	_, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := shardsCacheKey{
		base:           tableSliceCacheKey{stamp: stamp, filter: f, sortCol: ts.SortCol, sortDesc: ts.SortDesc},
		showSystem:     m.showSystem,
		unassignedOnly: m.unassignedOnly,
	}

	rc.mu.Lock()
	if rc.shardsValid && rc.shardsKey == key {
		out := rc.shards
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(f)
	out := make([]client.ShardInfo, 0, len(m.shards))
	for _, sh := range m.shards {
		if !m.showSystem && isSystemIndex(sh.Index) {
			continue
		}
		if m.unassignedOnly && isStartedShardState(sh.State) {
			continue
		}
		if !cf.empty {
			shdTag := strconv.Itoa(sh.Shard) + sh.PriRep
			if !cf.matches(sh.Index, shdTag, sh.State, sh.Node, sh.UnassignedReason) {
				continue
			}
		}
		out = append(out, sh)
	}

	sortShardsSlice(out, ts.SortCol, ts.SortDesc)

	rc.mu.Lock()
	rc.shardsKey = key
	rc.shards = out
	rc.shardsValid = true
	rc.mu.Unlock()
	return out
}

func sortShardsSlice(out []client.ShardInfo, sortCol int, sortDesc bool) {
	sort.SliceStable(out, func(i, j int) bool {
		var c int
		switch sortCol {
		case 1:
			c = cmp.Compare(out[i].Shard, out[j].Shard)
		case 2:
			c = cmp.Compare(shardSeverityRank(out[i].State), shardSeverityRank(out[j].State))
			if c == 0 && out[i].Primary != out[j].Primary {
				if out[i].Primary {
					c = -1
				} else {
					c = 1
				}
			}
		case 3:
			c = cmp.Compare(out[i].Docs, out[j].Docs)
		case 4:
			c = cmp.Compare(out[i].StoreBytes, out[j].StoreBytes)
		case 5:
			c = cmp.Compare(out[i].Node, out[j].Node)
		case 6:
			c = cmp.Compare(out[i].UnassignedReason, out[j].UnassignedReason)
		default:
			c = cmp.Compare(out[i].Index, out[j].Index)
		}
		if c == 0 {
			c = cmp.Compare(out[i].Index, out[j].Index)
			if c == 0 {
				c = cmp.Compare(out[i].Shard, out[j].Shard)
			}
		}
		if sortDesc {
			return c > 0
		}
		return c < 0
	})
}

func shardSeverityRank(state string) int {
	switch state {
	case "UNASSIGNED":
		return 0
	case "INITIALIZING":
		return 1
	case "RELOCATING":
		return 2
	case "STARTED":
		return 3
	}
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "UNASSIGNED":
		return 0
	case "INITIALIZING":
		return 1
	case "RELOCATING":
		return 2
	case "STARTED":
		return 3
	default:
		return 4
	}
}

func (m Model) filteredNodes() []client.NodeInfo {
	ts := m.tableStates[ViewNodes]
	return m.cachedFilteredNodes(m.filters[ViewNodes], ts.SortCol, ts.SortDesc)
}

func (m Model) cachedFilteredNodes(f string, sortCol int, sortDesc bool) []client.NodeInfo {
	_, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := tableSliceCacheKey{stamp: stamp, filter: f, sortCol: sortCol, sortDesc: sortDesc}

	rc.mu.Lock()
	if rc.nodesValid && rc.nodesKey == key {
		out := rc.nodes
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(f)
	out := make([]client.NodeInfo, 0, len(m.nodes))
	for _, n := range m.nodes {
		if !cf.empty {
			masterTag := ""
			if n.Master {
				masterTag = "master star"
			}
			if !cf.matches(n.Name, n.IP, n.Role, masterTag) {
				continue
			}
		}
		out = append(out, n)
	}

	m.sortNodesSlice(out, sortCol, sortDesc)

	rc.mu.Lock()
	rc.nodesKey = key
	rc.nodes = out
	rc.nodesValid = true
	rc.mu.Unlock()
	return out
}

func (m Model) sortNodesSlice(out []client.NodeInfo, sortCol int, sortDesc bool) {
	sort.SliceStable(out, func(i, j int) bool {
		var c int
		switch sortCol {
		case 0:
			c = cmp.Compare(m.nodeScore(out[i]), m.nodeScore(out[j]))
		case 2:
			c = cmp.Compare(out[i].IP, out[j].IP)
		case 3:
			c = cmp.Compare(out[i].CPUPercent, out[j].CPUPercent)
		case 4:
			c = cmp.Compare(out[i].Load1m, out[j].Load1m)
		case 5:
			c = cmp.Compare(out[i].HeapPercent, out[j].HeapPercent)
		case 6:
			c = cmp.Compare(out[i].DiskUsedPercent, out[j].DiskUsedPercent)
		case 7:
			pi := m.nodePressure[out[i].Name]
			pj := m.nodePressure[out[j].Name]
			c = cmp.Compare(pi.TotalRejPerSec*1000+float64(pi.TotalQueue), pj.TotalRejPerSec*1000+float64(pj.TotalQueue))
		case 8:
			c = cmp.Compare(out[i].ShardCount, out[j].ShardCount)
		default:
			c = cmp.Compare(out[i].Name, out[j].Name)
		}
		if c == 0 {
			c = cmp.Compare(out[i].Name, out[j].Name)
		}
		if sortDesc {
			return c > 0
		}
		return c < 0
	})
}

func (m Model) filteredTasks() []client.TaskInfo {
	f := m.filters[ViewTasks]
	ts := m.tableStates[ViewTasks]
	_, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := tasksCacheKey{
		base:             tableSliceCacheKey{stamp: stamp, filter: f, sortCol: ts.SortCol, sortDesc: ts.SortDesc},
		showMonitorTasks: m.showMonitorTasks,
	}

	rc.mu.Lock()
	if rc.tasksValid && rc.tasksKey == key {
		out := rc.tasks
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(f)
	out := make([]client.TaskInfo, 0, len(m.tasks))
	for _, tk := range m.tasks {
		if !m.showMonitorTasks && isInternalMonitorTask(tk) {
			continue
		}
		if !cf.empty && !cf.matches(tk.Node, tk.Action, tk.Type, tk.TaskID, tk.Description) {
			continue
		}
		out = append(out, tk)
	}

	sortTasksSlice(out, ts.SortCol, ts.SortDesc)

	rc.mu.Lock()
	rc.tasksKey = key
	rc.tasks = out
	rc.tasksValid = true
	rc.mu.Unlock()
	return out
}

func sortTasksSlice(out []client.TaskInfo, sortCol int, sortDesc bool) {
	sort.SliceStable(out, func(i, j int) bool {
		var c int
		switch sortCol {
		case 1:
			c = cmp.Compare(out[i].Action, out[j].Action)
		case 2:
			c = cmp.Compare(out[i].Type, out[j].Type)
		case 3:
			c = cmp.Compare(out[i].RunningTimeNs, out[j].RunningTimeNs)
		case 4:
			c = cmp.Compare(out[i].TaskID, out[j].TaskID)
		case 5:
			c = cmp.Compare(out[i].Description, out[j].Description)
		default:
			c = cmp.Compare(out[i].Node, out[j].Node)
		}
		if c == 0 {
			c = cmp.Compare(out[i].TaskID, out[j].TaskID)
		}
		if sortDesc {
			return c > 0
		}
		return c < 0
	})
}

func (m Model) filteredAliases() []client.AliasInfo {
	f := m.filters[ViewAliases]
	ts := m.tableStates[ViewAliases]
	d, stamp := m.derivedSnapshot()
	rc := m.activeRuntimeCache()
	key := tableSliceCacheKey{stamp: stamp, filter: f, sortCol: ts.SortCol, sortDesc: ts.SortDesc}

	rc.mu.Lock()
	if rc.aliasesValid && rc.aliasesKey == key {
		out := rc.aliases
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(f)
	writeCounts := d.writeAliasCounts

	out := make([]client.AliasInfo, 0, len(m.aliases))
	for _, a := range m.aliases {
		if !cf.empty {
			wTag := "read"
			if a.IsWriteIndex {
				if writeCounts[a.Alias] > 1 {
					wTag = "write multi collision"
				} else {
					wTag = "write"
				}
			}
			fltTag := ""
			if a.HasFilter {
				fltTag = "filtered"
			}
			if !cf.matches(a.Alias, a.Index, wTag, fltTag, a.RoutingIndex, a.RoutingSearch) {
				continue
			}
		}
		out = append(out, a)
	}

	sortAliasesSlice(out, ts.SortCol, ts.SortDesc, writeCounts)

	rc.mu.Lock()
	rc.aliasesKey = key
	rc.aliases = out
	rc.aliasesValid = true
	rc.mu.Unlock()
	return out
}

func sortAliasesSlice(out []client.AliasInfo, sortCol int, sortDesc bool, writeCounts map[string]int) {
	aliasRank := func(a client.AliasInfo) int {
		if a.IsWriteIndex && writeCounts[a.Alias] > 1 {
			return 0 // multi-write collision first
		}
		if a.IsWriteIndex {
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		var c int
		switch sortCol {
		case 1:
			c = cmp.Compare(out[i].Index, out[j].Index)
		case 2:
			c = cmp.Compare(aliasRank(out[i]), aliasRank(out[j]))
		default:
			c = cmp.Compare(out[i].Alias, out[j].Alias)
		}
		if c == 0 {
			c = cmp.Compare(out[i].Alias, out[j].Alias)
			if c == 0 {
				c = cmp.Compare(out[i].Index, out[j].Index)
			}
		}
		if sortDesc {
			return c > 0
		}
		return c < 0
	})
}

func severityRank(health string) int {
	switch health {
	case "red":
		return 0
	case "yellow":
		return 1
	case "green":
		return 2
	}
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

func isSystemIndex(name string) bool {
	return client.IsSystemIndex(name)
}

func (m Model) selectedIndex() (client.IndexInfo, bool) {
	rows := m.filteredIndices()
	if len(rows) == 0 {
		return client.IndexInfo{}, false
	}
	sel := min(max(0, m.tableStates[ViewIndices].Selected), len(rows)-1)
	return rows[sel], true
}

func (m Model) selectedIndexName() string {
	idx, ok := m.selectedIndex()
	if !ok {
		return ""
	}
	return idx.Index
}

func (m Model) selectedShard() (client.ShardInfo, bool) {
	rows := m.filteredShards()
	if len(rows) == 0 {
		return client.ShardInfo{}, false
	}
	sel := min(max(0, m.tableStates[ViewShards].Selected), len(rows)-1)
	return rows[sel], true
}

func (m Model) selectedNode() (client.NodeInfo, bool) {
	rows := m.filteredNodes()
	if len(rows) == 0 {
		return client.NodeInfo{}, false
	}
	sel := min(max(0, m.tableStates[ViewNodes].Selected), len(rows)-1)
	return rows[sel], true
}

func (m Model) selectedNodeName() string {
	n, ok := m.selectedNode()
	if !ok {
		return ""
	}
	return n.Name
}

func (m Model) selectedTask() (client.TaskInfo, bool) {
	rows := m.filteredTasks()
	if len(rows) == 0 {
		return client.TaskInfo{}, false
	}
	sel := min(max(0, m.tableStates[ViewTasks].Selected), len(rows)-1)
	return rows[sel], true
}

func (m Model) selectedAlias() (client.AliasInfo, bool) {
	rows := m.filteredAliases()
	if len(rows) == 0 {
		return client.AliasInfo{}, false
	}
	sel := min(max(0, m.tableStates[ViewAliases].Selected), len(rows)-1)
	return rows[sel], true
}
