package doctor

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func isIgnorableOptionalDiagErr(err error) bool {
	if err == nil {
		return true
	}
	code := exitcode.CodeOf(err)
	if code == exitcode.BadRequest || code == exitcode.Auth {
		return true
	}
	return strings.Contains(err.Error(), "(HTTP 501)")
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
	nodeName string
	tripped  int64
	pct      float64
	crit92   bool
}

func shouldFlagBreaker(b client.CircuitBreakerStat) bool {
	if b.LimitBytes <= 0 || b.Tripped <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(b.Name)) {
	case "parent", "fielddata", "request":
		return true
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
		crit92 := name == "parent" && b.EstimatedBytes*100 >= b.LimitBytes*92

		if grouped[name] == nil {
			grouped[name] = make(map[string]trippedNodeBreaker)
		}
		existing, ok := grouped[name][node]
		if !ok || pct > existing.pct || b.Tripped > existing.tripped {
			grouped[name][node] = trippedNodeBreaker{
				nodeName: node,
				tripped:  b.Tripped,
				pct:      pct,
				crit92:   crit92 || existing.crit92,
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
	sev := SeverityWarning
	for _, s := range stats {
		nodes = append(nodes, s.nodeName)
		totalTripped += s.tripped
		if s.crit92 {
			sev = SeverityCritical
		}
	}

	var title, expl string
	if len(stats) == 1 {
		s := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker tripped on %s", breakerName, s.nodeName)
		expl = fmt.Sprintf("Node %s tripped %q circuit breaker %d time(s) (estimated %.1f%% of limit).", s.nodeName, breakerName, s.tripped, s.pct)
	} else {
		top := stats[0]
		title = fmt.Sprintf("JVM %s circuit breaker tripped (%d nodes)", breakerName, len(stats))
		expl = fmt.Sprintf("Nodes (%s) tripped %q circuit breaker %d time(s) total (peak estimated %.1f%% of limit on %s).", strings.Join(nodes, ", "), breakerName, totalTripped, top.pct, top.nodeName)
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

func checkIndexOperationalStates(op *client.IndexOperationalSnapshot, clusterStatus string) []Finding {
	if op == nil {
		return nil
	}
	closed := checkClosedUserIndices(op)
	blocks := checkIndexWriteBlocks(op)
	rollover := checkRolloverMisconfigurations(op, clusterStatus)
	out := make([]Finding, 0, len(closed)+len(blocks)+len(rollover))
	out = append(out, closed...)
	out = append(out, blocks...)
	out = append(out, rollover...)
	return out
}

func checkClosedUserIndices(op *client.IndexOperationalSnapshot) []Finding {
	aliasesByIndex := make(map[string][]string)
	for _, b := range op.Aliases {
		aliasesByIndex[b.Index] = append(aliasesByIndex[b.Index], b.Alias)
	}

	var closed []string
	for _, idx := range op.Indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			closed = append(closed, name)
		}
	}
	if len(closed) == 0 {
		return nil
	}
	sort.Strings(closed)

	var aliasNotes []string
	for _, name := range closed {
		if al := aliasesByIndex[name]; len(al) > 0 {
			sort.Strings(al)
			aliasNotes = append(aliasNotes, fmt.Sprintf("%s (behind alias %s)", name, strings.Join(al, ", ")))
		}
	}

	sev := SeverityInfo
	if len(aliasNotes) > 0 {
		sev = SeverityWarning
	}

	var title, expl string
	if len(closed) == 1 {
		title = fmt.Sprintf("Closed index %s rejects read and write operations", closed[0])
	} else {
		title = fmt.Sprintf("%d user indices are closed", len(closed))
	}
	if len(aliasNotes) > 0 {
		expl = fmt.Sprintf("Closed index(es) %s block all search and write requests with index_closed_exception.", strings.Join(aliasNotes, ", "))
	} else {
		expl = fmt.Sprintf("Closed index(es) (%s) reject search and write requests with index_closed_exception while closed.", strings.Join(closed, ", "))
	}

	seg, quote := SafeIndexTarget(strings.Join(closed, ","))
	openCmd := fmt.Sprintf("es9s req POST /%s/_open --allow-write", seg)
	if quote {
		openCmd = fmt.Sprintf("es9s req POST %s --allow-write", formatCLIArg("/"+seg+"/_open"))
	}
	return []Finding{{
		Code:        "CLOSED_INDEX",
		Severity:    sev,
		Title:       title,
		Explanation: expl,
		Fix:         "Re-open index when searches are needed: " + openCmd,
		Indices:     closed,
	}}
}

func checkIndexWriteBlocks(op *client.IndexOperationalSnapshot) []Finding {
	if len(op.WriteBlocks) == 0 {
		return nil
	}
	closedSet := make(map[string]bool)
	for _, idx := range op.Indices {
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			closedSet[strings.TrimSpace(idx.Index)] = true
		}
	}

	var blocked []string
	blockNames := make(map[string]bool)
	for idxName, blks := range op.WriteBlocks {
		if closedSet[idxName] || len(blks) == 0 {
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
	sort.Strings(blocked)
	var sortedBlks []string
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

	return []Finding{{
		Code:        "INDEX_WRITE_BLOCK",
		Severity:    SeverityWarning,
		Title:       fmt.Sprintf("Write block active on %s", strings.Join(blocked, ", ")),
		Explanation: fmt.Sprintf("Setting(s) %s=true block indexing writes on %s.", strings.Join(sortedBlks, ", "), strings.Join(blocked, ", ")),
		Fix:         "After confirming disk headroom, clear block: " + formatSettingsPutCmd(strings.Join(blocked, ","), body),
		Indices:     blocked,
	}}
}

func checkRolloverMisconfigurations(op *client.IndexOperationalSnapshot, clusterStatus string) []Finding {
	if len(op.RolloverConfigs) == 0 {
		return nil
	}

	bindingsByAlias := make(map[string][]client.IndexAliasBinding)
	aliasesOnIndex := make(map[string][]client.IndexAliasBinding)
	for _, b := range op.Aliases {
		bindingsByAlias[b.Alias] = append(bindingsByAlias[b.Alias], b)
		aliasesOnIndex[b.Index] = append(aliasesOnIndex[b.Index], b)
	}

	out := make([]Finding, 0, len(op.RolloverConfigs))
	for _, rc := range op.RolloverConfigs {
		if f, ok := diagnoseRolloverConfig(rc, op, bindingsByAlias, aliasesOnIndex, clusterStatus); ok {
			out = append(out, f)
		}
	}
	return out
}

func diagnoseRolloverConfig(
	rc client.IndexRolloverConfig,
	op *client.IndexOperationalSnapshot,
	bindingsByAlias map[string][]client.IndexAliasBinding,
	aliasesOnIndex map[string][]client.IndexAliasBinding,
	clusterStatus string,
) (Finding, bool) {
	if !rc.PolicyHasRollover {
		return Finding{}, false
	}

	reasons := collectRolloverAliasReasons(rc, bindingsByAlias, aliasesOnIndex, clusterStatus)
	nextIdx, prefix, hasGen := nextRolloverIndexName(rc.Index)
	if hasGen && op.TemplatesChecked && !matchesAnyTemplatePattern(nextIdx, op.TemplatePatterns) {
		reasons = append(reasons, fmt.Sprintf("no index template matches %s-* (next rollover %s will lose mappings, replicas, and lifecycle settings)", prefix, nextIdx))
	}
	if len(reasons) == 0 {
		return Finding{}, false
	}

	label := "ILM"
	if rc.Source == "ism" {
		label = "ISM"
	}
	targetAlias := rc.RolloverAlias
	if targetAlias == "" && len(aliasesOnIndex[rc.Index]) > 0 {
		targetAlias = aliasesOnIndex[rc.Index][0].Alias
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

func collectRolloverAliasReasons(
	rc client.IndexRolloverConfig,
	bindingsByAlias map[string][]client.IndexAliasBinding,
	aliasesOnIndex map[string][]client.IndexAliasBinding,
	clusterStatus string,
) []string {
	var reasons []string
	if rc.RolloverAlias == "" {
		settingName := "index.lifecycle.rollover_alias"
		if rc.Source == "ism" {
			settingName = "index.plugins.index_state_management.rollover_alias"
		}
		reasons = append(reasons, fmt.Sprintf("missing %s setting for rollover policy %q", settingName, rc.Policy))
		if rc.Source == "ism" && clusterStatus == "red" {
			reasons = append(reasons, "cluster RED state pauses OpenSearch ISM job execution")
		}
	} else {
		reasons = append(reasons, checkExplicitRolloverAliasBindings(rc.Index, rc.RolloverAlias, bindingsByAlias[rc.RolloverAlias])...)
	}

	for _, b := range aliasesOnIndex[rc.Index] {
		if b.Alias != rc.RolloverAlias && !aliasHasEffectiveWriteTarget(bindingsByAlias[b.Alias]) {
			reasons = append(reasons, fmt.Sprintf("alias %q on %s has no write target (is_write_index=false)", b.Alias, rc.Index))
		}
	}
	return reasons
}

func checkExplicitRolloverAliasBindings(indexName, aliasName string, rBindings []client.IndexAliasBinding) []string {
	if len(rBindings) == 0 {
		return []string{fmt.Sprintf("rollover_alias %q does not exist", aliasName)}
	}
	pointsHere := false
	writeHere := false
	anyWrite := false
	var otherTargets []string
	for _, b := range rBindings {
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
	return reasons
}

func aliasHasEffectiveWriteTarget(bindings []client.IndexAliasBinding) bool {
	for _, b := range bindings {
		if isEffectiveAliasWriteBinding(b, len(bindings)) {
			return true
		}
	}
	return false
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

func nextRolloverIndexName(indexName string) (nextName string, prefix string, ok bool) {
	dash := strings.LastIndexByte(indexName, '-')
	if dash <= 0 || dash >= len(indexName)-1 {
		return "", "", false
	}
	suffix := indexName[dash+1:]
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return "", "", false
		}
	}
	num, err := strconv.Atoi(suffix)
	if err != nil {
		return "", "", false
	}
	pref := indexName[:dash]
	return fmt.Sprintf("%s-%0*d", pref, len(suffix), num+1), pref, true
}

func matchesAnyTemplatePattern(indexName string, patterns []string) bool {
	cand := strings.ToLower(strings.TrimSpace(indexName))
	for _, rawPat := range patterns {
		pat := strings.ToLower(strings.TrimSpace(rawPat))
		if pat == "" {
			continue
		}
		if pat == "*" || pat == cand {
			return true
		}
		if ok, err := path.Match(pat, cand); err == nil && ok {
			return true
		}
	}
	return false
}
