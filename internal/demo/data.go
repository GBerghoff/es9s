// Package demo runs an in-process simulated Elasticsearch 8.17 cluster
// for offline demos, integration checks, and live write-guard experimentation.
package demo

import (
	"fmt"
	"maps"
	"time"
)

type demoIndex struct {
	Name        string
	Status      string
	Primary     int
	Replica     int
	StoreBytes  int64
	Mappings    map[string]any
	Docs        []demoDoc
	ExtraFields map[string]any
}

type demoDoc struct {
	ID     string
	Source map[string]any
}

type demoShard struct {
	Index            string
	Shard            int
	PriRep           string
	Primary          bool
	State            string
	Docs             int64
	StoreBytes       int64
	Node             string
	UnassignedReason string
	Decider          string
	DeciderExpl      string
	AllocateExpl     string
}

type demoNode struct {
	ID              string
	Name            string
	IP              string
	Role            string
	Master          bool
	CPUPercent      float64
	Load1m          float64
	HeapPercent     float64
	RAMPercent      float64
	DiskUsedPercent float64
	DiskAvailBytes  int64
	DiskTotalBytes  int64
	HotThreads      string
}

type demoAlias struct {
	Alias         string
	Index         string
	Filter        string
	RoutingIndex  string
	RoutingSearch string
	IsWriteIndex  bool
}

type demoTask struct {
	Node         string
	TaskID       string
	ParentTaskID string
	Action       string
	Type         string
	StartTime    string
	Timestamp    string
	RunningTime  string
	Description  string
}

type demoThreadPool struct {
	NodeName  string
	Name      string
	Active    int64
	Queue     int64
	Rejected  int64
	Completed int64
	Size      int64
}

type demoState struct {
	clusterName string
	clusterUUID string
	version     string
	nodes       []demoNode
	indices     map[string]*demoIndex
	indexOrder  []string
	aliases     []demoAlias
	tasks       []demoTask
	threadPools []demoThreadPool
}

func newInitialState() *demoState {
	st := &demoState{
		clusterName: "acme-prod-search",
		clusterUUID: "demo-9200-acme-cluster",
		version:     "8.17.0",
		nodes: []demoNode{
			{
				ID:              "n1-es-data-01",
				Name:            "es-data-01",
				IP:              "10.24.1.11",
				Role:            "cdfhilmrstw",
				Master:          true,
				CPUPercent:      28,
				Load1m:          1.14,
				HeapPercent:     61,
				RAMPercent:      72,
				DiskUsedPercent: 54.3,
				DiskAvailBytes:  490699964416,
				DiskTotalBytes:  1073741824000,
				HotThreads: `::: {es-data-01}{n1-es-data-01}{10.24.1.11}{10.24.1.11:9300}{cdfhilmrstw}
   Hot threads at 2026-12-16T15:00:00Z, interval=500ms, busiestThreads=3, ignoreIdleThreads=true:

   14.2% (71ms out of 500ms) cpu usage by thread 'elasticsearch[es-data-01][write][T#2]'
     unique snapshot
     org.apache.lucene.index.DocumentsWriterPerThread.updateDocuments(DocumentsWriterPerThread.java:241)
     org.elasticsearch.index.engine.InternalEngine.index(InternalEngine.java:1042)`,
			},
			{
				ID:              "n2-es-data-02",
				Name:            "es-data-02",
				IP:              "10.24.1.12",
				Role:            "cdfhilmrstw",
				Master:          false,
				CPUPercent:      76,
				Load1m:          3.82,
				HeapPercent:     88,
				RAMPercent:      91,
				DiskUsedPercent: 87.2,
				DiskAvailBytes:  137438953472,
				DiskTotalBytes:  1073741824000,
				HotThreads: `::: {es-data-02}{n2-es-data-02}{10.24.1.12}{10.24.1.12:9300}{cdfhilmrstw}
   Hot threads at 2026-12-16T15:00:00Z, interval=500ms, busiestThreads=3, ignoreIdleThreads=true:

   84.6% (423ms out of 500ms) cpu usage by thread 'elasticsearch[es-data-02][search][T#4]'
     10/10 snapshots sharing following 3 elements
       org.apache.lucene.search.TopScoreDocCollector$SimpleTopScoreDocCollector.collect(TopScoreDocCollector.java:92)
       org.apache.lucene.search.Weight$DefaultBulkScorer.scoreAll(Weight.java:280)
       org.elasticsearch.search.query.QueryPhase.execute(QueryPhase.java:267)

   41.0% (205ms out of 500ms) cpu usage by thread 'elasticsearch[es-data-02][write][T#1]'
     unique snapshot
     org.elasticsearch.action.bulk.TransportShardBulkAction.performOnPrimary(TransportShardBulkAction.java:214)`,
			},
		},
		indices: map[string]*demoIndex{},
		aliases: []demoAlias{
			{Alias: "payments-write", Index: "payments-api-2026.12.16", IsWriteIndex: true},
			{Alias: "payments-read", Index: "payments-api-2026.12.16"},
			{Alias: "orders-live", Index: "orders-search-v3", IsWriteIndex: true},
			{Alias: "auth-current", Index: "auth-events-2026.12", Filter: "*"},
			{Alias: "dlq-errors", Index: "billing-dlq", Filter: "*"},
		},
		tasks: []demoTask{
			{
				Node:         "es-data-02",
				TaskID:       "n2-es-data-02:49210",
				ParentTaskID: "-",
				Action:       "indices:data/write/reindex",
				Type:         "transport",
				StartTime:    "1797451100000",
				Timestamp:    "14:58:20",
				RunningTime:  "4m12s",
				Description:  "reindex from [orders-search-v2] to [orders-search-v3]",
			},
			{
				Node:         "es-data-02",
				TaskID:       "n2-es-data-02:49511",
				ParentTaskID: "n2-es-data-02:49210",
				Action:       "indices:data/read/search",
				Type:         "transport",
				StartTime:    "1797451340000",
				Timestamp:    "15:02:20",
				RunningTime:  "842ms",
				Description:  "indices[payments-api-2026.12.16], types[], search_type[QUERY_THEN_FETCH]",
			},
			{
				Node:         "es-data-01",
				TaskID:       "n1-es-data-01:18204",
				ParentTaskID: "-",
				Action:       "cluster:monitor/tasks/lists",
				Type:         "transport",
				StartTime:    "1797451355000",
				Timestamp:    "15:02:35",
				RunningTime:  "310micros",
				Description:  "",
			},
		},
		threadPools: []demoThreadPool{
			{NodeName: "es-data-02", Name: "search", Active: 6, Queue: 18, Rejected: 7, Completed: 148920, Size: 8},
			{NodeName: "es-data-02", Name: "write", Active: 4, Queue: 12, Rejected: 3, Completed: 63410, Size: 4},
			{NodeName: "es-data-02", Name: "get", Active: 1, Queue: 0, Rejected: 0, Completed: 21500, Size: 4},
			{NodeName: "es-data-02", Name: "refresh", Active: 1, Queue: 0, Rejected: 0, Completed: 8910, Size: 4},
			{NodeName: "es-data-01", Name: "search", Active: 2, Queue: 0, Rejected: 0, Completed: 132040, Size: 8},
			{NodeName: "es-data-01", Name: "write", Active: 1, Queue: 0, Rejected: 0, Completed: 59120, Size: 4},
			{NodeName: "es-data-01", Name: "management", Active: 1, Queue: 0, Rejected: 0, Completed: 12450, Size: 5},
		},
	}

	addIdx := func(idx *demoIndex) {
		st.indices[idx.Name] = idx
		st.indexOrder = append(st.indexOrder, idx.Name)
	}

	addIdx(&demoIndex{
		Name:       "payments-api-2026.12.16",
		Status:     "open",
		Primary:    2,
		Replica:    1,
		StoreBytes: 184320000,
		Mappings: map[string]any{
			"properties": map[string]any{
				"timestamp":    map[string]any{"type": "date"},
				"level":        map[string]any{"type": "keyword"},
				"service":      map[string]any{"type": "keyword"},
				"status":       map[string]any{"type": "integer"},
				"latency_ms":   map[string]any{"type": "long"},
				"client_ip":    map[string]any{"type": "ip"},
				"amount_cents": map[string]any{"type": "long"},
				"currency":     map[string]any{"type": "keyword"},
				"order_id":     map[string]any{"type": "keyword"},
				"message": map[string]any{
					"type": "text",
					"fields": map[string]any{
						"keyword": map[string]any{"type": "keyword", "ignore_above": 256},
					},
				},
				"http": map[string]any{
					"properties": map[string]any{
						"method": map[string]any{"type": "keyword"},
						"path":   map[string]any{"type": "keyword"},
						"status": map[string]any{"type": "integer"},
					},
				},
			},
		},
		Docs: generatePaymentsDocs(25),
	})

	addIdx(&demoIndex{
		Name:       "auth-events-2026.12",
		Status:     "open",
		Primary:    1,
		Replica:    1,
		StoreBytes: 64512000,
		Mappings: map[string]any{
			"properties": map[string]any{
				"timestamp": map[string]any{"type": "date"},
				"level":     map[string]any{"type": "keyword"},
				"event":     map[string]any{"type": "keyword"},
				"user_id":   map[string]any{"type": "keyword"},
				"client_ip": map[string]any{"type": "ip"},
				"status":    map[string]any{"type": "integer"},
				"message":   map[string]any{"type": "text"},
			},
		},
		Docs: generateAuthDocs(15),
	})

	addIdx(&demoIndex{
		Name:       "orders-search-v3",
		Status:     "open",
		Primary:    1,
		Replica:    1,
		StoreBytes: 91200000,
		Mappings: map[string]any{
			"properties": map[string]any{
				"timestamp":     map[string]any{"type": "date"},
				"order_id":      map[string]any{"type": "keyword"},
				"customer_tier": map[string]any{"type": "keyword"},
				"region":        map[string]any{"type": "keyword"},
				"total_cents":   map[string]any{"type": "long"},
				"status":        map[string]any{"type": "integer"},
				"message":       map[string]any{"type": "text"},
			},
		},
		Docs: generateOrderDocs(15),
	})

	addIdx(&demoIndex{
		Name:       "billing-dlq",
		Status:     "open",
		Primary:    1,
		Replica:    2,
		StoreBytes: 12800000,
		Mappings: map[string]any{
			"properties": map[string]any{
				"timestamp":   map[string]any{"type": "date"},
				"level":       map[string]any{"type": "keyword"},
				"service":     map[string]any{"type": "keyword"},
				"status":      map[string]any{"type": "integer"},
				"retry_count": map[string]any{"type": "integer"},
				"error_code":  map[string]any{"type": "keyword"},
				"message":     map[string]any{"type": "text"},
			},
		},
		Docs: generateDLQDocs(10),
	})

	addIdx(&demoIndex{
		Name:       ".kibana_8.17.0",
		Status:     "open",
		Primary:    1,
		Replica:    0,
		StoreBytes: 4200000,
		Mappings: map[string]any{
			"properties": map[string]any{
				"type":       map[string]any{"type": "keyword"},
				"updated_at": map[string]any{"type": "date"},
			},
		},
		Docs: []demoDoc{
			{ID: "space:default", Source: map[string]any{"type": "space", "updated_at": "2026-12-16T10:00:00Z"}},
			{ID: "config:8.17.0", Source: map[string]any{"type": "config", "updated_at": "2026-12-16T10:00:00Z"}},
		},
	})

	return st
}

func generatePaymentsDocs(n int) []demoDoc {
	base := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	services := []string{"payments-gateway", "stripe-webhook", "ledger-writer"}
	methods := []string{"POST", "GET"}
	paths := []string{"/v1/charges", "/v1/refunds", "/v1/payouts"}
	currencies := []string{"USD", "EUR", "GBP"}

	docs := make([]demoDoc, 0, n)
	for i := 0; i < n; i++ {
		status := 200
		level := "info"
		latency := int64(24 + (i*17)%140)
		msg := "payment authorized and captured"
		switch {
		case i%5 == 2:
			status = 500
			level = "error"
			latency = 1850 + int64(i*23)
			msg = "upstream gateway timeout while capturing payment"
		case i%7 == 4:
			status = 402
			level = "warn"
			latency = 310
			msg = "card declined by issuer fraud rule"
		}
		docs = append(docs, demoDoc{
			ID: fmt.Sprintf("pay-%04d", i+1),
			Source: map[string]any{
				"timestamp":    base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
				"level":        level,
				"service":      services[i%len(services)],
				"status":       status,
				"latency_ms":   latency,
				"client_ip":    fmt.Sprintf("198.51.100.%d", 10+i),
				"amount_cents": int64(1500 + i*450),
				"currency":     currencies[i%len(currencies)],
				"order_id":     fmt.Sprintf("ord-%d", 9000+i),
				"message":      msg,
				"http": map[string]any{
					"method": methods[i%len(methods)],
					"path":   paths[i%len(paths)],
					"status": status,
				},
			},
		})
	}
	return docs
}

func generateAuthDocs(n int) []demoDoc {
	base := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	events := []string{"login.success", "token.refresh", "login.denied", "mfa.verified"}
	docs := make([]demoDoc, 0, n)
	for i := 0; i < n; i++ {
		status := 200
		level := "info"
		ev := events[i%len(events)]
		msg := "session token issued"
		if ev == "login.denied" {
			status = 401
			level = "warn"
			msg = "invalid TOTP code for user"
		}
		docs = append(docs, demoDoc{
			ID: fmt.Sprintf("auth-%04d", i+1),
			Source: map[string]any{
				"timestamp": base.Add(time.Duration(i) * 2 * time.Minute).Format(time.RFC3339),
				"level":     level,
				"event":     ev,
				"user_id":   fmt.Sprintf("usr_%d", 400+i),
				"client_ip": fmt.Sprintf("203.0.113.%d", 20+i),
				"status":    status,
				"message":   msg,
			},
		})
	}
	return docs
}

func generateOrderDocs(n int) []demoDoc {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	tiers := []string{"enterprise", "pro", "starter"}
	regions := []string{"us-east-1", "eu-west-1", "us-west-2"}
	docs := make([]demoDoc, 0, n)
	for i := 0; i < n; i++ {
		status := 200
		msg := "order indexed for fulfillment"
		if i%6 == 5 {
			status = 500
			msg = "inventory reservation RPC error"
		}
		docs = append(docs, demoDoc{
			ID: fmt.Sprintf("ord-%04d", i+1),
			Source: map[string]any{
				"timestamp":     base.Add(time.Duration(i) * 3 * time.Minute).Format(time.RFC3339),
				"order_id":      fmt.Sprintf("ord-%d", 9000+i),
				"customer_tier": tiers[i%len(tiers)],
				"region":        regions[i%len(regions)],
				"total_cents":   int64(4200 + i*890),
				"status":        status,
				"message":       msg,
			},
		})
	}
	return docs
}

func generateDLQDocs(n int) []demoDoc {
	base := time.Date(2026, 12, 16, 14, 30, 0, 0, time.UTC)
	codes := []string{"INVOICE_SYNC_500", "TAX_PROVIDER_502", "LEDGER_LOCK_503"}
	statuses := []int{500, 502, 503}
	docs := make([]demoDoc, 0, n)
	for i := 0; i < n; i++ {
		docs = append(docs, demoDoc{
			ID: fmt.Sprintf("dlq-%04d", i+1),
			Source: map[string]any{
				"timestamp":   base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
				"level":       "error",
				"service":     "billing-worker",
				"status":      statuses[i%len(statuses)],
				"retry_count": 3 + i%4,
				"error_code":  codes[i%len(codes)],
				"message":     "dead-lettered billing event after max retries",
			},
		})
	}
	return docs
}

func (s *demoState) computeShards(indexFilter string) []demoShard {
	var out []demoShard
	for _, name := range s.indexOrder {
		if indexFilter != "" && name != indexFilter {
			continue
		}
		idx := s.indices[name]
		if idx == nil || idx.Status == "closed" {
			continue
		}
		docCount := int64(len(idx.Docs))
		perPrimary := max(int64(1), docCount/int64(max(1, idx.Primary)))
		shardBytes := max(int64(4096), idx.StoreBytes/int64(max(1, idx.Primary)))

		for sh := 0; sh < idx.Primary; sh++ {
			primaryNode := s.nodes[sh%len(s.nodes)].Name
			if name == "payments-api-2026.12.16" && sh == 0 {
				primaryNode = "es-data-02"
			} else if name == "payments-api-2026.12.16" && sh == 1 {
				primaryNode = "es-data-01"
			}
			out = append(out, demoShard{
				Index:      name,
				Shard:      sh,
				PriRep:     "p",
				Primary:    true,
				State:      "STARTED",
				Docs:       perPrimary,
				StoreBytes: shardBytes,
				Node:       primaryNode,
			})

			for r := 0; r < idx.Replica; r++ {
				if name == "payments-api-2026.12.16" && sh == 1 && r == 0 {
					out = append(out, demoShard{
						Index:            name,
						Shard:            sh,
						PriRep:           "r",
						Primary:          false,
						State:            "UNASSIGNED",
						UnassignedReason: "ALLOCATION_FAILED",
						Decider:          "disk_threshold",
						DeciderExpl:      "the node is above the low watermark disk threshold [85%], used [87.2%]",
						AllocateExpl:     "cannot allocate because node es-data-02 exceeds low disk watermark and es-data-01 already holds primary",
					})
					continue
				}
				if r >= len(s.nodes)-1 {
					out = append(out, demoShard{
						Index:            name,
						Shard:            sh,
						PriRep:           "r",
						Primary:          false,
						State:            "UNASSIGNED",
						UnassignedReason: "INDEX_CREATED",
						Decider:          "same_shard",
						DeciderExpl:      "a copy of this shard is already allocated to this node",
						AllocateExpl:     "cannot allocate because allocation is not permitted to any of the nodes",
					})
					continue
				}
				repNode := "es-data-02"
				if primaryNode == "es-data-02" {
					repNode = "es-data-01"
				}
				out = append(out, demoShard{
					Index:      name,
					Shard:      sh,
					PriRep:     "r",
					Primary:    false,
					State:      "STARTED",
					Docs:       perPrimary,
					StoreBytes: shardBytes,
					Node:       repNode,
				})
			}
		}
	}
	return out
}

func (s *demoState) indexHealth(name string, shards []demoShard) string {
	hasUnassignedReplica := false
	for _, sh := range shards {
		if sh.Index != name {
			continue
		}
		if sh.State != "STARTED" {
			if sh.Primary {
				return "red"
			}
			hasUnassignedReplica = true
		}
	}
	if hasUnassignedReplica {
		return "yellow"
	}
	return "green"
}

func (s *demoState) clusterStatus(shards []demoShard) (status string, activePrim, active, unass int) {
	status = "green"
	for _, sh := range shards {
		if sh.State == "STARTED" {
			active++
			if sh.Primary {
				activePrim++
			}
			continue
		}
		unass++
		if sh.Primary {
			status = "red"
		} else if status != "red" {
			status = "yellow"
		}
	}
	return status, activePrim, active, unass
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	maps.Copy(out, src)
	return out
}
