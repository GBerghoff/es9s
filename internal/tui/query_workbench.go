package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
	"github.com/GBerghoff/es9s/internal/ui"
)

// QueryMode identifies the active query dialect in 7 Query Workbench.
type QueryMode int

const (
	QueryModeDSL QueryMode = iota
	QueryModePipe
	QueryModeLucene
	QueryModeREST
)

// QueryPane identifies which sub-pane of 7 Query Workbench holds keyboard focus.
type QueryPane int

const (
	QPaneResults QueryPane = iota
	QPaneEditor
	QPaneTarget
	QPaneMethod
	QPaneSchema
)

// ResultViewMode controls how query results render in the Workbench response pane.
type ResultViewMode int

const (
	ResultViewTable ResultViewMode = iota
	ResultViewJSON
	ResultViewAggs
)

// QueryHistoryEntry records an executed Search, ES|QL/PPL, or REST request.
type QueryHistoryEntry struct {
	Profile string    `json:"profile,omitempty"`
	Mode    QueryMode `json:"mode"`
	Target  string    `json:"target,omitempty"`
	Query   string    `json:"query,omitempty"`
	Method  string    `json:"method,omitempty"`
	Path    string    `json:"path,omitempty"`
	Body    string    `json:"body,omitempty"`
}

type schemaLoadedMsg struct {
	profileGen int
	target     string
	fields     []render.FieldMapping
	err        error
}

type editorFinishedMsg struct {
	tempPath string
	err      error
}

type queryResultMsg struct {
	profileGen   int
	mode         QueryMode
	wasWrite     bool
	envelope     string
	envelopeTone CellTone
	rawBytes     []byte
	searchResp   *client.SearchResponse
	pipeCols     []string
	pipeRows     [][]string
	errBody      []byte
	err          error
}

const defaultDSLTemplate = "{\n  \"query\": {\n    \"match_all\": {}\n  }\n}"

func (m Model) isOpenSearch() bool {
	return m.info != nil && m.info.Flavor == client.FlavorOpenSearch
}

func (m Model) pipeDialectName() string {
	if m.isOpenSearch() {
		return "PPL"
	}
	return "ES|QL"
}

func (m Model) queryModeLabel(mode QueryMode) string {
	switch mode {
	case QueryModeDSL:
		return "DSL"
	case QueryModePipe:
		return m.pipeDialectName()
	case QueryModeLucene:
		return "Lucene"
	case QueryModeREST:
		return "REST"
	default:
		return "DSL"
	}
}

func (m *Model) setQueryMode(mode QueryMode) {
	m.queryMode = mode
	m.queryRestMode = mode == QueryModeREST
	cur := strings.TrimSpace(m.queryBuf.Text())
	target := strings.TrimSpace(m.targetInput.Text())
	if target == "" || target == "_all" {
		target = "*"
	}
	switch mode {
	case QueryModeDSL:
		if cur == "" || cur == "*" || strings.HasPrefix(cur, "FROM ") || strings.HasPrefix(cur, "source =") {
			m.queryBuf.SetText(defaultDSLTemplate)
		}
	case QueryModePipe:
		isDefaultOther := cur == "" || cur == "*" || strings.HasPrefix(cur, "{") ||
			(m.isOpenSearch() && strings.HasPrefix(cur, "FROM ")) ||
			(!m.isOpenSearch() && strings.HasPrefix(cur, "source =")) ||
			(!strings.Contains(cur, "|") && !strings.HasPrefix(cur, "FROM ") && !strings.HasPrefix(cur, "source ="))
		if isDefaultOther {
			if m.isOpenSearch() {
				m.queryBuf.SetText(fmt.Sprintf("source = %s\n| head 20", target))
			} else {
				m.queryBuf.SetText(fmt.Sprintf("FROM %s\n| LIMIT 20", target))
			}
		}
	case QueryModeLucene:
		if cur == "" || strings.HasPrefix(cur, "{") || strings.HasPrefix(cur, "FROM ") || strings.HasPrefix(cur, "source =") {
			m.queryBuf.SetText("*")
		}
	}
}

func (m *Model) handoffToQueryWorkbench(target string) tea.Cmd {
	clean := strings.TrimSpace(target)
	if clean == "" {
		clean = "_all"
	}
	m.pushPivot(clean, "")
	m.closeInspector()
	m.activeView = ViewQuery
	m.targetInput.SetText(clean)
	switch m.queryMode {
	case QueryModeREST:
		m.setQueryMode(QueryModeDSL)
	case QueryModePipe:
		if m.isOpenSearch() {
			m.queryBuf.SetText(fmt.Sprintf("source = %s\n| head 20", clean))
		} else {
			m.queryBuf.SetText(fmt.Sprintf("FROM %s\n| LIMIT 20", clean))
		}
	}
	m.queryPane = QPaneEditor
	m.queryEditing = true
	return m.ensureQuerySchemaCmd()
}

func (m Model) ensureQuerySchemaCmd() tea.Cmd {
	if m.queryMode == QueryModeREST {
		return nil
	}
	target := strings.TrimSpace(m.targetInput.Text())
	if target == "" || target == "_all" || target == "*" {
		return nil
	}
	if _, ok := m.schemaCache[target]; ok {
		return nil
	}
	c := m.client
	gen := m.profileGen
	parentCtx := m.activeProfileContext()
	return func() tea.Msg {
		if c == nil {
			return schemaLoadedMsg{profileGen: gen, target: target}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 8*time.Second))
		defer cancel()
		raw, err := c.IndexMappings(ctx, target)
		if err != nil {
			return schemaLoadedMsg{profileGen: gen, target: target, err: err}
		}
		return schemaLoadedMsg{
			profileGen: gen,
			target:     target,
			fields:     render.FlattenMappings(raw),
		}
	}
}

func schemaFieldMatchesToken(f render.FieldMapping, lowerNeedle string) bool {
	if containsFold(f.Path, lowerNeedle) || containsFold(f.Type, lowerNeedle) || containsFold(f.NestedParent, lowerNeedle) {
		return true
	}
	for _, sf := range f.Subfields {
		if containsFold(sf, lowerNeedle) {
			return true
		}
	}
	return false
}

func schemaFieldMatches(cf compiledFilter, f render.FieldMapping) bool {
	if cf.empty {
		return true
	}
	for _, tok := range cf.neg {
		if schemaFieldMatchesToken(f, tok) {
			return false
		}
	}
	for _, tok := range cf.pos {
		if !schemaFieldMatchesToken(f, tok) {
			return false
		}
	}
	return true
}

func (m Model) filteredSchemaFields() []render.FieldMapping {
	target := strings.TrimSpace(m.targetInput.Text())
	all := m.schemaCache[target]
	if len(all) == 0 {
		return nil
	}
	q := strings.TrimSpace(m.schemaFilter.Text())
	if q == "" {
		return all
	}
	rc := m.activeRuntimeCache()
	key := schemaFilterCacheKey{
		firstPtr: sliceFirstPtr(all),
		allLen:   len(all),
		filter:   q,
	}
	rc.mu.Lock()
	if rc.schemaValid && rc.schemaKey == key {
		out := rc.schemaFields
		rc.mu.Unlock()
		return out
	}
	rc.mu.Unlock()

	cf := compileFilter(q)
	var out []render.FieldMapping
	for _, f := range all {
		if schemaFieldMatches(cf, f) {
			out = append(out, f)
		}
	}

	rc.mu.Lock()
	rc.schemaKey = key
	rc.schemaFields = out
	rc.schemaValid = true
	rc.mu.Unlock()
	return out
}

func (m *Model) insertSchemaFieldIntoQuery(f render.FieldMapping, asClause bool) {
	rawPath := redact.SanitizeInline(f.Path)
	cleanType := strings.TrimSpace(redact.SanitizeInline(f.Type))
	if !asClause {
		// Bare Enter inserts the exact selected field path without rewriting text to .keyword.
		if m.queryMode == QueryModeREST {
			m.restBodyBuf.InsertText(rawPath)
		} else {
			m.queryBuf.InsertText(rawPath)
		}
		m.queryPane = QPaneEditor
		m.queryEditing = true
		return
	}

	// Filter clause ('f') prefers exact .keyword subfield on text / match_only_text fields.
	path := rawPath
	if cleanType == "text" || cleanType == "match_only_text" {
		for _, sf := range f.Subfields {
			if strings.HasPrefix(sf, "keyword:") {
				path = rawPath + ".keyword"
				break
			}
		}
	}

	switch m.queryMode {
	case QueryModeDSL:
		var leaf map[string]any
		if cleanType == "semantic_text" {
			leaf = map[string]any{"semantic": map[string]any{"field": path, "query": ""}}
		} else {
			leaf = map[string]any{"term": map[string]any{path: ""}}
		}
		var inner map[string]any
		if f.NestedParent != "" {
			inner = map[string]any{
				"nested": map[string]any{
					"path":  redact.SanitizeInline(f.NestedParent),
					"query": leaf,
				},
			}
		} else {
			inner = leaf
		}
		cur := strings.TrimSpace(m.queryBuf.Text())
		if cur == "" || cur == strings.TrimSpace(defaultDSLTemplate) {
			fullDoc, _ := json.MarshalIndent(map[string]any{"query": inner}, "", "  ")
			m.queryBuf.SetText(string(fullDoc))
			m.queryBuf.dirty = true
		} else {
			clauseBytes, _ := json.Marshal(inner)
			// Avoid appending outside the root '}' if cursor is resting at very end of buffer.
			m.stepInsideTrailingBrace()
			m.queryBuf.InsertText(string(clauseBytes))
		}
	case QueryModePipe:
		if m.isOpenSearch() {
			m.queryBuf.InsertText(fmt.Sprintf("\n| where %s = \"\"", path))
		} else {
			m.queryBuf.InsertText(fmt.Sprintf("\n| WHERE %s == \"\"", path))
		}
	default:
		m.queryBuf.InsertText(path + ":")
	}
	m.queryPane = QPaneEditor
	m.queryEditing = true
}

func (m *Model) stepInsideTrailingBrace() {
	m.queryBuf.clamp()
	lastRow := len(m.queryBuf.lines) - 1
	if m.queryBuf.row == lastRow && m.queryBuf.col == len(m.queryBuf.lines[lastRow]) {
		line := m.queryBuf.lines[lastRow]
		for i := len(line) - 1; i >= 0; i-- {
			if line[i] == '}' {
				m.queryBuf.col = i
				return
			}
		}
	}
}

func (m Model) launchExternalEditorCmd() tea.Cmd {
	ext := ".json"
	if m.queryMode == QueryModePipe {
		ext = ".esql"
	}
	content := m.queryBuf.Text()
	if m.queryMode == QueryModeREST {
		content = m.restBodyBuf.Text()
	}

	editorSpec := strings.TrimSpace(os.Getenv("VISUAL"))
	if editorSpec == "" {
		editorSpec = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	var bin string
	var args []string
	if editorSpec != "" {
		parts := splitCommandSpec(editorSpec)
		if len(parts) > 0 {
			bin = parts[0]
			args = parts[1:]
		}
	}
	if bin == "" {
		candidates := []string{"nvim", "vim", "vi", "nano"}
		if runtime.GOOS == "windows" {
			candidates = []string{"nvim", "vim", "notepad"}
		}
		for _, cand := range candidates {
			if p, err := exec.LookPath(cand); err == nil && p != "" {
				bin = p
				break
			}
		}
	}
	if bin == "" {
		return func() tea.Msg {
			return editorFinishedMsg{err: fmt.Errorf("no $VISUAL or $EDITOR configured")}
		}
	}

	tmpDir, err := os.MkdirTemp("", "es9s-edit-*")
	if err != nil {
		return func() tea.Msg {
			return editorFinishedMsg{err: fmt.Errorf("create private editor temp dir: %w", err)}
		}
	}
	tmpPath := filepath.Join(tmpDir, "query"+ext)
	//nolint:gosec // tmpPath is inside our newly created 0700 private directory.
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return func() tea.Msg {
			return editorFinishedMsg{err: fmt.Errorf("create temp query file: %w", err)}
		}
	}
	_, werr := f.WriteString(content)
	_ = f.Close()
	if werr != nil {
		_ = os.RemoveAll(tmpDir)
		return func() tea.Msg {
			return editorFinishedMsg{err: fmt.Errorf("write temp query file: %w", werr)}
		}
	}

	cmdArgs := append(append([]string(nil), args...), tmpPath)
	//nolint:gosec // Launching the user's own configured $VISUAL / $EDITOR is the explicit purpose of ^G / ^E.
	proc := exec.Command(bin, cmdArgs...)
	return tea.ExecProcess(proc, func(runErr error) tea.Msg {
		return editorFinishedMsg{tempPath: tmpPath, err: runErr}
	})
}

func splitCommandSpec(spec string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range spec {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func (m *Model) executeWorkbenchRequest() tea.Cmd {
	m.errMsg = ""
	// Leave editing mode on run so result hotkeys (t, J, a, w, v, /, j/k, Enter, y) work immediately.
	m.queryEditing = false
	if m.queryRestMode {
		m.queryMode = QueryModeREST
	}

	if m.queryMode == QueryModeREST {
		method := strings.ToUpper(strings.TrimSpace(m.methodInput.Text()))
		if method == "" {
			method = "GET"
			m.methodInput.SetText(method)
		}
		reqPath := strings.TrimSpace(m.pathInput.Text())
		if reqPath == "" {
			reqPath = "/"
			m.pathInput.SetText(reqPath)
		}
		body := m.restBodyBuf.Text()
		if err := client.CheckWriteGuardWithBody(method, reqPath, []byte(body), false); err != nil {
			if m.readOnly {
				safeReqPath := redact.SanitizeInline(redact.URL(reqPath))
				m.errMsg = fmt.Sprintf("read-only mode blocked %s %s (relaunch es9s with --allow-write, or press y e / y c to yank CLI/curl)", method, safeReqPath)
				return nil
			}
			m.pendingMethod = method
			m.pendingPath = reqPath
			m.pendingBody = body
			m.overlay = OverlayConfirmWrite
			return nil
		}
		m.recordQueryHistory(QueryHistoryEntry{
			Profile: m.profileName,
			Mode:    QueryModeREST,
			Method:  method,
			Path:    reqPath,
			Body:    body,
		})
		m.restBodyBuf.MarkClean()
		m.queryLoading = true
		m.setTimedStatus("executing REST request…", 10*time.Second)
		return m.runRestWorkbenchCmd(method, reqPath, body, false)
	}

	target := strings.TrimSpace(m.targetInput.Text())
	if target == "" {
		target = "_all"
		m.targetInput.SetText(target)
	}
	qText := strings.TrimSpace(m.queryBuf.Text())

	m.recordQueryHistory(QueryHistoryEntry{
		Profile: m.profileName,
		Mode:    m.queryMode,
		Target:  target,
		Query:   qText,
	})
	m.queryBuf.MarkClean()
	m.queryLoading = true
	m.setTimedStatus("running query…", 10*time.Second)

	if m.queryMode == QueryModePipe {
		return m.runPipeWorkbenchCmd(qText)
	}
	return m.runSearchWorkbenchCmd(target, qText, m.queryMode)
}

func (m Model) runSearchWorkbenchCmd(index, input string, mode QueryMode) tea.Cmd {
	c := m.client
	gen := m.profileGen
	hasColor := m.styles.Color
	parentCtx := m.activeProfileContext()

	return func() tea.Msg {
		if c == nil {
			return queryResultMsg{profileGen: gen, mode: mode, err: fmt.Errorf("no cluster client")}
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 15*time.Second))
		defer cancel()

		var lucene string
		var dsl []byte
		trimmed := strings.TrimSpace(input)
		switch {
		case strings.HasPrefix(trimmed, "{"):
			dsl = []byte(trimmed)
		case trimmed != "" && trimmed != "*":
			lucene = trimmed
		}

		sr, err := c.Search(ctx, index, lucene, dsl, 25, "", nil)
		durMs := time.Since(start).Milliseconds()
		if err != nil {
			return queryResultMsg{
				profileGen:   gen,
				mode:         mode,
				envelope:     fmt.Sprintf("SEARCH ERROR · %dms", durMs),
				envelopeTone: ToneFail,
				err:          err,
			}
		}

		tone := TonePass
		rel := sr.TotalRel
		if rel == "" {
			rel = "eq"
		}
		shardPart := ""
		if sr.ShardTotal > 0 {
			okShards := sr.ShardTotal - sr.ShardFailed
			shardPart = fmt.Sprintf(" · shards %d/%d", okShards, sr.ShardTotal)
		}
		flags := ""
		if sr.ShardFailed > 0 {
			tone = ToneFail
			failGlyph := "✖"
			if !hasColor {
				failGlyph = "X"
			}
			flags += fmt.Sprintf(" · %s %d SHARD FAILURES", failGlyph, sr.ShardFailed)
		}
		if sr.TimedOut {
			if tone != ToneFail {
				tone = ToneWarn
			}
			warnGlyph := "▲"
			if !hasColor {
				warnGlyph = "!"
			}
			flags += " · " + warnGlyph + " TIMED_OUT"
		}
		env := fmt.Sprintf("200 OK · %dms (took %dms) · %s hits (%s)%s%s",
			durMs, sr.Took, render.FormatCount(sr.TotalHits), rel, shardPart, flags)

		return queryResultMsg{
			profileGen:   gen,
			mode:         mode,
			envelope:     env,
			envelopeTone: tone,
			rawBytes:     sr.RawResponse,
			searchResp:   sr,
		}
	}
}

func isMissingPipeEndpoint(res *client.RawResponse) bool {
	if res == nil {
		return false
	}
	switch res.StatusCode {
	case 404, 405, 501:
		return true
	case 400:
		lower := strings.ToLower(string(res.Body))
		return strings.Contains(lower, "no handler found") ||
			strings.Contains(lower, "incorrect http method") ||
			strings.Contains(lower, "unrecognized") ||
			strings.Contains(lower, "invalid action")
	default:
		return false
	}
}

func executePipeRequestWithFallback(
	ctx context.Context,
	c *client.Client,
	flavor client.Flavor,
	payload []byte,
) (*client.RawResponse, string, error) {
	pplPaths := []string{"/_plugins/_ppl", "/_opendistro/_ppl", "/_ppl"}

	if flavor == client.FlavorElasticsearch {
		reqPath := "/_query?format=json"
		res, err := c.RawRequest(ctx, "POST", reqPath, payload)
		return res, reqPath, err
	}

	if flavor == client.FlavorUnknown {
		esPath := "/_query?format=json"
		firstRes, firstErr := c.RawRequest(ctx, "POST", esPath, payload)
		if firstErr == nil || firstRes == nil ||
			(firstRes.StatusCode != 400 && firstRes.StatusCode != 404 && firstRes.StatusCode != 405 && firstRes.StatusCode != 501) {
			return firstRes, esPath, firstErr
		}
		for _, pPath := range pplPaths {
			res, err := c.RawRequest(ctx, "POST", pPath, payload)
			if err == nil || !isMissingPipeEndpoint(res) {
				return res, pPath, err
			}
		}
		return firstRes, esPath, firstErr
	}

	// OpenSearch PPL endpoint evolution: /_plugins/_ppl -> /_opendistro/_ppl -> /_ppl
	var firstRes *client.RawResponse
	var firstPath string
	var firstErr error
	for i, pPath := range pplPaths {
		res, err := c.RawRequest(ctx, "POST", pPath, payload)
		if i == 0 {
			firstRes, firstPath, firstErr = res, pPath, err
		}
		if err == nil || !isMissingPipeEndpoint(res) {
			return res, pPath, err
		}
	}
	return firstRes, firstPath, firstErr
}

func extractEmbeddedPipeError(errVal any) string {
	switch v := errVal.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case bool:
		if v {
			return "pipe query error"
		}
		return ""
	case map[string]any:
		reason, _ := v["reason"].(string)
		details, _ := v["details"].(string)
		message, _ := v["message"].(string)
		typ, _ := v["type"].(string)
		reason = strings.TrimSpace(reason)
		details = strings.TrimSpace(details)
		message = strings.TrimSpace(message)
		typ = strings.TrimSpace(typ)
		switch {
		case reason != "" && details != "" && !strings.Contains(reason, details):
			return reason + " (" + details + ")"
		case reason != "":
			return reason
		case details != "":
			return details
		case message != "":
			return message
		case typ != "":
			return typ
		default:
			if len(v) > 0 {
				b, _ := json.Marshal(v)
				return string(b)
			}
		}
	}
	return ""
}

func inspectPipeResponseMeta(raw []byte) (embeddedStatus int, embeddedErr string, isPartial bool, shardsFailed int) {
	var meta struct {
		Status    int  `json:"status"`
		Error     any  `json:"error"`
		IsPartial bool `json:"is_partial"`
		TimedOut  bool `json:"timed_out"`
		Shards    *struct {
			Total  int `json:"total"`
			Failed int `json:"failed"`
		} `json:"_shards"`
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	dec.UseNumber()
	if err := dec.Decode(&meta); err != nil {
		return 0, "", false, 0
	}
	failed := 0
	if meta.Shards != nil && meta.Shards.Failed > 0 {
		failed = meta.Shards.Failed
	}
	return meta.Status, extractEmbeddedPipeError(meta.Error), meta.IsPartial || meta.TimedOut, failed
}

func (m Model) runPipeWorkbenchCmd(pipeQuery string) tea.Cmd {
	c := m.client
	gen := m.profileGen
	hasColor := m.styles.Color
	parentCtx := m.activeProfileContext()
	flavor := client.FlavorUnknown
	if m.info != nil && m.info.Flavor != "" {
		flavor = m.info.Flavor
	}
	dialect := m.pipeDialectName()
	rawVectors := m.queryRawVectors

	return func() tea.Msg {
		if c == nil {
			return queryResultMsg{profileGen: gen, mode: QueryModePipe, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 15*time.Second))
		defer cancel()

		payload, _ := json.Marshal(map[string]string{"query": pipeQuery})
		res, reqPath, err := executePipeRequestWithFallback(ctx, c, flavor, payload)
		if err != nil {
			var errBody []byte
			status := 0
			if res != nil {
				errBody = res.Body
				status = res.StatusCode
			}
			env := "PIPE QUERY ERROR"
			if status > 0 {
				env = fmt.Sprintf("HTTP %d · %s", status, reqPath)
			}
			return queryResultMsg{
				profileGen:   gen,
				mode:         QueryModePipe,
				envelope:     env,
				envelopeTone: ToneFail,
				errBody:      errBody,
				err:          err,
			}
		}

		embStatus, embErr, isPartial, shardsFailed := inspectPipeResponseMeta(res.Body)
		if embErr != "" || embStatus >= 400 {
			if embErr == "" {
				embErr = fmt.Sprintf("pipe query failed with embedded status %d", embStatus)
			}
			statusTag := res.StatusCode
			if embStatus >= 400 {
				statusTag = embStatus
			}
			safeBody := []byte(c.Scrub(string(res.Body)))
			return queryResultMsg{
				profileGen:   gen,
				mode:         QueryModePipe,
				envelope:     fmt.Sprintf("PIPE ERROR (%d) · %dms · %s", statusTag, res.DurationMs, reqPath),
				envelopeTone: ToneFail,
				errBody:      safeBody,
				err:          errors.New(redact.SanitizeInline(c.Scrub(embErr))),
			}
		}

		tabRes, tabErr := render.ParseTabularResult(dialect, res.Body, false, 0)
		if tabErr != nil {
			safeBody := []byte(c.Scrub(string(res.Body)))
			return queryResultMsg{
				profileGen:   gen,
				mode:         QueryModePipe,
				envelope:     fmt.Sprintf("PIPE ERROR · %dms · %s", res.DurationMs, reqPath),
				envelopeTone: ToneFail,
				errBody:      safeBody,
				err:          errors.New(redact.SanitizeInline(c.Scrub(tabErr.Error()))),
			}
		}

		cols, rows := tabularResultToPipeStrings(tabRes, rawVectors)
		tone := TonePass
		flags := ""
		warnGlyph := "▲"
		if !hasColor {
			warnGlyph = "!"
		}
		if shardsFailed > 0 {
			tone = ToneWarn
			flags += fmt.Sprintf(" · %s %d SHARD FAILURES", warnGlyph, shardsFailed)
		}
		if isPartial {
			tone = ToneWarn
			flags += " · " + warnGlyph + " PARTIAL"
		}
		env := fmt.Sprintf("HTTP %d · %dms · %d rows × %d cols%s", res.StatusCode, res.DurationMs, len(rows), len(cols), flags)
		return queryResultMsg{
			profileGen:   gen,
			mode:         QueryModePipe,
			envelope:     env,
			envelopeTone: tone,
			rawBytes:     res.Body,
			pipeCols:     cols,
			pipeRows:     rows,
		}
	}
}

func (m Model) runRestWorkbenchCmd(method, reqPath, body string, wasWrite bool) tea.Cmd {
	c := m.client
	gen := m.profileGen
	parentCtx := m.activeProfileContext()

	return func() tea.Msg {
		if c == nil {
			return queryResultMsg{profileGen: gen, mode: QueryModeREST, err: fmt.Errorf("no cluster client")}
		}
		ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout(c, 15*time.Second))
		defer cancel()

		var bodyBytes []byte
		if strings.TrimSpace(body) != "" {
			bodyBytes = []byte(body)
		}
		res, err := c.RawRequest(ctx, method, reqPath, bodyBytes)
		if err != nil {
			var errBody []byte
			status := 0
			if res != nil {
				errBody = res.Body
				status = res.StatusCode
			}
			env := fmt.Sprintf("%s %s FAILED", method, redact.SanitizeInline(reqPath))
			if status > 0 {
				env = fmt.Sprintf("HTTP %d · %dms · %s %s", status, res.DurationMs, method, redact.SanitizeInline(res.Path))
			}
			return queryResultMsg{
				profileGen:   gen,
				mode:         QueryModeREST,
				envelope:     env,
				envelopeTone: ToneFail,
				errBody:      errBody,
				err:          err,
			}
		}

		env := fmt.Sprintf("HTTP %d · %dms · %s %s", res.StatusCode, res.DurationMs, res.Method, redact.SanitizeInline(res.Path))
		return queryResultMsg{
			profileGen:   gen,
			mode:         QueryModeREST,
			wasWrite:     wasWrite,
			envelope:     env,
			envelopeTone: TonePass,
			rawBytes:     res.Body,
		}
	}
}

func tabularResultToPipeStrings(tr *render.TabularResult, rawVectors bool) ([]string, [][]string) {
	if tr == nil || len(tr.Columns) == 0 {
		return nil, nil
	}
	cols := make([]string, len(tr.Columns))
	for i, c := range tr.Columns {
		cols[i] = redact.SanitizeInline(c.Name)
	}
	rows := make([][]string, len(tr.Rows))
	for rIdx, rv := range tr.Rows {
		cells := make([]string, len(cols))
		for cIdx := range cols {
			if cIdx < len(rv) {
				cells[cIdx] = formatScalarCell(rv[cIdx], rawVectors)
			}
		}
		rows[rIdx] = cells
	}
	return cols, rows
}

func formatScalarCell(v any, rawVectors bool) string {
	if v == nil {
		return "null"
	}
	switch val := v.(type) {
	case string:
		return redact.SanitizeInline(val)
	case json.Number:
		return val.String()
	case bool:
		if val {
			return "true"
		}
		return "false"
	case []any:
		if !rawVectors && len(val) > 32 && isNumericAnySlice(val) {
			return fmt.Sprintf("[<numeric_array len=%d>]", len(val))
		}
		b, _ := json.Marshal(val)
		return redact.SanitizeInline(string(b))
	case map[string]any:
		b, _ := json.Marshal(val)
		return redact.SanitizeInline(string(b))
	default:
		return redact.SanitizeInline(fmt.Sprintf("%v", val))
	}
}

func isNumericAnySlice(s []any) bool {
	if len(s) == 0 {
		return false
	}
	for _, elem := range s {
		switch elem.(type) {
		case float64, float32, json.Number, int, int64, int32:
		default:
			return false
		}
	}
	return true
}

func (m *Model) applyQueryResult(msg queryResultMsg) {
	m.queryLoading = false
	m.queryEnvelope = msg.envelope
	m.queryEnvelopeTone = msg.envelopeTone
	m.queryRespScroll = 0
	m.queryHitDetailOpen = false
	m.queryHitDetailUnwrapped = false
	m.queryHitDetailIdx = -1
	m.querySearch = ""
	m.queryMatches = nil
	m.queryMatchIdx = 0

	if msg.err != nil {
		m.errMsg = ""
		m.statusMsg = ""
		m.querySearchResp = nil
		m.queryPipeCols = nil
		m.queryPipeRows = nil
		m.queryResultView = ResultViewJSON
		if len(msg.errBody) > 0 {
			m.queryRawBytes = msg.errBody
			formatted := render.FormatJSON(msg.errBody, m.styles)
			errHeader := m.styles.Fail.Render(" Error: " + redact.SanitizeInline(msg.err.Error()))
			m.queryOutput = append([]string{errHeader, ""}, strings.Split(strings.TrimRight(formatted, "\n"), "\n")...)
		} else {
			m.queryRawBytes = nil
			m.queryOutput = []string{
				m.styles.Fail.Render(" " + redact.SanitizeInline(msg.err.Error())),
			}
		}
		return
	}

	// Do not paint shard-failure or timed-out envelopes in green Pass status.
	if msg.envelopeTone == TonePass {
		m.setTimedStatus(msg.envelope, 4*time.Second)
	} else {
		m.statusMsg = ""
	}

	m.queryRawBytes = msg.rawBytes
	m.querySearchResp = msg.searchResp
	m.queryPipeCols = msg.pipeCols
	m.queryPipeRows = msg.pipeRows
	m.queryHitTableState = TableState{SortCol: -1}

	switch {
	case len(msg.pipeCols) > 0:
		m.queryResultView = ResultViewTable
	case msg.searchResp != nil && len(msg.searchResp.Hits) > 0:
		if m.queryResultView == ResultViewAggs && len(msg.searchResp.Aggregations) == 0 {
			m.queryResultView = ResultViewTable
		}
	case msg.searchResp != nil && len(msg.searchResp.Aggregations) > 0:
		m.queryResultView = ResultViewAggs
	default:
		m.queryResultView = ResultViewJSON
	}

	m.rebuildQueryJSONLines()
	m.refreshCachedHitsTable()
}

func (m *Model) rebuildQueryJSONLines() {
	st := m.styles
	if len(m.queryRawBytes) > 0 {
		src := m.queryRawBytes
		if !m.queryRawVectors {
			// Preserves _score, _explanation, inner_hits, highlight, sort, and matched_queries while compacting float vectors.
			src = render.CompactJSONBytes(src)
		}
		formatted := render.FormatJSON(src, st)
		lines := strings.Split(strings.TrimRight(formatted, "\n"), "\n")
		if m.queryFolded {
			lines = foldPrettyJSONLines(lines, 2)
		}
		m.queryOutput = lines
	}
	if m.queryHitDetailOpen {
		m.rebuildSingleHitDetailLines()
	}
	m.recomputeQueryMatches()
}

func (m *Model) restyleQueryOutputForTheme() {
	if len(m.queryOutput) > 0 && strings.HasPrefix(ansi.Strip(m.queryOutput[0]), " Error: ") && len(m.queryRawBytes) > 0 {
		errHeader := m.styles.Fail.Render(ansi.Strip(m.queryOutput[0]))
		formatted := render.FormatJSON(m.queryRawBytes, m.styles)
		m.queryOutput = append([]string{errHeader, ""}, strings.Split(strings.TrimRight(formatted, "\n"), "\n")...)
		m.recomputeQueryMatches()
		return
	}
	if len(m.queryRawBytes) > 0 {
		m.rebuildQueryJSONLines()
		return
	}
	if len(m.queryOutput) == 1 {
		m.queryOutput = []string{m.styles.Fail.Render(ansi.Strip(m.queryOutput[0]))}
	}
	if m.queryHitDetailIdx >= 0 {
		m.rebuildSingleHitDetailLines()
	}
	m.recomputeQueryMatches()
}

func (m Model) activeQueryTextLines() []string {
	if m.queryHitDetailOpen {
		return m.queryHitDetailLines
	}
	if m.queryResultView == ResultViewAggs && m.querySearchResp != nil && len(m.querySearchResp.Aggregations) > 0 {
		raw := marshalPrettySafe(m.querySearchResp.Aggregations)
		return strings.Split(strings.TrimRight(render.FormatJSON([]byte(raw), m.styles), "\n"), "\n")
	}
	return m.queryOutput
}

func formatShardFailureBanner(sh *client.SearchShards, width int, st ui.Styles) []string {
	if sh == nil || sh.Failed <= 0 {
		return nil
	}
	failGlyph := "✖"
	if !st.Color {
		failGlyph = "X"
	}
	lines := []string{
		st.Fail.Render(render.Truncate(fmt.Sprintf(" %s Partial shard failure: %d of %d shards failed", failGlyph, sh.Failed, sh.Total), width)),
	}
	seen := make(map[string]int)
	var order []string
	for _, f := range sh.Failures {
		sig := fmt.Sprintf("[%s] %s", f.Index, f.Reason)
		if seen[sig] == 0 {
			order = append(order, sig)
		}
		seen[sig]++
	}
	for i := 0; i < min(len(order), 3); i++ {
		sig := order[i]
		cnt := seen[sig]
		prefix := "   "
		if cnt > 1 {
			prefix = fmt.Sprintf("   (%d×) ", cnt)
		}
		for _, wrapped := range render.WrapLine(prefix+sig, max(20, width-2)) {
			lines = append(lines, st.Warn.Render(wrapped))
		}
	}
	if rem := len(order) - 3; rem > 0 {
		lines = append(lines, st.Warn.Render(fmt.Sprintf("   … +%d more distinct failure reasons (press J for raw _shards JSON)", rem)))
	}
	return lines
}

func foldPrettyJSONLines(lines []string, maxIndentSpaces int) []string {
	out := make([]string, 0, len(lines)/2+1)
	skipped := false
	for _, l := range lines {
		plain := ansi.Strip(l)
		spaces := 0
		for spaces < len(plain) && plain[spaces] == ' ' {
			spaces++
		}
		if spaces > maxIndentSpaces {
			if !skipped {
				out = append(out, strings.Repeat(" ", maxIndentSpaces+2)+"…")
				skipped = true
			}
			continue
		}
		skipped = false
		out = append(out, l)
	}
	return out
}

func (m *Model) recomputeQueryMatches() {
	m.queryMatches = computeTextMatches(m.activeQueryTextLines(), m.querySearch)
	if len(m.queryMatches) == 0 || m.queryMatchIdx >= len(m.queryMatches) {
		m.queryMatchIdx = 0
	}
}

const hitsCacheSlots = 8

type preparedSearchHitItem struct {
	id    string
	index string
	bag   string
	row   TableRow
}

type preparedSearchHitsEntry struct {
	searchResp  *client.SearchResponse
	firstHitPtr *client.SearchHit
	hitsLen     int
	rawVectors  bool
	cols        []Column
	allRows     []TableRow
	allOrig     []int
	items       []preparedSearchHitItem
}

type hitsTableCacheKey struct {
	searchResp    *client.SearchResponse
	firstHitPtr   *client.SearchHit
	hitsLen       int
	pipeColsFirst *string
	pipeColsLen   int
	pipeRowsFirst *[]string
	pipeRowsLen   int
	querySearch   string
	rawVectors    bool
}

type hitsTableCacheEntry struct {
	key  hitsTableCacheKey
	cols []Column
	rows []TableRow
	orig []int
}

func sliceFirstPtr[T any](s []T) *T {
	if len(s) == 0 {
		return nil
	}
	return &s[0]
}

func (m Model) currentHitsTableCacheKey() hitsTableCacheKey {
	var firstHit *client.SearchHit
	var hitsLen int
	if m.querySearchResp != nil {
		firstHit = sliceFirstPtr(m.querySearchResp.Hits)
		hitsLen = len(m.querySearchResp.Hits)
	}
	return hitsTableCacheKey{
		searchResp:    m.querySearchResp,
		firstHitPtr:   firstHit,
		hitsLen:       hitsLen,
		pipeColsFirst: sliceFirstPtr(m.queryPipeCols),
		pipeColsLen:   len(m.queryPipeCols),
		pipeRowsFirst: sliceFirstPtr(m.queryPipeRows),
		pipeRowsLen:   len(m.queryPipeRows),
		querySearch:   m.querySearch,
		rawVectors:    m.queryRawVectors,
	}
}

func (m Model) refreshCachedHitsTable() {
	_, _, _ = m.buildHitsTable()
}

// buildHitsTable extracts scannable dynamic columns, filtered rows, and original hit/row indices.
// Results are cached across render/scroll frames and invalidated only when response data or querySearch changes.
func (m Model) buildHitsTable() ([]Column, []TableRow, []int) {
	if len(m.queryPipeCols) == 0 && (m.querySearchResp == nil || len(m.querySearchResp.Hits) == 0) {
		return nil, nil, nil
	}
	rc := m.activeRuntimeCache()
	key := m.currentHitsTableCacheKey()
	for i := 0; i < hitsCacheSlots; i++ {
		if e := rc.hitsTableRing[i].Load(); e != nil && e.key == key {
			return e.cols, e.rows, e.orig
		}
	}

	var (
		cols []Column
		rows []TableRow
		orig []int
	)
	if len(m.queryPipeCols) > 0 {
		cols, rows, orig = m.buildPipeHitsTable()
	} else {
		cols, rows, orig = m.buildSearchHitsTable()
	}
	slot := (rc.hitsTableNext.Add(1) - 1) % hitsCacheSlots
	rc.hitsTableRing[slot].Store(&hitsTableCacheEntry{
		key:  key,
		cols: cols,
		rows: rows,
		orig: orig,
	})
	return cols, rows, orig
}

func (m Model) buildPipeHitsTable() ([]Column, []TableRow, []int) {
	const maxVisibleCols = 6
	visCount := min(len(m.queryPipeCols), maxVisibleCols)
	cols := make([]Column, visCount)
	for i := 0; i < visCount; i++ {
		title := strings.ToUpper(m.queryPipeCols[i])
		if i == visCount-1 && len(m.queryPipeCols) > maxVisibleCols {
			title += fmt.Sprintf(" (+%d)", len(m.queryPipeCols)-maxVisibleCols)
		}
		cols[i] = Column{Title: title, MinWidth: 8, Weight: 1}
	}
	rows := make([]TableRow, 0, len(m.queryPipeRows))
	orig := make([]int, 0, len(m.queryPipeRows))
	for idx, r := range m.queryPipeRows {
		if m.querySearch != "" && !matchesFilter(m.querySearch, r...) {
			continue
		}
		cells := make([]Cell, visCount)
		for cIdx := 0; cIdx < visCount; cIdx++ {
			val := ""
			if cIdx < len(r) {
				val = r[cIdx]
			}
			tone := ToneDefault
			if cIdx == 0 {
				tone = ToneBright
			}
			cells[cIdx] = Cell{Text: val, Tone: tone}
		}
		rows = append(rows, TableRow{Key: fmt.Sprintf("pipe:%d", idx), Cells: cells})
		orig = append(orig, idx)
	}
	return cols, rows, orig
}

func loadOrPrepareSearchHits(rc *tuiRuntimeCache, sr *client.SearchResponse, rawVectors bool) *preparedSearchHitsEntry {
	firstHit := sliceFirstPtr(sr.Hits)
	hitsLen := len(sr.Hits)
	for i := 0; i < hitsCacheSlots; i++ {
		if e := rc.preparedHitsRing[i].Load(); e != nil && e.searchResp == sr && e.firstHitPtr == firstHit && e.hitsLen == hitsLen && e.rawVectors == rawVectors {
			return e
		}
	}

	hits := sr.Hits
	if !rawVectors {
		hits = render.CompactSearchHits(sr.Hits)
	}
	hasScore := false
	for _, h := range hits {
		if h.Score != nil {
			hasScore = true
			break
		}
	}
	topKeys := pickTopHitSourceKeys(hits, 4)

	cols := []Column{
		{Title: "_ID", MinWidth: 10, Weight: 1, TruncMiddle: true},
	}
	if hasScore {
		cols = append(cols, Column{Title: "_SCORE", MinWidth: 7, Weight: 0, RightAlign: true})
	}
	showIdx := len(distinctHitIndices(hits)) > 1
	if showIdx {
		cols = append(cols, Column{Title: "_INDEX", MinWidth: 12, Weight: 1, TruncMiddle: true})
	}
	for _, k := range topKeys {
		cols = append(cols, Column{Title: strings.ToUpper(redact.SanitizeInline(k)), MinWidth: 10, Weight: 2})
	}
	if len(topKeys) == 0 {
		cols = append(cols, Column{Title: "_SOURCE", MinWidth: 24, Weight: 4})
	}

	allRows := make([]TableRow, len(hits))
	allOrig := make([]int, len(hits))
	items := make([]preparedSearchHitItem, len(hits))
	for hIdx, h := range hits {
		fullCompactedJSON, _ := json.Marshal(h)
		fullBag := redact.SanitizeInline(string(fullCompactedJSON))
		row := TableRow{
			Key:   fmt.Sprintf("%d:%s/%s", hIdx, h.Index, h.ID),
			Cells: buildSearchHitRowCells(h, hasScore, showIdx, topKeys, rawVectors),
		}
		allRows[hIdx] = row
		allOrig[hIdx] = hIdx
		items[hIdx] = preparedSearchHitItem{
			id:    h.ID,
			index: h.Index,
			bag:   fullBag,
			row:   row,
		}
	}

	entry := &preparedSearchHitsEntry{
		searchResp:  sr,
		firstHitPtr: firstHit,
		hitsLen:     hitsLen,
		rawVectors:  rawVectors,
		cols:        cols,
		allRows:     allRows,
		allOrig:     allOrig,
		items:       items,
	}
	slot := (rc.preparedHitsNext.Add(1) - 1) % hitsCacheSlots
	rc.preparedHitsRing[slot].Store(entry)
	return entry
}

func (m Model) buildSearchHitsTable() ([]Column, []TableRow, []int) {
	if m.querySearchResp == nil || len(m.querySearchResp.Hits) == 0 {
		return nil, nil, nil
	}
	prep := loadOrPrepareSearchHits(m.activeRuntimeCache(), m.querySearchResp, m.queryRawVectors)
	if m.querySearch == "" {
		return prep.cols, prep.allRows, prep.allOrig
	}
	rows := make([]TableRow, 0, len(prep.items))
	orig := make([]int, 0, len(prep.items))
	for hIdx, it := range prep.items {
		if !matchesFilter(m.querySearch, it.id, it.index, it.bag) {
			continue
		}
		rows = append(rows, it.row)
		orig = append(orig, hIdx)
	}
	return prep.cols, rows, orig
}

func buildSearchHitRowCells(h client.SearchHit, hasScore, showIdx bool, topKeys []string, rawVectors bool) []Cell {
	cells := []Cell{
		{Text: redact.SanitizeInline(h.ID), Tone: ToneBright, TruncMiddle: true},
	}
	if hasScore {
		scStr := "-"
		if h.Score != nil {
			scStr = fmt.Sprintf("%.3f", *h.Score)
		}
		cells = append(cells, Cell{Text: scStr, Tone: ToneAccent})
	}
	if showIdx {
		cells = append(cells, Cell{Text: redact.SanitizeInline(h.Index), Tone: ToneDim, TruncMiddle: true})
	}
	if len(topKeys) == 0 {
		rawSrc, _ := json.Marshal(h.Source)
		cells = append(cells, Cell{Text: redact.SanitizeInline(string(rawSrc)), Tone: ToneDefault})
		return cells
	}
	for _, k := range topKeys {
		valStr := formatScalarCell(lookupDotKey(h.Source, k), rawVectors)
		cells = append(cells, Cell{Text: valStr, Tone: classifyHitCellTone(k, valStr)})
	}
	return cells
}

// selectedFilteredHitIndex returns the original index into querySearchResp.Hits (or queryPipeRows)
// for the currently highlighted row in the filtered Hits Table, or -1 if none.
func (m Model) selectedFilteredHitIndex() int {
	if m.queryHitDetailOpen && m.queryHitDetailIdx >= 0 {
		return m.queryHitDetailIdx
	}
	_, _, orig := m.buildHitsTable()
	if len(orig) == 0 {
		return -1
	}
	sel := min(max(0, m.queryHitTableState.Selected), len(orig)-1)
	return orig[sel]
}

// singleHitJSONForIndex returns the full unstripped JSON (preserving _explanation, inner_hits, highlight, sort)
// for original hit/row index idx, honoring m.queryRawVectors.
func (m Model) singleHitJSONForIndex(idx int) string {
	if idx < 0 {
		return ""
	}
	if len(m.queryPipeCols) > 0 && idx < len(m.queryPipeRows) {
		rowObj := make(map[string]string, len(m.queryPipeCols))
		r := m.queryPipeRows[idx]
		for cIdx, colName := range m.queryPipeCols {
			if cIdx < len(r) {
				rowObj[colName] = r[cIdx]
			} else {
				rowObj[colName] = ""
			}
		}
		return marshalPrettySafe(rowObj)
	}
	rawHits := render.ExtractRawHits(m.queryRawBytes, !m.queryRawVectors)
	if idx < len(rawHits) {
		return marshalPrettySafe(rawHits[idx])
	}
	if m.querySearchResp != nil && idx < len(m.querySearchResp.Hits) {
		hits := m.querySearchResp.Hits
		if !m.queryRawVectors {
			hits = render.CompactSearchHits(hits)
		}
		return marshalPrettySafe(hits[idx])
	}
	return ""
}

func (m *Model) rebuildSingleHitDetailLines() {
	raw := m.singleHitJSONForIndex(m.queryHitDetailIdx)
	if raw == "" {
		m.queryHitDetailLines = nil
		return
	}
	formatted := render.FormatJSON([]byte(raw), m.styles)
	m.queryHitDetailLines = strings.Split(strings.TrimRight(formatted, "\n"), "\n")
}

func distinctHitIndices(hits []client.SearchHit) map[string]bool {
	m := make(map[string]bool)
	for _, h := range hits {
		if h.Index != "" {
			m[h.Index] = true
		}
	}
	return m
}

func pickTopHitSourceKeys(hits []client.SearchHit, limit int) []string {
	freq := make(map[string]int)
	for _, h := range hits {
		for k := range h.Source {
			freq[k]++
		}
	}
	if len(freq) == 0 {
		return nil
	}
	keys := make([]string, 0, len(freq))
	for k := range freq {
		keys = append(keys, k)
	}
	priority := func(k string) int {
		lk := strings.ToLower(k)
		switch {
		case lk == "@timestamp" || lk == "timestamp" || lk == "updated_at" || lk == "created_at":
			return 0
		case lk == "status" || lk == "level" || lk == "severity" || lk == "service":
			return 1
		case strings.Contains(lk, "embed") || strings.Contains(lk, "vector"):
			return 9
		default:
			return 4
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		pi, pj := priority(keys[i]), priority(keys[j])
		if pi != pj {
			return pi < pj
		}
		if freq[keys[i]] != freq[keys[j]] {
			return freq[keys[i]] > freq[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}

func lookupDotKey(m map[string]any, key string) any {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		return v
	}
	return ""
}

func classifyHitCellTone(key, val string) CellTone {
	lk := strings.ToLower(key)
	lv := strings.ToLower(val)
	if strings.HasPrefix(val, "[<numeric_array") {
		return ToneDim
	}
	if lk == "status" || lk == "level" || lk == "severity" {
		switch {
		case strings.HasPrefix(lv, "5") || lv == "error" || lv == "fatal" || lv == "critical" || lv == "declined" || lv == "failed":
			return ToneFail
		case strings.HasPrefix(lv, "4") || lv == "warn" || lv == "warning":
			return ToneWarn
		case strings.HasPrefix(lv, "2") || lv == "ok" || lv == "info":
			return TonePass
		}
	}
	return ToneDefault
}

func (m Model) shouldShowQuerySchemaRail(w int) bool {
	if !m.querySchemaOpen || m.queryRestMode || w < 78 {
		return false
	}
	if w <= 92 && !m.querySchemaPinned && m.queryPane != QPaneSchema {
		return false
	}
	target := strings.TrimSpace(m.targetInput.Text())
	if m.queryMode == QueryModePipe && (target == "" || target == "_all" || target == "*") && len(m.schemaCache[target]) == 0 {
		return false
	}
	return true
}

func (m Model) renderQueryWorkbenchWidth(w, bodyHeight int) []string {
	w = max(1, w)
	if !m.shouldShowQuerySchemaRail(w) {
		return m.renderQueryMainColumn(w, bodyHeight)
	}

	railW := min(30, max(22, (w*27)/100))
	mainW := max(20, w-railW-1)
	railLines := m.renderQuerySchemaRail(railW, bodyHeight)
	mainLines := m.renderQueryMainColumn(mainW, bodyHeight)
	sep := m.styles.Divider.Render("│")

	out := make([]string, bodyHeight)
	for i := 0; i < bodyHeight; i++ {
		l := ""
		if i < len(railLines) {
			l = railLines[i]
		}
		r := ""
		if i < len(mainLines) {
			r = mainLines[i]
		}
		lw := lipgloss.Width(l)
		if lw < railW {
			l += strings.Repeat(" ", railW-lw)
		} else if lw > railW {
			l = render.Truncate(l, railW)
		}
		out[i] = l + sep + render.Truncate(r, mainW)
	}
	return out
}

func (m Model) renderQuerySchemaRail(width, height int) []string {
	st := m.styles
	s := redact.SanitizeInline
	target := strings.TrimSpace(m.targetInput.Text())
	all := m.schemaCache[target]
	fields := m.filteredSchemaFields()

	hdrTitle := fmt.Sprintf("SCHEMA (%d)", len(all))
	if m.queryPane == QPaneSchema {
		if st.Color {
			hdrTitle = "● " + hdrTitle
		} else {
			hdrTitle = "* " + hdrTitle
		}
	}
	hdr := renderBandBetween(hdrTitle, "Ctrl+B", width, st)
	if height <= 1 {
		return []string{hdr}
	}

	filterFocused := m.queryPane == QPaneSchema && m.schemaFiltering
	fltPrompt := "/ "
	if !filterFocused && m.schemaFilter.Text() == "" {
		fltPrompt = "/ filter"
	}
	var fltLine string
	if !filterFocused && m.schemaFilter.Text() == "" {
		fltLine = " " + st.Dim.Render(fltPrompt)
	} else {
		fltLine = " " + st.Key.Render("/") + m.schemaFilter.Render(max(1, width-3), st, filterFocused)
	}
	out := []string{hdr, render.Truncate(fltLine, width)}
	listH := max(1, height-2)

	if len(fields) == 0 {
		hint := " (set Target to load)"
		if target != "" && target != "_all" && target != "*" && len(all) == 0 {
			hint = " (press r to load)"
		} else if len(all) > 0 {
			hint = " (0 field matches)"
		}
		out = append(out, st.Dim.Render(render.Truncate(hint, width)))
		return padLinesToHeight(out, height)
	}

	sel := min(max(0, m.schemaSel), len(fields)-1)
	offset := 0
	if sel >= listH {
		offset = sel - listH + 1
	}
	end := min(len(fields), offset+listH)
	for i := offset; i < end; i++ {
		f := fields[i]
		badge := compactSchemaTypeBadge(f)
		badgeW := lipgloss.Width(badge)
		pathW := max(4, width-badgeW-3)
		pathCol := padPlainCell(s(f.Path), pathW, false, true)
		if i == sel && m.queryPane == QPaneSchema {
			lead := " "
			if !st.Color {
				lead = ">"
			}
			plainRow := lead + pathCol + " " + badge
			out = append(out, renderSurfaceLine(plainRow, width, st.SelectedRow, st.Color))
		} else {
			bStyled := st.Accent.Render(badge)
			if f.NestedParent != "" || f.Type == "nested" {
				bStyled = st.Warn.Render(badge)
			}
			out = append(out, render.Truncate(" "+st.Value.Render(pathCol)+" "+bStyled, width))
		}
	}
	return padLinesToHeight(out, height)
}

func compactSchemaTypeBadge(f render.FieldMapping) string {
	t := strings.TrimSpace(redact.SanitizeInline(f.Type))
	if f.NestedParent != "" || t == "nested" {
		return "nest!"
	}
	switch {
	case t == "keyword":
		return "kw"
	case t == "constant_keyword":
		return "ckw"
	case t == "text" || t == "match_only_text":
		for _, sf := range f.Subfields {
			if strings.HasPrefix(sf, "keyword:") {
				return "txt+kw"
			}
		}
		return "txt"
	case t == "semantic_text":
		return "sem"
	case t == "flattened" || t == "flat_object":
		return "flat"
	case t == "rank_feature" || t == "rank_features":
		return "rank"
	case t == "integer" || t == "long" || t == "short" || t == "byte" || t == "unsigned_long":
		return "int"
	case t == "float" || t == "double" || t == "half_float" || t == "scaled_float":
		return "flt"
	case t == "boolean":
		return "bool"
	case t == "object":
		return "obj"
	case t == "date_nanos":
		return "date_n"
	case strings.HasPrefix(t, "dense_vector[") || strings.HasPrefix(t, "knn_vector["):
		start := strings.IndexByte(t, '[')
		end := strings.IndexByte(t, ']')
		if start > 0 && end > start+1 {
			return "v" + t[start+1:end]
		}
		return "vec"
	case t == "dense_vector" || t == "knn_vector" || t == "sparse_vector":
		return "vec"
	default:
		return render.Truncate(t, 6)
	}
}

func (m Model) queryEditorHeight(availBelow int) int {
	editorH := min(max(3, (availBelow*2)/5), 10)
	if m.queryMode == QueryModeLucene {
		editorH = min(2, max(1, availBelow/4))
	}
	editorFocused := m.queryEditing && m.queryPane == QPaneEditor
	activeBuf := &m.queryBuf
	if m.queryMode == QueryModeREST {
		activeBuf = &m.restBodyBuf
	}
	if !editorFocused && m.queryEnvelope != "" && m.queryMode != QueryModeLucene {
		editorH = min(editorH, max(3, activeBuf.LineCount()))
	}
	return editorH
}

func (m Model) renderQueryMainColumn(width, height int) []string {
	st := m.styles
	if height <= 2 {
		return make([]string, max(0, height))
	}

	topBar := m.renderQueryModeBar(width)
	targetLine := m.renderQueryTargetBar(width)

	availBelow := max(2, height-2)
	editorH := m.queryEditorHeight(availBelow)
	editorFocused := m.queryEditing && m.queryPane == QPaneEditor
	activeBuf := &m.queryBuf
	if m.queryMode == QueryModeREST {
		activeBuf = &m.restBodyBuf
	}
	editorLines := activeBuf.Render(width, editorH, st, editorFocused)

	out := make([]string, 0, height)
	out = append(out, topBar, render.Truncate(targetLine, width))
	out = append(out, editorLines...)

	remH := height - len(out)
	if remH <= 0 {
		return out[:height]
	}

	out = append(out, m.renderQueryResultsBar(width))
	resH := height - len(out)
	if resH <= 0 {
		return out[:height]
	}

	out = append(out, m.renderQueryResultsBody(width, resH)...)
	return padLinesToHeight(out, height)
}

func (m Model) renderQueryModeBar(width int) string {
	st := m.styles
	modes := []QueryMode{QueryModeDSL, QueryModePipe, QueryModeLucene, QueryModeREST}
	modeChips := make([]string, 0, len(modes))
	for _, md := range modes {
		lbl := m.queryModeLabel(md)
		if md == m.queryMode {
			modeChips = append(modeChips, st.Title.Render("["+lbl+"]"))
		} else {
			modeChips = append(modeChips, st.Dim.Render(lbl))
		}
	}
	histTag := "Ctrl+R run · ^G editor"
	if !m.shouldShowQuerySchemaRail(m.width) && !m.queryRestMode {
		histTag = "Ctrl+B schema · Ctrl+R run"
	} else if len(m.queryHistory) > 0 {
		if m.queryHistoryIdx >= 0 && m.queryHistoryIdx < len(m.queryHistory) {
			histTag = fmt.Sprintf("hist %d/%d · Ctrl+R run", m.queryHistoryIdx+1, len(m.queryHistory))
		} else {
			histTag = fmt.Sprintf("hist %d · Ctrl+R run · ^G editor", len(m.queryHistory))
		}
	}
	return renderBandBetween("MODE "+strings.Join(modeChips, " "), histTag, width, st)
}

func (m Model) renderQueryTargetBar(width int) string {
	st := m.styles
	if m.queryMode == QueryModeREST {
		mFocus := m.queryEditing && m.queryPane == QPaneMethod
		pFocus := m.queryEditing && m.queryPane == QPaneTarget
		mEdit := m.methodInput.Render(8, st, mFocus)
		pEdit := m.pathInput.Render(max(10, width-24), st, pFocus)
		return fmt.Sprintf(" %s %s  %s %s", st.Key.Render("Method:"), mEdit, st.Key.Render("Path:"), pEdit)
	}
	tFocus := m.queryEditing && m.queryPane == QPaneTarget
	endpointSuffix := "/_search"
	if m.queryMode == QueryModePipe {
		if m.isOpenSearch() {
			endpointSuffix = " (POST /_plugins/_ppl)"
		} else {
			endpointSuffix = " (POST /_query)"
		}
	}
	tEdit := m.targetInput.Render(max(12, min(36, width/2)), st, tFocus)
	return fmt.Sprintf(" %s %s%s", st.Key.Render("Target:"), tEdit, st.Dim.Render(endpointSuffix))
}

func (m Model) renderQueryResultsBar(width int) string {
	st := m.styles
	s := redact.SanitizeInline
	envLeft := "READY · press Ctrl+R to execute or i to edit"
	if m.queryLoading {
		envLeft = st.Warn.Render("↻ running request…")
	} else if m.queryEnvelope != "" {
		envLeft = applyCellTone(s(m.queryEnvelope), m.queryEnvelopeTone, st)
	}

	var viewTabs []string
	hasHitsTable := len(m.queryPipeCols) > 0 || (m.querySearchResp != nil && len(m.querySearchResp.Hits) > 0)
	hasAggs := m.querySearchResp != nil && len(m.querySearchResp.Aggregations) > 0
	if hasHitsTable {
		if m.queryResultView == ResultViewTable && !m.queryHitDetailOpen {
			viewTabs = append(viewTabs, "[Table]")
		} else {
			viewTabs = append(viewTabs, "t Table")
		}
	}
	if hasAggs {
		if m.queryResultView == ResultViewAggs && !m.queryHitDetailOpen {
			viewTabs = append(viewTabs, "[Aggs]")
		} else {
			viewTabs = append(viewTabs, "a Aggs")
		}
	}
	if (m.queryResultView == ResultViewJSON && !m.queryHitDetailOpen) || (!hasHitsTable && !hasAggs) {
		viewTabs = append(viewTabs, "[JSON]")
	} else {
		viewTabs = append(viewTabs, "J JSON")
	}
	if m.querySearch != "" {
		if m.queryResultView == ResultViewTable && !m.queryHitDetailOpen {
			_, fRows, _ := m.buildHitsTable()
			viewTabs = append(viewTabs, fmt.Sprintf("/%s (%d)", s(m.querySearch), len(fRows)))
		} else if len(m.queryMatches) > 0 {
			viewTabs = append(viewTabs, fmt.Sprintf("/%s %d/%d", s(m.querySearch), m.queryMatchIdx+1, len(m.queryMatches)))
		} else {
			viewTabs = append(viewTabs, fmt.Sprintf("/%s 0/0", s(m.querySearch)))
		}
	}
	return renderBandBetween(envLeft, strings.Join(viewTabs, " · "), width, st)
}

func (m Model) isQueryTextResultActive() bool {
	if m.queryHitDetailOpen {
		return true
	}
	if m.queryResultView == ResultViewJSON || m.queryResultView == ResultViewAggs {
		return true
	}
	cols, _, _ := m.buildHitsTable()
	return len(cols) == 0 && len(m.queryOutput) > 0
}

func (m Model) shouldSoftWrapQueryResults() bool {
	if m.queryHitDetailOpen {
		return !m.queryHitDetailUnwrapped
	}
	return m.wrapLines
}

func (m Model) activeQueryMatchLine() int {
	if len(m.queryMatches) > 0 && m.queryMatchIdx < len(m.queryMatches) {
		return m.queryMatches[m.queryMatchIdx]
	}
	return -1
}

func (m Model) cachedSoftWrapQueryLines(lines []string, width, activeMatchLine int) []string {
	if width <= 0 || len(lines) == 0 {
		return nil
	}
	rc := m.activeRuntimeCache()
	key := inspectorWrapCacheKey{
		firstLinePtr:    sliceFirstPtr(lines),
		linesLen:        len(lines),
		width:           width,
		activeMatchLine: activeMatchLine,
		hasColor:        m.styles.Color,
		darkBg:          m.styles.DarkBg,
	}
	rc.mu.Lock()
	if rc.queryWrapValid && rc.queryWrapKey == key {
		wrapped := rc.queryWrapped
		rc.mu.Unlock()
		return wrapped
	}
	rc.mu.Unlock()

	wrapped := softWrapStyledLines(lines, width, activeMatchLine, m.styles)

	rc.mu.Lock()
	rc.queryWrapKey = key
	rc.queryWrapped = wrapped
	rc.queryWrapValid = true
	rc.mu.Unlock()
	return wrapped
}

func (m Model) renderQueryTextSlice(lines []string, height, width, activeMatch int) []string {
	if m.shouldSoftWrapQueryResults() {
		wrapped := m.cachedSoftWrapQueryLines(lines, width, activeMatch)
		return sliceLinesFixed(wrapped, m.queryRespScroll, height)
	}
	return sliceAndClampLines(lines, m.queryRespScroll, height, width, activeMatch, m.styles)
}

func (m Model) queryShardBannerLines(width, height int) []string {
	if m.querySearchResp == nil || m.querySearchResp.ShardFailed <= 0 || m.querySearchResp.Shards == nil || height < 4 {
		return nil
	}
	banner := formatShardFailureBanner(m.querySearchResp.Shards, width, m.styles)
	if len(banner) > height/2 {
		banner = banner[:max(1, height/2)]
	}
	return banner
}

func (m Model) renderQueryResultsBody(width, height int) []string {
	st := m.styles
	if len(m.queryOutput) == 0 && len(m.queryPipeCols) == 0 && m.querySearchResp == nil {
		hint := " Press i to edit query, ^E/^G editor, Ctrl+B for field schema, Ctrl+R to run."
		return padLinesToHeight([]string{st.Dim.Render(render.Truncate(hint, width))}, height)
	}

	var out []string
	// Show partial shard failure warning banner across all result views (Table, Aggs, JSON).
	if banner := m.queryShardBannerLines(width, height); len(banner) > 0 {
		out = append(out, banner...)
	}
	remH := height - len(out)
	if remH <= 0 {
		return padLinesToHeight(out, height)
	}

	activeMatch := m.activeQueryMatchLine()

	if m.queryHitDetailOpen && len(m.queryHitDetailLines) > 0 {
		vecMode := "v raw vectors"
		if m.queryRawVectors {
			vecMode = "v compact vectors"
		}
		wrapMode := "w unwrap"
		if !m.shouldSoftWrapQueryResults() {
			wrapMode = "w wrap"
		}
		hdr := st.Key.Render(fmt.Sprintf(" Single Hit Detail (Esc table · %s · %s · y j yank hit JSON)", wrapMode, vecMode))
		if remH == 1 {
			out = append(out, render.Truncate(hdr, width))
			return padLinesToHeight(out, height)
		}
		body := m.renderQueryTextSlice(m.queryHitDetailLines, remH-1, width, activeMatch)
		out = append(out, render.Truncate(hdr, width))
		out = append(out, body...)
		return padLinesToHeight(out, height)
	}

	switch m.queryResultView {
	case ResultViewTable:
		cols, rows, _ := m.buildHitsTable()
		if len(cols) > 0 {
			ts := m.queryHitTableState
			tbl := renderStyledTable(cols, rows, &ts, width, remH, "No hits matched /"+redact.SanitizeInline(m.querySearch)+" (press X to clear)", st)
			out = append(out, tbl...)
			return padLinesToHeight(out, height)
		}
	case ResultViewAggs:
		if m.querySearchResp != nil && len(m.querySearchResp.Aggregations) > 0 {
			lines := m.activeQueryTextLines()
			out = append(out, m.renderQueryTextSlice(lines, remH, width, activeMatch)...)
			return padLinesToHeight(out, height)
		}
	}

	out = append(out, m.renderQueryTextSlice(m.queryOutput, remH, width, activeMatch)...)
	return padLinesToHeight(out, height)
}

func resolveDefaultHistoryPath(configPath, explicitPath string) string {
	if explicitPath == "-" {
		return ""
	}
	if strings.TrimSpace(explicitPath) != "" {
		return explicitPath
	}
	if strings.TrimSpace(configPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(configPath), "history.jsonl")
}

func loadQueryHistoryFromDisk(path string) []QueryHistoryEntry {
	if path == "" {
		return nil
	}
	//nolint:gosec // path is resolved from user's es9s config directory.
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	var entries []QueryHistoryEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var e QueryHistoryEntry
		if json.Unmarshal(line, &e) == nil {
			entries = append(entries, e)
		}
	}
	if len(entries) > maxQueryHistory {
		entries = entries[len(entries)-maxQueryHistory:]
	}
	return entries
}

func (m Model) scrubForDisk(s string) string {
	if m.client != nil {
		return m.client.Scrub(s)
	}
	return redact.ScrubSecrets(s)
}

func (m *Model) saveQueryHistoryToDisk() {
	if m.historyPath == "" {
		return
	}
	var buf bytes.Buffer
	for _, e := range m.queryHistory {
		safe := QueryHistoryEntry{
			Profile: redact.SanitizeInline(e.Profile),
			Mode:    e.Mode,
			Target:  m.scrubForDisk(e.Target),
			Query:   m.scrubForDisk(e.Query),
			Method:  redact.SanitizeInline(e.Method),
			Path:    m.scrubForDisk(e.Path),
			Body:    m.scrubForDisk(e.Body),
		}
		b, err := json.Marshal(safe)
		if err == nil {
			buf.Write(b)
			buf.WriteByte('\n')
		}
	}
	_ = config.WriteAtomic0600(m.historyPath, buf.Bytes())
}
