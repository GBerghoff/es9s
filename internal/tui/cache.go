package tui

import (
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/doctor"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

type clusterDataStamp struct {
	fetchSeq       int
	profileGen     int
	indicesPtr     *client.IndexInfo
	indicesLen     int
	firstIndex     string
	shardsPtr      *client.ShardInfo
	shardsLen      int
	firstShardIdx  string
	firstShardSt   string
	aliasesPtr     *client.AliasInfo
	aliasesLen     int
	firstAlias     string
	firstAliasIdx  string
	nodesPtr       *client.NodeInfo
	nodesLen       int
	firstNode      string
	firstNodeDisk  float64
	firstNodeHeap  float64
	firstNodeRole  string
	tasksPtr       *client.TaskInfo
	tasksLen       int
	firstTaskID    string
	doctorPtr      *doctor.Report
	doctorFindings int
	healthPtr      *client.ClusterHealth
	healthStatus   string
	healthUnassign int
	pressureLen    int
	pressureXOR    uint64
	pressureSum    uint64
}

type indexAliasSummary struct {
	cellText               string
	cellTone               CellTone
	filterBag              string
	nonCollidingWriteAlias string
	primaryAlias           string
}

type multiWriteAliasSummary struct {
	alias            string
	sanitizedTargets []string
}

type matrixCellKey struct {
	node string
	idx  string
}

type precomputedMatrix struct {
	hotIndices      []string
	byCell          map[matrixCellKey][]client.ShardInfo
	unassignedByIdx map[string][]client.ShardInfo
}

type clusterDerived struct {
	writeAliasCounts  map[string]int
	byIndex           map[string]indexAliasSummary
	multiWriteAliases []multiWriteAliasSummary
	unassignedPri     int
	unassignedRep     int
	systemIndexCount  int
	monitorTaskCount  int
	slowTaskCount     int
	hotNodeCount      int
	matrixUser        precomputedMatrix
	matrixAll         precomputedMatrix
}

type triageCacheKey struct {
	stamp  clusterDataStamp
	filter string
}

type tableSliceCacheKey struct {
	stamp    clusterDataStamp
	filter   string
	sortCol  int
	sortDesc bool
}

type indicesCacheKey struct {
	base       tableSliceCacheKey
	showSystem bool
}

type shardsCacheKey struct {
	base           tableSliceCacheKey
	showSystem     bool
	unassignedOnly bool
}

type tasksCacheKey struct {
	base             tableSliceCacheKey
	showMonitorTasks bool
}

type inspectorWrapCacheKey struct {
	cacheKey        string
	firstLinePtr    *string
	linesLen        int
	width           int
	activeMatchLine int
	hasColor        bool
	darkBg          bool
}

type schemaFilterCacheKey struct {
	firstPtr *render.FieldMapping
	allLen   int
	filter   string
}

type tuiRuntimeCache struct {
	mu sync.Mutex

	pollClient        *client.Client
	breakersCached    bool
	breakers          []client.CircuitBreakerStat
	lifecycleCached   bool
	lifecycleErrs     []client.LifecycleError
	operationalCached bool
	operational       *client.IndexOperationalSnapshot

	derivedStamp clusterDataStamp
	derived      *clusterDerived

	triageUnfilteredStamp clusterDataStamp
	triageUnfilteredValid bool
	triageUnfiltered      []TriageItem

	triageKey   triageCacheKey
	triageValid bool
	triageItems []TriageItem

	nodesKey   tableSliceCacheKey
	nodesValid bool
	nodes      []client.NodeInfo

	indicesKey   indicesCacheKey
	indicesValid bool
	indices      []client.IndexInfo

	aliasesKey   tableSliceCacheKey
	aliasesValid bool
	aliases      []client.AliasInfo

	shardsKey   shardsCacheKey
	shardsValid bool
	shards      []client.ShardInfo

	tasksKey   tasksCacheKey
	tasksValid bool
	tasks      []client.TaskInfo

	inspWrapKey   inspectorWrapCacheKey
	inspWrapValid bool
	inspWrapped   []string

	queryWrapKey   inspectorWrapCacheKey
	queryWrapValid bool
	queryWrapped   []string

	schemaKey    schemaFilterCacheKey
	schemaValid  bool
	schemaFields []render.FieldMapping

	preparedHitsRing [hitsCacheSlots]atomic.Pointer[preparedSearchHitsEntry]
	preparedHitsNext atomic.Uint32

	hitsTableRing [hitsCacheSlots]atomic.Pointer[hitsTableCacheEntry]
	hitsTableNext atomic.Uint32
}

func (rc *tuiRuntimeCache) ensurePollClientLocked(c *client.Client) {
	if rc.pollClient != c {
		rc.pollClient = c
		rc.breakersCached = false
		rc.breakers = nil
		rc.lifecycleCached = false
		rc.lifecycleErrs = nil
		rc.operationalCached = false
		rc.operational = nil
	}
}

func (rc *tuiRuntimeCache) loadLifecycle(c *client.Client) ([]client.LifecycleError, bool) {
	if rc == nil || c == nil {
		return nil, false
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.pollClient != c || !rc.lifecycleCached {
		return nil, false
	}
	cp := make([]client.LifecycleError, len(rc.lifecycleErrs))
	copy(cp, rc.lifecycleErrs)
	return cp, true
}

func (rc *tuiRuntimeCache) storeLifecycle(c *client.Client, errs []client.LifecycleError) {
	if rc == nil || c == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.ensurePollClientLocked(c)
	cp := make([]client.LifecycleError, len(errs))
	copy(cp, errs)
	rc.lifecycleErrs = cp
	rc.lifecycleCached = true
}

func (rc *tuiRuntimeCache) loadBreakers(c *client.Client) ([]client.CircuitBreakerStat, bool) {
	if rc == nil || c == nil {
		return nil, false
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.pollClient != c || !rc.breakersCached {
		return nil, false
	}
	cp := make([]client.CircuitBreakerStat, len(rc.breakers))
	copy(cp, rc.breakers)
	return cp, true
}

func (rc *tuiRuntimeCache) storeBreakers(c *client.Client, stats []client.CircuitBreakerStat) {
	if rc == nil || c == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.ensurePollClientLocked(c)
	cp := make([]client.CircuitBreakerStat, len(stats))
	copy(cp, stats)
	rc.breakers = cp
	rc.breakersCached = true
}

func (rc *tuiRuntimeCache) loadOperational(c *client.Client) (*client.IndexOperationalSnapshot, bool) {
	if rc == nil || c == nil {
		return nil, false
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.pollClient != c || !rc.operationalCached {
		return nil, false
	}
	return rc.operational, true
}

func (rc *tuiRuntimeCache) storeOperational(c *client.Client, snap *client.IndexOperationalSnapshot) {
	if rc == nil || c == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.ensurePollClientLocked(c)
	rc.operational = snap
	rc.operationalCached = true
}

var fallbackRuntimeCache tuiRuntimeCache

func (m Model) activeRuntimeCache() *tuiRuntimeCache {
	if m.runtimeCache != nil {
		return m.runtimeCache
	}
	return &fallbackRuntimeCache
}

func (m Model) computeDataStamp() clusterDataStamp {
	var st clusterDataStamp
	st.fetchSeq = m.fetchSeq
	st.profileGen = m.profileGen

	st.indicesPtr = sliceFirstPtr(m.indices)
	st.indicesLen = len(m.indices)
	if len(m.indices) > 0 {
		st.firstIndex = m.indices[0].Index
	}

	st.shardsPtr = sliceFirstPtr(m.shards)
	st.shardsLen = len(m.shards)
	if len(m.shards) > 0 {
		st.firstShardIdx = m.shards[0].Index
		st.firstShardSt = m.shards[0].State
	}

	st.aliasesPtr = sliceFirstPtr(m.aliases)
	st.aliasesLen = len(m.aliases)
	if len(m.aliases) > 0 {
		st.firstAlias = m.aliases[0].Alias
		st.firstAliasIdx = m.aliases[0].Index
	}

	st.nodesPtr = sliceFirstPtr(m.nodes)
	st.nodesLen = len(m.nodes)
	if len(m.nodes) > 0 {
		st.firstNode = m.nodes[0].Name
		st.firstNodeDisk = m.nodes[0].DiskUsedPercent
		st.firstNodeHeap = m.nodes[0].HeapPercent
		st.firstNodeRole = m.nodes[0].Role
	}

	st.tasksPtr = sliceFirstPtr(m.tasks)
	st.tasksLen = len(m.tasks)
	if len(m.tasks) > 0 {
		st.firstTaskID = m.tasks[0].TaskID
	}

	st.doctorPtr = m.doctorRep
	if m.doctorRep != nil {
		st.doctorFindings = len(m.doctorRep.Findings)
	}

	st.healthPtr = m.health
	if m.health != nil {
		st.healthStatus = m.health.Status
		st.healthUnassign = m.health.UnassignedShards
	}

	st.pressureLen = len(m.nodePressure)
	for name, np := range m.nodePressure {
		eh := hashNodePressureEntry(name, np)
		st.pressureXOR ^= eh
		st.pressureSum += eh
	}
	return st
}

func hashNodePressureEntry(name string, np NodePressure) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	var buf [64]byte
	b := append(buf[:0], ':')
	b = strconv.AppendInt(b, np.TotalQueue, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, np.TotalRejDelta, 10)
	b = append(b, ':')
	b = strconv.AppendFloat(b, np.TotalRejPerSec, 'g', -1, 64)
	_, _ = h.Write(b)
	return h.Sum64()
}

func (m Model) derivedSnapshot() (*clusterDerived, clusterDataStamp) {
	stamp := m.computeDataStamp()
	rc := m.activeRuntimeCache()
	rc.mu.Lock()
	if rc.derived != nil && rc.derivedStamp == stamp {
		d := rc.derived
		rc.mu.Unlock()
		return d, stamp
	}
	rc.mu.Unlock()

	built := buildClusterDerived(&m)

	rc.mu.Lock()
	rc.derivedStamp = stamp
	rc.derived = built
	rc.mu.Unlock()
	return built, stamp
}

func buildClusterDerived(m *Model) *clusterDerived {
	d := &clusterDerived{}
	d.writeAliasCounts, d.byIndex, d.multiWriteAliases = precomputeAliasIndex(m.aliases)

	nonStartedUser := make(map[string]int)
	nonStartedAll := make(map[string]int)
	for _, sh := range m.shards {
		if isStartedShardState(sh.State) {
			continue
		}
		if isUnassignedShardState(sh.State) {
			if sh.Primary {
				d.unassignedPri++
			} else {
				d.unassignedRep++
			}
		}
		nonStartedAll[sh.Index]++
		if !isSystemIndex(sh.Index) {
			nonStartedUser[sh.Index]++
		}
	}

	for _, idx := range m.indices {
		if isSystemIndex(idx.Index) {
			d.systemIndexCount++
		}
	}
	for _, tk := range m.tasks {
		if isInternalMonitorTask(tk) {
			d.monitorTaskCount++
		} else if tk.RunningTimeNs >= int64(10*time.Second) {
			d.slowTaskCount++
		}
	}
	for _, n := range m.nodes {
		np := m.nodePressure[n.Name]
		if n.HeapPercent >= 85 || (doctor.IsDataCapableRole(n.Role) && n.DiskUsedPercent >= 85) || np.TotalRejDelta > 0 {
			d.hotNodeCount++
		}
	}

	hotUser := selectTopHotIndices(m.indices, nonStartedUser, false, 3)
	hotAll := selectTopHotIndices(m.indices, nonStartedAll, true, 3)
	d.matrixUser, d.matrixAll = precomputeMatrixShards(m.shards, hotUser, hotAll)
	return d
}

func precomputeAliasIndex(aliases []client.AliasInfo) (
	map[string]int,
	map[string]indexAliasSummary,
	[]multiWriteAliasSummary,
) {
	if len(aliases) == 0 {
		return nil, nil, nil
	}
	s := redact.SanitizeInline
	writeCounts := make(map[string]int)
	writeTargets := make(map[string][]string)
	byIdxList := make(map[string][]client.AliasInfo)

	for _, a := range aliases {
		if a.IsWriteIndex {
			writeCounts[a.Alias]++
			writeTargets[a.Alias] = append(writeTargets[a.Alias], s(a.Index))
		}
		byIdxList[a.Index] = append(byIdxList[a.Index], a)
	}

	var multiNames []string
	for al, targets := range writeTargets {
		if len(targets) > 1 {
			multiNames = append(multiNames, al)
		}
	}
	sort.Strings(multiNames)
	var multiSummaries []multiWriteAliasSummary
	if len(multiNames) > 0 {
		multiSummaries = make([]multiWriteAliasSummary, len(multiNames))
		for i, al := range multiNames {
			multiSummaries[i] = multiWriteAliasSummary{
				alias:            al,
				sanitizedTargets: writeTargets[al],
			}
		}
	}

	byIndex := make(map[string]indexAliasSummary, len(byIdxList))
	for idxName, list := range byIdxList {
		byIndex[idxName] = summarizeIndexAliases(list, writeCounts)
	}
	return writeCounts, byIndex, multiSummaries
}

func summarizeIndexAliases(list []client.AliasInfo, writeCounts map[string]int) indexAliasSummary {
	s := redact.SanitizeInline
	var writeRev []string
	var reads []string
	var bag strings.Builder
	hasWrite := false
	hasCollision := false
	nonCollidingWrite := ""
	primary := ""

	for _, a := range list {
		bag.WriteByte(' ')
		bag.WriteString(a.Alias)

		lbl := s(a.Alias)
		if a.IsWriteIndex {
			if primary == "" || !hasWrite {
				primary = a.Alias
			}
			if writeCounts[a.Alias] > 1 {
				lbl += "★!"
				hasCollision = true
			} else {
				lbl += "★"
				if nonCollidingWrite == "" {
					nonCollidingWrite = a.Alias
				}
			}
			hasWrite = true
			writeRev = append(writeRev, lbl)
		} else {
			if primary == "" {
				primary = a.Alias
			}
			reads = append(reads, lbl)
		}
	}

	ordered := make([]string, 0, len(writeRev)+len(reads))
	for i := len(writeRev) - 1; i >= 0; i-- {
		ordered = append(ordered, writeRev[i])
	}
	ordered = append(ordered, reads...)

	tone := ToneDefault
	if hasCollision {
		tone = ToneFail
	} else if hasWrite {
		tone = ToneAccent
	}
	return indexAliasSummary{
		cellText:               strings.Join(ordered, ", "),
		cellTone:               tone,
		filterBag:              bag.String(),
		nonCollidingWriteAlias: nonCollidingWrite,
		primaryAlias:           primary,
	}
}

type hotIndexCand struct {
	name       string
	unassigned int
	sev        int
	bytes      int64
}

func hotIndexBetter(a, b hotIndexCand) bool {
	if (a.unassigned > 0) != (b.unassigned > 0) {
		return a.unassigned > 0
	}
	if a.sev != b.sev {
		return a.sev < b.sev
	}
	if a.unassigned != b.unassigned {
		return a.unassigned > b.unassigned
	}
	if a.bytes != b.bytes {
		return a.bytes > b.bytes
	}
	return a.name < b.name
}

func insertTopHotCand(top []hotIndexCand, limit int, c hotIndexCand) []hotIndexCand {
	if len(top) == limit && !hotIndexBetter(c, top[limit-1]) {
		return top
	}
	pos := len(top)
	for pos > 0 && hotIndexBetter(c, top[pos-1]) {
		pos--
	}
	if len(top) < limit {
		top = append(top, hotIndexCand{})
	}
	copy(top[pos+1:], top[pos:len(top)-1])
	top[pos] = c
	return top
}

func selectTopHotIndices(indices []client.IndexInfo, unassignedCount map[string]int, showSystem bool, limit int) []string {
	if limit <= 0 {
		return nil
	}
	top := make([]hotIndexCand, 0, limit)
	var seen map[string]bool
	if len(unassignedCount) > 0 {
		seen = make(map[string]bool, len(unassignedCount))
	}
	for _, idx := range indices {
		if !showSystem && isSystemIndex(idx.Index) {
			continue
		}
		u := unassignedCount[idx.Index]
		if u > 0 {
			seen[idx.Index] = true
		}
		top = insertTopHotCand(top, limit, hotIndexCand{
			name:       idx.Index,
			unassigned: u,
			sev:        severityRank(idx.Health),
			bytes:      idx.StoreBytes,
		})
	}
	for name, u := range unassignedCount {
		if !seen[name] {
			top = insertTopHotCand(top, limit, hotIndexCand{
				name:       name,
				unassigned: u,
				sev:        0,
			})
		}
	}
	out := make([]string, len(top))
	for i, c := range top {
		out[i] = c.name
	}
	return out
}

func precomputeMatrixShards(shards []client.ShardInfo, hotUser, hotAll []string) (precomputedMatrix, precomputedMatrix) {
	mUser := precomputedMatrix{hotIndices: hotUser}
	mAll := precomputedMatrix{hotIndices: hotAll}
	if len(hotUser) == 0 && len(hotAll) == 0 {
		return mUser, mAll
	}
	sameHot := slicesEqualStrings(hotUser, hotAll)
	mUser.byCell = make(map[matrixCellKey][]client.ShardInfo)
	mUser.unassignedByIdx = make(map[string][]client.ShardInfo)
	if !sameHot {
		mAll.byCell = make(map[matrixCellKey][]client.ShardInfo)
		mAll.unassignedByIdx = make(map[string][]client.ShardInfo)
	}

	for _, sh := range shards {
		inUser := containsShortString(hotUser, sh.Index)
		inAll := sameHot && inUser
		if !sameHot {
			inAll = containsShortString(hotAll, sh.Index)
		}
		if !inUser && !inAll {
			continue
		}
		unassigned, nodeName := classifyMatrixShardTarget(sh)
		if inUser {
			appendMatrixShard(&mUser, sh, unassigned, nodeName)
		}
		if !sameHot && inAll {
			appendMatrixShard(&mAll, sh, unassigned, nodeName)
		}
	}

	sortMatrixShardBuckets(&mUser)
	if sameHot {
		mAll = mUser
	} else {
		sortMatrixShardBuckets(&mAll)
	}
	return mUser, mAll
}

func classifyMatrixShardTarget(sh client.ShardInfo) (bool, string) {
	if isUnassignedShardState(sh.State) {
		return true, ""
	}
	nodeName := strings.TrimSpace(sh.Node)
	if nodeName == "" {
		return true, ""
	}
	if arrow := strings.Index(nodeName, " -> "); arrow > 0 {
		nodeName = strings.TrimSpace(nodeName[:arrow])
	}
	return false, nodeName
}

func appendMatrixShard(pm *precomputedMatrix, sh client.ShardInfo, unassigned bool, nodeName string) {
	if unassigned {
		pm.unassignedByIdx[sh.Index] = append(pm.unassignedByIdx[sh.Index], sh)
		return
	}
	k := matrixCellKey{node: nodeName, idx: sh.Index}
	pm.byCell[k] = append(pm.byCell[k], sh)
}

func sortMatrixShardBuckets(pm *precomputedMatrix) {
	cmpShards := func(list []client.ShardInfo) {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Primary != list[j].Primary {
				return list[i].Primary
			}
			return list[i].Shard < list[j].Shard
		})
	}
	for _, list := range pm.byCell {
		cmpShards(list)
	}
	for _, list := range pm.unassignedByIdx {
		cmpShards(list)
	}
}

func slicesEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsShortString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func isStartedShardState(state string) bool {
	switch state {
	case "STARTED":
		return true
	case "UNASSIGNED", "INITIALIZING", "RELOCATING":
		return false
	default:
		return strings.EqualFold(state, "STARTED")
	}
}

func isUnassignedShardState(state string) bool {
	switch state {
	case "UNASSIGNED":
		return true
	case "STARTED", "INITIALIZING", "RELOCATING":
		return false
	default:
		return strings.EqualFold(state, "UNASSIGNED")
	}
}

func formatShardKey(sh client.ShardInfo) string {
	var buf [16]byte
	num := strconv.AppendInt(buf[:0], int64(sh.Shard), 10)
	var b strings.Builder
	b.Grow(len(sh.Index) + len(num) + len(sh.PriRep) + 2)
	b.WriteString(sh.Index)
	b.WriteByte('#')
	b.Write(num)
	b.WriteByte('#')
	b.WriteString(sh.PriRep)
	return b.String()
}

func matchShardKey(sh client.ShardInfo, target string) bool {
	idxLen := len(sh.Index)
	prLen := len(sh.PriRep)
	if len(target) < idxLen+prLen+3 {
		return false
	}
	if target[idxLen] != '#' || target[len(target)-prLen-1] != '#' {
		return false
	}
	if !strings.HasPrefix(target, sh.Index) || !strings.HasSuffix(target, sh.PriRep) {
		return false
	}
	mid := target[idxLen+1 : len(target)-prLen-1]
	n, err := strconv.Atoi(mid)
	return err == nil && n == sh.Shard
}

func matchAliasKey(a client.AliasInfo, target string) bool {
	aLen := len(a.Alias)
	if len(target) != aLen+2+len(a.Index) {
		return false
	}
	if target[aLen] != '-' || target[aLen+1] != '>' {
		return false
	}
	return strings.HasPrefix(target, a.Alias) && strings.HasSuffix(target, a.Index)
}
