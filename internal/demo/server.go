package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server serves a stateful in-memory Elasticsearch 8.17 simulation over HTTP.
type Server struct {
	mu       sync.RWMutex
	state    *demoState
	listener net.Listener
	httpSrv  *http.Server
	url      string
}

// Start binds an HTTP listener on addr (defaulting to 127.0.0.1:0) and starts serving.
func Start(addr string) (*Server, error) {
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}

	s := &Server{
		state:    newInitialState(),
		listener: ln,
		url:      "http://" + ln.Addr().String(),
	}
	s.httpSrv = &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		err := s.httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = ln.Close()
		}
	}()

	return s, nil
}

// URL returns the base HTTP URL (e.g. http://127.0.0.1:19200).
func (s *Server) URL() string {
	return s.url
}

// Close gracefully shuts down the simulated cluster server.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.httpSrv.Shutdown(ctx)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path

	switch {
	case r.Method == "GET" && p == "/":
		s.handleRoot(w)
	case r.Method == "GET" && p == "/_cluster/health":
		s.handleHealth(w)
	case r.Method == "GET" && (p == "/_cat/indices" || strings.HasPrefix(p, "/_cat/indices/")):
		s.handleCatIndices(w, strings.TrimPrefix(p, "/_cat/indices"))
	case r.Method == "GET" && (p == "/_cat/shards" || strings.HasPrefix(p, "/_cat/shards/")):
		s.handleCatShards(w, strings.TrimPrefix(p, "/_cat/shards"))
	case r.Method == "GET" && p == "/_cat/nodes":
		s.handleCatNodes(w)
	case r.Method == "GET" && (p == "/_cat/aliases" || strings.HasPrefix(p, "/_cat/aliases/")):
		s.handleCatAliases(w, strings.TrimPrefix(p, "/_cat/aliases"))
	case r.Method == "GET" && p == "/_cat/tasks":
		s.handleCatTasks(w)
	case r.Method == "GET" && p == "/_cat/thread_pool":
		s.handleCatThreadPool(w)
	case r.Method == "GET" && (p == "/_nodes/hot_threads" || (strings.HasPrefix(p, "/_nodes/") && strings.HasSuffix(p, "/hot_threads"))):
		s.handleHotThreads(w, p)
	case (r.Method == "GET" || r.Method == "POST") && p == "/_cluster/allocation/explain":
		s.handleAllocationExplain(w, r)
	case (r.Method == "GET" || r.Method == "POST") && (p == "/_search" || strings.HasSuffix(p, "/_search")):
		s.handleSearch(w, r)
	case r.Method == "GET" && strings.HasSuffix(p, "/_mapping"):
		s.handleMappings(w, p)
	case r.Method == "GET" && strings.HasSuffix(p, "/_settings"):
		s.handleGetSettings(w, p)
	case r.Method == "PUT" && strings.HasSuffix(p, "/_settings"):
		s.handlePutSettings(w, r)
	case r.Method == "PUT" && strings.Contains(p, "/_doc/"):
		s.handlePutDoc(w, r)
	case r.Method == "DELETE":
		s.handleDeleteIndex(w, p)
	default:
		writeJSONError(w, http.StatusNotFound, "no_handler_exception", "unsupported demo endpoint "+r.Method+" "+p)
	}
}

func (s *Server) handleRoot(w http.ResponseWriter) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":         s.state.nodes[0].Name,
		"cluster_name": s.state.clusterName,
		"cluster_uuid": s.state.clusterUUID,
		"version": map[string]any{
			"number":         s.state.version,
			"build_flavor":   "default",
			"lucene_version": "9.12.0",
		},
		"tagline": "You Know, for Search",
	})
}

func (s *Server) handleHealth(w http.ResponseWriter) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	shards := s.state.computeShards("")
	status, activePrim, active, unass := s.state.clusterStatus(shards)
	total := active + unass
	pct := 100.0
	if total > 0 {
		pct = (float64(active) / float64(total)) * 100
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"cluster_name":                    s.state.clusterName,
		"status":                          status,
		"timed_out":                       false,
		"number_of_nodes":                 len(s.state.nodes),
		"number_of_data_nodes":            len(s.state.nodes),
		"active_primary_shards":           activePrim,
		"active_shards":                   active,
		"relocating_shards":               0,
		"initializing_shards":             0,
		"unassigned_shards":               unass,
		"delayed_unassigned_shards":       0,
		"number_of_pending_tasks":         0,
		"active_shards_percent_as_number": pct,
	})
}

func (s *Server) handleCatIndices(w http.ResponseWriter, suffix string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pat := strings.Trim(suffix, "/")
	shards := s.state.computeShards("")
	rows := make([]map[string]any, 0, len(s.state.indexOrder))

	for _, name := range s.state.indexOrder {
		if pat != "" {
			if ok, _ := path.Match(pat, name); !ok && !strings.Contains(name, pat) {
				continue
			}
		}
		idx := s.state.indices[name]
		rows = append(rows, map[string]any{
			"health":         s.state.indexHealth(name, shards),
			"status":         idx.Status,
			"index":          idx.Name,
			"pri":            strconv.Itoa(idx.Primary),
			"rep":            strconv.Itoa(idx.Replica),
			"docs.count":     strconv.Itoa(len(idx.Docs)),
			"docs.deleted":   "0",
			"store.size":     strconv.FormatInt(idx.StoreBytes, 10),
			"pri.store.size": strconv.FormatInt(idx.StoreBytes, 10),
		})
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleCatShards(w http.ResponseWriter, suffix string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pat := strings.Trim(suffix, "/")
	shards := s.state.computeShards("")
	rows := make([]map[string]any, 0, len(shards))

	for _, sh := range shards {
		if pat != "" {
			if ok, _ := path.Match(pat, sh.Index); !ok && sh.Index != pat {
				continue
			}
		}
		row := map[string]any{
			"index":             sh.Index,
			"shard":             strconv.Itoa(sh.Shard),
			"prirep":            sh.PriRep,
			"state":             sh.State,
			"docs":              nil,
			"store":             nil,
			"node":              nil,
			"unassigned.reason": nil,
		}
		if sh.State == "STARTED" {
			row["docs"] = strconv.FormatInt(sh.Docs, 10)
			row["store"] = strconv.FormatInt(sh.StoreBytes, 10)
			row["node"] = sh.Node
		} else {
			row["unassigned.reason"] = sh.UnassignedReason
		}
		rows = append(rows, row)
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleCatNodes(w http.ResponseWriter) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := make([]map[string]any, 0, len(s.state.nodes))
	for _, n := range s.state.nodes {
		master := " "
		if n.Master {
			master = "*"
		}
		rows = append(rows, map[string]any{
			"name":              n.Name,
			"ip":                n.IP,
			"node.role":         n.Role,
			"master":            master,
			"cpu":               fmt.Sprintf("%.0f", n.CPUPercent),
			"load_1m":           fmt.Sprintf("%.2f", n.Load1m),
			"heap.percent":      fmt.Sprintf("%.0f", n.HeapPercent),
			"ram.percent":       fmt.Sprintf("%.0f", n.RAMPercent),
			"disk.used_percent": fmt.Sprintf("%.1f", n.DiskUsedPercent),
			"disk.avail":        strconv.FormatInt(n.DiskAvailBytes, 10),
			"disk.total":        strconv.FormatInt(n.DiskTotalBytes, 10),
		})
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleCatAliases(w http.ResponseWriter, suffix string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pat := strings.Trim(suffix, "/")
	rows := make([]map[string]any, 0, len(s.state.aliases))
	for _, a := range s.state.aliases {
		if _, ok := s.state.indices[a.Index]; !ok {
			continue
		}
		if pat != "" {
			if ok, _ := path.Match(pat, a.Alias); !ok && !strings.Contains(a.Alias, pat) {
				continue
			}
		}
		flt := "-"
		if a.Filter != "" {
			flt = a.Filter
		}
		ri := "-"
		if a.RoutingIndex != "" {
			ri = a.RoutingIndex
		}
		rs := "-"
		if a.RoutingSearch != "" {
			rs = a.RoutingSearch
		}
		isWrite := "false"
		if a.IsWriteIndex {
			isWrite = "true"
		}
		rows = append(rows, map[string]any{
			"alias":          a.Alias,
			"index":          a.Index,
			"filter":         flt,
			"routing.index":  ri,
			"routing.search": rs,
			"is_write_index": isWrite,
		})
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleCatTasks(w http.ResponseWriter) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := make([]map[string]any, 0, len(s.state.tasks))
	for _, t := range s.state.tasks {
		rows = append(rows, map[string]any{
			"action":         t.Action,
			"task_id":        t.TaskID,
			"parent_task_id": t.ParentTaskID,
			"type":           t.Type,
			"start_time":     t.StartTime,
			"timestamp":      t.Timestamp,
			"running_time":   t.RunningTime,
			"node":           t.Node,
			"description":    t.Description,
		})
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleCatThreadPool(w http.ResponseWriter) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := make([]map[string]any, 0, len(s.state.threadPools))
	for _, tp := range s.state.threadPools {
		rows = append(rows, map[string]any{
			"node_name": tp.NodeName,
			"name":      tp.Name,
			"active":    strconv.FormatInt(tp.Active, 10),
			"queue":     strconv.FormatInt(tp.Queue, 10),
			"rejected":  strconv.FormatInt(tp.Rejected, 10),
			"completed": strconv.FormatInt(tp.Completed, 10),
			"size":      strconv.FormatInt(tp.Size, 10),
		})
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) handleHotThreads(w http.ResponseWriter, p string) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	nodeFilter := ""
	if p != "/_nodes/hot_threads" {
		trimmed := strings.TrimPrefix(p, "/_nodes/")
		nodeFilter = strings.TrimSuffix(trimmed, "/hot_threads")
	}

	var parts []string
	for _, n := range s.state.nodes {
		if nodeFilter != "" && !strings.EqualFold(n.Name, nodeFilter) && !strings.EqualFold(n.ID, nodeFilter) {
			continue
		}
		parts = append(parts, n.HotThreads)
	}
	if nodeFilter != "" && len(parts) == 0 {
		writeJSONError(w, http.StatusNotFound, "node_not_found_exception", "no such node "+nodeFilter)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(strings.Join(parts, "\n\n") + "\n"))
}

func (s *Server) handleAllocationExplain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index   string `json:"index"`
		Shard   int    `json:"shard"`
		Primary bool   `json:"primary"`
	}
	if r.Method == "POST" {
		body, _ := io.ReadAll(r.Body)
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "parse_exception", err.Error())
				return
			}
		}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	shards := s.state.computeShards(req.Index)
	var target *demoShard
	for i := range shards {
		sh := shards[i]
		if sh.State == "UNASSIGNED" {
			if req.Index == "" || (sh.Index == req.Index && sh.Shard == req.Shard && sh.Primary == req.Primary) {
				cp := sh
				target = &cp
				break
			}
		}
	}
	if target == nil && req.Index != "" {
		// Fall back to any unassigned shard for that index.
		for i := range shards {
			sh := shards[i]
			if sh.State == "UNASSIGNED" && sh.Index == req.Index {
				cp := sh
				target = &cp
				break
			}
		}
	}
	if target == nil {
		writeJSONError(w, http.StatusBadRequest, "illegal_argument_exception", "unable to find any unassigned shards to explain")
		return
	}

	decisions := make([]map[string]any, 0, len(s.state.nodes))
	for _, n := range s.state.nodes {
		decider := target.Decider
		expl := target.DeciderExpl
		if target.Decider == "disk_threshold" && n.Name == "es-data-01" {
			decider = "same_shard"
			expl = "a copy of this shard is already allocated to this node"
		}
		decisions = append(decisions, map[string]any{
			"node_id":       n.ID,
			"node_name":     n.Name,
			"node_decision": "no",
			"deciders": []map[string]any{
				{
					"decider":     decider,
					"decision":    "NO",
					"explanation": expl,
				},
			},
		})
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"index":                target.Index,
		"shard":                target.Shard,
		"primary":              target.Primary,
		"current_state":        "unassigned",
		"can_allocate":         "no",
		"allocate_explanation": target.AllocateExpl,
		"unassigned_info": map[string]any{
			"reason":                     target.UnassignedReason,
			"at":                         "2026-12-16T14:55:00Z",
			"failed_allocation_attempts": 1,
			"last_allocation_status":     "no_attempt",
		},
		"node_allocation_decisions": decisions,
	})
}

func (s *Server) handleMappings(w http.ResponseWriter, p string) {
	target := strings.Trim(strings.TrimSuffix(p, "/_mapping"), "/")
	s.mu.RLock()
	defer s.mu.RUnlock()
	names, ok := s.state.resolveTargetIndices(target)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "index_not_found_exception", "no such index ["+target+"]")
		return
	}
	out := make(map[string]any, len(names))
	for _, n := range names {
		out[n] = map[string]any{"mappings": s.state.indices[n].Mappings}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, p string) {
	target := strings.Trim(strings.TrimSuffix(p, "/_settings"), "/")
	s.mu.RLock()
	defer s.mu.RUnlock()
	names, ok := s.state.resolveTargetIndices(target)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "index_not_found_exception", "no such index ["+target+"]")
		return
	}
	out := make(map[string]any, len(names))
	for _, n := range names {
		idx := s.state.indices[n]
		indexMap := map[string]any{
			"number_of_shards":   strconv.Itoa(idx.Primary),
			"number_of_replicas": strconv.Itoa(idx.Replica),
			"creation_date":      "1797440000000",
		}
		for k, v := range idx.ExtraFields {
			indexMap[k] = v
		}
		out[n] = map[string]any{
			"settings": map[string]any{
				"index": indexMap,
			},
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	target := strings.Trim(strings.TrimSuffix(r.URL.Path, "/_settings"), "/")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "json_parse_exception", err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	names, ok := s.state.resolveTargetIndices(target)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "index_not_found_exception", "no such index ["+target+"]")
		return
	}

	settingsObj := payload
	if nested, ok := payload["index"].(map[string]any); ok {
		settingsObj = nested
	}

	for _, name := range names {
		idx := s.state.indices[name]
		if repRaw, has := settingsObj["number_of_replicas"]; has {
			if rep, ok := toInt(repRaw); ok && rep >= 0 {
				idx.Replica = rep
			}
		}
		if idx.ExtraFields == nil {
			idx.ExtraFields = map[string]any{}
		}
		for k, v := range settingsObj {
			if k == "number_of_replicas" {
				continue
			}
			if v == nil {
				delete(idx.ExtraFields, k)
			} else {
				idx.ExtraFields[k] = v
			}
		}
	}

	_ = json.NewEncoder(w).Encode(map[string]any{"acknowledged": true})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	target := strings.Trim(strings.TrimSuffix(r.URL.Path, "/_search"), "/")
	if target == "" {
		target = "_all"
	}

	var dsl map[string]any
	if r.Method == "POST" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &dsl); err != nil {
				writeJSONError(w, http.StatusBadRequest, "parsing_exception", err.Error())
				return
			}
		}
	}

	q := r.URL.Query().Get("q")
	size := 10
	if szStr := r.URL.Query().Get("size"); szStr != "" {
		if n, err := strconv.Atoi(szStr); err == nil && n > 0 {
			size = n
		}
	}
	sortExpr := r.URL.Query().Get("sort")
	var fields []string
	if inc := r.URL.Query().Get("_source_includes"); inc != "" {
		for _, f := range strings.Split(inc, ",") {
			if tr := strings.TrimSpace(f); tr != "" {
				fields = append(fields, tr)
			}
		}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	hits, total, ok := s.state.runSearch(target, q, dsl, size, sortExpr, fields)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "index_not_found_exception", "no such index ["+target+"]")
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"took":      3,
		"timed_out": false,
		"_shards":   map[string]any{"total": len(hits), "successful": len(hits), "skipped": 0, "failed": 0},
		"hits": map[string]any{
			"total": map[string]any{"value": total, "relation": "eq"},
			"hits":  hits,
		},
	})
}

func (s *Server) handlePutDoc(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 {
		writeJSONError(w, http.StatusBadRequest, "illegal_argument_exception", "expected /<index>/_doc/<id>")
		return
	}
	idxName, docID := parts[0], parts[2]
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		writeJSONError(w, http.StatusBadRequest, "mapper_parsing_exception", err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.state.indices[idxName]
	if !ok {
		idx = &demoIndex{Name: idxName, Status: "open", Primary: 1, Replica: 0, StoreBytes: 4096, Mappings: map[string]any{"properties": map[string]any{}}}
		s.state.indices[idxName] = idx
		s.state.indexOrder = append(s.state.indexOrder, idxName)
	}
	idx.Docs = append(idx.Docs, demoDoc{ID: docID, Source: doc})
	_ = json.NewEncoder(w).Encode(map[string]any{"_index": idxName, "_id": docID, "result": "created"})
}

func (s *Server) handleDeleteIndex(w http.ResponseWriter, p string) {
	target := strings.Trim(p, "/")
	if target == "" || strings.Contains(target, "/") {
		writeJSONError(w, http.StatusBadRequest, "illegal_argument_exception", "unsupported delete path "+p)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.indices[target]; !ok {
		writeJSONError(w, http.StatusNotFound, "index_not_found_exception", "no such index ["+target+"]")
		return
	}
	delete(s.state.indices, target)
	filtered := make([]string, 0, len(s.state.indexOrder))
	for _, name := range s.state.indexOrder {
		if name != target {
			filtered = append(filtered, name)
		}
	}
	s.state.indexOrder = filtered
	_ = json.NewEncoder(w).Encode(map[string]any{"acknowledged": true})
}

func writeJSONError(w http.ResponseWriter, status int, errType, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"type":   errType,
			"reason": reason,
		},
		"status": status,
	})
}
