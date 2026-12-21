package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func unmarshalJSONUseNumber(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(dst)
}

func escapeIndexPattern(target string) string {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return ""
	}
	commaParts := strings.Split(trimmed, ",")
	outComma := make([]string, 0, len(commaParts))
	for _, part := range commaParts {
		starParts := strings.Split(strings.TrimSpace(part), "*")
		for i, seg := range starParts {
			starParts[i] = url.PathEscape(seg)
		}
		outComma = append(outComma, strings.Join(starParts, "*"))
	}
	return strings.Join(outComma, ",")
}

// MatchNodeFilter reports whether nodeName matches filter (case-insensitive exact or glob match).
func MatchNodeFilter(nodeName, filter string) bool {
	flt := strings.ToLower(strings.TrimSpace(filter))
	if flt == "" {
		return true
	}
	cand := strings.ToLower(strings.TrimSpace(nodeName))
	if strings.ContainsAny(flt, "*?[") {
		matched, err := path.Match(flt, cand)
		return err == nil && matched
	}
	return cand == flt
}

// ErrNoUnassignedShards indicates `/_cluster/allocation/explain` found no unassigned shards.
var ErrNoUnassignedShards = errors.New("no unassigned shards found")

// Info queries `GET /` and detects Elasticsearch vs OpenSearch flavor and version.
func (c *Client) Info(ctx context.Context) (*ClusterInfo, error) {
	_, body, err := c.Do(ctx, "GET", "/", nil)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Name        string `json:"name"`
		ClusterName string `json:"cluster_name"`
		ClusterUUID string `json:"cluster_uuid"`
		Tagline     string `json:"tagline"`
		Version     struct {
			Number        string `json:"number"`
			Distribution  string `json:"distribution"`
			BuildFlavor   string `json:"build_flavor"`
			LuceneVersion string `json:"lucene_version"`
		} `json:"version"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		if bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) {
			return nil, exitcode.New(exitcode.Connection, "cluster endpoint returned HTML instead of JSON (check port, path, or SSO proxy)", nil)
		}
		return nil, exitcode.New(exitcode.BadRequest, "decode cluster info response", err)
	}

	flavor := FlavorUnknown
	dist := strings.ToLower(strings.TrimSpace(raw.Version.Distribution))
	tagline := strings.ToLower(strings.TrimSpace(raw.Tagline))
	switch {
	case dist == "opensearch" || strings.Contains(tagline, "opensearch"):
		flavor = FlavorOpenSearch
	case raw.Version.Number != "":
		flavor = FlavorElasticsearch
	}
	if flavor == FlavorOpenSearch && !strings.HasPrefix(strings.TrimSpace(raw.Version.Number), "1.") {
		c.useClusterManager.Store(true)
	}

	return &ClusterInfo{
		Name:         raw.Name,
		ClusterName:  raw.ClusterName,
		ClusterUUID:  raw.ClusterUUID,
		Flavor:       flavor,
		Version:      raw.Version.Number,
		Distribution: raw.Version.Distribution,
		BuildFlavor:  raw.Version.BuildFlavor,
		LuceneVer:    raw.Version.LuceneVersion,
		Tagline:      raw.Tagline,
	}, nil
}

func isMasterTimeoutError(status int, body []byte, err error) bool {
	if err == nil {
		return false
	}
	if status == http.StatusGatewayTimeout {
		return true
	}
	if status == http.StatusServiceUnavailable {
		lowerBody := strings.ToLower(string(body))
		lowerErr := strings.ToLower(err.Error())
		for _, kw := range []string{
			"master_not_discovered",
			"cluster_manager_not_discovered",
			"master_timeout",
			"cluster_manager_timeout",
			"cluster_block_exception",
			"no_master",
			"no_cluster_manager",
			"gateway_timeout",
		} {
			if strings.Contains(lowerBody, kw) || strings.Contains(lowerErr, kw) {
				return true
			}
		}
		return false
	}
	if status == 0 {
		if errors.Is(err, context.Canceled) {
			return false
		}
		lowerErr := strings.ToLower(err.Error())
		if strings.Contains(lowerErr, "context canceled") {
			return false
		}
		return errors.Is(err, context.DeadlineExceeded) ||
			strings.Contains(lowerErr, "context deadline exceeded") ||
			strings.Contains(lowerErr, "client.timeout") ||
			strings.Contains(lowerErr, "timeout awaiting response headers")
	}
	return false
}

func withLocalFallbackReserve(ctx context.Context) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok {
		return ctx, func() {}
	}
	rem := time.Until(dl)
	if rem <= 120*time.Millisecond {
		return ctx, func() {}
	}
	reserve := min(2*time.Second, rem/3)
	return context.WithTimeout(ctx, rem-reserve)
}

func decodeClusterHealth(body []byte) (*ClusterHealth, error) {
	var h ClusterHealth
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode cluster health response", err)
	}
	h.Status = strings.ToLower(strings.TrimSpace(h.Status))
	return &h, nil
}

// Health queries `GET /_cluster/health`.
func (c *Client) Health(ctx context.Context) (*ClusterHealth, error) {
	_, body, err := c.Do(ctx, "GET", "/_cluster/health", nil)
	if err != nil {
		return nil, err
	}
	return decodeClusterHealth(body)
}

// HealthResilient queries `GET /_cluster/health` and retries with `?local=true`
// when the elected master / cluster-manager is unreachable or timed out.
func (c *Client) HealthResilient(ctx context.Context) (*ClusterHealth, bool, error) {
	primaryCtx, cancel := withLocalFallbackReserve(ctx)
	defer cancel()

	status, body, err := c.Do(primaryCtx, "GET", "/_cluster/health", nil)
	if err == nil {
		h, derr := decodeClusterHealth(body)
		return h, false, derr
	}
	if ctx.Err() == nil && isMasterTimeoutError(status, body, err) {
		_, localBody, localErr := c.Do(ctx, "GET", "/_cluster/health?local=true", nil)
		if localErr == nil {
			h, derr := decodeClusterHealth(localBody)
			if derr != nil {
				return nil, false, derr
			}
			return h, true, nil
		}
	}
	return nil, false, err
}

func catIndicesPath(pattern string, local bool) string {
	reqPath := "/_cat/indices"
	escaped := escapeIndexPattern(pattern)
	if escaped != "" {
		reqPath += "/" + escaped
	}
	reqPath += "?format=json&bytes=b&h=health,status,index,pri,rep,docs.count,docs.deleted,store.size,pri.store.size"
	if escaped != "" {
		reqPath += "&expand_wildcards=all"
	}
	if local {
		reqPath += "&local=true"
	}
	return reqPath
}

func decodeCatIndices(body []byte) ([]IndexInfo, error) {
	var rows []struct {
		Health       FlexString `json:"health"`
		Status       FlexString `json:"status"`
		Index        FlexString `json:"index"`
		Pri          FlexString `json:"pri"`
		Rep          FlexString `json:"rep"`
		DocsCount    FlexString `json:"docs.count"`
		DocsDeleted  FlexString `json:"docs.deleted"`
		StoreSize    FlexString `json:"store.size"`
		PriStoreSize FlexString `json:"pri.store.size"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/indices response", err)
	}

	out := make([]IndexInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, IndexInfo{
			Index:         string(r.Index),
			Health:        strings.ToLower(strings.TrimSpace(string(r.Health))),
			Status:        strings.ToLower(strings.TrimSpace(string(r.Status))),
			Primary:       parseInt(r.Pri),
			Replica:       parseInt(r.Rep),
			DocsCount:     parseInt64(r.DocsCount),
			DocsDeleted:   parseInt64(r.DocsDeleted),
			StoreBytes:    parseInt64(r.StoreSize),
			PriStoreBytes: parseInt64(r.PriStoreSize),
		})
	}
	return out, nil
}

// CatIndices queries `/_cat/indices` with numeric byte/doc parsing, falling back to
// `/_resolve/index` when least-privilege RBAC denies `indices:monitor/stats` (HTTP 403).
func (c *Client) CatIndices(ctx context.Context, pattern string) ([]IndexInfo, error) {
	status, body, err := c.Do(ctx, "GET", catIndicesPath(pattern, false), nil)
	if err != nil {
		if status == http.StatusForbidden {
			return c.catIndicesFromResolveFallback(ctx, pattern, err)
		}
		return nil, err
	}
	return decodeCatIndices(body)
}

// CatIndicesResilient queries `/_cat/indices` and retries with `&local=true`
// when the elected master / cluster-manager is unreachable or timed out.
func (c *Client) CatIndicesResilient(ctx context.Context, pattern string) ([]IndexInfo, bool, error) {
	primaryCtx, cancel := withLocalFallbackReserve(ctx)
	defer cancel()

	status, body, err := c.Do(primaryCtx, "GET", catIndicesPath(pattern, false), nil)
	if err == nil {
		out, derr := decodeCatIndices(body)
		return out, false, derr
	}
	if status == http.StatusForbidden && ctx.Err() == nil {
		out, ferr := c.catIndicesFromResolveFallback(ctx, pattern, err)
		return out, false, ferr
	}
	if ctx.Err() == nil && isMasterTimeoutError(status, body, err) {
		_, localBody, localErr := c.Do(ctx, "GET", catIndicesPath(pattern, true), nil)
		if localErr == nil {
			out, derr := decodeCatIndices(localBody)
			if derr != nil {
				return nil, false, derr
			}
			return out, true, nil
		}
	}
	return nil, false, err
}

type resolvedIndexItem struct {
	name   string
	status string
}

type indexShardCounts struct {
	pri int
	rep int
}

type clusterHealthIndexSummary struct {
	Status           string `json:"status"`
	NumberOfShards   int    `json:"number_of_shards"`
	NumberOfReplicas int    `json:"number_of_replicas"`
}

func (c *Client) catIndicesFromResolveFallback(ctx context.Context, pattern string, origErr error) ([]IndexInfo, error) {
	escaped := escapeIndexPattern(pattern)
	if escaped == "" {
		escaped = "*"
	}
	items, ok := c.resolveAuthorizedIndices(ctx, escaped)
	if !ok {
		return nil, origErr
	}
	if len(items) == 0 {
		return []IndexInfo{}, nil
	}

	var (
		settingsMap map[string]indexShardCounts
		healthMap   map[string]clusterHealthIndexSummary
		wg          sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		settingsMap = c.fetchSettingsShardCounts(ctx, escaped)
	}()
	go func() {
		defer wg.Done()
		healthMap = c.fetchClusterHealthIndexMap(ctx, escaped)
	}()
	wg.Wait()

	out := make([]IndexInfo, 0, len(items))
	for _, it := range items {
		info := IndexInfo{
			Index:  it.name,
			Status: it.status,
		}
		sc, hasSettings := settingsMap[it.name]
		if hasSettings {
			info.Primary = sc.pri
			info.Replica = sc.rep
		}
		if he, hasHealth := healthMap[it.name]; hasHealth {
			if info.Status != "close" {
				info.Health = strings.ToLower(strings.TrimSpace(he.Status))
			}
			if !hasSettings {
				info.Primary = he.NumberOfShards
				info.Replica = he.NumberOfReplicas
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Index < out[j].Index
	})
	return out, nil
}

func (c *Client) resolveAuthorizedIndices(ctx context.Context, escaped string) ([]resolvedIndexItem, bool) {
	reqPath := "/_resolve/index/" + escaped + "?expand_wildcards=open,closed"
	status, _, body, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil || status != http.StatusOK || len(bytes.TrimSpace(body)) == 0 {
		return nil, false
	}
	items, extraNames, ok := c.parseResolveIndexPayload(body)
	if !ok {
		return nil, false
	}
	if len(items) == 0 && len(extraNames) > 0 && len(extraNames) <= 150 {
		backingPath := "/_resolve/index/" + escapeIndexPattern(strings.Join(extraNames, ",")) + "?expand_wildcards=open,closed"
		bStatus, _, bBody, _, bErr := c.doHTTP(ctx, "GET", backingPath, nil)
		if bErr == nil && bStatus == http.StatusOK {
			if bItems, _, bOK := c.parseResolveIndexPayload(bBody); bOK && len(bItems) > 0 {
				return bItems, true
			}
		}
	}
	for _, extra := range extraNames {
		items = append(items, resolvedIndexItem{name: extra, status: "open"})
	}
	return items, true
}

func (c *Client) parseResolveIndexPayload(body []byte) ([]resolvedIndexItem, []string, bool) {
	var raw struct {
		Indices []struct {
			Name       string   `json:"name"`
			Attributes []string `json:"attributes"`
		} `json:"indices"`
		Aliases []struct {
			Indices []string `json:"indices"`
		} `json:"aliases"`
		DataStreams []struct {
			BackingIndices []string `json:"backing_indices"`
		} `json:"data_streams"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || raw.Indices == nil {
		return nil, nil, false
	}

	seen := make(map[string]struct{}, len(raw.Indices))
	items := make([]resolvedIndexItem, 0, len(raw.Indices))
	for _, entry := range raw.Indices {
		clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Name)))
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		items = append(items, resolvedIndexItem{
			name:   clean,
			status: resolveAttributesToCatStatus(entry.Attributes),
		})
	}

	extra := make([]string, 0, len(raw.Aliases)+len(raw.DataStreams))
	addExtra := func(names []string) {
		for _, n := range names {
			clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(n)))
			if clean == "" {
				continue
			}
			if _, dup := seen[clean]; dup {
				continue
			}
			seen[clean] = struct{}{}
			extra = append(extra, clean)
		}
	}
	for _, al := range raw.Aliases {
		addExtra(al.Indices)
	}
	for _, ds := range raw.DataStreams {
		addExtra(ds.BackingIndices)
	}
	sort.Strings(extra)
	return items, extra, true
}

func resolveAttributesToCatStatus(attrs []string) string {
	for _, attr := range attrs {
		a := strings.ToLower(strings.TrimSpace(attr))
		if a == "closed" || a == "close" {
			return "close"
		}
	}
	return "open"
}

func (c *Client) fetchSettingsShardCounts(ctx context.Context, escaped string) map[string]indexShardCounts {
	reqPath := "/" + escaped + "/_settings?expand_wildcards=open,closed&ignore_unavailable=true&flat_settings=true"
	status, _, body, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil || status != http.StatusOK || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var raw map[string]struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || len(raw) == 0 {
		return nil
	}
	out := make(map[string]indexShardCounts, len(raw))
	for rawIdx, entry := range raw {
		clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawIdx)))
		if clean == "" || len(entry.Settings) == 0 {
			continue
		}
		if sc, ok := extractIndexShardCounts(entry.Settings); ok {
			out[clean] = sc
		}
	}
	return out
}

func extractIndexShardCounts(settings map[string]json.RawMessage) (indexShardCounts, bool) {
	var priRaw, repRaw json.RawMessage
	_, hasFlatPri := settings["index.number_of_shards"]
	_, hasFlatRep := settings["index.number_of_replicas"]
	if hasFlatPri || hasFlatRep {
		priRaw = settings["index.number_of_shards"]
		repRaw = settings["index.number_of_replicas"]
	} else if nestedRaw, ok := settings["index"]; ok {
		var nested struct {
			Pri FlexString `json:"number_of_shards"`
			Rep FlexString `json:"number_of_replicas"`
		}
		if json.Unmarshal(nestedRaw, &nested) == nil && (nested.Pri != "" || nested.Rep != "") {
			return indexShardCounts{pri: parseInt(nested.Pri), rep: parseInt(nested.Rep)}, true
		}
		return indexShardCounts{}, false
	} else {
		return indexShardCounts{}, false
	}

	var priFS, repFS FlexString
	if len(priRaw) > 0 {
		_ = json.Unmarshal(priRaw, &priFS)
	}
	if len(repRaw) > 0 {
		_ = json.Unmarshal(repRaw, &repFS)
	}
	return indexShardCounts{pri: parseInt(priFS), rep: parseInt(repFS)}, true
}

func (c *Client) fetchClusterHealthIndexMap(ctx context.Context, escaped string) map[string]clusterHealthIndexSummary {
	reqPath := "/_cluster/health/" + escaped + "?level=indices&expand_wildcards=open,closed"
	status, _, body, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err == nil && status == http.StatusBadRequest {
		status, _, body, _, err = c.doHTTP(ctx, "GET", "/_cluster/health/"+escaped+"?level=indices", nil)
	}
	if err != nil || status != http.StatusOK || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var raw struct {
		Indices map[string]clusterHealthIndexSummary `json:"indices"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || len(raw.Indices) == 0 {
		return nil
	}
	out := make(map[string]clusterHealthIndexSummary, len(raw.Indices))
	for rawIdx, entry := range raw.Indices {
		clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawIdx)))
		if clean != "" {
			out[clean] = entry
		}
	}
	return out
}

func catShardsPath(index string, local bool) string {
	reqPath := "/_cat/shards"
	escaped := escapeIndexPattern(index)
	if escaped != "" {
		reqPath += "/" + escaped
	}
	reqPath += "?format=json&bytes=b&h=index,shard,prirep,state,docs,store,node,unassigned.reason"
	if local {
		reqPath += "&local=true"
	}
	return reqPath
}

func decodeCatShards(body []byte) ([]ShardInfo, error) {
	var rows []struct {
		Index            FlexString `json:"index"`
		Shard            FlexString `json:"shard"`
		PriRep           FlexString `json:"prirep"`
		State            FlexString `json:"state"`
		Docs             FlexString `json:"docs"`
		Store            FlexString `json:"store"`
		Node             FlexString `json:"node"`
		UnassignedReason FlexString `json:"unassigned.reason"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/shards response", err)
	}

	out := make([]ShardInfo, 0, len(rows))
	for _, r := range rows {
		prirep := strings.ToLower(strings.TrimSpace(string(r.PriRep)))
		out = append(out, ShardInfo{
			Index:            string(r.Index),
			Shard:            parseInt(r.Shard),
			Primary:          prirep == "p",
			PriRep:           prirep,
			State:            strings.ToUpper(strings.TrimSpace(string(r.State))),
			Docs:             parseInt64(r.Docs),
			StoreBytes:       parseInt64(r.Store),
			Node:             normalizeCatDash(string(r.Node)),
			UnassignedReason: normalizeCatDash(string(r.UnassignedReason)),
		})
	}
	return out, nil
}

func catShardsRoutingPath(pattern string) string {
	reqPath := "/_cat/shards"
	escaped := escapeIndexPattern(pattern)
	if escaped != "" {
		reqPath += "/" + escaped
	}
	reqPath += "?format=json&h=index,shard,prirep,state,node,unassigned.reason"
	return reqPath
}

// CatShardsRouting queries `/_cat/shards` with routing-only columns so shard placement
// is read from cluster state without scattering stats requests across data nodes.
// When `/_cat/shards` returns HTTP 403 under least-privilege RBAC, it falls back to
// `/_cluster/health?level=shards`.
func (c *Client) CatShardsRouting(ctx context.Context, pattern string) ([]ShardInfo, error) {
	status, body, err := c.Do(ctx, "GET", catShardsRoutingPath(pattern), nil)
	if err != nil {
		if status == http.StatusForbidden {
			return c.catShardsFromClusterHealthFallback(ctx, pattern, err)
		}
		return nil, err
	}
	return decodeCatShards(body)
}

// CatShards queries `/_cat/shards` optionally scoped to an index pattern, falling back
// to `/_cluster/health?level=shards` when `/_cat/shards` returns HTTP 403.
func (c *Client) CatShards(ctx context.Context, index string) ([]ShardInfo, error) {
	status, body, err := c.Do(ctx, "GET", catShardsPath(index, false), nil)
	if err != nil {
		if status == http.StatusForbidden {
			return c.catShardsFromClusterHealthFallback(ctx, index, err)
		}
		return nil, err
	}
	return decodeCatShards(body)
}

// CatShardsResilient queries `/_cat/shards` and retries with `&local=true`
// when the elected master / cluster-manager is unreachable or timed out.
func (c *Client) CatShardsResilient(ctx context.Context, index string) ([]ShardInfo, bool, error) {
	primaryCtx, cancel := withLocalFallbackReserve(ctx)
	defer cancel()

	status, body, err := c.Do(primaryCtx, "GET", catShardsPath(index, false), nil)
	if err == nil {
		out, derr := decodeCatShards(body)
		return out, false, derr
	}
	if status == http.StatusForbidden && ctx.Err() == nil {
		out, ferr := c.catShardsFromClusterHealthFallback(ctx, index, err)
		return out, false, ferr
	}
	if ctx.Err() == nil && isMasterTimeoutError(status, body, err) {
		_, localBody, localErr := c.Do(ctx, "GET", catShardsPath(index, true), nil)
		if localErr == nil {
			out, derr := decodeCatShards(localBody)
			if derr != nil {
				return nil, false, derr
			}
			return out, true, nil
		}
	}
	return nil, false, err
}

type clusterHealthShardSlot struct {
	Status             string `json:"status"`
	PrimaryActive      bool   `json:"primary_active"`
	ActiveShards       int    `json:"active_shards"`
	RelocatingShards   int    `json:"relocating_shards"`
	InitializingShards int    `json:"initializing_shards"`
	UnassignedShards   int    `json:"unassigned_shards"`
}

const (
	maxSynthesizedShardsPerCluster = 65536
	maxSynthesizedShardInitCap     = 4096
)

func (c *Client) catShardsFromClusterHealthFallback(ctx context.Context, index string, origErr error) ([]ShardInfo, error) {
	reqPath := "/_cluster/health?level=shards"
	if escaped := escapeIndexPattern(index); escaped != "" {
		reqPath = "/_cluster/health/" + escaped + "?level=shards"
	}
	status, _, body, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil || status != http.StatusOK || len(bytes.TrimSpace(body)) == 0 {
		return nil, origErr
	}

	var raw struct {
		Indices map[string]struct {
			Shards map[string]clusterHealthShardSlot `json:"shards"`
		} `json:"indices"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || raw.Indices == nil {
		return nil, origErr
	}

	idxNames := make([]string, 0, len(raw.Indices))
	for k := range raw.Indices {
		idxNames = append(idxNames, k)
	}
	sort.Strings(idxNames)

	out := make([]ShardInfo, 0, min(len(idxNames), maxSynthesizedShardInitCap))
	remaining := maxSynthesizedShardsPerCluster
	for _, rawIdx := range idxNames {
		if remaining <= 0 {
			break
		}
		cleanIdx := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawIdx)))
		if cleanIdx == "" {
			continue
		}
		shardMap := raw.Indices[rawIdx].Shards
		if len(shardMap) == 0 {
			continue
		}
		type numberedSlot struct {
			num  int
			slot clusterHealthShardSlot
		}
		slots := make([]numberedSlot, 0, len(shardMap))
		for k, slot := range shardMap {
			num, perr := strconv.Atoi(strings.TrimSpace(k))
			if perr != nil {
				continue
			}
			slots = append(slots, numberedSlot{num: num, slot: slot})
		}
		sort.Slice(slots, func(i, j int) bool {
			return slots[i].num < slots[j].num
		})
		for _, ns := range slots {
			if remaining <= 0 {
				break
			}
			synth := synthesizeShardInfosBounded(cleanIdx, ns.num, ns.slot, remaining)
			out = append(out, synth...)
			remaining -= len(synth)
		}
	}
	return out, nil
}

func synthesizeShardInfosBounded(idxName string, shardNum int, slot clusterHealthShardSlot, budget int) []ShardInfo {
	if budget <= 0 {
		return nil
	}
	active := min(max(0, slot.ActiveShards), budget)
	rem := max(0, budget-active)
	initShards := min(max(0, slot.InitializingShards), rem)
	rem = max(0, rem-initShards)
	unassigned := min(max(0, slot.UnassignedShards), rem)

	total := max(1, active+initShards+unassigned)
	out := make([]ShardInfo, 0, min(total, maxSynthesizedShardInitCap))
	if slot.PrimaryActive {
		activeReplicas := max(0, active-1)
		relocReplicas := min(max(0, slot.RelocatingShards), activeReplicas)
		priState := "STARTED"
		if slot.RelocatingShards > activeReplicas {
			priState = "RELOCATING"
		}
		out = append(out, ShardInfo{
			Index:   idxName,
			Shard:   shardNum,
			Primary: true,
			PriRep:  "p",
			State:   priState,
		})
		for i := 0; i < activeReplicas-relocReplicas && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "STARTED"})
		}
		for i := 0; i < relocReplicas && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "RELOCATING"})
		}
		for i := 0; i < initShards && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "INITIALIZING"})
		}
		for i := 0; i < unassigned && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "UNASSIGNED"})
		}
		return out
	}

	if unassigned > 0 {
		out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: true, PriRep: "p", State: "UNASSIGNED"})
		for i := 0; i < unassigned-1 && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "UNASSIGNED"})
		}
		for i := 0; i < initShards && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "INITIALIZING"})
		}
		return out
	}

	if initShards > 0 {
		out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: true, PriRep: "p", State: "INITIALIZING"})
		for i := 0; i < initShards-1 && len(out) < budget; i++ {
			out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: false, PriRep: "r", State: "INITIALIZING"})
		}
		return out
	}

	out = append(out, ShardInfo{Index: idxName, Shard: shardNum, Primary: true, PriRep: "p", State: "UNASSIGNED"})
	return out
}

// CatNodeShardCounts queries `/_cat/allocation` for lightweight O(nodes) shard counts,
// falling back to `/_cat/shards` only if `/_cat/allocation` is unavailable.
func (c *Client) CatNodeShardCounts(ctx context.Context) (map[string]int, error) {
	status, body, err := c.Do(ctx, "GET", "/_cat/allocation?format=json&h=node,shards", nil)
	if err == nil {
		var rows []struct {
			Node   FlexString `json:"node"`
			Shards FlexString `json:"shards"`
		}
		if uerr := json.Unmarshal(body, &rows); uerr == nil {
			counts := make(map[string]int, len(rows))
			for _, r := range rows {
				n := normalizeCatDash(string(r.Node))
				if n != "" && !strings.EqualFold(n, "UNASSIGNED") {
					counts[n] = parseInt(r.Shards)
				}
			}
			return counts, nil
		}
	}
	if status != http.StatusNotFound && status != http.StatusBadRequest {
		return nil, err
	}
	shards, serr := c.CatShards(ctx, "")
	if serr != nil {
		return nil, serr
	}
	return CountShardsByNode(shards), nil
}

// CountShardsByNode tallies allocated (including relocating) shards per source node name.
func CountShardsByNode(shards []ShardInfo) map[string]int {
	counts := make(map[string]int)
	for _, sh := range shards {
		n := strings.TrimSpace(sh.Node)
		if n == "" {
			continue
		}
		if arrowIdx := strings.Index(n, " -> "); arrowIdx > 0 {
			n = strings.TrimSpace(n[:arrowIdx])
		}
		if n != "" {
			counts[n]++
		}
	}
	return counts
}

func catNodesPath(useClusterManager bool) string {
	col := "master"
	if useClusterManager {
		col = "cluster_manager"
	}
	return "/_cat/nodes?format=json&bytes=b&h=name,ip,node.role," + col + ",cpu,load_1m,heap.percent,ram.percent,disk.used_percent,disk.avail,disk.total"
}

func isCatNodesColumnError(status int, body []byte, err error, col string) bool {
	if status != http.StatusBadRequest {
		var ce *exitcode.CodedError
		if !errors.As(err, &ce) || ce == nil || ce.Code != exitcode.BadRequest {
			return false
		}
	}
	return strings.Contains(strings.ToLower(string(body)), col) ||
		strings.Contains(strings.ToLower(err.Error()), col)
}

// CatNodes queries `/_cat/nodes` across Elasticsearch and OpenSearch clusters.
func (c *Client) CatNodes(ctx context.Context) ([]NodeInfo, error) {
	useCM := c.useClusterManager.Load()
	status, body, err := c.Do(ctx, "GET", catNodesPath(useCM), nil)
	if err != nil {
		if !useCM && isCatNodesColumnError(status, body, err, "master") {
			c.useClusterManager.Store(true)
			_, body, err = c.Do(ctx, "GET", catNodesPath(true), nil)
		} else if useCM && isCatNodesColumnError(status, body, err, "cluster_manager") {
			c.useClusterManager.Store(false)
			_, body, err = c.Do(ctx, "GET", catNodesPath(false), nil)
		}
	}
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Name            FlexString `json:"name"`
		IP              FlexString `json:"ip"`
		NodeRole        FlexString `json:"node.role"`
		Master          FlexString `json:"master"`
		ClusterManager  FlexString `json:"cluster_manager"`
		CPU             FlexString `json:"cpu"`
		Load1m          FlexString `json:"load_1m"`
		HeapPercent     FlexString `json:"heap.percent"`
		RAMPercent      FlexString `json:"ram.percent"`
		DiskUsedPercent FlexString `json:"disk.used_percent"`
		DiskAvail       FlexString `json:"disk.avail"`
		DiskTotal       FlexString `json:"disk.total"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/nodes response", err)
	}

	out := make([]NodeInfo, 0, len(rows))
	for _, r := range rows {
		isMaster := strings.TrimSpace(string(r.Master)) == "*" ||
			strings.TrimSpace(string(r.ClusterManager)) == "*"
		out = append(out, NodeInfo{
			Name:            string(r.Name),
			IP:              string(r.IP),
			Role:            string(r.NodeRole),
			Master:          isMaster,
			CPUPercent:      parseFloat64(r.CPU),
			Load1m:          parseFloat64(r.Load1m),
			HeapPercent:     parseFloat64(r.HeapPercent),
			RAMPercent:      parseFloat64(r.RAMPercent),
			DiskUsedPercent: parseFloat64(r.DiskUsedPercent),
			DiskAvailBytes:  parseInt64(r.DiskAvail),
			DiskTotalBytes:  parseInt64(r.DiskTotal),
		})
	}
	return out, nil
}

// CatTasks queries `/_cat/tasks?format=json&detailed=true` and sorts longest tasks first.
func (c *Client) CatTasks(ctx context.Context) ([]TaskInfo, error) {
	reqPath := "/_cat/tasks?format=json&detailed=true&h=action,task_id,parent_task_id,type,start_time,timestamp,running_time,node,description"
	_, body, err := c.Do(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Action       FlexString `json:"action"`
		TaskID       FlexString `json:"task_id"`
		ParentTaskID FlexString `json:"parent_task_id"`
		Type         FlexString `json:"type"`
		StartTime    FlexString `json:"start_time"`
		Timestamp    FlexString `json:"timestamp"`
		RunningTime  FlexString `json:"running_time"`
		Node         FlexString `json:"node"`
		Description  FlexString `json:"description"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/tasks response", err)
	}

	out := make([]TaskInfo, 0, len(rows))
	for _, r := range rows {
		rt := strings.TrimSpace(string(r.RunningTime))
		start := strings.TrimSpace(string(r.Timestamp))
		if start == "" {
			start = strings.TrimSpace(string(r.StartTime))
		}
		out = append(out, TaskInfo{
			Node:          strings.TrimSpace(string(r.Node)),
			TaskID:        strings.TrimSpace(string(r.TaskID)),
			ParentTaskID:  normalizeCatDash(string(r.ParentTaskID)),
			Action:        strings.TrimSpace(string(r.Action)),
			Type:          strings.TrimSpace(string(r.Type)),
			StartTime:     start,
			RunningTime:   rt,
			RunningTimeNs: parseRunningTimeNs(rt),
			Description:   strings.TrimSpace(string(r.Description)),
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].RunningTimeNs > out[j].RunningTimeNs
	})
	return out, nil
}

func parseRunningTimeNs(raw string) int64 {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"nanos", 1},
		{"ns", 1},
		{"micros", 1e3},
		{"µs", 1e3},
		{"μs", 1e3},
		{"us", 1e3},
		{"ms", 1e6},
		{"s", 1e9},
		{"m", 60 * 1e9},
		{"h", 3600 * 1e9},
		{"d", 86400 * 1e9},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			num := strings.TrimSpace(strings.TrimSuffix(s, u.suffix))
			if v, err := strconv.ParseFloat(num, 64); err == nil {
				return int64(v * u.mult)
			}
		}
	}
	return 0
}

// AllocationExplain queries `/_cluster/allocation/explain`.
// When req is nil or req.Index is empty, GET is used to explain the first unassigned shard;
// if none exist, (nil, ErrNoUnassignedShards) is returned.
func (c *Client) AllocationExplain(ctx context.Context, req *ExplainRequest) (*AllocationExplain, error) {
	method := "GET"
	var bodyBytes []byte
	if req != nil && strings.TrimSpace(req.Index) != "" {
		method = "POST"
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, exitcode.New(exitcode.BadRequest, "encode allocation explain request", err)
		}
		bodyBytes = encoded
	}

	status, _, respBytes, _, err := c.doHTTP(ctx, method, "/_cluster/allocation/explain", bodyBytes)
	if err != nil {
		return nil, err
	}
	if status == 400 && strings.Contains(strings.ToLower(string(respBytes)), "unable to find any unassigned shards") {
		return nil, ErrNoUnassignedShards
	}
	if err := c.mapHTTPError(status, respBytes, "/_cluster/allocation/explain"); err != nil {
		return nil, err
	}

	var exp AllocationExplain
	if err := json.Unmarshal(respBytes, &exp); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode allocation explain response", err)
	}
	return &exp, nil
}

func (c *Client) fetchIndexMetadataJSON(ctx context.Context, index, endpointSuffix string) ([]byte, error) {
	trimmed := strings.TrimSpace(index)
	escaped := escapeIndexPattern(trimmed)
	if escaped == "" {
		return nil, exitcode.New(exitcode.BadRequest, "index name or pattern is required", nil)
	}
	basePath := "/" + escaped + "/" + endpointSuffix
	if hasDotOrDataStreamTarget(trimmed) {
		_, body, err := c.Do(ctx, "GET", basePath+"?expand_wildcards=all", nil)
		return body, err
	}
	if strings.Contains(trimmed, "*") {
		_, body, err := c.Do(ctx, "GET", basePath+"?expand_wildcards=open", nil)
		if err != nil || !isEmptyJSONPayload(body) {
			return body, err
		}
		_, body, err = c.Do(ctx, "GET", basePath+"?expand_wildcards=open,closed", nil)
		return body, err
	}
	_, body, err := c.Do(ctx, "GET", basePath, nil)
	return body, err
}

// IndexMappings returns the decoded `/<index>/_mapping` response.
func (c *Client) IndexMappings(ctx context.Context, index string) (map[string]any, error) {
	body, err := c.fetchIndexMetadataJSON(ctx, index, "_mapping")
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := unmarshalJSONUseNumber(body, &out); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode index mappings", err)
	}
	return out, nil
}

// IndexSettings returns the decoded `/<index>/_settings` response with sensitive settings scrubbed.
func (c *Client) IndexSettings(ctx context.Context, index string) (map[string]any, error) {
	body, err := c.fetchIndexMetadataJSON(ctx, index, "_settings")
	if err != nil {
		return nil, err
	}
	body = redact.ScrubSensitiveJSON(body)
	var out map[string]any
	if err := unmarshalJSONUseNumber(body, &out); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode index settings", err)
	}
	return out, nil
}

// IndexAliases queries `/<target>/_alias?expand_wildcards=open,closed&ignore_unavailable=true`
// for exact target-scoped alias bindings.
func (c *Client) IndexAliases(ctx context.Context, target string) ([]AliasInfo, error) {
	escaped := escapeIndexPattern(target)
	if escaped == "" {
		return nil, exitcode.New(exitcode.BadRequest, "index or alias target is required", nil)
	}
	reqPath := "/" + escaped + "/_alias?expand_wildcards=open,closed&ignore_unavailable=true"
	_, body, err := c.Do(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(body) {
		return []AliasInfo{}, nil
	}

	var raw map[string]struct {
		Aliases map[string]struct {
			IsWriteIndex  *bool           `json:"is_write_index"`
			Filter        json.RawMessage `json:"filter"`
			IndexRouting  FlexString      `json:"index_routing"`
			SearchRouting FlexString      `json:"search_routing"`
			Routing       FlexString      `json:"routing"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _alias response", err)
	}

	out := make([]AliasInfo, 0, len(raw))
	for idxName, entry := range raw {
		cleanIdx := strings.TrimSpace(idxName)
		for aliasName, meta := range entry.Aliases {
			cleanAlias := strings.TrimSpace(aliasName)
			if cleanAlias == "" {
				continue
			}
			trimmedFilter := bytes.TrimSpace(meta.Filter)
			hasFilter := len(trimmedFilter) > 0 &&
				!bytes.Equal(trimmedFilter, []byte("null")) &&
				!bytes.Equal(trimmedFilter, []byte("{}"))
			routingIdx := strings.TrimSpace(string(meta.IndexRouting))
			if routingIdx == "" {
				routingIdx = strings.TrimSpace(string(meta.Routing))
			}
			routingSearch := strings.TrimSpace(string(meta.SearchRouting))
			if routingSearch == "" {
				routingSearch = strings.TrimSpace(string(meta.Routing))
			}
			out = append(out, AliasInfo{
				Alias:         cleanAlias,
				Index:         cleanIdx,
				IsWriteIndex:  meta.IsWriteIndex != nil && *meta.IsWriteIndex,
				HasFilter:     hasFilter,
				RoutingIndex:  routingIdx,
				RoutingSearch: routingSearch,
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Alias != out[j].Alias {
			return out[i].Alias < out[j].Alias
		}
		return out[i].Index < out[j].Index
	})
	return out, nil
}

// ExecutePPL executes a read-only Piped Processing Language query across OpenSearch
// (`/_plugins/_ppl`, `/_opendistro/_ppl`) and generic `/_ppl` endpoints.
func (c *Client) ExecutePPL(ctx context.Context, query string) ([]byte, error) {
	if strings.TrimSpace(query) == "" {
		return nil, exitcode.New(exitcode.BadRequest, "PPL query is required", nil)
	}
	payload, err := json.Marshal(struct {
		Query string `json:"query"`
	}{Query: query})
	if err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "encode PPL query body", err)
	}

	endpoints := []string{"/_plugins/_ppl", "/_opendistro/_ppl", "/_ppl"}
	var lastStatus int
	var lastBody []byte
	var lastPath string
	for i, ep := range endpoints {
		status, _, respBytes, _, reqErr := c.doHTTP(ctx, "POST", ep, payload)
		if reqErr != nil {
			return nil, reqErr
		}
		if status >= 200 && status < 300 {
			return respBytes, nil
		}
		lastStatus, lastBody, lastPath = status, respBytes, ep
		if i < len(endpoints)-1 && isMissingPPLEndpoint(status, respBytes) {
			continue
		}
		return nil, c.mapHTTPError(status, respBytes, ep)
	}
	return nil, c.mapHTTPError(lastStatus, lastBody, lastPath)
}

func isMissingPPLEndpoint(status int, body []byte) bool {
	switch status {
	case http.StatusMethodNotAllowed, http.StatusGone, http.StatusNotImplemented:
		return true
	case http.StatusNotFound:
		lower := strings.ToLower(string(body))
		if strings.Contains(lower, "index_not_found") || strings.Contains(lower, "nosuchindex") || strings.Contains(lower, "no such index") {
			return false
		}
		return true
	case http.StatusBadRequest:
		lower := strings.ToLower(string(body))
		return strings.Contains(lower, "no handler found") ||
			strings.Contains(lower, "invalid_index_name_exception") ||
			strings.Contains(lower, "[_plugins]") ||
			strings.Contains(lower, "[_opendistro]") ||
			strings.Contains(lower, "[_ppl]")
	default:
		return false
	}
}

// SearchOptions configures optional overrides for Client.SearchWithOptions.
type SearchOptions struct {
	Index        string
	Query        string
	DSL          []byte
	Size         int
	SizeExplicit bool
	Sort         string
	Fields       []string
}

// Search executes a read-only query against `<index>/_search`.
func (c *Client) Search(ctx context.Context, index, q string, dsl []byte, size int, sortExpr string, fields []string) (*SearchResponse, error) {
	if size <= 0 {
		size = 10
	}
	return c.SearchWithOptions(ctx, SearchOptions{
		Index:  index,
		Query:  q,
		DSL:    dsl,
		Size:   size,
		Sort:   sortExpr,
		Fields: fields,
	})
}

func hasDotOrDataStreamTarget(trimmedIdx string) bool {
	if strings.HasPrefix(trimmedIdx, ".") || strings.Contains(trimmedIdx, ",.") || strings.Contains(trimmedIdx, ".ds-") {
		return true
	}
	for _, part := range strings.Split(trimmedIdx, ",") {
		if strings.HasPrefix(strings.TrimSpace(part), ".") {
			return true
		}
	}
	return false
}

func isClosedIndexSearchError(status int, body []byte, err error) bool {
	if status != http.StatusBadRequest {
		return false
	}
	if strings.Contains(strings.ToLower(string(body)), "index_closed_exception") {
		return true
	}
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "index_closed_exception")
}

// SearchWithOptions executes a read-only query with explicit size/zero-hit support.
func (c *Client) SearchWithOptions(ctx context.Context, opts SearchOptions) (*SearchResponse, error) {
	size := opts.Size
	if size < 0 {
		size = 10
	}

	trimmedIdx := strings.TrimSpace(opts.Index)
	basePath := "/_search"
	if escaped := escapeIndexPattern(trimmedIdx); escaped != "" {
		basePath = "/" + escaped + "/_search"
	}

	params := url.Values{}
	hasDotOrDataStream := hasDotOrDataStreamTarget(trimmedIdx)
	if trimmedIdx == "" || trimmedIdx == "_all" || strings.Contains(trimmedIdx, "*") || strings.Contains(trimmedIdx, ",") || hasDotOrDataStream {
		params.Set("ignore_unavailable", "true")
		if hasDotOrDataStream {
			params.Set("expand_wildcards", "open,hidden")
		} else {
			params.Set("expand_wildcards", "open")
		}
	}
	if len(bytes.TrimSpace(opts.DSL)) == 0 && strings.TrimSpace(opts.Query) != "" {
		params.Set("q", opts.Query)
	}
	if strings.TrimSpace(opts.Sort) != "" {
		params.Set("sort", strings.TrimSpace(opts.Sort))
	}
	if len(opts.Fields) > 0 {
		params.Set("_source_includes", strings.Join(opts.Fields, ","))
	}

	method, reqBody, err := buildSearchMethodAndBody(opts, size, params)
	if err != nil {
		return nil, err
	}

	fullPath := basePath
	if encodedParams := params.Encode(); encodedParams != "" {
		fullPath += "?" + encodedParams
	}

	status, respBytes, err := c.Do(ctx, method, fullPath, reqBody)
	retriedClosed := false
	origErr := err
	if err != nil && params.Get("ignore_unavailable") != "true" && isClosedIndexSearchError(status, respBytes, err) {
		retriedClosed = true
		params.Set("ignore_unavailable", "true")
		params.Set("expand_wildcards", "open,hidden")
		retryPath := basePath + "?" + params.Encode()
		_, respBytes, err = c.Do(ctx, method, retryPath, reqBody)
		if err != nil {
			return nil, origErr
		}
	}
	if err != nil {
		return nil, err
	}

	respBytes = c.scrubResponseJSONValues(respBytes)

	var raw rawSearchPayload
	if err := unmarshalJSONUseNumber(respBytes, &raw); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode search response", err)
	}

	totalHits, totalRel := parseSearchTotal(raw.Hits.Total)
	if retriedClosed && raw.Shards.Total == 0 && len(raw.Hits.Hits) == 0 && totalHits == 0 {
		return nil, origErr
	}
	shardHealth := c.extractSearchShards(&raw.Shards)

	return &SearchResponse{
		Took:         raw.Took,
		TimedOut:     raw.TimedOut,
		TotalHits:    totalHits,
		TotalRel:     totalRel,
		Hits:         raw.Hits.Hits,
		Aggregations: raw.Aggregations,
		Shards:       shardHealth,
		RawResponse:  respBytes,
		ShardTotal:   raw.Shards.Total,
		ShardFailed:  raw.Shards.Failed,
		ShardSkipped: raw.Shards.Skipped,
	}, nil
}

func buildSearchMethodAndBody(opts SearchOptions, size int, params url.Values) (string, []byte, error) {
	if len(bytes.TrimSpace(opts.DSL)) == 0 {
		params.Set("size", strconv.Itoa(size))
		return "GET", nil, nil
	}
	var payload map[string]any
	if err := unmarshalJSONUseNumber(opts.DSL, &payload); err != nil {
		return "", nil, exitcode.New(exitcode.BadRequest, "invalid JSON DSL query body", err)
	}
	if payload == nil {
		return "", nil, exitcode.New(exitcode.BadRequest, "JSON DSL query body must be an object", nil)
	}
	if _, hasSize := payload["size"]; !hasSize || opts.SizeExplicit {
		payload["size"] = size
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", nil, exitcode.New(exitcode.BadRequest, "encode search DSL body", err)
	}
	return "POST", encoded, nil
}

type rawSearchShards struct {
	Total      int `json:"total"`
	Successful int `json:"successful"`
	Skipped    int `json:"skipped"`
	Failed     int `json:"failed"`
	Failures   []struct {
		Shard  int    `json:"shard"`
		Index  string `json:"index"`
		Node   string `json:"node"`
		Reason struct {
			Type     string `json:"type"`
			Reason   string `json:"reason"`
			CausedBy *struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"caused_by"`
		} `json:"reason"`
	} `json:"failures"`
}

type rawSearchPayload struct {
	Took     int64           `json:"took"`
	TimedOut bool            `json:"timed_out"`
	Shards   rawSearchShards `json:"_shards"`
	Hits     struct {
		Total json.RawMessage `json:"total"`
		Hits  []SearchHit     `json:"hits"`
	} `json:"hits"`
	Aggregations map[string]any `json:"aggregations"`
}

func (c *Client) extractSearchShards(shards *rawSearchShards) *SearchShards {
	if shards == nil || shards.Failed <= 0 {
		return nil
	}
	failures := make([]SearchShardFailure, 0, len(shards.Failures))
	for _, f := range shards.Failures {
		reason := strings.TrimSpace(f.Reason.Reason)
		if reason == "" {
			reason = strings.TrimSpace(f.Reason.Type)
		}
		if f.Reason.CausedBy != nil {
			cause := strings.TrimSpace(f.Reason.CausedBy.Reason)
			if cause == "" {
				cause = strings.TrimSpace(f.Reason.CausedBy.Type)
			}
			if cause != "" && !strings.Contains(reason, cause) {
				if reason != "" {
					reason += " (caused_by: " + cause + ")"
				} else {
					reason = cause
				}
			}
		}
		failures = append(failures, SearchShardFailure{
			Shard:  f.Shard,
			Index:  redact.SanitizeInline(c.scrub(f.Index)),
			Node:   redact.SanitizeInline(c.scrub(f.Node)),
			Reason: redact.SanitizeInline(c.scrub(reason)),
		})
	}
	return &SearchShards{
		Total:      shards.Total,
		Successful: shards.Successful,
		Skipped:    shards.Skipped,
		Failed:     shards.Failed,
		Failures:   failures,
	}
}

func parseSearchTotal(raw json.RawMessage) (int64, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Value    int64  `json:"value"`
			Relation string `json:"relation"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			return obj.Value, obj.Relation
		}
		return 0, ""
	}
	var legacy int64
	if err := json.Unmarshal(trimmed, &legacy); err == nil {
		return legacy, "eq"
	}
	return 0, ""
}

// RawRequest sends a user-supplied HTTP request after enforcing the read-only guard.
// For HTTP >= 300 responses, RawResponse is still returned alongside the CodedError
// so callers can inspect or forward the scrubbed error body.
func (c *Client) RawRequest(ctx context.Context, method, reqPath string, body []byte) (*RawResponse, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		return nil, exitcode.New(exitcode.BadRequest, "HTTP method is required", nil)
	}
	p := strings.TrimSpace(reqPath)
	lowerP := strings.ToLower(p)
	if strings.HasPrefix(lowerP, "http://") || strings.HasPrefix(lowerP, "https://") {
		return nil, exitcode.New(exitcode.BadRequest, "PATH must be a relative endpoint (e.g. /_cat/health); pass the cluster URL via --url", nil)
	}
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}

	status, hdrs, respBytes, durMs, err := c.doHTTP(ctx, m, p, body)
	if err != nil {
		return nil, err
	}
	safeRespBody := c.scrubRawResponseBody(p, status, respBytes)
	res := &RawResponse{
		Method:     m,
		Path:       c.scrub(redact.URL(p)),
		StatusCode: status,
		DurationMs: durMs,
		Headers:    hdrs,
		Body:       safeRespBody,
	}
	if err := c.mapHTTPError(status, respBytes, p); err != nil {
		return res, err
	}
	return res, nil
}

func (c *Client) scrubRawResponseBody(reqPath string, status int, respBytes []byte) []byte {
	if len(respBytes) == 0 {
		return respBytes
	}
	trimmed := bytes.TrimSpace(respBytes)
	isJSONStart := len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')

	if status >= 200 && status < 300 && isSensitiveAdminMetadataPath(reqPath) {
		if isJSONStart {
			out := redact.ScrubSensitiveJSON(respBytes)
			if c.containsAnyClientSecret(string(out)) {
				if scrubbed, ok := redact.ScrubJSONValues(out, c.scrubClientSecretsOnly); ok {
					return scrubbed
				}
			}
			return out
		}
		yamlScrubbed := redact.ScrubSensitiveYAML(respBytes)
		return []byte(c.scrub(string(yamlScrubbed)))
	}

	if !redact.MightContainSecret(string(respBytes)) && !c.containsAnyClientSecret(string(respBytes)) {
		return respBytes
	}
	if isJSONStart {
		if scrubbed, ok := redact.ScrubJSONValues(respBytes, c.scrub); ok {
			return scrubbed
		}
	}
	return []byte(c.scrub(string(respBytes)))
}

func isSensitiveAdminMetadataPath(rawPath string) bool {
	p := strings.TrimSpace(rawPath)
	if fIdx := strings.IndexByte(p, '#'); fIdx >= 0 {
		p = p[:fIdx]
	}
	if qIdx := strings.IndexByte(p, '?'); qIdx >= 0 {
		p = p[:qIdx]
	}
	parts := strings.Split(p, "/")
	segs := make([]string, 0, len(parts))
	for _, rawSeg := range parts {
		if rawSeg == "" {
			continue
		}
		unesc, err := url.PathUnescape(rawSeg)
		if err != nil {
			unesc = rawSeg
		}
		segs = append(segs, strings.ToLower(strings.TrimSpace(unesc)))
	}
	if len(segs) == 0 {
		return false
	}
	last := segs[len(segs)-1]
	switch {
	case strings.HasPrefix(segs[0], "_snapshot"),
		strings.HasPrefix(segs[0], "_nodes"),
		strings.HasPrefix(segs[0], "_security"),
		strings.HasPrefix(segs[0], "_watcher"),
		strings.HasPrefix(segs[0], "_ingest"),
		strings.HasPrefix(segs[0], "_xpack"),
		last == "_settings":
		return true
	case segs[0] == "_cluster" && len(segs) >= 2 && (strings.HasPrefix(segs[1], "settings") || strings.HasPrefix(segs[1], "state")):
		return true
	case (segs[0] == "_plugins" || segs[0] == "_opendistro") && len(segs) >= 2 &&
		(strings.HasPrefix(segs[1], "_security") || strings.HasPrefix(segs[1], "_alerting") || strings.HasPrefix(segs[1], "_notifications")):
		return true
	default:
		return false
	}
}

// CatAliases queries `/_cat/aliases` and optionally filters by glob or substring pattern
// against either alias name or target index name.
func (c *Client) CatAliases(ctx context.Context, pattern string) ([]AliasInfo, error) {
	reqPath := "/_cat/aliases?format=json&h=alias,index,filter,routing.index,routing.search,is_write_index"
	_, body, err := c.Do(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Alias         FlexString `json:"alias"`
		Index         FlexString `json:"index"`
		Filter        FlexString `json:"filter"`
		RoutingIndex  FlexString `json:"routing.index"`
		RoutingSearch FlexString `json:"routing.search"`
		IsWriteIndex  FlexString `json:"is_write_index"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/aliases response", err)
	}

	pat := strings.ToLower(strings.TrimSpace(pattern))
	hasGlob := strings.ContainsAny(pat, "*?[")
	if hasGlob {
		if _, merr := path.Match(pat, ""); merr != nil {
			return nil, exitcode.New(exitcode.BadRequest, "invalid alias --pattern glob", merr)
		}
	}

	out := make([]AliasInfo, 0, len(rows))
	for _, r := range rows {
		aliasName := strings.TrimSpace(string(r.Alias))
		indexName := strings.TrimSpace(string(r.Index))
		if pat != "" {
			lowerAlias := strings.ToLower(aliasName)
			lowerIndex := strings.ToLower(indexName)
			if hasGlob {
				mAlias, _ := path.Match(pat, lowerAlias)
				mIndex, _ := path.Match(pat, lowerIndex)
				if !mAlias && !mIndex {
					continue
				}
			} else if !strings.Contains(lowerAlias, pat) && !strings.Contains(lowerIndex, pat) {
				continue
			}
		}

		flt := normalizeCatDash(string(r.Filter))
		out = append(out, AliasInfo{
			Alias:         aliasName,
			Index:         indexName,
			IsWriteIndex:  strings.EqualFold(strings.TrimSpace(string(r.IsWriteIndex)), "true"),
			HasFilter:     flt != "",
			RoutingIndex:  normalizeCatDash(string(r.RoutingIndex)),
			RoutingSearch: normalizeCatDash(string(r.RoutingSearch)),
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Alias != out[j].Alias {
			return out[i].Alias < out[j].Alias
		}
		return out[i].Index < out[j].Index
	})
	return out, nil
}

func normalizeCatDash(s string) string {
	v := strings.TrimSpace(s)
	if v == "-" {
		return ""
	}
	return v
}

// CatThreadPool queries `/_cat/thread_pool` and sorts rejecting/queued pools first.
func (c *Client) CatThreadPool(ctx context.Context, node string) ([]ThreadPoolInfo, error) {
	reqPath := "/_cat/thread_pool?format=json&h=node_name,name,active,queue,rejected,completed,size"
	_, body, err := c.Do(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}

	var rows []struct {
		NodeName  FlexString `json:"node_name"`
		Name      FlexString `json:"name"`
		Active    FlexString `json:"active"`
		Queue     FlexString `json:"queue"`
		Rejected  FlexString `json:"rejected"`
		Completed FlexString `json:"completed"`
		Size      FlexString `json:"size"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/thread_pool response", err)
	}

	nodeFilter := strings.TrimSpace(node)
	out := make([]ThreadPoolInfo, 0, len(rows))
	for _, r := range rows {
		n := strings.TrimSpace(string(r.NodeName))
		if !MatchNodeFilter(n, nodeFilter) {
			continue
		}
		out = append(out, ThreadPoolInfo{
			NodeName:  n,
			Name:      strings.TrimSpace(string(r.Name)),
			Active:    parseInt64(r.Active),
			Queue:     parseInt64(r.Queue),
			Rejected:  parseInt64(r.Rejected),
			Completed: parseInt64(r.Completed),
			Size:      parseInt64(r.Size),
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rejected != out[j].Rejected {
			return out[i].Rejected > out[j].Rejected
		}
		if out[i].Queue != out[j].Queue {
			return out[i].Queue > out[j].Queue
		}
		if out[i].Active != out[j].Active {
			return out[i].Active > out[j].Active
		}
		if out[i].NodeName != out[j].NodeName {
			return out[i].NodeName < out[j].NodeName
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// NodeHotThreads queries `/_nodes/hot_threads` (or `/_nodes/<node>/hot_threads`).
func (c *Client) NodeHotThreads(ctx context.Context, node string) (*HotThreadsResult, error) {
	reqPath := "/_nodes/hot_threads"
	if n := strings.TrimSpace(node); n != "" {
		reqPath = "/_nodes/" + escapeIndexPattern(n) + "/hot_threads"
	}

	status, _, respBytes, _, err := c.doHTTPWithAccept(ctx, "GET", reqPath, nil, "text/plain, application/json;q=0.5")
	if err != nil {
		return nil, err
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}

	raw := strings.TrimRight(string(respBytes), "\r\n")
	return &HotThreadsResult{
		Raw:      raw,
		Sections: parseHotThreads(raw),
	}, nil
}

func parseHotThreads(raw string) []HotThreadSection {
	sections := make([]HotThreadSection, 0)
	if strings.TrimSpace(raw) == "" {
		return sections
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var current *HotThreadSection
	var bodyLines []string

	flush := func() {
		if current == nil {
			return
		}
		current.Body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
		sections = append(sections, *current)
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ":::") {
			flush()
			current = &HotThreadSection{
				Node:   extractHotThreadNode(trimmed),
				Header: trimmed,
			}
			bodyLines = nil
			continue
		}
		if current == nil {
			if trimmed == "" {
				continue
			}
			current = &HotThreadSection{Header: "hot_threads"}
		}
		bodyLines = append(bodyLines, line)
	}
	flush()
	return sections
}

func extractHotThreadNode(header string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(header, ":::"))
	if strings.HasPrefix(rest, "{") {
		if end := strings.IndexByte(rest, '}'); end > 1 {
			return strings.TrimSpace(rest[1:end])
		}
	}
	if strings.HasPrefix(rest, "[") {
		if end := strings.IndexByte(rest, ']'); end > 1 {
			return strings.TrimSpace(rest[1:end])
		}
	}
	fields := strings.Fields(rest)
	if len(fields) > 0 {
		return fields[0]
	}
	return ""
}
