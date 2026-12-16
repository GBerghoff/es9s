package doctor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

const maxExplainGroups = 5

// ClusterSummary aggregates high-level cluster capacity and shard state.
type ClusterSummary struct {
	Nodes               int     `json:"nodes"`
	DataNodes           int     `json:"data_nodes"`
	ActivePrimaryShards int     `json:"active_primary_shards"`
	ActiveShards        int     `json:"active_shards"`
	RelocatingShards    int     `json:"relocating_shards"`
	InitializingShards  int     `json:"initializing_shards"`
	UnassignedShards    int     `json:"unassigned_shards"`
	DelayedShards       int     `json:"delayed_shards"`
	PendingTasks        int     `json:"pending_tasks"`
	MaxHeapPercent      float64 `json:"max_heap_percent"`
	MaxDiskUsedPercent  float64 `json:"max_disk_used_percent"`
}

// Report is the structured diagnostic output returned by Diagnose.
type Report struct {
	ClusterName string         `json:"cluster_name"`
	Flavor      client.Flavor  `json:"flavor"`
	Version     string         `json:"version"`
	Status      string         `json:"status"`
	ExitCode    int            `json:"exit_code"`
	Summary     ClusterSummary `json:"summary"`
	Findings    []Finding      `json:"findings"`
	Warnings    []string       `json:"warnings,omitempty"`
}

type unassignedGroup struct {
	Index       string
	Primary     bool
	Reason      string
	SampleShard int
	Count       int
}

// Diagnose inspects cluster health, node resources, and unassigned shards to produce a Report.
func Diagnose(ctx context.Context, c *client.Client) (*Report, error) {
	info, err := c.Info(ctx)
	if err != nil {
		return nil, err
	}
	health, err := c.Health(ctx)
	if err != nil {
		return nil, err
	}

	clusterName := health.ClusterName
	if clusterName == "" {
		clusterName = info.ClusterName
	}

	rep := &Report{
		ClusterName: clusterName,
		Flavor:      info.Flavor,
		Version:     info.Version,
		Status:      health.Status,
		Summary: ClusterSummary{
			Nodes:               health.NumberOfNodes,
			DataNodes:           health.NumberOfDataNodes,
			ActivePrimaryShards: health.ActivePrimaryShards,
			ActiveShards:        health.ActiveShards,
			RelocatingShards:    health.RelocatingShards,
			InitializingShards:  health.InitializingShards,
			UnassignedShards:    health.UnassignedShards,
			DelayedShards:       health.DelayedUnassignedShards,
			PendingTasks:        health.NumberOfPendingTasks,
		},
		Findings: []Finding{},
	}

	nodes, nerr := c.CatNodes(ctx)
	if nerr != nil {
		if exitcode.CodeOf(nerr) == exitcode.Connection {
			return nil, nerr
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query _cat/nodes: %v", nerr))
	} else {
		rep.Findings = append(rep.Findings, checkNodeResources(nodes, &rep.Summary)...)
	}

	shards, serr := c.CatShards(ctx, "")
	if serr != nil {
		if exitcode.CodeOf(serr) == exitcode.Connection {
			return nil, serr
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query _cat/shards: %v", serr))
	}

	groups := groupUnassignedShards(shards)
	if len(groups) > 0 {
		explainFindings := make([]Finding, 0, len(groups))
		limit := min(len(groups), maxExplainGroups)
		for i := 0; i < limit; i++ {
			g := groups[i]
			exp, eerr := c.AllocationExplain(ctx, &client.ExplainRequest{
				Index:   g.Index,
				Shard:   g.SampleShard,
				Primary: g.Primary,
			})
			if eerr != nil {
				if errors.Is(eerr, client.ErrNoUnassignedShards) {
					continue
				}
				if exitcode.CodeOf(eerr) == exitcode.Connection {
					return nil, eerr
				}
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("allocation explain failed for %s[%d]: %v", g.Index, g.SampleShard, eerr))
				continue
			}
			explainFindings = append(explainFindings, TranslateExplain(exp, health.NumberOfDataNodes, g.Count, []string{g.Index}))
		}
		if len(groups) > maxExplainGroups {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("inspected first %d of %d unassigned shard groups; run 'es9s explain --index <name>' for others", maxExplainGroups, len(groups)))
		}
		rep.Findings = append(rep.Findings, mergeFindings(explainFindings)...)
	} else if health.UnassignedShards > 0 {
		exp, eerr := c.AllocationExplain(ctx, nil)
		if eerr == nil && exp != nil {
			rep.Findings = append(rep.Findings, TranslateExplain(exp, health.NumberOfDataNodes, health.UnassignedShards, []string{exp.Index}))
		} else if eerr != nil && !errors.Is(eerr, client.ErrNoUnassignedShards) {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("allocation explain unavailable: %v", eerr))
		}
	}

	if rep.Status == "red" && !hasSeverity(rep.Findings, SeverityCritical) {
		rep.Findings = append(rep.Findings, Finding{
			Code:        "CLUSTER_RED_UNASSIGNED_PRIMARIES",
			Severity:    SeverityCritical,
			Title:       "Cluster is RED due to unavailable primary shards",
			Explanation: fmt.Sprintf("Cluster reports %d unassigned shard(s), %d initializing shard(s).", health.UnassignedShards, health.InitializingShards),
			Fix:         "Run 'es9s shards --unassigned' and 'es9s explain' to locate missing primary shards.",
			ShardCount:  health.UnassignedShards,
		})
	} else if rep.Status == "yellow" && len(rep.Findings) == 0 {
		rep.Findings = append(rep.Findings, Finding{
			Code:        "CLUSTER_YELLOW_RECOVERING",
			Severity:    SeverityWarning,
			Title:       "Cluster is YELLOW",
			Explanation: fmt.Sprintf("%d unassigned, %d initializing, %d relocating shards.", health.UnassignedShards, health.InitializingShards, health.RelocatingShards),
			Fix:         "Inspect active shard states with 'es9s shards'.",
			ShardCount:  health.UnassignedShards + health.InitializingShards,
		})
	}

	rep.ExitCode = computeExitCode(rep)
	return rep, nil
}

func checkNodeResources(nodes []client.NodeInfo, summary *ClusterSummary) []Finding {
	var floodNodes, highNodes, lowNodes []string
	var critHeapNodes, highHeapNodes []string

	for _, n := range nodes {
		if n.HeapPercent > summary.MaxHeapPercent {
			summary.MaxHeapPercent = n.HeapPercent
		}
		if n.DiskUsedPercent > summary.MaxDiskUsedPercent {
			summary.MaxDiskUsedPercent = n.DiskUsedPercent
		}

		switch {
		case n.DiskUsedPercent >= 95:
			floodNodes = append(floodNodes, n.Name)
		case n.DiskUsedPercent >= 90:
			highNodes = append(highNodes, n.Name)
		case n.DiskUsedPercent >= 85:
			lowNodes = append(lowNodes, n.Name)
		}

		switch {
		case n.HeapPercent >= 92:
			critHeapNodes = append(critHeapNodes, n.Name)
		case n.HeapPercent >= 85:
			highHeapNodes = append(highHeapNodes, n.Name)
		}
	}

	var out []Finding
	if len(floodNodes) > 0 {
		sort.Strings(floodNodes)
		out = append(out, Finding{
			Code:        "DISK_FLOOD_WATERMARK",
			Severity:    SeverityCritical,
			Title:       "Node disk usage exceeded 95% flood-stage watermark",
			Explanation: fmt.Sprintf("Nodes (%s) are >= 95%% disk used (max %.1f%%). Indices may be locked read-only (read_only_allow_delete).", strings.Join(floodNodes, ", "), summary.MaxDiskUsedPercent),
			Fix:         "Free disk space on the affected nodes, then clear the read-only block: es9s req PUT /_all/_settings --allow-write -d '{\"index.blocks.read_only_allow_delete\":null}'",
			Nodes:       floodNodes,
		})
	}
	if len(highNodes) > 0 {
		sort.Strings(highNodes)
		out = append(out, Finding{
			Code:        "DISK_HIGH_WATERMARK",
			Severity:    SeverityCritical,
			Title:       "Node disk usage exceeded 90% high watermark",
			Explanation: fmt.Sprintf("Nodes (%s) are >= 90%% disk used (max %.1f%%). Cluster will attempt to relocate shards off these nodes.", strings.Join(highNodes, ", "), summary.MaxDiskUsedPercent),
			Fix:         "Free disk space, delete stale indices, or expand storage on affected nodes.",
			Nodes:       highNodes,
		})
	}
	if len(lowNodes) > 0 {
		sort.Strings(lowNodes)
		out = append(out, Finding{
			Code:        "DISK_LOW_WATERMARK",
			Severity:    SeverityWarning,
			Title:       "Node disk usage exceeded 85% low watermark",
			Explanation: fmt.Sprintf("Nodes (%s) are >= 85%% disk used (max %.1f%%). New shards will not be allocated to these nodes.", strings.Join(lowNodes, ", "), summary.MaxDiskUsedPercent),
			Fix:         "Free disk space or prune old indices before adding new shards.",
			Nodes:       lowNodes,
		})
	}
	if len(critHeapNodes) > 0 {
		sort.Strings(critHeapNodes)
		out = append(out, Finding{
			Code:        "JVM_HEAP_CRITICAL",
			Severity:    SeverityCritical,
			Title:       "Node JVM heap usage is critically high (>= 92%)",
			Explanation: fmt.Sprintf("Nodes (%s) reached %.0f%% JVM heap. Risk of long GC pauses, circuit breaker errors, or OOM.", strings.Join(critHeapNodes, ", "), summary.MaxHeapPercent),
			Fix:         "Check heavy aggregations, fielddata cache usage, or oversized shard counts per node.",
			Nodes:       critHeapNodes,
		})
	}
	if len(highHeapNodes) > 0 {
		sort.Strings(highHeapNodes)
		out = append(out, Finding{
			Code:        "JVM_HEAP_HIGH",
			Severity:    SeverityWarning,
			Title:       "Node JVM heap usage is elevated (>= 85%)",
			Explanation: fmt.Sprintf("Nodes (%s) reached %.0f%% JVM heap, leaving narrow headroom before GC throttling.", strings.Join(highHeapNodes, ", "), summary.MaxHeapPercent),
			Fix:         "Inspect running search tasks ('es9s req GET /_tasks?detailed=true') and shard counts.",
			Nodes:       highHeapNodes,
		})
	}
	return out
}

func groupUnassignedShards(shards []client.ShardInfo) []unassignedGroup {
	type key struct {
		index   string
		primary bool
		reason  string
	}
	idxMap := make(map[key]*unassignedGroup)
	for _, s := range shards {
		if s.State != "UNASSIGNED" {
			continue
		}
		k := key{index: s.Index, primary: s.Primary, reason: s.UnassignedReason}
		g, ok := idxMap[k]
		if !ok {
			idxMap[k] = &unassignedGroup{
				Index:       s.Index,
				Primary:     s.Primary,
				Reason:      s.UnassignedReason,
				SampleShard: s.Shard,
				Count:       1,
			}
		} else {
			g.Count++
			if s.Shard < g.SampleShard {
				g.SampleShard = s.Shard
			}
		}
	}

	out := make([]unassignedGroup, 0, len(idxMap))
	for _, g := range idxMap {
		out = append(out, *g)
	}
	// Prioritize primary shards first, then highest count, then index name.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Primary != out[j].Primary {
			return out[i].Primary
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Index < out[j].Index
	})
	return out
}

func mergeFindings(findings []Finding) []Finding {
	if len(findings) <= 1 {
		return findings
	}
	type key struct {
		code string
		sev  Severity
	}
	order := make([]key, 0, len(findings))
	grouped := make(map[key]Finding, len(findings))

	for _, f := range findings {
		k := key{code: f.Code, sev: f.Severity}
		existing, ok := grouped[k]
		if !ok {
			order = append(order, k)
			grouped[k] = f
			continue
		}
		existing.ShardCount += f.ShardCount
		existing.Indices = uniqueSorted(append(existing.Indices, f.Indices...))
		existing.Nodes = uniqueSorted(append(existing.Nodes, f.Nodes...))
		if len(existing.Indices) > 1 && existing.Code == "SINGLE_NODE_REPLICA" {
			existing.Fix = fmt.Sprintf("Set replicas to 0 on affected indices: es9s req PUT /%s/_settings --allow-write -d '{\"index\":{\"number_of_replicas\":0}}'", strings.Join(existing.Indices, ","))
		}
		grouped[k] = existing
	}

	out := make([]Finding, 0, len(order))
	for _, k := range order {
		out = append(out, grouped[k])
	}
	return out
}

func uniqueSorted(items []string) []string {
	set := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" || set[item] {
			continue
		}
		set[item] = true
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}

func hasSeverity(findings []Finding, sev Severity) bool {
	for _, f := range findings {
		if f.Severity == sev {
			return true
		}
	}
	return false
}

func computeExitCode(rep *Report) int {
	if rep.Status == "red" || hasSeverity(rep.Findings, SeverityCritical) {
		return exitcode.Critical
	}
	if rep.Status == "yellow" || hasSeverity(rep.Findings, SeverityWarning) || len(rep.Warnings) > 0 {
		return exitcode.Warning
	}
	return exitcode.OK
}
