// Package doctor diagnoses Elasticsearch and OpenSearch cluster health
// and translates allocation explain decisions into plain-English findings.
package doctor

import (
	"fmt"
	"net/url"
	"runtime"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/redact"
)

// Severity classifies diagnostic urgency.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Finding describes a concrete cluster issue and recommended remediation.
type Finding struct {
	Code        string   `json:"code"`
	Severity    Severity `json:"severity"`
	Title       string   `json:"title"`
	Explanation string   `json:"explanation"`
	Fix         string   `json:"fix,omitempty"`
	Indices     []string `json:"indices,omitempty"`
	Nodes       []string `json:"nodes,omitempty"`
	ShardCount  int      `json:"shard_count,omitempty"`
	RawDecider  string   `json:"raw_decider,omitempty"`
}

// SafeIndexTarget escapes and shell-quotes index names containing shell metacharacters
// before interpolating them into recommended CLI commands.
func SafeIndexTarget(target string) (pathSeg string, quoted bool) {
	clean := redact.SanitizeInline(target)
	if clean == "" || clean == "<index>" {
		return "<index>", false
	}
	if isPlainIndexList(clean) {
		return clean, false
	}
	parts := strings.Split(clean, ",")
	for i, p := range parts {
		parts[i] = url.PathEscape(strings.TrimSpace(p))
	}
	return strings.Join(parts, ","), true
}

func formatSettingsPutCmd(target, body string) string {
	seg, quote := SafeIndexTarget(target)
	if quote {
		return fmt.Sprintf("es9s req PUT %s --allow-write -d '%s'", formatCLIArg("/"+seg+"/_settings"), body)
	}
	return fmt.Sprintf("es9s req PUT /%s/_settings --allow-write -d '%s'", seg, body)
}

func formatCLIArg(arg string) string {
	return formatCLIArgForOS(arg, runtime.GOOS)
}

func formatCLIArgForOS(arg, goos string) string {
	clean := redact.SanitizeInline(arg)
	if isPlainIndexList(clean) {
		return clean
	}
	if goos == "windows" {
		return "'" + strings.ReplaceAll(clean, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(clean, "'", `'\''`) + "'"
}

func formatInspectSettingsCmd(index string) string {
	clean := strings.TrimSpace(redact.SanitizeInline(index))
	safeIdx := formatCLIArg(clean)
	if strings.HasPrefix(clean, "-") {
		return fmt.Sprintf("es9s inspect --settings -- %s", safeIdx)
	}
	return fmt.Sprintf("es9s inspect %s --settings", safeIdx)
}

func formatAliasesCmd(alias string) string {
	clean := strings.TrimSpace(redact.SanitizeInline(alias))
	safeAlias := formatCLIArg(clean)
	if strings.HasPrefix(clean, "-") {
		return fmt.Sprintf("es9s aliases -- %s", safeAlias)
	}
	return fmt.Sprintf("es9s aliases %s", safeAlias)
}

func formatFlagArg(flag, val string) string {
	clean := strings.TrimSpace(redact.SanitizeInline(val))
	safeVal := formatCLIArg(clean)
	if strings.HasPrefix(clean, "-") {
		return fmt.Sprintf("%s=%s", flag, safeVal)
	}
	return fmt.Sprintf("%s %s", flag, safeVal)
}

func isPlainIndexList(s string) bool {
	if s == "" || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ',' && i+1 < len(s) && s[i+1] == '-' {
			return false
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == ',' {
			continue
		}
		return false
	}
	return true
}

// TranslateExplain converts a raw `_cluster/allocation/explain` payload into a Finding.
func TranslateExplain(exp *client.AllocationExplain, dataNodes int, shardCount int, indices []string) Finding {
	if exp == nil {
		return Finding{}
	}
	if len(indices) == 0 && exp.Index != "" {
		indices = []string{exp.Index}
	}
	if shardCount <= 0 {
		shardCount = 1
	}

	curState := strings.TrimSpace(exp.CurrentState)
	if curState != "" && !strings.EqualFold(curState, "unassigned") {
		return Finding{
			Code:        "SHARD_ASSIGNED",
			Severity:    SeverityInfo,
			Title:       fmt.Sprintf("Shard is currently %s", strings.ToLower(curState)),
			Explanation: firstSentence(exp.AllocateExplanation, "Shard is allocated and active."),
			Indices:     indices,
			ShardCount:  shardCount,
		}
	}

	targetIndex := exp.Index
	if len(indices) > 1 {
		targetIndex = strings.Join(indices, ",")
	}
	if targetIndex == "" {
		targetIndex = "<index>"
	}

	effectiveNodes := dataNodes
	if effectiveNodes <= 0 {
		effectiveNodes = max(1, len(exp.NodeAllocationDecisions))
	}

	decider, deciderExpl, deniedNodes := pickPrimaryDecider(exp)
	lowerDecider := strings.ToLower(decider)
	lowerExpl := strings.ToLower(exp.AllocateExplanation + " " + deciderExpl)
	sameShardOnlyNodes, allOthersTierOrFilter := countTieredSameShardNodes(exp)

	reason := ""
	details := ""
	if exp.UnassignedInfo != nil {
		reason = strings.ToUpper(strings.TrimSpace(exp.UnassignedInfo.Reason))
		details = strings.TrimSpace(exp.UnassignedInfo.Details)
	}

	if reason == "NODE_LEFT" && strings.Contains(lowerExpl, "delay") {
		return Finding{
			Code:        "DELAYED_NODE_LEFT",
			Severity:    SeverityWarning,
			Title:       "Shard allocation delayed after a node left",
			Explanation: "Replicas are waiting out index.unassigned.node_left.delayed_timeout before re-allocating elsewhere.",
			Fix:         "Wait for the node to rejoin, or lower delay: " + formatSettingsPutCmd(targetIndex, `{"index":{"unassigned":{"node_left":{"delayed_timeout":"0"}}}}`),
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}
	}

	if !exp.Primary && sameShardOnlyNodes >= 1 && allOthersTierOrFilter {
		return buildReplicaCapacityFinding(targetIndex, dataNodes, effectiveNodes, sameShardOnlyNodes, shardCount, indices, deniedNodes, "same_shard")
	}

	switch lowerDecider {
	case "same_shard":
		return buildReplicaCapacityFinding(targetIndex, dataNodes, effectiveNodes, sameShardOnlyNodes, shardCount, indices, deniedNodes, decider)

	case "disk_threshold":
		sev := SeverityWarning
		if exp.Primary || strings.Contains(lowerExpl, "flood") || strings.Contains(lowerExpl, "high disk") {
			sev = SeverityCritical
		}
		return Finding{
			Code:        "DISK_WATERMARK_ALLOCATION",
			Severity:    sev,
			Title:       "Shard blocked by disk watermark threshold",
			Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "Target data nodes exceeded disk watermark thresholds."),
			Fix:         "Free disk space on affected nodes or delete old indices; if flood-stage triggered read_only_allow_delete, clear the block after freeing space.",
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}

	case "enable":
		sev := SeverityWarning
		if exp.Primary {
			sev = SeverityCritical
		}
		return Finding{
			Code:        "ALLOCATION_DISABLED",
			Severity:    sev,
			Title:       "Shard allocation is disabled by cluster or index settings",
			Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "Shard allocation is disabled via cluster.routing.allocation.enable or index.routing.allocation.enable."),
			Fix:         allocationDisabledFix(lowerExpl, targetIndex),
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}

	case "max_retry":
		sev := SeverityWarning
		if exp.Primary {
			sev = SeverityCritical
		}
		expl := "Shard exceeded index.allocation.max_retries after repeated allocation failures."
		if details != "" {
			expl += " Last failure: " + details
		}
		return Finding{
			Code:        "MAX_ALLOCATION_RETRIES",
			Severity:    sev,
			Title:       "Shard stopped allocating after max retries",
			Explanation: expl,
			Fix:         "Inspect node logs for the underlying shard failure, then retry allocation: es9s req POST '/_cluster/reroute?retry_failed=true' --allow-write",
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}

	case "data_tier", "filter", "awareness":
		sev := SeverityWarning
		if exp.Primary {
			sev = SeverityCritical
		}
		idxArg := "<index>"
		if len(indices) > 0 && indices[0] != "" {
			idxArg = indices[0]
		}
		return Finding{
			Code:        "ROUTING_OR_TIER_MISMATCH",
			Severity:    sev,
			Title:       "Shard routing, tier, or awareness filter mismatch",
			Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "No online data node satisfies the index routing or tier preferences."),
			Fix:         routingMismatchFix(idxArg, lowerDecider, deciderExpl),
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}

	case "node_version":
		sev := SeverityWarning
		if exp.Primary {
			sev = SeverityCritical
		}
		return Finding{
			Code:        "NODE_VERSION_MISMATCH",
			Severity:    sev,
			Title:       "Shard version incompatible with available nodes",
			Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "Shard was created by a newer node version than the candidate nodes."),
			Fix:         "Upgrade remaining nodes or bring back a node running the newer search version.",
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}

	case "shards_limit":
		sev := SeverityWarning
		if exp.Primary {
			sev = SeverityCritical
		}
		return Finding{
			Code:        "MAX_SHARDS_PER_NODE",
			Severity:    sev,
			Title:       "Node shard limit reached",
			Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "Nodes have reached cluster.max_shards_per_node or index shard limits."),
			Fix:         "Delete unused indices, consolidate tiny indices, or add data nodes.",
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  decider,
		}
	}

	sev := SeverityWarning
	if exp.Primary {
		sev = SeverityCritical
	}
	idxArg := "<index>"
	if len(indices) > 0 && indices[0] != "" {
		idxArg = indices[0]
	}
	return Finding{
		Code:        "ALLOCATION_BLOCKED",
		Severity:    sev,
		Title:       "Unassigned shard could not be allocated",
		Explanation: firstSentence(deciderExpl, exp.AllocateExplanation, "Cluster allocation deciders prevented shard placement."),
		Fix:         fmt.Sprintf("Run detailed explain: es9s explain %s --json", formatFlagArg("--index", idxArg)),
		Indices:     indices,
		Nodes:       deniedNodes,
		ShardCount:  shardCount,
		RawDecider:  decider,
	}
}

var deciderPriority = map[string]int{
	"disk_threshold": 100,
	"enable":         98,
	"max_retry":      95,
	"node_version":   90,
	"data_tier":      85,
	"filter":         80,
	"awareness":      75,
	"shards_limit":   70,
	"same_shard":     5,
}

func pickPrimaryDecider(exp *client.AllocationExplain) (decider string, expl string, nodes []string) {
	bestPriority := -1
	nodeSet := map[string]bool{}

	for _, nd := range exp.NodeAllocationDecisions {
		if strings.EqualFold(nd.NodeDecision, "no") || strings.EqualFold(nd.NodeDecision, "throttled") {
			if nd.NodeName != "" {
				nodeSet[nd.NodeName] = true
			}
		}
		for _, d := range nd.Deciders {
			dec := strings.ToUpper(strings.TrimSpace(d.Decision))
			if dec != "NO" && dec != "THROTTLED" {
				continue
			}
			p := deciderPriority[strings.ToLower(strings.TrimSpace(d.Decider))]
			if p == 0 {
				p = 10
			}
			if p > bestPriority {
				bestPriority = p
				decider = d.Decider
				expl = d.Explanation
			}
		}
	}

	nodes = make([]string, 0, len(nodeSet))
	for n := range nodeSet {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	return decider, expl, nodes
}

func firstSentence(parts ...string) string {
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s != "" {
			return s
		}
	}
	return ""
}

func buildReplicaCapacityFinding(
	targetIndex string,
	dataNodes, effectiveNodes, sameShardOnlyNodes, shardCount int,
	indices, deniedNodes []string,
	rawDecider string,
) Finding {
	if dataNodes == 1 || (dataNodes <= 0 && effectiveNodes <= 1) {
		return Finding{
			Code:        "SINGLE_NODE_REPLICA",
			Severity:    SeverityWarning,
			Title:       "Replica shards unassigned on single-node cluster",
			Explanation: "Primary and replica copies of the same shard cannot live on the same data node (cluster has 1 data node).",
			Fix:         formatSingleNodeReplicaFix(indices, targetIndex, false),
			Indices:     indices,
			Nodes:       deniedNodes,
			ShardCount:  shardCount,
			RawDecider:  rawDecider,
		}
	}

	eligibleNodes := effectiveNodes
	if sameShardOnlyNodes >= 1 && sameShardOnlyNodes < eligibleNodes {
		eligibleNodes = sameShardOnlyNodes
	}
	maxReplicas := max(0, eligibleNodes-1)

	expl := fmt.Sprintf("Cluster has %d data nodes, which is not enough to hold all replica copies without co-locating with an existing shard copy.", effectiveNodes)
	if eligibleNodes < effectiveNodes {
		expl = fmt.Sprintf("Only %d of %d data node(s) satisfy the index tier, routing, or awareness constraints and already hold copies of this shard.", eligibleNodes, effectiveNodes)
	}
	maxRepStr := fmt.Sprintf("%d", maxReplicas)
	body := fmt.Sprintf(`{"index":{"number_of_replicas":%d}}`, maxReplicas)
	return Finding{
		Code:        "EXCESS_REPLICAS",
		Severity:    SeverityWarning,
		Title:       "Replica count exceeds available data nodes",
		Explanation: expl,
		Fix:         formatExcessReplicasFix(indices, targetIndex, maxRepStr, body),
		Indices:     indices,
		Nodes:       deniedNodes,
		ShardCount:  shardCount,
		RawDecider:  rawDecider,
	}
}

func partitionSystemIndices(indices []string) ([]string, []string) {
	userIndices := make([]string, 0, len(indices))
	systemIndices := make([]string, 0, len(indices))
	for _, idx := range indices {
		trimmed := strings.TrimSpace(idx)
		if trimmed == "" {
			continue
		}
		if client.IsSystemIndex(trimmed) {
			systemIndices = append(systemIndices, trimmed)
		} else {
			userIndices = append(userIndices, trimmed)
		}
	}
	return userIndices, systemIndices
}

func formatSystemIndicesExclusionNote(sysIndices []string) string {
	if len(sysIndices) == 0 {
		return ""
	}
	if len(sysIndices) <= 3 {
		return fmt.Sprintf(" (excluding .system index(es): %s)", strings.Join(sysIndices, ", "))
	}
	return fmt.Sprintf(" (excluding %d .system indices: %s, ...)", len(sysIndices), strings.Join(sysIndices[:3], ", "))
}

func formatSingleNodeReplicaFix(indices []string, singleTargetFallback string, merged bool) string {
	const body = `{"index":{"number_of_replicas":0}}`
	userIdx, sysIdx := partitionSystemIndices(indices)
	switch {
	case len(userIdx) > 0 && len(sysIdx) > 0:
		return "Set replicas to 0 on affected user indices" + formatSystemIndicesExclusionNote(sysIdx) + ": " + formatCappedSettingsPutCmd(userIdx, body)
	case len(userIdx) == 0 && len(sysIdx) > 0:
		return "Affected .system index(es) only (may be plugin-protected); if mutable, set replicas to 0: " + formatCappedSettingsPutCmd(sysIdx, body)
	case merged || len(userIdx) > 1:
		return "Set replicas to 0 on affected indices: " + formatCappedSettingsPutCmd(userIdx, body)
	default:
		target := singleTargetFallback
		if len(userIdx) == 1 {
			target = userIdx[0]
		}
		return "Set replicas to 0 for single-node clusters: " + formatSettingsPutCmd(target, body)
	}
}

func formatExcessReplicasFix(indices []string, singleTargetFallback string, maxReplicasStr string, body string) string {
	userIdx, sysIdx := partitionSystemIndices(indices)
	switch {
	case len(userIdx) > 0 && len(sysIdx) > 0:
		return fmt.Sprintf("Add eligible data nodes or reduce number_of_replicas to %s on user indices%s: %s",
			maxReplicasStr, formatSystemIndicesExclusionNote(sysIdx), formatCappedSettingsPutCmd(userIdx, body))
	case len(userIdx) == 0 && len(sysIdx) > 0:
		return fmt.Sprintf("Affected .system index(es) only (may be plugin-protected); add eligible data nodes or if mutable reduce number_of_replicas to %s: %s",
			maxReplicasStr, formatCappedSettingsPutCmd(sysIdx, body))
	case len(userIdx) > 1:
		return fmt.Sprintf("Add eligible data nodes or reduce number_of_replicas to %s: %s",
			maxReplicasStr, formatCappedSettingsPutCmd(userIdx, body))
	default:
		target := singleTargetFallback
		if len(userIdx) == 1 {
			target = userIdx[0]
		}
		return fmt.Sprintf("Add eligible data nodes or reduce number_of_replicas to %s: %s",
			maxReplicasStr, formatSettingsPutCmd(target, body))
	}
}

func countTieredSameShardNodes(exp *client.AllocationExplain) (sameShardOnlyNodes int, allOthersTierOrFilter bool) {
	if exp == nil || len(exp.NodeAllocationDecisions) == 0 {
		return 0, false
	}
	otherTierFilterNodes := 0
	for _, nd := range exp.NodeAllocationDecisions {
		hasSameShard := false
		hasTierOrFilter := false
		for _, d := range nd.Deciders {
			dec := strings.ToUpper(strings.TrimSpace(d.Decision))
			if dec == "THROTTLED" {
				return 0, false
			}
			if dec != "NO" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(d.Decider)) {
			case "same_shard":
				hasSameShard = true
			case "data_tier", "filter", "awareness":
				hasTierOrFilter = true
			default:
				return 0, false
			}
		}
		if !hasSameShard && !hasTierOrFilter {
			return 0, false
		}
		if hasSameShard && !hasTierOrFilter {
			sameShardOnlyNodes++
		} else {
			otherTierFilterNodes++
		}
	}
	return sameShardOnlyNodes, sameShardOnlyNodes >= 1 && otherTierFilterNodes >= 1
}

func allocationDisabledFix(lowerExpl, targetIndex string) string {
	if strings.Contains(lowerExpl, "index.routing.allocation.enable") {
		return "Re-enable index shard allocation: " + formatSettingsPutCmd(targetIndex, `{"index":{"routing":{"allocation":{"enable":null}}}}`)
	}
	return `Re-enable shard allocation: es9s req PUT /_cluster/settings --allow-write -d '{"persistent":{"cluster.routing.allocation.enable":null},"transient":{"cluster.routing.allocation.enable":null}}'`
}

func routingMismatchFix(index, lowerDecider, expl string) string {
	inspectCmd := formatInspectSettingsCmd(index)
	if op, attr, ok := parseRoutingAllocationFilter(expl); ok {
		if strings.EqualFold(attr, "_tier_preference") {
			return fmt.Sprintf("Verify target data-tier nodes are online ('es9s nodes') and inspect tier preference (%s) before modifying routing settings.", inspectCmd)
		}
		if op == "exclude" {
			return fmt.Sprintf("Verify non-excluded data nodes are online ('es9s nodes'), inspect node attrs (es9s req GET /_cat/nodeattrs), and review exclusions (%s) before modifying routing filters.", inspectCmd)
		}
		body := fmt.Sprintf(`{"index":{"routing":{"allocation":{"%s":{"%s":null}}}}}`, op, attr)
		return "Check node attrs (es9s req GET /_cat/nodeattrs) or clear filter: " + formatSettingsPutCmd(index, body)
	}
	if lowerDecider == "filter" || lowerDecider == "awareness" {
		return fmt.Sprintf("Inspect index routing settings (%s) and node attrs (es9s req GET /_cat/nodeattrs).", inspectCmd)
	}
	return fmt.Sprintf("Inspect index tier/routing settings: %s", inspectCmd)
}

func parseRoutingAllocationFilter(expl string) (op string, attr string, ok bool) {
	lower := strings.ToLower(expl)
	const prefix = "index.routing.allocation."
	idx := strings.Index(lower, prefix)
	if idx < 0 {
		return "", "", false
	}
	rest := lower[idx+len(prefix):]
	for _, cand := range []string{"require", "include", "exclude"} {
		if strings.HasPrefix(rest, cand) {
			op = cand
			break
		}
	}
	if op == "" {
		return "", "", false
	}
	fIdx := strings.Index(lower, "filters [")
	if fIdx < 0 {
		return "", "", false
	}
	inner := expl[fIdx+len("filters ["):]
	end := strings.IndexByte(inner, ']')
	if end <= 0 {
		return "", "", false
	}
	inner = strings.TrimSpace(inner[:end])
	sep := strings.IndexAny(inner, ":=")
	if sep <= 0 {
		return "", "", false
	}
	attr = strings.TrimSpace(inner[:sep])
	if !isSafeRoutingKey(attr) {
		return "", "", false
	}
	return op, attr, true
}

func isSafeRoutingKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}
