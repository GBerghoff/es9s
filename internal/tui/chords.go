package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

// YankOption represents one chord entry in the 'y' Yank popup.
type YankOption struct {
	Key     rune
	Label   string
	Payload string
}

// SortOption represents one mnemonic column sort entry in the 's' Sort popup.
type SortOption struct {
	Key         rune
	Label       string
	Col         int
	DefaultDesc bool
}

// PaletteItem represents a suggestion in the live ':' command palette.
type PaletteItem struct {
	Command string
	Desc    string
	Hotkey  string
}

var basePaletteItems = []PaletteItem{
	{"triage", "Cluster triage, findings & shard topology matrix", "1"},
	{"nodes", "Cluster nodes sorted by resource & queue pressure", "2"},
	{"indices", "Indices, data streams, aliases & deleted-doc bloat", "3"},
	{"aliases", "Alias-to-index routing and write targets", "4"},
	{"shards", "Shard allocation states & unassigned reasons", "5"},
	{"tasks", "Active cluster tasks (longest-running first)", "6"},
	{"query", "Query & ES|QL / PPL / REST workbench (:query <target>)", "7"},
	{"doc ", "Fetch single document by ID (:doc <index> <_id>)", ""},
	{"analyze ", "Test field/analyzer (:analyze <idx> [field=<f>|analyzer=<a>] <text>)", ""},
	{"pause", "Toggle 5-second background polling pause", "P"},
	{"ctx", "Switch saved cluster profile (:ctx [profile], resets [RO])", "c"},
	{"q", "Quit es9s immediately", "Ctrl+C"},
}

func appendYankOpt(opts *[]YankOption, k rune, label, payload string) {
	if strings.TrimSpace(payload) != "" {
		*opts = append(*opts, YankOption{Key: k, Label: label, Payload: payload})
	}
}

func safeTaskPathID(taskID string) string {
	return url.PathEscape(strings.TrimSpace(redact.SanitizeInline(taskID)))
}

func (m Model) inspectorOrFallbackJSON(fallback any) string {
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		return redact.SanitizeTerminal(m.inspectorRawJSON)
	}
	if fallback == nil {
		return ""
	}
	return marshalPrettySafe(fallback)
}

func (m Model) buildYankOptions() []YankOption {
	switch m.activeView {
	case ViewTriage:
		return m.buildTriageYankOptions()
	case ViewNodes:
		return m.buildNodeYankOptions()
	case ViewIndices:
		return m.buildIndexYankOptions()
	case ViewAliases:
		return m.buildAliasYankOptions()
	case ViewShards:
		return m.buildShardYankOptions()
	case ViewTasks:
		return m.buildTaskYankOptions()
	case ViewQuery:
		return m.buildQueryYankOptions()
	default:
		return nil
	}
}

func (m Model) buildTriageYankOptions() []YankOption {
	var opts []YankOption
	s := redact.SanitizeInline
	items := m.buildTriageItems()
	if len(items) > 0 {
		ts := m.tableStates[ViewTriage]
		sel := min(max(0, ts.Selected), len(items)-1)
		it := items[sel]
		cleanSubj := s(it.Subject)
		appendYankOpt(&opts, 'y', "finding subject ("+render.TruncateMiddle(cleanSubj, 20)+")", cleanSubj)
		appendYankOpt(&opts, 'f', "recommended fix command", s(it.Fix))
		appendYankOpt(&opts, 's', "1-line incident summary", fmt.Sprintf("[%s %s] %s — %s (%s)", m.clusterLabelPlain(), m.healthStatusUpper(), cleanSubj, s(it.Summary), s(it.Impact)))
	}
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		appendYankOpt(&opts, 'j', "open inspector payload", redact.SanitizeTerminal(m.inspectorRawJSON))
	} else if m.doctorRep != nil {
		appendYankOpt(&opts, 'j', "full triage report JSON", marshalPrettySafe(m.doctorRep))
	}
	appendYankOpt(&opts, 'e', "es9s doctor CLI command", "es9s doctor --short")
	return opts
}

func (m Model) buildNodeYankOptions() []YankOption {
	var opts []YankOption
	n, ok := m.selectedNode()
	if !ok {
		return nil
	}
	s := redact.SanitizeInline
	np := m.nodePressure[n.Name]
	cleanName := s(n.Name)
	cleanIP := s(n.IP)
	appendYankOpt(&opts, 'y', "node name ("+render.TruncateMiddle(cleanName, 22)+")", cleanName)
	appendYankOpt(&opts, 'i', "node IP ("+cleanIP+")", cleanIP)
	lbl := "node telemetry JSON"
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		lbl = "open inspector payload"
	}
	appendYankOpt(&opts, 'j', lbl, m.inspectorOrFallbackJSON(n))
	nodeFlag := "--node " + shellQuoteSafe(n.Name)
	if strings.HasPrefix(cleanName, "-") {
		nodeFlag = "--node=" + shellQuoteSafe(n.Name)
	}
	appendYankOpt(&opts, 'e', "es9s nodes CLI command", fmt.Sprintf("es9s nodes %s --thread-pools --hot-threads", nodeFlag))
	appendYankOpt(&opts, 's', "1-line node pressure summary", fmt.Sprintf("[%s] %s (%s) heap %.0f%% disk %.1f%% cpu %.0f%% rej +%.0f/s",
		m.clusterLabelPlain(), cleanName, cleanIP, n.HeapPercent, n.DiskUsedPercent, n.CPUPercent, np.TotalRejPerSec))
	return opts
}

func (m Model) buildIndexYankOptions() []YankOption {
	var opts []YankOption
	idx, ok := m.selectedIndex()
	if !ok {
		return nil
	}
	s := redact.SanitizeInline
	cleanIdx := s(idx.Index)
	appendYankOpt(&opts, 'y', "index name ("+render.TruncateMiddle(cleanIdx, 22)+")", cleanIdx)
	if al := m.primaryAliasForIndex(idx.Index); al != "" {
		cleanAl := s(al)
		appendYankOpt(&opts, 'a', "alias ("+cleanAl+")", cleanAl)
	}
	lbl := "index metadata JSON"
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		lbl = "open inspector JSON"
	}
	appendYankOpt(&opts, 'j', lbl, m.inspectorOrFallbackJSON(idx))
	seg, _ := doctor.SafeIndexTarget(idx.Index)
	appendYankOpt(&opts, 'c', "redacted curl _mapping", m.formatSafeCurl("GET", "/"+seg+"/_mapping", ""))
	inspectCLI := fmt.Sprintf("es9s inspect %s --mappings", shellQuoteSafe(idx.Index))
	if strings.HasPrefix(cleanIdx, "-") {
		inspectCLI = fmt.Sprintf("es9s inspect --mappings -- %s", shellQuoteSafe(idx.Index))
	}
	appendYankOpt(&opts, 'e', "es9s inspect CLI command", inspectCLI)
	return opts
}

func (m Model) buildAliasYankOptions() []YankOption {
	var opts []YankOption
	al, ok := m.selectedAlias()
	if !ok {
		return nil
	}
	s := redact.SanitizeInline
	cleanAlias := s(al.Alias)
	cleanIndex := s(al.Index)
	appendYankOpt(&opts, 'y', "alias name ("+render.TruncateMiddle(cleanAlias, 22)+")", cleanAlias)
	appendYankOpt(&opts, 'i', "target index ("+render.TruncateMiddle(cleanIndex, 20)+")", cleanIndex)
	lbl := "alias entry JSON"
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		lbl = "open inspector JSON"
	}
	appendYankOpt(&opts, 'j', lbl, m.inspectorOrFallbackJSON(al))
	seg, _ := doctor.SafeIndexTarget(al.Alias)
	appendYankOpt(&opts, 'c', "redacted curl _alias", m.formatSafeCurl("GET", "/_alias/"+seg, ""))
	aliasCLI := fmt.Sprintf("es9s aliases %s", shellQuoteSafe(al.Alias))
	if strings.HasPrefix(cleanAlias, "-") {
		aliasCLI = fmt.Sprintf("es9s aliases -- %s", shellQuoteSafe(al.Alias))
	}
	appendYankOpt(&opts, 'e', "es9s aliases CLI command", aliasCLI)
	return opts
}

func (m Model) buildShardYankOptions() []YankOption {
	var opts []YankOption
	sh, ok := m.selectedShard()
	if !ok {
		return nil
	}
	s := redact.SanitizeInline
	cleanIdx := s(sh.Index)
	id := s(fmt.Sprintf("%s[%d%s]", cleanIdx, sh.Shard, s(sh.PriRep)))
	appendYankOpt(&opts, 'y', "shard ID ("+render.TruncateMiddle(id, 22)+")", id)
	appendYankOpt(&opts, 'i', "index name", cleanIdx)
	lbl := "shard entry JSON"
	if m.inspectorOpen && m.inspectorRawJSON != "" {
		lbl = "allocation explain JSON"
	}
	appendYankOpt(&opts, 'j', lbl, m.inspectorOrFallbackJSON(sh))
	expBody, _ := json.Marshal(map[string]any{"index": sh.Index, "shard": sh.Shard, "primary": sh.Primary})
	appendYankOpt(&opts, 'c', "redacted curl allocation/explain", m.formatSafeCurl("POST", "/_cluster/allocation/explain", string(expBody)))
	priFlag := ""
	if sh.Primary {
		priFlag = " --primary"
	}
	idxFlag := "--index " + shellQuoteSafe(sh.Index)
	if strings.HasPrefix(cleanIdx, "-") {
		idxFlag = "--index=" + shellQuoteSafe(sh.Index)
	}
	appendYankOpt(&opts, 'e', "es9s explain CLI command", fmt.Sprintf("es9s explain %s --shard %d%s", idxFlag, sh.Shard, priFlag))
	return opts
}

func (m Model) buildTaskYankOptions() []YankOption {
	var opts []YankOption
	tk, ok := m.selectedTask()
	if !ok {
		return nil
	}
	s := redact.SanitizeInline
	cleanTaskID := s(tk.TaskID)
	cleanNode := s(tk.Node)
	escapedTaskID := safeTaskPathID(tk.TaskID)
	appendYankOpt(&opts, 'y', "full task ID ("+render.TruncateMiddle(cleanTaskID, 22)+")", cleanTaskID)
	appendYankOpt(&opts, 'n', "node name ("+cleanNode+")", cleanNode)
	appendYankOpt(&opts, 'j', "task detail JSON", marshalPrettySafe(tk))
	appendYankOpt(&opts, 'c', "redacted curl _cancel task", m.formatSafeCurl("POST", "/_tasks/"+escapedTaskID+"/_cancel", ""))
	appendYankOpt(&opts, 'e', "es9s cancel task CLI command", fmt.Sprintf("es9s req POST '/_tasks/%s/_cancel' --allow-write", escapedTaskID))
	appendYankOpt(&opts, 's', "1-line runaway task summary", fmt.Sprintf("[%s] task %s on %s running %s (%s)",
		m.clusterLabelPlain(), cleanTaskID, cleanNode, s(tk.RunningTime), s(tk.Action)))
	return opts
}

func (m Model) buildQueryYankOptions() []YankOption {
	var opts []YankOption
	target := m.scrubForDisk(strings.TrimSpace(m.targetInput.Text()))
	if target == "" {
		target = "_all"
	}
	if m.queryMode == QueryModeREST {
		m.appendQueryRESTYankOptions(&opts)
	} else {
		m.appendQuerySearchYankOptions(&opts, target)
	}
	m.appendQueryResultYankOptions(&opts)
	return opts
}

func normalizeHTTPMethod(method string) string {
	mStr := strings.ToUpper(strings.TrimSpace(redact.SanitizeInline(method)))
	if mStr == "" || !isASCIIUpperAlpha(mStr) {
		return "GET"
	}
	return mStr
}

func isASCIIUpperAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func isSafeAWSToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func sanitizeCurlHeaderName(name string) string {
	clean := redact.SanitizeInline(strings.TrimSpace(name))
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		}
	}
	out := b.String()
	if out == "" {
		return "X-Custom-Header"
	}
	return out
}

func (m Model) appendQueryRESTYankOptions(opts *[]YankOption) {
	method := normalizeHTTPMethod(m.methodInput.Text())
	rawPath := strings.TrimSpace(m.pathInput.Text())
	safePath := redact.SanitizeInline(m.scrubForDisk(redact.URL(rawPath)))
	rawBody := m.restBodyBuf.Text()
	safeBody := redact.SanitizeTerminal(m.scrubForDisk(strings.TrimSpace(rawBody)))

	appendYankOpt(opts, 'y', "REST path ("+safePath+")", safePath)
	if safeBody != "" {
		appendYankOpt(opts, 'q', "request body", safeBody)
		if mini := minifyJSONString(safeBody); mini != "" {
			appendYankOpt(opts, 'm', "minified request JSON", mini)
		}
	}
	appendYankOpt(opts, 'c', "redacted curl command", m.formatSafeCurl(method, safePath, safeBody))
	var cliFlags []string
	if client.CheckWriteGuardWithBody(method, rawPath, []byte(rawBody), false) != nil {
		cliFlags = append(cliFlags, "--allow-write")
	}
	if safeBody != "" {
		cliFlags = append(cliFlags, "-d "+shellQuoteSafe(minifyOrRaw(safeBody)))
	}
	var cli string
	if strings.HasPrefix(safePath, "-") {
		prefix := "es9s req"
		if len(cliFlags) > 0 {
			prefix += " " + strings.Join(cliFlags, " ")
		}
		cli = fmt.Sprintf("%s -- %s %s", prefix, method, shellQuoteSafe(safePath))
	} else {
		cli = fmt.Sprintf("es9s req %s %s", method, shellQuoteSafe(safePath))
		if len(cliFlags) > 0 {
			cli += " " + strings.Join(cliFlags, " ")
		}
	}
	appendYankOpt(opts, 'e', "es9s req CLI command", cli)
	appendYankOpt(opts, 's', "1-line request summary", fmt.Sprintf("[%s] %s %s", m.clusterLabelPlain(), method, safePath))
}

func (m Model) appendQuerySearchYankOptions(opts *[]YankOption, target string) {
	s := redact.SanitizeInline
	cleanTarget := s(target)
	qText := redact.SanitizeTerminal(m.scrubForDisk(strings.TrimSpace(m.queryBuf.Text())))
	appendYankOpt(opts, 'y', "query text", qText)
	if strings.HasPrefix(qText, "{") {
		if mini := minifyJSONString(qText); mini != "" {
			appendYankOpt(opts, 'm', "minified query JSON (for code/tests)", mini)
		}
	}

	origIdx := m.selectedFilteredHitIndex()
	if m.querySearchResp != nil && origIdx >= 0 && origIdx < len(m.querySearchResp.Hits) {
		hit := m.querySearchResp.Hits[origIdx]
		cleanHitID := s(hit.ID)
		appendYankOpt(opts, 'i', "selected hit _id ("+cleanHitID+")", cleanHitID)
		appendYankOpt(opts, 's', "selected hit _source JSON", marshalPrettySafe(render.CompactSearchHits([]client.SearchHit{hit})[0].Source))
	}

	if m.queryMode == QueryModePipe {
		reqPath := "/_query?format=json"
		if m.isOpenSearch() {
			reqPath = "/_plugins/_ppl"
		}
		wrapped, _ := json.Marshal(map[string]string{"query": qText})
		safeWrapped := string(redact.EscapeJSONControls(wrapped))
		appendYankOpt(opts, 'c', "redacted curl "+m.pipeDialectName(), m.formatSafeCurl("POST", reqPath, safeWrapped))
		appendYankOpt(opts, 'e', "es9s req "+m.pipeDialectName()+" CLI command", fmt.Sprintf("es9s req POST %s -d %s", reqPath, shellQuoteSafe(safeWrapped)))
		return
	}

	seg, _ := doctor.SafeIndexTarget(target)
	if strings.HasPrefix(qText, "{") {
		appendYankOpt(opts, 'c', "redacted curl _search", m.formatSafeCurl("POST", "/"+seg+"/_search", minifyOrRaw(qText)))
		dArg := shellQuoteSafe(minifyOrRaw(qText))
		queryCLI := fmt.Sprintf("es9s query %s -d %s", shellQuoteSafe(target), dArg)
		if strings.HasPrefix(cleanTarget, "-") {
			queryCLI = fmt.Sprintf("es9s query -d %s -- %s", dArg, shellQuoteSafe(target))
		}
		appendYankOpt(opts, 'e', "es9s query CLI command", queryCLI)
	} else {
		escapedQ := url.QueryEscape(qText)
		appendYankOpt(opts, 'c', "redacted curl _search?q=", m.formatSafeCurl("GET", fmt.Sprintf("/%s/_search?q=%s", seg, escapedQ), ""))
		qFlag := "-q " + shellQuoteSafe(qText)
		if strings.HasPrefix(s(qText), "-") {
			qFlag = "-q=" + shellQuoteSafe(qText)
		}
		queryCLI := fmt.Sprintf("es9s query %s %s", shellQuoteSafe(target), qFlag)
		if strings.HasPrefix(cleanTarget, "-") {
			queryCLI = fmt.Sprintf("es9s query %s -- %s", qFlag, shellQuoteSafe(target))
		}
		appendYankOpt(opts, 'e', "es9s query CLI command", queryCLI)
	}
}

func formatSafeYankRawBytes(raw []byte) (string, bool) {
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		escaped := redact.EscapeJSONControls(pretty.Bytes())
		return redact.SanitizeTerminal(string(escaped)), true
	}
	escaped := redact.EscapeJSONControls(raw)
	return redact.SanitizeTerminal(string(escaped)), false
}

func (m Model) appendQueryResultYankOptions(opts *[]YankOption) {
	if m.inspectorOpen && m.inspectorTab == InspCustom && m.inspectorRawJSON != "" {
		appendYankOpt(opts, 'j', "open inspector JSON", redact.SanitizeTerminal(m.inspectorRawJSON))
		return
	}
	if m.queryHitDetailOpen && m.queryHitDetailIdx >= 0 {
		appendYankOpt(opts, 'j', "selected single hit JSON", m.singleHitJSONForIndex(m.queryHitDetailIdx))
		if len(m.queryRawBytes) > 0 {
			if formatted, isJSON := formatSafeYankRawBytes(m.queryRawBytes); isJSON {
				appendYankOpt(opts, 'r', "full multi-hit response JSON", formatted)
			}
		}
		return
	}
	if len(m.queryRawBytes) > 0 {
		formatted, isJSON := formatSafeYankRawBytes(m.queryRawBytes)
		if isJSON {
			appendYankOpt(opts, 'j', "full response JSON", formatted)
		} else {
			appendYankOpt(opts, 'j', "full response body", formatted)
		}
	}
}

func (m Model) formatSafeCurl(method, reqPath, body string) string {
	mStr := normalizeHTTPMethod(method)
	pStr := strings.TrimSpace(reqPath)
	if !strings.HasPrefix(pStr, "/") {
		pStr = "/" + pStr
	}
	pStr = redact.SanitizeInline(m.scrubForDisk(redact.URL(pStr)))
	pStr = strings.ReplaceAll(pStr, "'", "%27")

	baseURL := "$ES_URL"
	var flags []string
	flags = append(flags, "-sS")
	if m.client != nil {
		cfg := m.client.Config()
		if cfg.URL != "" {
			baseURL = redact.SanitizeInline(strings.TrimRight(redact.URL(cfg.URL), "/"))
			baseURL = strings.ReplaceAll(baseURL, "'", "%27")
		}
		if cfg.Insecure {
			flags = append(flags, "-k")
		}
		if cfg.Cert != "" && cfg.Key != "" {
			flags = append(flags, "--cert "+shellQuoteSafe(cfg.Cert), "--key "+shellQuoteSafe(cfg.Key))
		}
		switch {
		case cfg.AWSSigV4:
			rawRegion := strings.TrimSpace(redact.SanitizeInline(cfg.AWSRegion))
			region := "$AWS_REGION"
			if rawRegion != "" && isSafeAWSToken(rawRegion) {
				region = rawRegion
			}
			rawService := strings.TrimSpace(redact.SanitizeInline(cfg.AWSService))
			service := "es"
			if rawService != "" && isSafeAWSToken(rawService) {
				service = rawService
			}
			flags = append(flags,
				fmt.Sprintf(`--aws-sigv4 "aws:amz:%s:%s"`, region, service),
				`--user "$AWS_ACCESS_KEY_ID:$AWS_SECRET_ACCESS_KEY"`,
			)
		case cfg.APIKey != "":
			flags = append(flags, `-H "Authorization: ApiKey $ES_API_KEY"`)
		case cfg.Bearer != "":
			flags = append(flags, `-H "Authorization: Bearer $ES_BEARER_TOKEN"`)
		case cfg.User != "" || cfg.Password != "":
			flags = append(flags, `-u "$ES_USER:$ES_PASSWORD"`)
		}
		if len(cfg.Headers) > 0 {
			hdrKeys := make([]string, 0, len(cfg.Headers))
			for k := range cfg.Headers {
				hdrKeys = append(hdrKeys, k)
			}
			sort.Strings(hdrKeys)
			for _, k := range hdrKeys {
				safeHdrName := sanitizeCurlHeaderName(k)
				flags = append(flags, fmt.Sprintf(`-H "%s: $ES_HEADER_%s"`, safeHdrName, headerEnvVarSuffix(safeHdrName)))
			}
		}
	}
	if mStr != "GET" {
		flags = append(flags, "-X "+mStr)
	}
	safeBody := redact.SanitizeTerminal(m.scrubForDisk(strings.TrimSpace(body)))
	if safeBody != "" {
		flags = append(flags, "-H 'Content-Type: application/json'")
		flags = append(flags, "-d "+shellQuoteSafe(safeBody))
	}
	return fmt.Sprintf("curl %s %s", strings.Join(flags, " "), shellQuoteSafe(baseURL+pStr))
}

func headerEnvVarSuffix(name string) string {
	upper := strings.ToUpper(strings.TrimSpace(name))
	var b strings.Builder
	b.Grow(len(upper))
	prevUnderscore := true
	for i := 0; i < len(upper); i++ {
		c := upper[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	out := strings.TrimRight(b.String(), "_")
	if out == "" {
		return "CUSTOM"
	}
	return out
}

func shellQuoteSafe(s string) string {
	return shellQuoteSafeForOS(s, runtime.GOOS)
}

func shellQuoteSafeForOS(s, goos string) string {
	clean := redact.SanitizeInline(s)
	if clean == "" {
		return "''"
	}
	safe := clean[0] != '-'
	if safe {
		for i := 0; i < len(clean); i++ {
			c := clean[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
				c == '_' || c == '.' || c == '-' || c == '/' || c == ':' {
				continue
			}
			safe = false
			break
		}
	}
	if safe {
		return clean
	}
	if goos == "windows" {
		return "'" + strings.ReplaceAll(clean, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(clean, "'", `'\''`) + "'"
}

func minifyJSONString(s string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(s)); err != nil {
		return ""
	}
	return redact.SanitizeTerminal(string(redact.EscapeJSONControls(buf.Bytes())))
}

func minifyOrRaw(s string) string {
	if mini := minifyJSONString(s); mini != "" {
		return mini
	}
	return s
}

func (m *Model) executeYank(opt YankOption) tea.Cmd {
	m.overlay = OverlayNone
	m.lastYanked = opt.Payload
	preview := render.TruncateMiddle(redact.SanitizeInline(strings.TrimSpace(opt.Payload)), 34)
	m.setTimedStatus(fmt.Sprintf("Copied %s: %s", opt.Label, preview), 3500*time.Millisecond)

	oscCmd := tea.SetClipboard(opt.Payload)
	if m.disableOSClipboard {
		return oscCmd
	}
	payload := opt.Payload
	osCmd := func() tea.Msg {
		bestEffortOSClipboard(payload)
		return nil
	}
	return tea.Batch(oscCmd, osCmd)
}

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	buf := make([]byte, 2+len(u16)*2)
	buf[0], buf[1] = 0xff, 0xfe
	for i, code := range u16 {
		binary.LittleEndian.PutUint16(buf[2+i*2:], code)
	}
	return buf
}

func bestEffortOSClipboard(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()

	type candidate struct {
		bin     string
		args    []string
		utf16LE bool
	}
	var cands []candidate
	switch runtime.GOOS {
	case "windows":
		cands = []candidate{{"clip.exe", nil, true}}
	case "darwin":
		cands = []candidate{{"pbcopy", nil, false}}
	default:
		cands = []candidate{
			{"wl-copy", nil, false},
			{"xclip", []string{"-selection", "clipboard"}, false},
			{"xsel", []string{"--clipboard", "--input"}, false},
		}
	}
	for _, cand := range cands {
		path, err := exec.LookPath(cand.bin)
		if err != nil || path == "" {
			continue
		}
		//nolint:gosec // Executing standard OS clipboard binary resolved via LookPath with stdin only.
		cmd := exec.CommandContext(ctx, path, cand.args...)
		if cand.utf16LE {
			cmd.Stdin = bytes.NewReader(encodeUTF16LEWithBOM(text))
		} else {
			cmd.Stdin = strings.NewReader(text)
		}
		if cmd.Run() == nil {
			return
		}
	}
}

func (m Model) buildSortOptions() []SortOption {
	switch m.activeView {
	case ViewNodes:
		return []SortOption{
			{'p', "Pressure (rej/s + max watermark)", 0, true},
			{'n', "Node name", 1, false},
			{'c', "CPU %", 3, true},
			{'l', "Load 1m", 4, true},
			{'h', "JVM Heap %", 5, true},
			{'d', "Disk Used %", 6, true},
			{'r', "Live Rejections/s", 7, true},
			{'s', "Allocated Shards", 8, true},
		}
	case ViewIndices:
		return []SortOption{
			{'h', "Health severity (RED → GREEN)", 0, false},
			{'n', "Index name", 1, false},
			{'d', "Document count", 4, true},
			{'x', "Deleted docs % (segment bloat)", 5, true},
			{'z', "Total store size", 6, true},
		}
	case ViewAliases:
		return []SortOption{
			{'w', "Collisions & write targets first", 2, false},
			{'a', "Alias name", 0, false},
			{'i', "Target index", 1, false},
		}
	case ViewShards:
		return []SortOption{
			{'u', "State (UNASSIGNED & PRI first)", 2, false},
			{'i', "Index name", 0, false},
			{'d', "Docs count", 3, true},
			{'z', "Shard size", 4, true},
			{'n', "Node name", 5, false},
		}
	case ViewTasks:
		return []SortOption{
			{'r', "Running duration", 3, true},
			{'n', "Node name", 0, false},
			{'a', "Action", 1, false},
			{'t', "Task ID", 4, false},
		}
	default:
		return nil
	}
}

func (m Model) filteredPaletteItems() []PaletteItem {
	q := strings.ToLower(strings.TrimSpace(m.cmdEditor.Text()))
	items := make([]PaletteItem, 0, len(basePaletteItems)+len(m.profileList))
	items = append(items, basePaletteItems...)
	for _, p := range m.profileList {
		items = append(items, PaletteItem{
			Command: "ctx " + redact.SanitizeInline(p.Name),
			Desc:    "Switch profile to " + redact.SanitizeInline(p.URL) + " ([RO])",
			Hotkey:  "",
		})
	}
	if q == "" {
		return items
	}
	var matched []PaletteItem
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Command), q) || strings.Contains(strings.ToLower(it.Desc), q) {
			matched = append(matched, it)
		}
	}
	return matched
}

func (m Model) overlayBottomRightCard(bodyLines []string, title string, cardRows []string) []string {
	if len(bodyLines) == 0 || m.width < 28 {
		return bodyLines
	}
	st := m.styles
	maxContentW := lipgloss.Width(title) + 6
	for _, r := range cardRows {
		if rw := lipgloss.Width(r); rw > maxContentW {
			maxContentW = rw
		}
	}
	innerW := min(max(24, maxContentW), max(20, m.width-6))

	borderStyle := st.Accent
	if st.Color {
		borderStyle = st.Accent.Background(st.Masthead1.GetBackground())
	}
	boxLines := make([]string, 0, len(cardRows)+2)
	topBorder := "╭─ " + title + " " + strings.Repeat("─", max(1, innerW-lipgloss.Width(title)-3)) + "╮"
	boxLines = append(boxLines, borderStyle.Render(render.Truncate(topBorder, innerW+2)))
	for _, r := range cardRows {
		var inner string
		if st.Color {
			inner = renderSurfaceLine(r, innerW, st.Masthead1, true)
		} else {
			clipped := render.Truncate(r, innerW)
			pad := max(0, innerW-lipgloss.Width(clipped))
			inner = clipped + strings.Repeat(" ", pad)
		}
		rowStr := borderStyle.Render("│") + inner + borderStyle.Render("│")
		boxLines = append(boxLines, rowStr)
	}
	botBorder := "╰" + strings.Repeat("─", innerW) + "╯"
	boxLines = append(boxLines, borderStyle.Render(botBorder))

	boxW := innerW + 2
	boxH := len(boxLines)
	startRow := max(0, len(bodyLines)-boxH)
	leftCol := max(0, m.width-boxW-1)

	out := append([]string(nil), bodyLines...)
	for i := 0; i < boxH && startRow+i < len(out); i++ {
		bg := out[startRow+i]
		clipped := ansi.Truncate(bg, leftCol, "")
		padW := max(0, leftCol-lipgloss.Width(clipped))
		reset := ""
		if st.Color {
			reset = "\x1b[m"
		}
		prefix := clipped + reset + strings.Repeat(" ", padW)
		out[startRow+i] = prefix + boxLines[i]
	}
	return out
}

func (m Model) overlayBottomDrawer(bodyLines []string, drawerLines []string) []string {
	if len(bodyLines) == 0 || len(drawerLines) == 0 {
		return bodyLines
	}
	out := append([]string(nil), bodyLines...)
	dh := min(len(out), len(drawerLines))
	start := len(out) - dh
	for i := 0; i < dh; i++ {
		out[start+i] = render.Truncate(drawerLines[len(drawerLines)-dh+i], max(1, m.width))
	}
	return out
}
