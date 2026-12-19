package doctor

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

const maxFixTargetIndices = 10

func isIgnorableOptionalDiagErr(err error) bool {
	if err == nil {
		return true
	}
	code := exitcode.CodeOf(err)
	if code == exitcode.BadRequest || code == exitcode.Auth {
		return true
	}
	return isServerlessUnsupportedErr(err)
}

type lifecycleGroupKey struct {
	isISM   bool
	policy  string
	action  string
	errType string
}

type lifecycleGroup struct {
	key          lifecycleGroupKey
	indices      []string
	samplePhase  string
	sampleReason string
}

func checkLifecycleErrors(errs []client.LifecycleError, flavor client.Flavor) []Finding {
	if len(errs) == 0 {
		return nil
	}

	byKey := make(map[lifecycleGroupKey]*lifecycleGroup)
	order := make([]lifecycleGroupKey, 0, len(errs))
	for _, e := range errs {
		idx := strings.TrimSpace(e.Index)
		if idx == "" {
			continue
		}
		isISM := strings.EqualFold(strings.TrimSpace(e.Source), "ism") ||
			(flavor == client.FlavorOpenSearch && !strings.EqualFold(strings.TrimSpace(e.Source), "ilm"))
		k := lifecycleGroupKey{
			isISM:   isISM,
			policy:  strings.TrimSpace(e.Policy),
			action:  strings.TrimSpace(e.Action),
			errType: strings.TrimSpace(e.ErrorType),
		}
		g, ok := byKey[k]
		if !ok {
			g = &lifecycleGroup{
				key:          k,
				samplePhase:  strings.TrimSpace(e.Phase),
				sampleReason: strings.TrimSpace(e.Reason),
			}
			byKey[k] = g
			order = append(order, k)
		} else {
			if g.samplePhase == "" && strings.TrimSpace(e.Phase) != "" {
				g.samplePhase = strings.TrimSpace(e.Phase)
			}
			if g.sampleReason == "" && strings.TrimSpace(e.Reason) != "" {
				g.sampleReason = strings.TrimSpace(e.Reason)
			}
		}
		g.indices = append(g.indices, idx)
	}
	if len(order) == 0 {
		return nil
	}

	groups := make([]*lifecycleGroup, 0, len(order))
	for _, k := range order {
		g := byKey[k]
		g.indices = uniqueSorted(g.indices)
		groups = append(groups, g)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if len(groups[i].indices) != len(groups[j].indices) {
			return len(groups[i].indices) > len(groups[j].indices)
		}
		if groups[i].key.policy != groups[j].key.policy {
			return groups[i].key.policy < groups[j].key.policy
		}
		if groups[i].key.action != groups[j].key.action {
			return groups[i].key.action < groups[j].key.action
		}
		return groups[i].key.errType < groups[j].key.errType
	})

	out := make([]Finding, 0, len(groups))
	for _, g := range groups {
		out = append(out, buildLifecycleFinding(g))
	}
	return out
}

func buildLifecycleFinding(g *lifecycleGroup) Finding {
	code := "ILM_POLICY_ERROR"
	label := "ILM"
	if g.key.isISM {
		code = "ISM_POLICY_ERROR"
		label = "ISM"
	}

	title := formatLifecycleTitle(label, g.key.policy, g.key.action, g.indices)
	expl := formatLifecycleExplanation(label, g.key.policy, g.key.action, g.samplePhase, g.sampleReason, g.key.errType)
	fix := formatLifecycleFix(g.indices, g.key.action, g.sampleReason, g.key.isISM)

	return Finding{
		Code:        code,
		Severity:    SeverityWarning,
		Title:       title,
		Explanation: expl,
		Fix:         fix,
		Indices:     g.indices,
	}
}

func formatLifecycleTitle(label, policy, action string, indices []string) string {
	var base string
	switch {
	case policy != "" && action != "":
		base = fmt.Sprintf("%s policy %q failed during %s", label, policy, action)
	case policy != "":
		base = fmt.Sprintf("%s policy %q execution error", label, policy)
	case action != "":
		base = fmt.Sprintf("%s lifecycle failed during %s", label, action)
	default:
		base = fmt.Sprintf("%s lifecycle policy error", label)
	}
	if len(indices) == 1 {
		return fmt.Sprintf("%s on %s", base, indices[0])
	}
	if len(indices) > 1 {
		return fmt.Sprintf("%s (%d indices)", base, len(indices))
	}
	return base
}

func formatLifecycleExplanation(label, policy, action, phase, reason, errType string) string {
	var prefix string
	switch {
	case policy != "" && action != "":
		prefix = fmt.Sprintf("Policy %q failed during %s", policy, action)
	case policy != "" && phase != "":
		prefix = fmt.Sprintf("Policy %q failed in %s phase", policy, phase)
	case policy != "":
		prefix = fmt.Sprintf("Policy %q failed", policy)
	default:
		prefix = fmt.Sprintf("%s lifecycle step failed", label)
	}
	detail := firstSentence(reason, errType)
	if detail == "" {
		return prefix
	}
	return prefix + ": " + detail
}

func formatLifecycleFix(indices []string, action, reason string, isISM bool) string {
	retryCmd := formatLifecycleRetryCmd(indices, isISM)
	if alias := extractRolloverAlias(reason); alias != "" {
		return fmt.Sprintf("Inspect rollover alias ('%s'), fix write-index target, then retry: %s", formatAliasesCmd(alias), retryCmd)
	}
	if strings.EqualFold(action, "rollover") || strings.Contains(strings.ToLower(reason), "rollover") {
		return fmt.Sprintf("Inspect write aliases ('es9s aliases --write-only'), then retry: %s", retryCmd)
	}
	firstIdx := "<index>"
	if len(indices) > 0 && indices[0] != "" {
		firstIdx = indices[0]
	}
	return fmt.Sprintf("Inspect settings ('%s'), then retry: %s", formatInspectSettingsCmd(firstIdx), retryCmd)
}

func formatLifecycleRetryCmd(indices []string, isISM bool) string {
	target := "<index>"
	switch {
	case len(indices) == 1:
		target = indices[0]
	case len(indices) > 1 && len(indices) <= 3:
		target = strings.Join(indices, ",")
	case len(indices) > 3:
		target = indices[0]
	}
	seg, quote := SafeIndexTarget(target)
	if isISM {
		if quote {
			return fmt.Sprintf("es9s req POST %s --allow-write", formatCLIArg("/_plugins/_ism/retry/"+seg))
		}
		return fmt.Sprintf("es9s req POST /_plugins/_ism/retry/%s --allow-write", seg)
	}
	if quote {
		return fmt.Sprintf("es9s req POST %s --allow-write", formatCLIArg("/"+seg+"/_ilm/retry"))
	}
	return fmt.Sprintf("es9s req POST /%s/_ilm/retry --allow-write", seg)
}

func extractRolloverAlias(reason string) string {
	lower := strings.ToLower(reason)
	for _, marker := range []string{"rollover_alias [", "rollover alias ["} {
		idx := strings.Index(lower, marker)
		if idx < 0 {
			continue
		}
		rest := reason[idx+len(marker):]
		end := strings.IndexByte(rest, ']')
		if end <= 0 {
			continue
		}
		alias := strings.TrimSpace(rest[:end])
		if alias != "" && !strings.ContainsAny(alias, " \t\r\n") {
			return alias
		}
	}
	return ""
}

var breakerOrder = map[string]int{
	"parent":             1,
	"fielddata":          2,
	"request":            3,
	"in_flight_requests": 4,
	"accounting":         5,
}

type trippedNodeBreaker struct {
	nodeName     string
	tripped      int64
	pct          float64
	crit92       bool
	warnPressure bool
}

func shouldFlagBreaker(b client.CircuitBreakerStat) bool {
	if b.LimitBytes <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(b.Name)) {
	case "parent", "fielddata":
		return b.Tripped > 0 || b.EstimatedBytes*100 >= b.LimitBytes*90
	case "request":
		return b.Tripped > 0
	default:
		return b.Tripped > 0 && b.EstimatedBytes*100 >= b.LimitBytes*75
	}
}

func hasElevatedBreakerPressure(name string, b client.CircuitBreakerStat) bool {
	if b.LimitBytes <= 0 {
		return false
	}
	switch name {
	case "parent":
		return b.EstimatedBytes*100 >= b.LimitBytes*70
	case "fielddata", "request":
		return b.EstimatedBytes*100 >= b.LimitBytes*25
	default:
		return b.EstimatedBytes*100 >= b.LimitBytes*75
	}
}

func checkCircuitBreakers(breakers []client.CircuitBreakerStat) []Finding {
	if len(breakers) == 0 {
		return nil
	}

	grouped := make(map[string]map[string]trippedNodeBreaker)
	for _, b := range breakers {
		if !shouldFlagBreaker(b) {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(b.Name))
		node := strings.TrimSpace(b.NodeName)
		if name == "" || node == "" {
			continue
		}
		pct := float64(b.EstimatedBytes) * 100.0 / float64(b.LimitBytes)
		crit92 := name == "parent" && b.Tripped > 0 && b.EstimatedBytes*100 >= b.LimitBytes*92
		warnPressure := hasElevatedBreakerPressure(name, b)

		if grouped[name] == nil {
			grouped[name] = make(map[string]trippedNodeBreaker)
		}
		existing, ok := grouped[name][node]
		if !ok || pct > existing.pct || b.Tripped > existing.tripped {
			grouped[name][node] = trippedNodeBreaker{
				nodeName:     node,
				tripped:      max(b.Tripped, existing.tripped),
				pct:          max(pct, existing.pct),
				crit92:       crit92 || existing.crit92,
				warnPressure: warnPressure || existing.warnPressure,
			}
		}
	}
	if len(grouped) == 0 {
		return nil
	}

	breakerNames := make([]string, 0, len(grouped))
	for name := range grouped {
		breakerNames = append(breakerNames, name)
	}
	sort.Slice(breakerNames, func(i, j int) bool {
		oi, oj := breakerOrder[breakerNames[i]], breakerOrder[breakerNames[j]]
		if oi == 0 {
			oi = 99
		}
		if oj == 0 {
			oj = 99
		}
		if oi != oj {
			return oi < oj
		}
		return breakerNames[i] < breakerNames[j]
	})

	out := make([]Finding, 0, len(breakerNames))
	for _, name := range breakerNames {
		out = append(out, buildCircuitBreakerFinding(name, grouped[name]))
	}
	return out
}

func buildCircuitBreakerFinding(breakerName string, byNode map[string]trippedNodeBreaker) Finding {
	stats := make([]trippedNodeBreaker, 0, len(byNode))
	for _, s := range byNode {
		stats = append(stats, s)
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].pct != stats[j].pct {
			return stats[i].pct > stats[j].pct
		}
		if stats[i].tripped != stats[j].tripped {
			return stats[i].tripped > stats[j].tripped
		}
		return stats[i].nodeName < stats[j].nodeName
	})

	nodes := make([]string, 0, len(stats))
	var totalTripped int64
	anyCrit92 := false
	anyWarnPressure := false
	for _, s := range stats {
		nodes = append(nodes, s.nodeName)
		totalTripped += s.tripped
		anyCrit92 = anyCrit92 || s.crit92
		anyWarnPressure = anyWarnPressure || s.warnPressure
	}

	sev := SeverityInfo
	switch {
	case anyCrit92:
		sev = SeverityCritical
	case anyWarnPressure || totalTripped == 0:
		sev = SeverityWarning
	}

	var title, expl string
	switch {
	case len(stats) == 1 && totalTripped == 0:
		s := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker near limit on %s", breakerName, s.nodeName)
		expl = fmt.Sprintf("Node %s is at %.1f%% of %q circuit breaker limit (0 trips so far, imminent trip risk).", s.nodeName, s.pct, breakerName)
	case len(stats) == 1:
		s := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker tripped on %s", breakerName, s.nodeName)
		expl = fmt.Sprintf("Node %s %q circuit breaker tripped %d time(s) since JVM start (current estimated %.1f%% of limit).", s.nodeName, breakerName, s.tripped, s.pct)
	case totalTripped == 0:
		top := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker near limit (%d nodes)", breakerName, len(stats))
		expl = fmt.Sprintf("Nodes (%s) peak on %s is at %.1f%% of %q circuit breaker limit (0 trips so far, imminent trip risk).", strings.Join(nodes, ", "), top.nodeName, top.pct, breakerName)
	default:
		top := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker tripped (%d nodes)", breakerName, len(stats))
		expl = fmt.Sprintf("Nodes (%s) %q circuit breaker tripped %d time(s) since JVM start (current estimated %.1f%% of limit), peak on %s.", strings.Join(nodes, ", "), breakerName, totalTripped, top.pct, top.nodeName)
	}

	fix := fmt.Sprintf("es9s nodes %s --thread-pools --hot-threads", formatFlagArg("--node", nodes[0]))
	return Finding{
		Code:        "CIRCUIT_BREAKER_TRIPPED",
		Severity:    sev,
		Title:       title,
		Explanation: expl,
		Fix:         fix,
		Nodes:       nodes,
	}
}

type indexOpContext struct {
	closedSet       map[string]bool
	maxOpenGen      map[string]int
	bindingsByAlias map[string][]client.IndexAliasBinding
	aliasesOnIndex  map[string][]client.IndexAliasBinding
	rolloverByIndex map[string]client.IndexRolloverConfig
}

func buildIndexOperationalContext(op *client.IndexOperationalSnapshot) indexOpContext {
	ctx := indexOpContext{
		closedSet:       make(map[string]bool, len(op.Indices)),
		maxOpenGen:      make(map[string]int),
		bindingsByAlias: make(map[string][]client.IndexAliasBinding),
		aliasesOnIndex:  make(map[string][]client.IndexAliasBinding),
		rolloverByIndex: make(map[string]client.IndexRolloverConfig, len(op.RolloverConfigs)),
	}
	for _, idx := range op.Indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			ctx.closedSet[name] = true
			continue
		}
		if prefix, gen, _, ok := parseRolloverGeneration(name); ok {
			if prev, exists := ctx.maxOpenGen[prefix]; !exists || gen > prev {
				ctx.maxOpenGen[prefix] = gen
			}
		}
	}
	for _, b := range op.Aliases {
		alias := strings.TrimSpace(b.Alias)
		index := strings.TrimSpace(b.Index)
		if alias == "" || index == "" {
			continue
		}
		norm := client.IndexAliasBinding{
			Alias:        alias,
			Index:        index,
			IsWriteIndex: b.IsWriteIndex,
		}
		ctx.bindingsByAlias[alias] = append(ctx.bindingsByAlias[alias], norm)
		ctx.aliasesOnIndex[index] = append(ctx.aliasesOnIndex[index], norm)
	}
	for _, rc := range op.RolloverConfigs {
		if idx := strings.TrimSpace(rc.Index); idx != "" {
			ctx.rolloverByIndex[idx] = rc
		}
	}
	return ctx
}

func checkIndexOperationalStates(op *client.IndexOperationalSnapshot, clusterStatus string) []Finding {
	if op == nil {
		return nil
	}
	opCtx := buildIndexOperationalContext(op)
	closed := checkClosedUserIndices(op, opCtx)
	blocks := checkIndexWriteBlocks(op, opCtx)
	multiWrite, multiWriteAliases := checkMultiWriteAliases(opCtx)
	rollover := checkRolloverMisconfigurations(op, opCtx, multiWriteAliases, clusterStatus)
	out := make([]Finding, 0, len(closed)+len(blocks)+len(multiWrite)+len(rollover))
	out = append(out, closed...)
	out = append(out, blocks...)
	out = append(out, multiWrite...)
	out = append(out, rollover...)
	return out
}

func checkClosedUserIndices(op *client.IndexOperationalSnapshot, opCtx indexOpContext) []Finding {
	var closed []string
	for _, idx := range op.Indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" || strings.HasPrefix(name, ".") || client.IsSystemIndex(name) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			closed = append(closed, name)
		}
	}
	if len(closed) == 0 {
		return nil
	}
	closed = uniqueSorted(closed)

	var aliasedClosed []string
	var aliasNotes []string
	for _, name := range closed {
		bindings := opCtx.aliasesOnIndex[name]
		if len(bindings) == 0 {
			continue
		}
		al := make([]string, 0, len(bindings))
		for _, b := range bindings {
			al = append(al, b.Alias)
		}
		al = uniqueSorted(al)
		aliasedClosed = append(aliasedClosed, name)
		aliasNotes = append(aliasNotes, fmt.Sprintf("%s (behind alias %s)", name, strings.Join(al, ", ")))
	}

	sev := SeverityInfo
	if len(aliasNotes) > 0 {
		sev = SeverityWarning
	}

	var title, expl, fix string
	if len(closed) == 1 {
		title = fmt.Sprintf("Closed index %s rejects read and write operations", closed[0])
	} else {
		title = fmt.Sprintf("%d user indices are closed", len(closed))
	}

	if len(aliasNotes) > 0 {
		shownNotes := aliasNotes
		suffix := ""
		if len(shownNotes) > maxFixTargetIndices {
			shownNotes = shownNotes[:maxFixTargetIndices]
			suffix = fmt.Sprintf(" (and %d more)", len(aliasNotes)-maxFixTargetIndices)
		}
		expl = fmt.Sprintf("Closed index(es) %s%s block all search and write requests with index_closed_exception.", strings.Join(shownNotes, ", "), suffix)
		openCmd := formatOpenIndicesCmd(aliasedClosed)
		if len(aliasedClosed) > maxFixTargetIndices {
			fix = fmt.Sprintf("Re-open aliased closed index(es) (first %d of %d) or remove them from active aliases via POST /_aliases: %s", maxFixTargetIndices, len(aliasedClosed), openCmd)
		} else {
			fix = "Re-open aliased closed index(es) or remove them from active aliases via POST /_aliases: " + openCmd
		}
	} else {
		shownClosed := closed
		suffix := ""
		if len(shownClosed) > maxFixTargetIndices {
			shownClosed = shownClosed[:maxFixTargetIndices]
			suffix = fmt.Sprintf(", and %d more", len(closed)-maxFixTargetIndices)
		}
		expl = fmt.Sprintf("Closed index(es) (%s%s) reject search and write requests with index_closed_exception while closed.", strings.Join(shownClosed, ", "), suffix)
		openCmd := formatOpenIndicesCmd(closed)
		if len(closed) > maxFixTargetIndices {
			fix = fmt.Sprintf("Re-open index when searches are needed (first %d of %d): %s", maxFixTargetIndices, len(closed), openCmd)
		} else {
			fix = "Re-open index when searches are needed: " + openCmd
		}
	}

	return []Finding{{
		Code:        "CLOSED_INDEX",
		Severity:    sev,
		Title:       title,
		Explanation: expl,
		Fix:         fix,
		Indices:     closed,
	}}
}

func formatOpenIndicesCmd(indices []string) string {
	targets := indices
	if len(targets) > maxFixTargetIndices {
		targets = targets[:maxFixTargetIndices]
	}
	seg, quote := SafeIndexTarget(strings.Join(targets, ","))
	if quote {
		return fmt.Sprintf("es9s req POST %s --allow-write", formatCLIArg("/"+seg+"/_open"))
	}
	return fmt.Sprintf("es9s req POST /%s/_open --allow-write", seg)
}

func checkIndexWriteBlocks(op *client.IndexOperationalSnapshot, opCtx indexOpContext) []Finding {
	if len(op.WriteBlocks) == 0 {
		return nil
	}

	var blocked []string
	blockNames := make(map[string]bool)
	for idxName, blks := range op.WriteBlocks {
		idxName = strings.TrimSpace(idxName)
		if idxName == "" || opCtx.closedSet[idxName] || len(blks) == 0 {
			continue
		}
		if shouldSkipSupersededWriteBlock(idxName, blks, op, opCtx) {
			continue
		}
		blocked = append(blocked, idxName)
		for _, b := range blks {
			blockNames[b] = true
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	blocked = uniqueSorted(blocked)

	sortedBlks := make([]string, 0, len(blockNames))
	for b := range blockNames {
		sortedBlks = append(sortedBlks, "index.blocks."+b)
	}
	sort.Strings(sortedBlks)

	clearPairs := make([]string, 0, len(blockNames))
	for _, b := range []string{"read_only_allow_delete", "read_only", "write"} {
		if blockNames[b] {
			clearPairs = append(clearPairs, fmt.Sprintf(`"%s":null`, b))
		}
	}
	body := fmt.Sprintf(`{"index":{"blocks":{%s}}}`, strings.Join(clearPairs, ","))

	var title, expl, fix string
	if len(blocked) > maxFixTargetIndices {
		title = fmt.Sprintf("Write block active on %d indices", len(blocked))
		expl = fmt.Sprintf("Setting(s) %s=true block indexing writes on %d indices (%s, and %d more).",
			strings.Join(sortedBlks, ", "), len(blocked), strings.Join(blocked[:maxFixTargetIndices], ", "), len(blocked)-maxFixTargetIndices)
		fix = fmt.Sprintf("After confirming disk headroom, clear block across open user indices (%d affected): es9s req PUT '/*,-.*/_settings?expand_wildcards=open&ignore_unavailable=true' --allow-write -d '%s'", len(blocked), body)
	} else {
		title = fmt.Sprintf("Write block active on %s", strings.Join(blocked, ", "))
		expl = fmt.Sprintf("Setting(s) %s=true block indexing writes on %s.", strings.Join(sortedBlks, ", "), strings.Join(blocked, ", "))
		fix = "After confirming disk headroom, clear block: " + formatSettingsPutCmd(strings.Join(blocked, ","), body)
	}

	return []Finding{{
		Code:        "INDEX_WRITE_BLOCK",
		Severity:    SeverityWarning,
		Title:       title,
		Explanation: expl,
		Fix:         fix,
		Indices:     blocked,
	}}
}

func shouldSkipSupersededWriteBlock(idxName string, blks []string, op *client.IndexOperationalSnapshot, opCtx indexOpContext) bool {
	for _, b := range blks {
		if b == "read_only_allow_delete" {
			return false
		}
	}
	if indexHasEffectiveWriteAlias(idxName, opCtx) {
		return false
	}
	if op != nil && op.ImmutableIndices[idxName] {
		return true
	}
	if prefix, gen, _, hasGen := parseRolloverGeneration(idxName); hasGen {
		if maxGen, ok := opCtx.maxOpenGen[prefix]; ok && maxGen > gen {
			return true
		}
	}
	if rc, ok := opCtx.rolloverByIndex[idxName]; ok && rc.RolloverAlias != "" {
		if isSupersededByActiveWriteTarget(idxName, rc.RolloverAlias, opCtx) {
			return true
		}
	}
	for _, b := range opCtx.aliasesOnIndex[idxName] {
		if isSupersededByActiveWriteTarget(idxName, b.Alias, opCtx) {
			return true
		}
	}
	return false
}

func checkMultiWriteAliases(opCtx indexOpContext) ([]Finding, map[string]bool) {
	if len(opCtx.bindingsByAlias) == 0 {
		return nil, nil
	}
	aliasNames := make([]string, 0, len(opCtx.bindingsByAlias))
	for alias := range opCtx.bindingsByAlias {
		aliasNames = append(aliasNames, alias)
	}
	sort.Strings(aliasNames)

	var out []Finding
	covered := make(map[string]bool)
	for _, alias := range aliasNames {
		bindings := opCtx.bindingsByAlias[alias]
		var writeIndices []string
		for _, b := range bindings {
			if b.IsWriteIndex != nil && *b.IsWriteIndex {
				writeIndices = append(writeIndices, b.Index)
			}
		}
		writeIndices = uniqueSorted(writeIndices)
		if len(writeIndices) < 2 {
			continue
		}
		covered[alias] = true
		safeAlias := redact.SanitizeInline(alias)
		safeIndices := make([]string, 0, len(writeIndices))
		for _, idx := range writeIndices {
			safeIndices = append(safeIndices, redact.SanitizeInline(idx))
		}
		out = append(out, Finding{
			Code:        "MULTI_WRITE_ALIAS",
			Severity:    SeverityWarning,
			Title:       fmt.Sprintf("Alias %q marks %d indices as write index", safeAlias, len(writeIndices)),
			Explanation: fmt.Sprintf("Multiple indices (%s) have is_write_index=true on alias %q, causing writes and rollovers to fail.", strings.Join(safeIndices, ", "), safeAlias),
			Fix:         formatMultiWriteAliasFix(alias, writeIndices),
			Indices:     writeIndices,
		})
	}
	return out, covered
}

func formatMultiWriteAliasFix(alias string, writeIndices []string) string {
	keep := pickNewestRolloverCandidate(writeIndices)
	if len(writeIndices) > 5 {
		return fmt.Sprintf("Inspect '%s' and update bindings via 'es9s req POST /_aliases --allow-write' so only %s has is_write_index=true.", formatAliasesCmd(alias), redact.SanitizeInline(keep))
	}
	type aliasAdd struct {
		Index        string `json:"index"`
		Alias        string `json:"alias"`
		IsWriteIndex bool   `json:"is_write_index"`
	}
	type aliasAction struct {
		Add aliasAdd `json:"add"`
	}
	actions := make([]aliasAction, 0, len(writeIndices))
	for _, idx := range writeIndices {
		actions = append(actions, aliasAction{
			Add: aliasAdd{
				Index:        redact.SanitizeInline(idx),
				Alias:        redact.SanitizeInline(alias),
				IsWriteIndex: idx == keep,
			},
		})
	}
	raw, err := json.Marshal(struct {
		Actions []aliasAction `json:"actions"`
	}{Actions: actions})
	if err != nil {
		return fmt.Sprintf("Inspect '%s' and set is_write_index=true on only %s via POST /_aliases.", formatAliasesCmd(alias), redact.SanitizeInline(keep))
	}
	bodyArg := "'" + string(raw) + "'"
	if strings.Contains(string(raw), "'") {
		bodyArg = formatCLIArg(string(raw))
	}
	return fmt.Sprintf("Keep is_write_index=true on only %s: es9s req POST /_aliases --allow-write -d %s", redact.SanitizeInline(keep), bodyArg)
}

func pickNewestRolloverCandidate(indices []string) string {
	best := indices[len(indices)-1]
	bestPref, bestGen, _, bestHasGen := parseRolloverGeneration(best)
	for _, idx := range indices {
		pref, gen, _, hasGen := parseRolloverGeneration(idx)
		if hasGen && !bestHasGen {
			best, bestPref, bestGen, bestHasGen = idx, pref, gen, true
			continue
		}
		if hasGen && bestHasGen {
			if gen > bestGen || (gen == bestGen && (pref > bestPref || idx > best)) {
				best, bestPref, bestGen = idx, pref, gen
			}
		}
	}
	return best
}

func checkRolloverMisconfigurations(
	op *client.IndexOperationalSnapshot,
	opCtx indexOpContext,
	multiWriteAliases map[string]bool,
	clusterStatus string,
) []Finding {
	if len(op.RolloverConfigs) == 0 {
		return nil
	}

	out := make([]Finding, 0, len(op.RolloverConfigs))
	for _, rc := range op.RolloverConfigs {
		if f, ok := diagnoseRolloverConfig(rc, op, opCtx, multiWriteAliases, clusterStatus); ok {
			out = append(out, f)
		}
	}
	return out
}

func diagnoseRolloverConfig(
	rc client.IndexRolloverConfig,
	op *client.IndexOperationalSnapshot,
	opCtx indexOpContext,
	multiWriteAliases map[string]bool,
	clusterStatus string,
) (Finding, bool) {
	if !rc.PolicyHasRollover {
		return Finding{}, false
	}
	if shouldSkipRolloverConfig(rc, opCtx) {
		return Finding{}, false
	}

	reasons := collectRolloverAliasReasons(rc, opCtx.bindingsByAlias, multiWriteAliases[rc.RolloverAlias])
	nextIdx, prefix, hasGen := nextRolloverIndexName(rc.Index)
	if hasGen && op.TemplatesChecked && !matchesAnyTemplatePattern(nextIdx, op.TemplatePatterns) {
		reasons = append(reasons, fmt.Sprintf("no index template matches %s-* (next rollover %s will lose mappings, replicas, and lifecycle settings)", prefix, nextIdx))
	}
	if len(reasons) == 0 {
		return Finding{}, false
	}
	if rc.Source == "ism" && strings.EqualFold(clusterStatus, "red") {
		reasons = append(reasons, "cluster RED state pauses OpenSearch ISM job execution")
	}

	label := "ILM"
	if rc.Source == "ism" {
		label = "ISM"
	}
	targetAlias := rc.RolloverAlias
	if targetAlias == "" && len(opCtx.aliasesOnIndex[rc.Index]) > 0 {
		targetAlias = opCtx.aliasesOnIndex[rc.Index][0].Alias
	}
	if targetAlias == "" {
		targetAlias = "<rollover-alias>"
	}
	fix := fmt.Sprintf("Configure an index template for %s*, set %s -> %s with is_write_index=true via POST /_aliases, and ensure rollover_alias=%q.",
		prefixOrIndex(prefix, rc.Index), targetAlias, rc.Index, targetAlias)

	polDesc := fmt.Sprintf("policy %q", rc.Policy)
	if rc.RolloverConditions != "" {
		polDesc = fmt.Sprintf("policy %q [%s]", rc.Policy, rc.RolloverConditions)
	}

	return Finding{
		Code:        "ROLLOVER_MISCONFIGURED",
		Severity:    SeverityWarning,
		Title:       fmt.Sprintf("%s rollover misconfigured on %s (%s)", label, rc.Index, polDesc),
		Explanation: strings.Join(reasons, "; ") + ".",
		Fix:         fix,
		Indices:     []string{rc.Index},
	}, true
}

func shouldSkipRolloverConfig(rc client.IndexRolloverConfig, opCtx indexOpContext) bool {
	idx := strings.TrimSpace(rc.Index)
	if (opCtx.closedSet[idx] || rc.IndexingComplete || rc.RolloverSkip) && !indexHasEffectiveWriteAlias(idx, opCtx) {
		return true
	}
	if rc.RolloverAlias != "" && isSupersededByActiveWriteTarget(idx, rc.RolloverAlias, opCtx) {
		return true
	}
	if prefix, gen, _, hasGen := parseRolloverGeneration(idx); hasGen {
		if maxGen, ok := opCtx.maxOpenGen[prefix]; ok && maxGen > gen {
			return true
		}
	}
	return false
}

func indexHasEffectiveWriteAlias(indexName string, opCtx indexOpContext) bool {
	for _, b := range opCtx.aliasesOnIndex[indexName] {
		if isEffectiveAliasWriteBinding(b, len(opCtx.bindingsByAlias[b.Alias])) {
			return true
		}
	}
	return false
}

func countEffectiveWriteTargets(bindings []client.IndexAliasBinding) (int, string) {
	count := 0
	target := ""
	for _, b := range bindings {
		if isEffectiveAliasWriteBinding(b, len(bindings)) {
			count++
			target = b.Index
		}
	}
	return count, target
}

func isSupersededByActiveWriteTarget(indexName, aliasName string, opCtx indexOpContext) bool {
	bindings := opCtx.bindingsByAlias[aliasName]
	count, writeTarget := countEffectiveWriteTargets(bindings)
	if count != 1 || writeTarget == "" || writeTarget == indexName || opCtx.closedSet[writeTarget] {
		return false
	}
	rcDemotedOnAlias := false
	for _, b := range bindings {
		if b.Index == indexName && b.IsWriteIndex != nil && !*b.IsWriteIndex {
			rcDemotedOnAlias = true
			break
		}
	}
	_, rcGen, _, rcHasGen := parseRolloverGeneration(indexName)
	_, wtGen, _, wtHasGen := parseRolloverGeneration(writeTarget)
	if rcHasGen && wtHasGen {
		if wtGen < rcGen {
			return false
		}
		if wtGen > rcGen {
			return true
		}
		return rcDemotedOnAlias
	}
	if rcHasGen && !wtHasGen {
		return rcDemotedOnAlias
	}
	return wtHasGen || rcDemotedOnAlias
}

func collectRolloverAliasReasons(
	rc client.IndexRolloverConfig,
	bindingsByAlias map[string][]client.IndexAliasBinding,
	multiWriteCovered bool,
) []string {
	if rc.RolloverAlias == "" {
		settingName := "index.lifecycle.rollover_alias"
		if rc.Source == "ism" {
			settingName = "index.plugins.index_state_management.rollover_alias"
		}
		return []string{fmt.Sprintf("missing %s setting for rollover policy %q", settingName, rc.Policy)}
	}
	return checkExplicitRolloverAliasBindings(rc.Index, rc.RolloverAlias, bindingsByAlias[rc.RolloverAlias], multiWriteCovered)
}

func checkExplicitRolloverAliasBindings(
	indexName, aliasName string,
	rBindings []client.IndexAliasBinding,
	multiWriteCovered bool,
) []string {
	if len(rBindings) == 0 {
		return []string{fmt.Sprintf("rollover_alias %q does not exist", aliasName)}
	}
	pointsHere := false
	writeHere := false
	anyWrite := false
	explicitWriteTrue := 0
	var otherTargets []string
	for _, b := range rBindings {
		if b.IsWriteIndex != nil && *b.IsWriteIndex {
			explicitWriteTrue++
		}
		effectiveWrite := isEffectiveAliasWriteBinding(b, len(rBindings))
		if effectiveWrite {
			anyWrite = true
		}
		if b.Index == indexName {
			pointsHere = true
			writeHere = writeHere || effectiveWrite
		} else {
			otherTargets = append(otherTargets, b.Index)
		}
	}
	var reasons []string
	if !pointsHere {
		reasons = append(reasons, fmt.Sprintf("rollover_alias %q points to [%s] instead of %s", aliasName, strings.Join(otherTargets, ", "), indexName))
	}
	if !anyWrite {
		reasons = append(reasons, fmt.Sprintf("rollover_alias %q has is_write_index=false (writes disabled)", aliasName))
	} else if pointsHere && !writeHere {
		reasons = append(reasons, fmt.Sprintf("rollover_alias %q does not mark %s as is_write_index=true", aliasName, indexName))
	}
	if explicitWriteTrue > 1 && !multiWriteCovered {
		reasons = append(reasons, fmt.Sprintf("rollover_alias %q marks multiple indices as is_write_index=true", aliasName))
	}
	return reasons
}

func isEffectiveAliasWriteBinding(b client.IndexAliasBinding, totalBindings int) bool {
	return (b.IsWriteIndex != nil && *b.IsWriteIndex) || (b.IsWriteIndex == nil && totalBindings == 1)
}

func prefixOrIndex(prefix, idx string) string {
	if prefix != "" {
		return prefix + "-"
	}
	return idx
}

func parseRolloverGeneration(indexName string) (prefix string, gen int, width int, ok bool) {
	dash := strings.LastIndexByte(indexName, '-')
	if dash <= 0 || dash >= len(indexName)-1 {
		return "", 0, 0, false
	}
	suffix := indexName[dash+1:]
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return "", 0, 0, false
		}
	}
	num, err := strconv.Atoi(suffix)
	if err != nil {
		return "", 0, 0, false
	}
	return indexName[:dash], num, len(suffix), true
}

func nextRolloverIndexName(indexName string) (nextName string, prefix string, ok bool) {
	pref, num, width, hasGen := parseRolloverGeneration(indexName)
	if !hasGen {
		return "", "", false
	}
	return fmt.Sprintf("%s-%0*d", pref, width, num+1), pref, true
}

func matchesAnyTemplatePattern(indexName string, patterns []string) bool {
	cand := strings.TrimSpace(indexName)
	if cand == "" {
		return false
	}
	for _, rawPat := range patterns {
		if matchESWildcard(rawPat, cand) {
			return true
		}
	}
	return false
}

func matchESWildcard(pattern, candidate string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	s := strings.ToLower(strings.TrimSpace(candidate))
	if p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && p[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case pi < len(p) && p[pi] == s[si]:
			pi++
			si++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
