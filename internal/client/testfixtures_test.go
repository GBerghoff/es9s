package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
)

type mockClusterOpts struct {
	Flavor       Flavor
	Status       string
	DataNodes    int
	Unassigned   int
	HeaderCheck  func(r *http.Request) int
	ExplainIndex map[string]string
}

func newMockClusterServer(opts mockClusterOpts) *httptest.Server {
	if opts.Status == "" {
		opts.Status = "green"
	}
	if opts.DataNodes == 0 {
		opts.DataNodes = 1
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.HeaderCheck != nil {
			if code := opts.HeaderCheck(r); code != 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"unauthorized"}}`))
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/":
			if opts.Flavor == FlavorOpenSearch {
				_, _ = w.Write([]byte(`{
					"name": "os-node-1",
					"cluster_name": "os-dev",
					"cluster_uuid": "os-uuid-1",
					"version": {"distribution": "opensearch", "number": "2.17.1", "build_flavor": "oss", "lucene_version": "9.11.1"},
					"tagline": "The OpenSearch Project: https://opensearch.org/"
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"name": "es-node-1",
				"cluster_name": "es-dev",
				"cluster_uuid": "es-uuid-1",
				"version": {"number": "8.17.0", "build_flavor": "default", "lucene_version": "9.12.0"},
				"tagline": "You Know, for Search"
			}`))
		case r.Method == "GET" && r.URL.Path == "/_cluster/health":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cluster_name":                    "test-cluster",
				"status":                          opts.Status,
				"number_of_nodes":                 opts.DataNodes,
				"number_of_data_nodes":            opts.DataNodes,
				"active_primary_shards":           2,
				"active_shards":                   2,
				"unassigned_shards":               opts.Unassigned,
				"active_shards_percent_as_number": 50.0,
			})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[
				{"health":"yellow","status":"open","index":"app-logs","pri":"1","rep":"1","docs.count":"5","docs.deleted":"0","store.size":"12040","pri.store.size":"12040"},
				{"health":"green","status":"open","index":"closed-idx","pri":"1","rep":"0","docs.count":null,"docs.deleted":null,"store.size":null,"pri.store.size":null}
			]`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			_, _ = w.Write([]byte(`[
				{"index":"app-logs","shard":"0","prirep":"p","state":"STARTED","docs":"5","store":"12040","node":"es-node-1","unassigned.reason":null},
				{"index":"app-logs","shard":"0","prirep":"r","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"INDEX_CREATED"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/nodes":
			_, _ = w.Write([]byte(`[
				{"name":"es-node-1","ip":"127.0.0.1","node.role":"cdfhilmrstw","master":"*","cpu":"12","load_1m":"0.42","heap.percent":"51","ram.percent":"64","disk.used_percent":"42.5","disk.avail":"107374182400","disk.total":"214748364800"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/tasks":
			_, _ = w.Write([]byte(`[
				{"action":"indices:data/read/search","task_id":"node1:10","parent_task_id":"","type":"transport","start_time":"1700000000","timestamp":"12:00:00","running_time":"1.5s","node":"es-node-1","description":"indices[app-logs]"},
				{"action":"cluster:monitor/tasks/lists","task_id":"node1:11","parent_task_id":"","type":"direct","start_time":"1700000001","timestamp":"12:00:01","running_time":"250micros","node":"es-node-1","description":""}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[
				{"alias":"payments-write","index":"payments-2026","filter":"-","routing.index":"-","routing.search":"-","is_write_index":"true"},
				{"alias":"logs-read","index":"app-logs","filter":"*","routing.index":null,"routing.search":"shard1","is_write_index":"-"}
			]`))
		case r.Method == "GET" && r.URL.Path == "/_cat/thread_pool":
			_, _ = w.Write([]byte(`[
				{"node_name":"es-node-1","name":"search","active":"2","queue":"4","rejected":"5","completed":"100","size":"8"},
				{"node_name":"es-node-2","name":"write","active":"1","queue":"0","rejected":"0","completed":"50","size":"4"}
			]`))
		case r.Method == "GET" && (r.URL.Path == "/_nodes/hot_threads" || r.URL.Path == "/_nodes/es-node-1/hot_threads"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("::: {es-node-1}{id1}{127.0.0.1}\n   Hot threads at 2026-12-16T12:00:00Z, interval=500ms\n   82.4% (412ms out of 500ms) cpu usage by thread 'search[T#1]'\n"))
		case r.URL.Path == "/_cluster/allocation/explain":
			if opts.Unassigned == 0 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"type":"illegal_argument_exception","reason":"unable to find any unassigned shards to explain"}}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"index": "app-logs",
				"shard": 0,
				"primary": false,
				"current_state": "unassigned",
				"can_allocate": "no",
				"allocate_explanation": "cannot allocate because allocation is not permitted to any of the nodes",
				"unassigned_info": {"reason": "INDEX_CREATED", "at": "2026-12-16T00:00:00Z", "failed_allocation_attempts": 0, "last_allocation_status": "no_attempt"},
				"node_allocation_decisions": [{
					"node_id": "n1",
					"node_name": "es-node-1",
					"node_decision": "no",
					"deciders": [{"decider": "same_shard", "decision": "NO", "explanation": "a copy of this shard is already allocated to this node"}]
				}]
			}`))
		case r.Method == "GET" && r.URL.Path == "/app-logs/_mapping":
			_, _ = w.Write([]byte(`{"app-logs":{"mappings":{"properties":{"status":{"type":"integer"},"message":{"type":"text","fields":{"keyword":{"type":"keyword"}}}}}}}`))
		case r.Method == "GET" && r.URL.Path == "/app-logs/_settings":
			_, _ = w.Write([]byte(`{"app-logs":{"settings":{"index":{"number_of_shards":"1","number_of_replicas":"1"}}}}`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			_, _ = w.Write([]byte(`{
				"took": 4,
				"timed_out": false,
				"_shards": {"total": 1, "successful": 1, "skipped": 0, "failed": 0},
				"hits": {
					"total": {"value": 1, "relation": "eq"},
					"hits": [{"_index": "app-logs", "_id": "1", "_score": 1.0, "_source": {"status": 500, "message": "boom"}}]
				}
			}`))
		case r.Method == "DELETE" && r.URL.Path == "/app-logs":
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index"}}`))
		}
	}))
}
