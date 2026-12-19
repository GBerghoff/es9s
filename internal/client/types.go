package client

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Flavor identifies the backing search engine distribution.
type Flavor string

const (
	FlavorElasticsearch Flavor = "elasticsearch"
	FlavorOpenSearch    Flavor = "opensearch"
	FlavorUnknown       Flavor = "unknown"
)

// FlexString unmarshals JSON strings, numbers, booleans, or null into a string.
// Elasticsearch and OpenSearch _cat APIs frequently return null or mixed types.
type FlexString string

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		inner := trimmed[1 : len(trimmed)-1]
		if bytes.IndexByte(inner, '\\') == -1 && isCleanJSONStringInner(inner) {
			*f = FlexString(inner)
			return nil
		}
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*f = FlexString(s)
		return nil
	}
	*f = FlexString(string(trimmed))
	return nil
}

func isCleanJSONStringInner(b []byte) bool {
	hasHigh := false
	for _, c := range b {
		if c < 0x20 || c == '"' {
			return false
		}
		if c >= 0x80 {
			hasHigh = true
		}
	}
	return !hasHigh || utf8.Valid(b)
}

// ClusterInfo describes root `/` metadata and detected cluster flavor.
type ClusterInfo struct {
	Name         string `json:"name"`
	ClusterName  string `json:"cluster_name"`
	ClusterUUID  string `json:"cluster_uuid"`
	Flavor       Flavor `json:"flavor"`
	Version      string `json:"version"`
	Distribution string `json:"distribution,omitempty"`
	BuildFlavor  string `json:"build_flavor,omitempty"`
	LuceneVer    string `json:"lucene_version,omitempty"`
	Tagline      string `json:"tagline,omitempty"`
}

// ClusterHealth models `/_cluster/health`.
type ClusterHealth struct {
	ClusterName                 string  `json:"cluster_name"`
	Status                      string  `json:"status"`
	TimedOut                    bool    `json:"timed_out"`
	NumberOfNodes               int     `json:"number_of_nodes"`
	NumberOfDataNodes           int     `json:"number_of_data_nodes"`
	ActivePrimaryShards         int     `json:"active_primary_shards"`
	ActiveShards                int     `json:"active_shards"`
	RelocatingShards            int     `json:"relocating_shards"`
	InitializingShards          int     `json:"initializing_shards"`
	UnassignedShards            int     `json:"unassigned_shards"`
	DelayedUnassignedShards     int     `json:"delayed_unassigned_shards"`
	NumberOfPendingTasks        int     `json:"number_of_pending_tasks"`
	ActiveShardsPercentAsNumber float64 `json:"active_shards_percent_as_number"`
}

// IndexInfo represents a parsed entry from `/_cat/indices`.
type IndexInfo struct {
	Index         string `json:"index"`
	Health        string `json:"health"`
	Status        string `json:"status"`
	Primary       int    `json:"pri"`
	Replica       int    `json:"rep"`
	DocsCount     int64  `json:"docs_count"`
	DocsDeleted   int64  `json:"docs_deleted"`
	StoreBytes    int64  `json:"store_bytes"`
	PriStoreBytes int64  `json:"pri_store_bytes"`
}

// IsSystemIndex reports whether name is a hidden/system index (including system data streams
// and OpenSearch Query Insights top_queries-* telemetry indices).
func IsSystemIndex(name string) bool {
	if strings.HasPrefix(name, "top_queries-") {
		return true
	}
	if !strings.HasPrefix(name, ".") {
		return false
	}
	if !strings.HasPrefix(name, ".ds-") {
		return true
	}
	return strings.HasPrefix(name, ".ds-.") || strings.HasPrefix(name, ".ds-ilm-history-")
}

// ShardInfo represents a parsed entry from `/_cat/shards`.
type ShardInfo struct {
	Index            string `json:"index"`
	Shard            int    `json:"shard"`
	Primary          bool   `json:"primary"`
	PriRep           string `json:"prirep"`
	State            string `json:"state"`
	Docs             int64  `json:"docs"`
	StoreBytes       int64  `json:"store_bytes"`
	Node             string `json:"node,omitempty"`
	UnassignedReason string `json:"unassigned_reason,omitempty"`
}

// NodeInfo represents a parsed entry from `/_cat/nodes`.
type NodeInfo struct {
	Name            string  `json:"name"`
	IP              string  `json:"ip"`
	Role            string  `json:"role"`
	Master          bool    `json:"master"`
	CPUPercent      float64 `json:"cpu_percent"`
	Load1m          float64 `json:"load_1m"`
	HeapPercent     float64 `json:"heap_percent"`
	RAMPercent      float64 `json:"ram_percent"`
	DiskUsedPercent float64 `json:"disk_used_percent"`
	DiskAvailBytes  int64   `json:"disk_avail_bytes"`
	DiskTotalBytes  int64   `json:"disk_total_bytes"`
	ShardCount      int     `json:"shard_count"`
}

// TaskInfo represents a running task from `/_cat/tasks` or `/_tasks`.
type TaskInfo struct {
	Node          string `json:"node"`
	TaskID        string `json:"task_id"`
	ParentTaskID  string `json:"parent_task_id,omitempty"`
	Action        string `json:"action"`
	Type          string `json:"type"`
	StartTime     string `json:"start_time,omitempty"`
	RunningTime   string `json:"running_time"`
	RunningTimeNs int64  `json:"running_time_ns"`
	Description   string `json:"description,omitempty"`
}

// ExplainRequest selects a specific shard for `/_cluster/allocation/explain`.
type ExplainRequest struct {
	Index   string `json:"index"`
	Shard   int    `json:"shard"`
	Primary bool   `json:"primary"`
}

// UnassignedInfo captures metadata about why a shard became unassigned.
type UnassignedInfo struct {
	Reason                   string `json:"reason"`
	At                       string `json:"at"`
	FailedAllocationAttempts int    `json:"failed_allocation_attempts"`
	LastAllocationStatus     string `json:"last_allocation_status"`
	Details                  string `json:"details"`
}

// ExplainDecider captures a single decider evaluation on a node.
type ExplainDecider struct {
	Decider     string `json:"decider"`
	Decision    string `json:"decision"`
	Explanation string `json:"explanation"`
}

// NodeAllocationDecision captures why a node accepted or rejected a shard.
type NodeAllocationDecision struct {
	NodeID       string           `json:"node_id"`
	NodeName     string           `json:"node_name"`
	NodeDecision string           `json:"node_decision"`
	Deciders     []ExplainDecider `json:"deciders"`
}

// AllocationExplain models `/_cluster/allocation/explain`.
type AllocationExplain struct {
	Index                   string                   `json:"index"`
	Shard                   int                      `json:"shard"`
	Primary                 bool                     `json:"primary"`
	CurrentState            string                   `json:"current_state"`
	UnassignedInfo          *UnassignedInfo          `json:"unassigned_info,omitempty"`
	CanAllocate             string                   `json:"can_allocate"`
	AllocateExplanation     string                   `json:"allocate_explanation"`
	NodeAllocationDecisions []NodeAllocationDecision `json:"node_allocation_decisions,omitempty"`
}

// SearchHit represents a single document returned from `_search`.
type SearchHit struct {
	Index  string         `json:"_index"`
	ID     string         `json:"_id"`
	Score  *float64       `json:"_score,omitempty"`
	Source map[string]any `json:"_source,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// SearchShardFailure captures a sanitized shard-level failure from `_search`.
type SearchShardFailure struct {
	Shard  int    `json:"shard"`
	Index  string `json:"index,omitempty"`
	Node   string `json:"node,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// SearchShards summarizes shard execution health from `_search` when failures occur.
type SearchShards struct {
	Total      int                  `json:"total"`
	Successful int                  `json:"successful"`
	Skipped    int                  `json:"skipped,omitempty"`
	Failed     int                  `json:"failed"`
	Failures   []SearchShardFailure `json:"failures,omitempty"`
}

// SearchResponse models a trimmed `_search` response.
type SearchResponse struct {
	Took         int64          `json:"took"`
	TimedOut     bool           `json:"timed_out"`
	TotalHits    int64          `json:"total_hits"`
	TotalRel     string         `json:"total_relation,omitempty"`
	Hits         []SearchHit    `json:"hits"`
	Aggregations map[string]any `json:"aggregations,omitempty"`
	Shards       *SearchShards  `json:"shards,omitempty"`
	RawResponse  []byte         `json:"-"`
	ShardTotal   int            `json:"-"`
	ShardFailed  int            `json:"-"`
	ShardSkipped int            `json:"-"`
}

// RawResponse captures the outcome of a direct REST call (`es9s req`).
type RawResponse struct {
	Method     string      `json:"method"`
	Path       string      `json:"path"`
	StatusCode int         `json:"status_code"`
	DurationMs int64       `json:"duration_ms"`
	Headers    http.Header `json:"headers,omitempty"`
	Body       []byte      `json:"-"`
}

// AliasInfo represents a parsed entry from `/_cat/aliases`.
type AliasInfo struct {
	Alias         string `json:"alias"`
	Index         string `json:"index"`
	IsWriteIndex  bool   `json:"is_write_index"`
	HasFilter     bool   `json:"has_filter"`
	RoutingIndex  string `json:"routing_index,omitempty"`
	RoutingSearch string `json:"routing_search,omitempty"`
}

// ThreadPoolInfo represents a parsed entry from `/_cat/thread_pool`.
type ThreadPoolInfo struct {
	NodeName  string `json:"node_name"`
	Name      string `json:"name"`
	Active    int64  `json:"active"`
	Queue     int64  `json:"queue"`
	Rejected  int64  `json:"rejected"`
	Completed int64  `json:"completed"`
	Size      int64  `json:"size"`
}

// HotThreadSection holds hot thread lines for one cluster node.
type HotThreadSection struct {
	Node   string `json:"node"`
	Header string `json:"header"`
	Body   string `json:"body"`
}

// HotThreadsResult models `/_nodes/hot_threads`.
type HotThreadsResult struct {
	Raw      string             `json:"-"`
	Sections []HotThreadSection `json:"sections"`
}

func parseInt64(s FlexString) int64 {
	v := strings.TrimSpace(string(s))
	if v == "" || v == "?" || v == "-" || v == "null" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err == nil {
		return n
	}
	f, ferr := strconv.ParseFloat(v, 64)
	if ferr == nil {
		return int64(f)
	}
	return 0
}

func parseInt(s FlexString) int {
	return int(parseInt64(s))
}

func parseFloat64(s FlexString) float64 {
	v := strings.TrimSpace(strings.TrimSuffix(string(s), "%"))
	if v == "" || v == "?" || v == "-" || v == "null" {
		return 0
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0
	}
	return f
}
