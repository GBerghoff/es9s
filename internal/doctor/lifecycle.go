package doctor

import (
	"fmt"
	"sort"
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
