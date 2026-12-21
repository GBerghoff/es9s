package tui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func isUnsupportedOrForbiddenEndpointErr(err error) bool {
	if err == nil {
		return false
	}
	if client.IsHTTPForbidden(err) {
		return true
	}
	msg := err.Error()
	for _, code := range []string{"(HTTP 403)", "(HTTP 404)", "(HTTP 405)", "(HTTP 410)", "(HTTP 501)"} {
		if strings.Contains(msg, code) {
			return true
		}
	}
	return false
}

func isIgnorableBreakerErr(err error) bool {
	if err == nil {
		return true
	}
	code := exitcode.CodeOf(err)
	return code == exitcode.BadRequest || code == exitcode.Auth || strings.Contains(err.Error(), "(HTTP 501)")
}

// PoolRate captures the delta and per-second rate of rejections between consecutive polls.
type PoolRate struct {
	RejDelta  int64
	RejPerSec float64
}

// NodePressure aggregates live thread-pool queue depth and rejection rates for one node.
type NodePressure struct {
	SearchQueue       int64
	WriteQueue        int64
	TotalQueue        int64
	SearchRejPerSec   float64
	WriteRejPerSec    float64
	TotalRejPerSec    float64
	TotalRejDelta     int64
	TotalRejectedBoot int64
}

type fetchOptions struct {
	seq           int
	parentCtx     context.Context
	cachedInfo    *client.ClusterInfo
	prevHealth    *client.ClusterHealth
	prevShards    []client.ShardInfo
	prevExplainFP string
	prevDoctor    *doctor.Report
	runtimeCache  *tuiRuntimeCache
	forceFull     bool
	skipShards    bool
}

type clusterSnapshotMsg struct {
	seq             int
	fetchedAt       time.Time
	pollMs          int64
	info            *client.ClusterInfo
	health          *client.ClusterHealth
	doctor          *doctor.Report
	explainFP       string
	indices         []client.IndexInfo
	indicesErr      error
	shards          []client.ShardInfo
	shardsErr       error
	shardsSkipped   bool
	nodes           []client.NodeInfo
	nodesErr        error
	tasks           []client.TaskInfo
	tasksErr        error
	aliases         []client.AliasInfo
	aliasesErr      error
	threadPools     []client.ThreadPoolInfo
	threadPoolsErr  error
	partialWarnings []string
	err             error
}

func shardHealthCountsChanged(a, b *client.ClusterHealth) bool {
	if a == nil || b == nil {
		return true
	}
	return a.UnassignedShards != b.UnassignedShards ||
		a.ActiveShards != b.ActiveShards ||
		a.RelocatingShards != b.RelocatingShards ||
		a.InitializingShards != b.InitializingShards
}

func (m Model) buildFetchOptions(seq int, forceFull bool) fetchOptions {
	skipShards := false
	var prevHealth *client.ClusterHealth
	if m.health != nil {
		cp := *m.health
		prevHealth = &cp
	}
	if !forceFull && len(m.shards) > 2000 && m.activeView != ViewShards && m.health != nil {
		changed := m.hasLastShardHealth && shardHealthCountsChanged(&m.lastShardHealth, m.health)
		if !changed && seq%3 != 0 {
			skipShards = true
		}
	}
	return fetchOptions{
		seq:           seq,
		parentCtx:     m.activeProfileContext(),
		cachedInfo:    m.info,
		prevHealth:    prevHealth,
		prevShards:    m.shards,
		prevExplainFP: m.lastExplainFP,
		prevDoctor:    m.doctorRep,
		runtimeCache:  m.activeRuntimeCache(),
		forceFull:     forceFull,
		skipShards:    skipShards,
	}
}

func (m Model) fetchClusterCmd(seq int) tea.Cmd {
	return m.fetchClusterWithOptsCmd(m.buildFetchOptions(seq, true))
}

func (m Model) fetchClusterWithOptsCmd(opts fetchOptions) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		return executeClusterFetch(c, opts)
	}
}

func resolveClusterInfoForPoll(ctx context.Context, c *client.Client, cached *client.ClusterInfo) (*client.ClusterInfo, error) {
	if cached != nil && cached.Flavor != "" {
		return cached, nil
	}
	fetchedInfo, err := c.Info(ctx)
	if err != nil {
		if isUnsupportedOrForbiddenEndpointErr(err) {
			return &client.ClusterInfo{Flavor: client.FlavorUnknown}, nil
		}
		return nil, err
	}
	return fetchedInfo, nil
}

func resolveClusterHealthForPoll(
	ctx context.Context,
	c *client.Client,
	info *client.ClusterInfo,
) (health *client.ClusterHealth, local bool, degraded bool, err error) {
	h, hLocal, hErr := c.HealthResilient(ctx)
	if hErr == nil {
		return h, hLocal, false, nil
	}
	if isUnsupportedOrForbiddenEndpointErr(hErr) {
		cName := ""
		if info != nil {
			cName = info.ClusterName
		}
		return &client.ClusterHealth{
			ClusterName: cName,
			Status:      "unknown",
		}, false, true, nil
	}
	return nil, false, false, hErr
}

func executeClusterFetch(c *client.Client, opts fetchOptions) clusterSnapshotMsg {
	start := time.Now()
	if c == nil {
		return clusterSnapshotMsg{seq: opts.seq, fetchedAt: start, err: errors.New("no cluster client configured")}
	}
	parent := opts.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, cmdTimeout(c, 10*time.Second))
	defer cancel()

	info, err := resolveClusterInfoForPoll(ctx, c, opts.cachedInfo)
	if err != nil {
		return clusterSnapshotMsg{seq: opts.seq, fetchedAt: time.Now(), pollMs: time.Since(start).Milliseconds(), err: err}
	}

	health, healthLocal, healthUnavailable, err := resolveClusterHealthForPoll(ctx, c, info)
	if err != nil {
		return clusterSnapshotMsg{seq: opts.seq, fetchedAt: time.Now(), pollMs: time.Since(start).Milliseconds(), info: info, err: err}
	}

	// Always fetch shards if shard counts in health changed since the last fetch.
	skipShards := opts.skipShards
	if skipShards {
		if healthUnavailable || opts.prevHealth == nil || shardHealthCountsChanged(opts.prevHealth, health) ||
			countUnassignedInSlice(opts.prevShards) != health.UnassignedShards {
			skipShards = false
		}
	}

	var (
		indices        []client.IndexInfo
		indicesLocal   bool
		indicesErr     error
		shards         []client.ShardInfo
		shardsLocal    bool
		shardsErr      error
		nodes          []client.NodeInfo
		nodesErr       error
		tasks          []client.TaskInfo
		tasksErr       error
		aliases        []client.AliasInfo
		aliasesErr     error
		threadPools    []client.ThreadPoolInfo
		threadPoolsErr error
		lifecycleErrs  []client.LifecycleError
		breakers       []client.CircuitBreakerStat
		operational    *client.IndexOperationalSnapshot
		wg             sync.WaitGroup
	)

	rc := opts.runtimeCache
	isCadenceTick := opts.forceFull || opts.seq <= 1 || opts.seq%3 == 0

	cachedBreakers, haveCachedBreakers := rc.loadBreakers(c)
	refreshBreakers := isCadenceTick || !haveCachedBreakers

	cachedLifecycle, haveCachedLifecycle := rc.loadLifecycle(c)
	refreshLifecycle := isCadenceTick || !haveCachedLifecycle

	cachedOperational, haveCachedOperational := rc.loadOperational(c)
	refreshOperational := (isCadenceTick || !haveCachedOperational) && !healthLocal

	wg.Add(4)
	go func() { defer wg.Done(); nodes, nodesErr = c.CatNodes(ctx) }()
	go func() { defer wg.Done(); tasks, tasksErr = c.CatTasks(ctx) }()
	go func() { defer wg.Done(); aliases, aliasesErr = c.CatAliases(ctx, "") }()
	go func() { defer wg.Done(); threadPools, threadPoolsErr = c.CatThreadPool(ctx, "") }()

	// When operational states are refreshed on a healthy master, IndexOperationalStates already
	// queries /_cat/indices once; reuse its slice instead of firing a duplicate /_cat/indices call.
	if !refreshOperational {
		wg.Add(1)
		go func() { defer wg.Done(); indices, indicesLocal, indicesErr = c.CatIndicesResilient(ctx, "") }()
	}

	if refreshLifecycle {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lifecycleErrs = fetchLifecycleForPoll(ctx, c, info.Flavor, rc, cachedLifecycle, haveCachedLifecycle)
		}()
	} else {
		lifecycleErrs = cachedLifecycle
	}

	if refreshBreakers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			breakers = fetchBreakersForPoll(ctx, c, rc, cachedBreakers, haveCachedBreakers)
		}()
	} else {
		breakers = cachedBreakers
	}

	if refreshOperational {
		wg.Add(1)
		go func() {
			defer wg.Done()
			operational = fetchOperationalForPoll(ctx, c, info.Flavor, rc, cachedOperational, haveCachedOperational)
		}()
	} else {
		operational = cachedOperational
	}

	if skipShards {
		shards = opts.prevShards
	} else {
		wg.Add(1)
		go func() { defer wg.Done(); shards, shardsLocal, shardsErr = c.CatShardsResilient(ctx, "") }()
	}
	wg.Wait()

	if refreshOperational {
		if operational != nil && operational.Indices != nil {
			indices = operational.Indices
		} else {
			indices, indicesLocal, indicesErr = c.CatIndicesResilient(ctx, "")
		}
	}
	if aliasesErr != nil && operational != nil && len(operational.Aliases) > 0 {
		aliases = aliasInfosFromOperational(operational.Aliases)
		aliasesErr = nil
	}

	if healthUnavailable {
		backfillDegradedHealth(health, nodes, nodesErr, shards, shardsErr)
	}

	if nodesErr == nil && shardsErr == nil {
		shardCounts := client.CountShardsByNode(shards)
		for i := range nodes {
			nodes[i].ShardCount = shardCounts[nodes[i].Name]
		}
	}

	usedLocalCache := healthLocal || indicesLocal || shardsLocal
	fp := unassignedFingerprint(health, shards)
	snap := doctor.Snapshot{
		Info:            info,
		Health:          health,
		Nodes:           nodes,
		NodesErr:        nodesErr,
		Shards:          shards,
		ShardsErr:       shardsErr,
		LifecycleErrors: lifecycleErrs,
		Breakers:        breakers,
		Operational:     operational,
	}

	var rep *doctor.Report
	var derr error
	if healthUnavailable || usedLocalCache || (!opts.forceFull && opts.prevDoctor != nil && fp == opts.prevExplainFP && shardsErr == nil) {
		// Master unreachable, serverless health unavailable, or unassigned topology unchanged:
		// refresh diagnostics without firing 5 POST /_cluster/allocation/explain calls.
		rep, derr = doctor.DiagnoseSnapshot(ctx, nil, snap)
		if rep != nil && opts.prevDoctor != nil && fp == opts.prevExplainFP {
			rep.Findings = mergeCachedExplainFindings(rep.Findings, opts.prevDoctor.Findings)
		}
	} else {
		rep, derr = doctor.DiagnoseSnapshot(ctx, c, snap)
	}

	var partials []string
	if healthUnavailable {
		partials = append(partials, "health unavailable")
	}
	partials = append(partials, collectPartialWarnings(indicesErr, shardsErr, nodesErr, tasksErr, aliasesErr, threadPoolsErr)...)
	if usedLocalCache {
		partials = append(partials, "local node state (master unreachable)")
	}
	now := time.Now()
	return clusterSnapshotMsg{
		seq:             opts.seq,
		fetchedAt:       now,
		pollMs:          now.Sub(start).Milliseconds(),
		info:            info,
		health:          health,
		doctor:          rep,
		explainFP:       fp,
		indices:         indices,
		indicesErr:      indicesErr,
		shards:          shards,
		shardsErr:       shardsErr,
		shardsSkipped:   skipShards,
		nodes:           nodes,
		nodesErr:        nodesErr,
		tasks:           tasks,
		tasksErr:        tasksErr,
		aliases:         aliases,
		aliasesErr:      aliasesErr,
		threadPools:     threadPools,
		threadPoolsErr:  threadPoolsErr,
		partialWarnings: partials,
		err:             derr,
	}
}

func fetchLifecycleForPoll(
	ctx context.Context,
	c *client.Client,
	flavor client.Flavor,
	rc *tuiRuntimeCache,
	cached []client.LifecycleError,
	haveCached bool,
) []client.LifecycleError {
	fetchedLC, lcErr := c.LifecycleErrorsForFlavor(ctx, flavor)
	if lcErr == nil || isIgnorableBreakerErr(lcErr) || isUnsupportedOrForbiddenEndpointErr(lcErr) {
		rc.storeLifecycle(c, fetchedLC)
		return fetchedLC
	}
	if haveCached {
		return cached
	}
	return nil
}

func fetchBreakersForPoll(
	ctx context.Context,
	c *client.Client,
	rc *tuiRuntimeCache,
	cached []client.CircuitBreakerStat,
	haveCached bool,
) []client.CircuitBreakerStat {
	fetched, bErr := c.NodeBreakers(ctx)
	if bErr == nil || isIgnorableBreakerErr(bErr) || isUnsupportedOrForbiddenEndpointErr(bErr) {
		rc.storeBreakers(c, fetched)
		return fetched
	}
	if haveCached {
		return cached
	}
	return nil
}

func aliasInfosFromOperational(bindings []client.IndexAliasBinding) []client.AliasInfo {
	out := make([]client.AliasInfo, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, client.AliasInfo{
			Alias:        b.Alias,
			Index:        b.Index,
			IsWriteIndex: b.IsWriteIndex != nil && *b.IsWriteIndex,
		})
	}
	return out
}

func fetchOperationalForPoll(
	ctx context.Context,
	c *client.Client,
	flavor client.Flavor,
	rc *tuiRuntimeCache,
	cached *client.IndexOperationalSnapshot,
	haveCached bool,
) *client.IndexOperationalSnapshot {
	opCtx, cancel := context.WithTimeout(ctx, cmdTimeout(c, 8*time.Second))
	defer cancel()
	fetchedOp, opErr := c.IndexOperationalStates(opCtx, flavor)
	if opErr == nil || isIgnorableBreakerErr(opErr) || isUnsupportedOrForbiddenEndpointErr(opErr) {
		rc.storeOperational(c, fetchedOp)
		return fetchedOp
	}
	if haveCached {
		return cached
	}
	return nil
}

func backfillDegradedHealth(
	health *client.ClusterHealth,
	nodes []client.NodeInfo,
	nodesErr error,
	shards []client.ShardInfo,
	shardsErr error,
) {
	if health == nil {
		return
	}
	if nodesErr == nil && len(nodes) > 0 {
		health.NumberOfNodes = len(nodes)
		dataCount := 0
		for _, n := range nodes {
			if doctor.IsDataCapableRole(n.Role) {
				dataCount++
			}
		}
		health.NumberOfDataNodes = dataCount
	}
	if shardsErr == nil && len(shards) > 0 {
		active, activePri, unassign := 0, 0, 0
		for _, sh := range shards {
			if isStartedShardState(sh.State) || sh.State == "RELOCATING" || strings.EqualFold(sh.State, "RELOCATING") {
				active++
				if sh.Primary {
					activePri++
				}
			} else if isUnassignedShardState(sh.State) {
				unassign++
			}
		}
		health.ActiveShards = active
		health.ActivePrimaryShards = activePri
		health.UnassignedShards = unassign
	}
}

func countUnassignedInSlice(shards []client.ShardInfo) int {
	n := 0
	for _, s := range shards {
		if !isStartedShardState(s.State) && s.State != "RELOCATING" && !strings.EqualFold(s.State, "RELOCATING") {
			n++
		}
	}
	return n
}

func unassignedFingerprint(h *client.ClusterHealth, shards []client.ShardInfo) string {
	if h == nil {
		return ""
	}
	var items []string
	for _, s := range shards {
		if strings.EqualFold(s.State, "UNASSIGNED") {
			items = append(items, fmt.Sprintf("%s#%d#%s#%s", s.Index, s.Shard, s.PriRep, s.UnassignedReason))
		}
	}
	sort.Strings(items)
	return fmt.Sprintf("%s:%d:%d:%s", h.Status, h.UnassignedShards, h.DelayedUnassignedShards, strings.Join(items, "|"))
}

func isNodeResourceFinding(code string) bool {
	switch code {
	case "DISK_FLOOD_WATERMARK", "DISK_HIGH_WATERMARK", "DISK_LOW_WATERMARK",
		"DISK_FLOOD_STAGE", "DISK_WATERMARK_HIGH", "DISK_WATERMARK_LOW", "GREEN_HIGH_DISK",
		"JVM_HEAP_CRITICAL", "JVM_HEAP_HIGH", "JVM_COMPRESSED_OOPS_EXCEEDED",
		"CIRCUIT_BREAKER_TRIPPED", "CIRCUIT_BREAKER_PRESSURE",
		"CLUSTER_PENDING_TASKS_BACKLOG",
		"CLUSTER_RED_UNASSIGNED_PRIMARIES", "CLUSTER_YELLOW_RECOVERING":
		return true
	default:
		return false
	}
}

func isLifecycleFinding(code string) bool {
	switch code {
	case "ILM_POLICY_ERROR", "ISM_POLICY_ERROR",
		"CLOSED_INDEX", "INDEX_WRITE_BLOCK",
		"ROLLOVER_MISCONFIGURED", "MULTI_WRITE_ALIAS",
		"SHARD_OVERSHARDING":
		return true
	default:
		return false
	}
}

func mergeCachedExplainFindings(fresh, prev []doctor.Finding) []doctor.Finding {
	var cached []doctor.Finding
	for _, f := range prev {
		if !isNodeResourceFinding(f.Code) && !isLifecycleFinding(f.Code) {
			cached = append(cached, f)
		}
	}
	if len(cached) == 0 {
		return fresh
	}
	// Replace generic fallback red/yellow findings when concrete explain findings exist.
	out := make([]doctor.Finding, 0, len(fresh)+len(cached))
	for _, f := range fresh {
		if f.Code == "CLUSTER_RED_UNASSIGNED_PRIMARIES" || f.Code == "CLUSTER_YELLOW_RECOVERING" {
			continue
		}
		out = append(out, f)
	}
	out = append(out, cached...)
	return out
}

func collectPartialWarnings(indicesErr, shardsErr, nodesErr, tasksErr, aliasesErr, poolsErr error) []string {
	type pair struct {
		name string
		err  error
	}
	checks := []pair{
		{"indices", indicesErr},
		{"shards", shardsErr},
		{"nodes", nodesErr},
		{"tasks", tasksErr},
		{"aliases", aliasesErr},
		{"pools", poolsErr},
	}
	var out []string
	for _, chk := range checks {
		if chk.err != nil {
			out = append(out, chk.name+" unavailable")
		}
	}
	return out
}

func poolMapKey(node, pool string) string {
	return node + "\x00" + pool
}

func computeThreadPoolDeltas(
	prev map[string]int64,
	elapsed time.Duration,
	pools []client.ThreadPoolInfo,
) (map[string]int64, map[string]PoolRate, map[string]NodePressure) {
	nextTotals := make(map[string]int64, len(pools))
	rates := make(map[string]PoolRate, len(pools))
	byNode := make(map[string]NodePressure)

	secs := elapsed.Seconds()
	havePrev := len(prev) > 0 && secs >= 0.2

	for _, tp := range pools {
		k := poolMapKey(tp.NodeName, tp.Name)
		nextTotals[k] = tp.Rejected

		var delta int64
		var perSec float64
		if havePrev {
			if old, ok := prev[k]; ok && tp.Rejected >= old {
				delta = tp.Rejected - old
				perSec = float64(delta) / secs
			}
		}
		rates[k] = PoolRate{RejDelta: delta, RejPerSec: perSec}

		np := byNode[tp.NodeName]
		np.TotalQueue += tp.Queue
		np.TotalRejectedBoot += tp.Rejected
		np.TotalRejDelta += delta
		np.TotalRejPerSec += perSec

		lowerPool := strings.ToLower(tp.Name)
		switch {
		case strings.Contains(lowerPool, "search"):
			np.SearchQueue += tp.Queue
			np.SearchRejPerSec += perSec
		case lowerPool == "write" || lowerPool == "bulk" || strings.Contains(lowerPool, "index"):
			np.WriteQueue += tp.Queue
			np.WriteRejPerSec += perSec
		}
		byNode[tp.NodeName] = np
	}
	return nextTotals, rates, byNode
}

// isInternalMonitorTask reports whether t is a transient cluster/es9s monitoring action
// so real search, write, reindex, and byquery tasks aren't buried by es9s's own polling.
func isInternalMonitorTask(t client.TaskInfo) bool {
	act := strings.ToLower(strings.TrimSpace(redact.SanitizeInline(t.Action)))
	if strings.HasPrefix(act, "cluster:monitor/") || strings.HasPrefix(act, "indices:monitor/") {
		return t.RunningTimeNs < int64(2*time.Second)
	}
	return false
}
