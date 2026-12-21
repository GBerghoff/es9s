package doctor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

const (
	maxExplainGroups           = 5
	minGreenHighDiskAvailBytes = int64(200) << 30
	compressedOOPsMinBytes     = int64(32) << 30
	compressedOOPsMaxBytes     = int64(48) << 30
	overshardingMinPrimaries   = 20
	overshardingMaxAvgBytes    = int64(10) << 20
	overshardingMaxTotalBytes  = int64(200) << 20
	pendingTasksWarnCount      = 10
	pendingTasksCritCount      = 50
	pendingTasksWarnWaitMs     = int64(5000)
	pendingTasksCritWaitMs     = int64(30000)
)

// Snapshot holds pre-fetched cluster telemetry passed to DiagnoseSnapshot.
type Snapshot struct {
	Info                        *client.ClusterInfo
	Health                      *client.ClusterHealth
	Nodes                       []client.NodeInfo
	NodesErr                    error
	Shards                      []client.ShardInfo
	ShardsErr                   error
	LifecycleErrors             []client.LifecycleError
	Breakers                    []client.CircuitBreakerStat
	Operational                 *client.IndexOperationalSnapshot
	NodeHeapMaxBytes            map[string]int64
	NodeGCPressure              map[string]bool
	TaskMaxWaitingInQueueMillis int64
}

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
	ClusterName    string         `json:"cluster_name"`
	Flavor         client.Flavor  `json:"flavor"`
	Version        string         `json:"version"`
	Status         string         `json:"status"`
	ExitCode       int            `json:"exit_code"`
	Summary        ClusterSummary `json:"summary"`
	Findings       []Finding      `json:"findings"`
	Warnings       []string       `json:"warnings,omitempty"`
	benignWarnings int
}

type unassignedGroup struct {
	Index       string
	Primary     bool
	Reason      string
	SampleShard int
	Count       int
}

func shouldFetchDoctorShards(health *client.ClusterHealth) bool {
	if health == nil {
		return false
	}
	return health.UnassignedShards > 0 ||
		strings.EqualFold(strings.TrimSpace(health.Status), "red")
}

func isServerlessUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, marker := range []string{"(HTTP 404)", "(HTTP 405)", "(HTTP 410)", "(HTTP 501)"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// Diagnose inspects cluster health, node resources, and unassigned shards to produce a Report.
func Diagnose(ctx context.Context, c *client.Client) (*Report, error) {
	if c == nil {
		return nil, errors.New("cluster client is nil")
	}

	var (
		info          *client.ClusterInfo
		infoErr       error
		resolvedFlv   client.Flavor
		skipDependent bool
		health        *client.ClusterHealth
		healthErr     error
		nodes         []client.NodeInfo
		nodesErr      error
		lifecycleErrs []client.LifecycleError
		lcErr         error
		breakers      []client.CircuitBreakerStat
		breakersErr   error
		operational   *client.IndexOperationalSnapshot
		opErr         error
		wg            sync.WaitGroup
	)
	infoDone := make(chan struct{})
	wg.Add(6)
	go func() {
		defer wg.Done()
		defer close(infoDone)
		info, infoErr = c.Info(ctx)
		if infoErr != nil {
			if client.IsHTTPForbidden(infoErr) || isServerlessUnsupportedErr(infoErr) {
				info = &client.ClusterInfo{Flavor: client.FlavorUnknown}
				infoErr = nil
			} else {
				skipDependent = true
				return
			}
		}
		if info != nil && info.Flavor != "" {
			resolvedFlv = info.Flavor
		} else {
			resolvedFlv = client.FlavorUnknown
		}
	}()
	go func() {
		defer wg.Done()
		health, healthErr = c.Health(ctx)
	}()
	go func() {
		defer wg.Done()
		nodes, nodesErr = c.CatNodes(ctx)
	}()
	go func() {
		defer wg.Done()
		breakers, breakersErr = c.NodeBreakers(ctx)
	}()
	go func() {
		defer wg.Done()
		<-infoDone
		if skipDependent {
			return
		}
		lifecycleErrs, lcErr = c.LifecycleErrorsForFlavor(ctx, resolvedFlv)
	}()
	go func() {
		defer wg.Done()
		<-infoDone
		if skipDependent {
			return
		}
		operational, opErr = c.IndexOperationalStates(ctx, resolvedFlv)
	}()
	wg.Wait()

	if infoErr != nil {
		return nil, infoErr
	}
	if healthErr != nil {
		return nil, healthErr
	}
	if nodesErr != nil && exitcode.CodeOf(nodesErr) == exitcode.Connection {
		return nil, nodesErr
	}
	if lcErr != nil && exitcode.CodeOf(lcErr) == exitcode.Connection {
		return nil, lcErr
	}
	if breakersErr != nil && exitcode.CodeOf(breakersErr) == exitcode.Connection {
		return nil, breakersErr
	}
	if opErr != nil && exitcode.CodeOf(opErr) == exitcode.Connection {
		return nil, opErr
	}

	var (
		shards    []client.ShardInfo
		shardsErr error
	)
	if shouldFetchDoctorShards(health) {
		shards, shardsErr = c.CatShardsRouting(ctx, "")
		if shardsErr != nil && exitcode.CodeOf(shardsErr) == exitcode.Connection {
			return nil, shardsErr
		}
	}

	rep, err := DiagnoseSnapshot(ctx, c, Snapshot{
		Info:            info,
		Health:          health,
		Nodes:           nodes,
		NodesErr:        nodesErr,
		Shards:          shards,
		ShardsErr:       shardsErr,
		LifecycleErrors: lifecycleErrs,
		Breakers:        breakers,
		Operational:     operational,
	})
	if err != nil {
		return nil, err
	}
	appendOptionalTelemetryWarnings(rep, lcErr, breakersErr, opErr)
	rep.ExitCode = computeExitCode(rep)
	return rep, nil
}

func appendOptionalTelemetryWarnings(rep *Report, lcErr, breakersErr, opErr error) {
	if !isIgnorableOptionalDiagErr(lcErr) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query index lifecycle state: %v", lcErr))
	}
	if !isIgnorableOptionalDiagErr(breakersErr) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query node circuit breakers: %v", breakersErr))
	}
	if !isIgnorableOptionalDiagErr(opErr) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query index operational state: %v", opErr))
	}
}

// DiagnoseSnapshot builds a diagnostic Report from pre-fetched cluster state.
func DiagnoseSnapshot(ctx context.Context, c *client.Client, snap Snapshot) (*Report, error) {
	if snap.Health == nil {
		return nil, errors.New("cluster health is required")
	}
	info := snap.Info
	if info == nil {
		info = &client.ClusterInfo{Flavor: client.FlavorUnknown}
	}
	flavor := info.Flavor
	if flavor == "" {
		flavor = client.FlavorUnknown
	}

	clusterName := snap.Health.ClusterName
	if clusterName == "" {
		clusterName = info.ClusterName
	}
	status := strings.ToLower(strings.TrimSpace(snap.Health.Status))

	rep := &Report{
		ClusterName: clusterName,
		Flavor:      flavor,
		Version:     info.Version,
		Status:      status,
		Summary: ClusterSummary{
			Nodes:               snap.Health.NumberOfNodes,
			DataNodes:           snap.Health.NumberOfDataNodes,
			ActivePrimaryShards: snap.Health.ActivePrimaryShards,
			ActiveShards:        snap.Health.ActiveShards,
			RelocatingShards:    snap.Health.RelocatingShards,
			InitializingShards:  snap.Health.InitializingShards,
			UnassignedShards:    snap.Health.UnassignedShards,
			DelayedShards:       snap.Health.DelayedUnassignedShards,
			PendingTasks:        snap.Health.NumberOfPendingTasks,
		},
		Findings: []Finding{},
	}

	if snap.NodesErr != nil {
		if exitcode.CodeOf(snap.NodesErr) == exitcode.Connection {
			return nil, snap.NodesErr
		}
		if isServerlessUnsupportedErr(snap.NodesErr) {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("node telemetry unavailable (_cat/nodes unsupported): %v", snap.NodesErr))
			rep.benignWarnings++
		} else {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query _cat/nodes: %v", snap.NodesErr))
			if exitcode.CodeOf(snap.NodesErr) == exitcode.Auth {
				rep.benignWarnings++
			}
		}
	} else {
		rep.Findings = append(rep.Findings, checkNodeResources(snap.Nodes, flavor, status, snap.Breakers, snap.NodeHeapMaxBytes, snap.NodeGCPressure, &rep.Summary)...)
	}

	rep.Findings = append(rep.Findings, checkPendingTasksBacklog(snap.Health, snap.TaskMaxWaitingInQueueMillis)...)
	rep.Findings = append(rep.Findings, checkCircuitBreakers(snap.Breakers)...)
	rep.Findings = append(rep.Findings, checkLifecycleErrors(snap.LifecycleErrors, flavor)...)
	rep.Findings = append(rep.Findings, checkIndexOperationalStates(snap.Operational, status)...)
	rep.Findings = append(rep.Findings, checkShardOversharding(snap.Operational)...)

	if snap.ShardsErr != nil {
		if exitcode.CodeOf(snap.ShardsErr) == exitcode.Connection {
			return nil, snap.ShardsErr
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not query _cat/shards: %v", snap.ShardsErr))
		if exitcode.CodeOf(snap.ShardsErr) == exitcode.Auth {
			rep.benignWarnings++
		}
	}

	if err := explainUnassignedShards(ctx, c, snap.Health, snap.Shards, rep); err != nil {
		return nil, err
	}

	if rep.Status == "red" && !hasSeverity(rep.Findings, SeverityCritical) {
		rep.Findings = append(rep.Findings, Finding{
			Code:        "CLUSTER_RED_UNASSIGNED_PRIMARIES",
			Severity:    SeverityCritical,
			Title:       "Cluster is RED due to unavailable primary shards",
			Explanation: fmt.Sprintf("Cluster reports %d unassigned shard(s), %d initializing shard(s).", snap.Health.UnassignedShards, snap.Health.InitializingShards),
			Fix:         "Run 'es9s shards --unassigned' and 'es9s explain' to locate missing primary shards.",
			ShardCount:  snap.Health.UnassignedShards,
		})
	} else if rep.Status == "yellow" && len(rep.Findings) == 0 {
		rep.Findings = append(rep.Findings, Finding{
			Code:        "CLUSTER_YELLOW_RECOVERING",
			Severity:    SeverityWarning,
			Title:       "Cluster is YELLOW",
			Explanation: fmt.Sprintf("%d unassigned, %d initializing, %d relocating shards.", snap.Health.UnassignedShards, snap.Health.InitializingShards, snap.Health.RelocatingShards),
			Fix:         "Inspect active shard states with 'es9s shards'.",
			ShardCount:  snap.Health.UnassignedShards + snap.Health.InitializingShards,
		})
	}

	rep.ExitCode = computeExitCode(rep)
	return rep, nil
}

type explainSlot struct {
	exp *client.AllocationExplain
	err error
}

func explainUnassignedShards(ctx context.Context, c *client.Client, health *client.ClusterHealth, shards []client.ShardInfo, rep *Report) error {
	if c == nil {
		return nil
	}
	groups := groupUnassignedShards(shards)
	if len(groups) > 0 {
		limit := min(len(groups), maxExplainGroups)
		results := make([]explainSlot, limit)
		var wg sync.WaitGroup
		wg.Add(limit)
		for i := 0; i < limit; i++ {
			go func(idx int, g unassignedGroup) {
				defer wg.Done()
				exp, eerr := c.AllocationExplain(ctx, &client.ExplainRequest{
					Index:   g.Index,
					Shard:   g.SampleShard,
					Primary: g.Primary,
				})
				results[idx] = explainSlot{exp: exp, err: eerr}
			}(i, groups[i])
		}
		wg.Wait()

		explainFindings := make([]Finding, 0, limit)
		for i := 0; i < limit; i++ {
			g := groups[i]
			res := results[i]
			if res.err != nil {
				if errors.Is(res.err, client.ErrNoUnassignedShards) {
					continue
				}
				if exitcode.CodeOf(res.err) == exitcode.Connection {
					return res.err
				}
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("allocation explain failed for %s[%d]: %v", g.Index, g.SampleShard, res.err))
				continue
			}
			if res.exp != nil {
				explainFindings = append(explainFindings, TranslateExplain(res.exp, health.NumberOfDataNodes, g.Count, []string{g.Index}))
			}
		}
		if len(groups) > maxExplainGroups {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("inspected first %d of %d unassigned shard groups; run 'es9s explain --index <name>' for others", maxExplainGroups, len(groups)))
		}
		rep.Findings = append(rep.Findings, mergeFindings(explainFindings)...)
		return nil
	}

	if health.UnassignedShards > 0 {
		exp, eerr := c.AllocationExplain(ctx, nil)
		if eerr == nil && exp != nil {
			rep.Findings = append(rep.Findings, TranslateExplain(exp, health.NumberOfDataNodes, 1, []string{exp.Index}))
		} else if eerr != nil && !errors.Is(eerr, client.ErrNoUnassignedShards) {
			if exitcode.CodeOf(eerr) == exitcode.Connection {
				return eerr
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("allocation explain unavailable: %v", eerr))
			if exitcode.CodeOf(eerr) == exitcode.Auth {
				rep.benignWarnings++
			}
		}
	}
	return nil
}

// IsDataCapableRole reports whether a `/_cat/nodes` role string represents a node that can hold shard data.
// An empty role string defaults to true (missing metadata), while "-" denotes a coordinating-only node.
func IsDataCapableRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return true
	}
	if r == "-" {
		return false
	}
	tokens := strings.FieldsFunc(r, func(c rune) bool {
		return c == ',' || c == ' ' || c == '\t' || c == '/'
	})
	for _, tok := range tokens {
		if ok, isWord := classifyWordNodeRole(tok); isWord {
			if ok {
				return true
			}
			continue
		}
		if strings.ContainsAny(tok, "dhwcfs") {
			return true
		}
	}
	return false
}

func isDataCapableRole(role string) bool {
	return IsDataCapableRole(role)
}

func isDedicatedCacheTierRole(role string, flavor client.Flavor) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" || r == "-" || !IsDataCapableRole(r) {
		return false
	}
	tokens := strings.FieldsFunc(r, func(c rune) bool {
		return c == ',' || c == ' ' || c == '\t' || c == '/'
	})
	sawCacheRole := false
	for _, tok := range tokens {
		switch tok {
		case "frozen", "data_frozen":
			sawCacheRole = true
			continue
		case "search", "data_search":
			if flavor == client.FlavorOpenSearch || flavor == client.FlavorUnknown {
				sawCacheRole = true
				continue
			}
			return false
		}
		if dataCapable, isWord := classifyWordNodeRole(tok); isWord {
			if dataCapable {
				return false
			}
			continue
		}
		if flavor == client.FlavorOpenSearch {
			if strings.ContainsAny(tok, "dhwc") {
				return false
			}
			if strings.ContainsAny(tok, "fs") {
				sawCacheRole = true
			}
		} else {
			// In Elasticsearch _cat/nodes, 's' is data_content (primary hot/content data tier)
			// and 'f' is data_frozen. Only 'f' without d/h/s/w/c is a dedicated cache tier.
			if strings.ContainsAny(tok, "dhswc") {
				return false
			}
			if strings.ContainsRune(tok, 'f') {
				sawCacheRole = true
			}
		}
	}
	return sawCacheRole
}

func classifyWordNodeRole(tok string) (dataCapable bool, isWord bool) {
	if strings.HasPrefix(tok, "data_") {
		return true, true
	}
	switch tok {
	case "data", "hot", "warm", "cold", "frozen", "content", "search":
		return true, true
	case "-", "master", "cluster_manager", "ingest", "transform",
		"coordinating", "coordinating_only", "only_coordinating",
		"ml", "machine_learning", "voting_only", "remote_cluster_client",
		"dedicated_master", "client":
		return false, true
	}
	if strings.Contains(tok, "_") {
		for _, sub := range []string{"data", "hot", "warm", "cold", "frozen", "content"} {
			if strings.Contains(tok, sub) {
				return true, true
			}
		}
		return false, true
	}
	return false, false
}

func nodeHeapMaxBytes(n client.NodeInfo, overrides map[string]int64) int64 {
	if overrides != nil {
		if v := overrides[n.Name]; v > 0 {
			return v
		}
	}
	rv := reflect.ValueOf(n)
	if f := rv.FieldByName("HeapMaxBytes"); f.IsValid() && f.CanInt() {
		return f.Int()
	}
	return 0
}

func nodeHasGCPressure(n client.NodeInfo, overrides map[string]bool) bool {
	if overrides != nil && overrides[n.Name] {
		return true
	}
	rv := reflect.ValueOf(n)
	if f := rv.FieldByName("OldGenGCPressure"); f.IsValid() && f.Kind() == reflect.Bool {
		return f.Bool()
	}
	return false
}

func clusterTaskMaxWaitMillis(h *client.ClusterHealth, snapWaitMs int64) int64 {
	if h != nil {
		rv := reflect.ValueOf(*h)
		if f := rv.FieldByName("TaskMaxWaitingInQueueMillis"); f.IsValid() && f.CanInt() {
			if v := f.Int(); v > 0 {
				return v
			}
		}
	}
	return snapWaitMs
}

func checkNodeResources(
	nodes []client.NodeInfo,
	flavor client.Flavor,
	clusterStatus string,
	breakers []client.CircuitBreakerStat,
	heapMaxOverrides map[string]int64,
	gcPressureOverrides map[string]bool,
	summary *ClusterSummary,
) []Finding {
	var floodNodes, highNodes, lowNodes []string
	var maxFloodDisk, maxHighDisk, maxLowDisk float64
	var critHeapNodes, highHeapNodes, correlatedHeapNodes []string
	var maxCritHeap, maxHighHeap float64
	var compressedOOPsNodes []string
	var maxCliffHeapBytes int64
	allHighNodesHaveHeadroom := true

	parentTrippedNodes := make(map[string]bool)
	for _, b := range breakers {
		if strings.EqualFold(strings.TrimSpace(b.Name), "parent") && b.Tripped > 0 {
			if node := strings.TrimSpace(b.NodeName); node != "" {
				parentTrippedNodes[node] = true
			}
		}
	}

	for _, n := range nodes {
		if n.HeapPercent > summary.MaxHeapPercent {
			summary.MaxHeapPercent = n.HeapPercent
		}
		trackDisk := isDataCapableRole(n.Role) && !isDedicatedCacheTierRole(n.Role, flavor)
		if trackDisk && n.DiskUsedPercent > summary.MaxDiskUsedPercent {
			summary.MaxDiskUsedPercent = n.DiskUsedPercent
		}

		if trackDisk {
			switch {
			case n.DiskUsedPercent >= 95:
				floodNodes = append(floodNodes, n.Name)
				maxFloodDisk = max(maxFloodDisk, n.DiskUsedPercent)
			case n.DiskUsedPercent >= 90:
				highNodes = append(highNodes, n.Name)
				maxHighDisk = max(maxHighDisk, n.DiskUsedPercent)
				if n.DiskAvailBytes < minGreenHighDiskAvailBytes {
					allHighNodesHaveHeadroom = false
				}
			case n.DiskUsedPercent >= 85:
				lowNodes = append(lowNodes, n.Name)
				maxLowDisk = max(maxLowDisk, n.DiskUsedPercent)
			}
		}

		switch {
		case n.HeapPercent >= 92:
			critHeapNodes = append(critHeapNodes, n.Name)
			maxCritHeap = max(maxCritHeap, n.HeapPercent)
		case n.HeapPercent >= 85:
			highHeapNodes = append(highHeapNodes, n.Name)
			maxHighHeap = max(maxHighHeap, n.HeapPercent)
		case n.HeapPercent >= 78 && (parentTrippedNodes[n.Name] || nodeHasGCPressure(n, gcPressureOverrides)):
			highHeapNodes = append(highHeapNodes, n.Name)
			correlatedHeapNodes = append(correlatedHeapNodes, n.Name)
			maxHighHeap = max(maxHighHeap, n.HeapPercent)
		}

		if heapMax := nodeHeapMaxBytes(n, heapMaxOverrides); heapMax > compressedOOPsMinBytes && heapMax < compressedOOPsMaxBytes {
			compressedOOPsNodes = append(compressedOOPsNodes, n.Name)
			maxCliffHeapBytes = max(maxCliffHeapBytes, heapMax)
		}
	}

	var out []Finding
	if len(floodNodes) > 0 {
		sort.Strings(floodNodes)
		out = append(out, Finding{
			Code:        "DISK_FLOOD_WATERMARK",
			Severity:    SeverityCritical,
			Title:       "Node disk usage exceeded 95% flood-stage watermark",
			Explanation: fmt.Sprintf("Nodes (%s) are >= 95%% disk used (max %.1f%%). Indices may be locked read-only (read_only_allow_delete).", strings.Join(floodNodes, ", "), maxFloodDisk),
			Fix:         "Free disk space on the affected nodes, then clear the read-only block: es9s req PUT '/*,-.*/_settings?expand_wildcards=open&ignore_unavailable=true' --allow-write -d '{\"index.blocks.read_only_allow_delete\":null}'",
			Nodes:       floodNodes,
		})
	}
	if len(highNodes) > 0 {
		sort.Strings(highNodes)
		sev := SeverityCritical
		if strings.EqualFold(clusterStatus, "green") && allHighNodesHaveHeadroom {
			sev = SeverityWarning
		}
		out = append(out, Finding{
			Code:        "DISK_HIGH_WATERMARK",
			Severity:    sev,
			Title:       "Node disk usage exceeded 90% high watermark",
			Explanation: fmt.Sprintf("Nodes (%s) are >= 90%% disk used (max %.1f%%). Cluster will attempt to relocate shards off these nodes.", strings.Join(highNodes, ", "), maxHighDisk),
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
			Explanation: fmt.Sprintf("Nodes (%s) are >= 85%% disk used (max %.1f%%). New shards will not be allocated to these nodes.", strings.Join(lowNodes, ", "), maxLowDisk),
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
			Explanation: fmt.Sprintf("Nodes (%s) reached %.0f%% JVM heap. Risk of long GC pauses, circuit breaker errors, or OOM.", strings.Join(critHeapNodes, ", "), maxCritHeap),
			Fix:         "Check heavy aggregations, fielddata cache usage, or oversized shard counts per node.",
			Nodes:       critHeapNodes,
		})
	}
	if len(highHeapNodes) > 0 {
		sort.Strings(highHeapNodes)
		title := "Node JVM heap usage is elevated (>= 85%)"
		expl := fmt.Sprintf("Nodes (%s) reached %.0f%% JVM heap, leaving narrow headroom before GC throttling.", strings.Join(highHeapNodes, ", "), maxHighHeap)
		if maxHighHeap < 85 && len(correlatedHeapNodes) > 0 {
			title = "Node JVM heap pressure correlated with breaker/GC activity (>= 78%)"
			expl = fmt.Sprintf("Nodes (%s) reached %.0f%% JVM heap alongside parent circuit breaker trips or elevated old-gen GC pressure.", strings.Join(highHeapNodes, ", "), maxHighHeap)
		}
		out = append(out, Finding{
			Code:        "JVM_HEAP_HIGH",
			Severity:    SeverityWarning,
			Title:       title,
			Explanation: expl,
			Fix:         "Inspect running search tasks ('es9s tasks') and shard counts.",
			Nodes:       highHeapNodes,
		})
	}
	if len(compressedOOPsNodes) > 0 {
		sort.Strings(compressedOOPsNodes)
		maxGiB := float64(maxCliffHeapBytes) / float64(int64(1)<<30)
		out = append(out, Finding{
			Code:        "JVM_COMPRESSED_OOPS_EXCEEDED",
			Severity:    SeverityWarning,
			Title:       "Node JVM heap exceeds ~32 GiB compressed OOPs threshold",
			Explanation: fmt.Sprintf("Nodes (%s) report JVM heap max up to %.1f GiB (between 32 GiB and 48 GiB). Crossing ~31-32 GiB disables JVM compressed OOPs and inflates object pointers, reducing effective usable heap until ~48 GiB.", strings.Join(compressedOOPsNodes, ", "), maxGiB),
			Fix:         "Configure JVM heap (-Xms/-Xmx) to <= 31g (keeping compressed OOPs enabled) or >= 48g if larger heap capacity is required.",
			Nodes:       compressedOOPsNodes,
		})
	}
	return out
}

func checkPendingTasksBacklog(health *client.ClusterHealth, snapWaitMs int64) []Finding {
	if health == nil {
		return nil
	}
	pending := health.NumberOfPendingTasks
	waitMs := clusterTaskMaxWaitMillis(health, snapWaitMs)
	if pending < pendingTasksWarnCount && waitMs < pendingTasksWarnWaitMs {
		return nil
	}

	sev := SeverityWarning
	title := "Cluster master/cluster-manager pending tasks backlog"
	if pending >= pendingTasksCritCount || waitMs >= pendingTasksCritWaitMs {
		sev = SeverityCritical
		title = "Cluster master/cluster-manager pending tasks backlog is critical"
	}

	var detail string
	switch {
	case pending > 0 && waitMs > 0:
		detail = fmt.Sprintf("Cluster reports %d pending cluster-state task(s) with max queue wait of %d ms.", pending, waitMs)
	case waitMs > 0:
		detail = fmt.Sprintf("Cluster reports pending cluster-state task queue wait of %d ms.", waitMs)
	default:
		detail = fmt.Sprintf("Cluster reports %d pending cluster-state task(s).", pending)
	}

	return []Finding{{
		Code:        "CLUSTER_PENDING_TASKS_BACKLOG",
		Severity:    sev,
		Title:       title,
		Explanation: detail + " Master/cluster-manager updates (mapping changes, shard routing, index creation) are queuing up.",
		Fix:         "Inspect queued cluster-state updates with 'es9s req GET /_cluster/pending_tasks' and active tasks with 'es9s tasks'.",
	}}
}

func effectivePrimaryStoreBytes(idx client.IndexInfo) int64 {
	if idx.PriStoreBytes > 0 {
		return idx.PriStoreBytes
	}
	if idx.StoreBytes > 0 {
		return idx.StoreBytes / int64(max(1, 1+idx.Replica))
	}
	return 0
}

func checkShardOversharding(op *client.IndexOperationalSnapshot) []Finding {
	if op == nil || len(op.Indices) == 0 {
		return nil
	}

	var (
		affected      []string
		totalPri      int
		totalPriStore int64
	)
	for _, idx := range op.Indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" || strings.HasPrefix(name, ".") || client.IsSystemIndex(name) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(idx.Status), "close") {
			continue
		}
		if idx.Primary <= 0 {
			continue
		}
		if idx.DocsCount == 0 && idx.Primary <= 3 {
			continue
		}
		priStore := effectivePrimaryStoreBytes(idx)
		if priStore/int64(idx.Primary) >= overshardingMaxAvgBytes {
			continue
		}
		affected = append(affected, name)
		totalPri += idx.Primary
		totalPriStore += priStore
	}
	if totalPri < overshardingMinPrimaries || totalPriStore >= overshardingMaxTotalBytes {
		return nil
	}
	avgBytes := totalPriStore / int64(totalPri)
	if avgBytes >= overshardingMaxAvgBytes {
		return nil
	}

	affected = uniqueSorted(affected)
	avgMiB := float64(avgBytes) / float64(int64(1)<<20)
	totalMiB := float64(totalPriStore) / float64(int64(1)<<20)

	return []Finding{{
		Code:        "SHARD_OVERSHARDING",
		Severity:    SeverityWarning,
		Title:       fmt.Sprintf("Oversharding detected (%d small primary shards across %d indices)", totalPri, len(affected)),
		Explanation: fmt.Sprintf("Open non-system indices hold %d primary shards with an average primary shard size of %.2f MiB (%.1f MiB total primary store). Excessive tiny shards waste JVM heap and slow cluster-state updates.", totalPri, avgMiB, totalMiB),
		Fix:         "Reduce index.number_of_shards in index templates, run _shrink on read-only indices, or adjust ILM/ISM rollover targets (aim for ~10-50 GiB per shard).",
		Indices:     affected,
		ShardCount:  totalPri,
	}}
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
	// Prioritize primary shards first, user indices ahead of system indices, then highest count, then index name.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Primary != out[j].Primary {
			return out[i].Primary
		}
		sysI := client.IsSystemIndex(out[i].Index)
		sysJ := client.IsSystemIndex(out[j].Index)
		if sysI != sysJ {
			return !sysI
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
		code   string
		sev    Severity
		fixSig string
	}
	order := make([]key, 0, len(findings))
	grouped := make(map[key]Finding, len(findings))

	for _, f := range findings {
		k := key{code: f.Code, sev: f.Severity, fixSig: mergeFixSignature(f)}
		existing, ok := grouped[k]
		if !ok {
			order = append(order, k)
			grouped[k] = f
			continue
		}
		existing.ShardCount += f.ShardCount
		existing.Indices = uniqueSorted(append(existing.Indices, f.Indices...))
		existing.Nodes = uniqueSorted(append(existing.Nodes, f.Nodes...))
		if len(existing.Indices) > 1 {
			existing.Fix = rebuildMergedFindingFix(existing, f.Fix)
		}
		grouped[k] = existing
	}

	out := make([]Finding, 0, len(order))
	for _, k := range order {
		out = append(out, grouped[k])
	}
	return out
}

func mergeFixSignature(f Finding) string {
	if _, body, ok := splitIndexSettingsPutFix(f.Fix); ok {
		return "put:" + body
	}
	if f.Code == "ROUTING_OR_TIER_MISMATCH" {
		if op, attr, ok := parseRoutingAllocationFilter(f.Explanation); ok {
			return "filter:" + op + ":" + strings.ToLower(attr)
		}
		return "decider:" + strings.ToLower(f.RawDecider)
	}
	if f.Code == "ALLOCATION_DISABLED" {
		return "cluster_enable"
	}
	if f.Code == "ALLOCATION_BLOCKED" {
		return "blocked:" + strings.ToLower(f.RawDecider)
	}
	return ""
}

func rebuildMergedFindingFix(existing Finding, nextFix string) string {
	if existing.Code == "SINGLE_NODE_REPLICA" {
		return formatSingleNodeReplicaFix(existing.Indices, "<index>", true)
	}
	if prefix, body, ok := splitIndexSettingsPutFix(existing.Fix); ok {
		if existing.Code == "EXCESS_REPLICAS" {
			if maxRep, okRep := extractReplicaCountFromBody(body); okRep {
				return formatExcessReplicasFix(existing.Indices, "<index>", maxRep, body)
			}
		}
		targets := existing.Indices
		if userIdx, sysIdx := partitionSystemIndices(existing.Indices); len(userIdx) > 0 && len(sysIdx) > 0 {
			targets = userIdx
		}
		return prefix + formatCappedSettingsPutCmd(targets, body)
	}
	if nextFix != "" && existing.Fix == "" {
		return nextFix
	}
	return existing.Fix
}

func extractReplicaCountFromBody(body string) (string, bool) {
	const pref = `{"index":{"number_of_replicas":`
	const suf = `}}`
	if !strings.HasPrefix(body, pref) || !strings.HasSuffix(body, suf) {
		return "", false
	}
	val := strings.TrimSpace(body[len(pref) : len(body)-len(suf)])
	if val == "" {
		return "", false
	}
	return val, true
}

func splitIndexSettingsPutFix(fix string) (prefix string, body string, ok bool) {
	if tail := strings.LastIndex(fix, "' (first "); tail > 0 && strings.HasSuffix(fix, " indices)") {
		fix = fix[:tail+1]
	}
	if strings.Contains(fix, "/_cluster/settings") || !strings.HasSuffix(fix, "'") {
		return "", "", false
	}
	const cmdMarker = ": es9s req PUT "
	cmdIdx := strings.Index(fix, cmdMarker)
	if cmdIdx < 0 {
		return "", "", false
	}
	const bodyMarker = " --allow-write -d '"
	relBodyIdx := strings.Index(fix[cmdIdx:], bodyMarker)
	if relBodyIdx < 0 {
		return "", "", false
	}
	bodyStart := cmdIdx + relBodyIdx + len(bodyMarker)
	if bodyStart >= len(fix)-1 {
		return "", "", false
	}
	return fix[:cmdIdx+2], fix[bodyStart : len(fix)-1], true
}

func formatCappedSettingsPutCmd(indices []string, body string) string {
	if len(indices) <= maxFixTargetIndices {
		return formatSettingsPutCmd(strings.Join(indices, ","), body)
	}
	cmd := formatSettingsPutCmd(strings.Join(indices[:maxFixTargetIndices], ","), body)
	return fmt.Sprintf("%s (first %d of %d indices)", cmd, maxFixTargetIndices, len(indices))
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
	if rep.Status == "yellow" || hasSeverity(rep.Findings, SeverityWarning) || len(rep.Warnings) > rep.benignWarnings {
		return exitcode.Warning
	}
	return exitcode.OK
}
