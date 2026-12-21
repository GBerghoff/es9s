package client

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

func TestWriteGuard(t *testing.T) {
	tests := []struct {
		method string
		path   string
		safe   bool
	}{
		{"GET", "/_cluster/health", true},
		{"HEAD", "/app-logs", true},
		{"OPTIONS", "/", true},
		{"POST", "/app-logs/_search?size=10", true},
		{"POST", "/_msearch", true},
		{"POST", "/_all/_search", true},
		{"POST", "/app-logs/_count", true},
		{"POST", "/app-logs/_explain/1", true},
		{"POST", "/app-logs/_doc/1/_explain", true},
		{"POST", "/_sql", true},
		{"POST", "/_sql/translate", true},
		{"POST", "/_ppl", true},
		{"POST", "/_query", true},
		{"POST", "/_query/async", false},
		{"POST", "/%3Clogs-%7Bnow%2Fd%7D%3E/_search", true},
		{"GET", "/%3Cidx%2F_refresh%3E", false},
		{"GET", "/%3Cidx%7B1%7D%2F_refresh%3E", false},
		{"POST", "/donn%C3%A9es-*/_search", true},
		{"POST", "/_search#/../orders/_delete_by_query", false},
		{"GET", "/_cluster/health#frag", false},
		{"GET", "/%2e%2e/admin", false},
		{"GET", "/_flush", false},
		{"GET", "/%5fflush", false},
		{"GET", "/_flush/synced", false},
		{"GET", "/app-logs/_flush/synced", false},
		{"GET", "/%5fflush/synced", false},
		{"GET", "/app-logs/_refresh", false},
		{"GET", "/_search?scroll=1m", false},
		{"GET", "/_search/scroll", false},
		{"GET", "/app-logs?_method=DELETE", false},
		{"GET", "/_plugins/_sql?sql=DELETE+FROM+app-logs", false},
		{"POST", "/_search?keep_alive=5m", false},
		{"POST", "/_plugins/_sql", true},
		{"POST", "/_plugins/_ppl", true},
		{"POST", "/_plugins/_sql/_explain", true},
		{"POST", "/_opendistro/_sql", true},
		{"POST", "/_opendistro/_ppl/_explain", true},
		{"POST", "/_plugins/_ism/explain", true},
		{"POST", "/_opendistro/_ism/explain", true},
		{"POST", "/_plugins/_ism/explain/app-logs*", true},
		{"POST", "/_opendistro/_ism/explain/_all", true},
		{"POST", "/_plugins/_ism/retry/app-logs", false},
		{"POST", "/_plugins/_ism/explain/_retry", false},
		{"POST", "/_cluster/allocation/explain", true},
		{"POST", "/app-logs/_validate/query", true},
		{"POST", "/app-logs/_search/template", true},
		{"POST", "/app-logs/_msearch/template", true},
		{"POST", "/app-logs/_rank_eval", true},
		{"POST", "/app-logs/_search_shards", true},
		{"POST", "/app-logs/_terms_enum", true},
		{"POST", "/_render/search_template", true},
		{"POST", "/my-index/_doc/_search", false},
		{"POST", "/_doc/_search", false},
		{"POST", "/_search/_search", false},
		{"POST", "/app-logs%2f_search", false},
		{"POST", "/app-logs/%3f/_search", false},
		{"POST", "/app-logs;v=1/_search", false},
		{"POST", `/app-logs\_search`, false},
		{"POST", "/app-logs/../_search", false},
		{"POST", "/app-logs/./_search", false},
		{"GET", "/_cluster/health\r\nEvil: true", false},
		{"GET", "/_cluster/health\x00", false},
		{"GET", "/_cluster/health\x7f", false},
		{"POST", "/app-logs/_delete_by_query", false},
		{"POST", "/app-logs/_update_by_query", false},
		{"POST", "/_reindex", false},
		{"POST", "/_bulk", false},
		{"POST", "/app-logs/_doc", false},
		{"POST", "/app-logs/_refresh", false},
		{"PUT", "/app-logs/_settings", false},
		{"DELETE", "/app-logs", false},
		{"PATCH", "/_cluster/settings", false},
	}

	for _, tc := range tests {
		got := IsReadOnlyRequest(tc.method, tc.path)
		if got != tc.safe {
			t.Errorf("IsReadOnlyRequest(%q, %q) = %v, want %v", tc.method, tc.path, got, tc.safe)
		}
		err := CheckWriteGuard(tc.method, tc.path, false)
		if tc.safe && err != nil {
			t.Errorf("CheckWriteGuard(%q, %q, false) unexpected err: %v", tc.method, tc.path, err)
		}
		if !tc.safe && exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Errorf("CheckWriteGuard(%q, %q, false) exitcode = %d, want %d", tc.method, tc.path, exitcode.CodeOf(err), exitcode.BadRequest)
		}
		if err := CheckWriteGuard(tc.method, tc.path, true); err != nil {
			t.Errorf("CheckWriteGuard(%q, %q, true) unexpected err: %v", tc.method, tc.path, err)
		}
	}
}

func TestFlavorDetectionAndCatParsing(t *testing.T) {
	ctx := context.Background()

	for _, flavor := range []Flavor{FlavorElasticsearch, FlavorOpenSearch} {
		t.Run(string(flavor), func(t *testing.T) {
			srv := newMockClusterServer(mockClusterOpts{
				Flavor:     flavor,
				Status:     "yellow",
				DataNodes:  1,
				Unassigned: 1,
			})
			defer srv.Close()

			c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("New failed: %v", err)
			}

			assertFlavorCoreEndpoints(ctx, t, c, flavor)
			assertFlavorExtendedEndpoints(ctx, t, c)
		})
	}
}

func assertFlavorCoreEndpoints(ctx context.Context, t *testing.T, c *Client, flavor Flavor) {
	t.Helper()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("Info failed: %v", err)
	}
	if info.Flavor != flavor {
		t.Fatalf("Flavor = %q, want %q", info.Flavor, flavor)
	}

	indices, err := c.CatIndices(ctx, "")
	if err != nil {
		t.Fatalf("CatIndices failed: %v", err)
	}
	if len(indices) != 2 || indices[0].DocsCount != 5 || indices[1].DocsCount != 0 {
		t.Fatalf("unexpected indices: %+v", indices)
	}

	shards, err := c.CatShards(ctx, "")
	if err != nil {
		t.Fatalf("CatShards failed: %v", err)
	}
	if len(shards) != 2 || shards[1].State != "UNASSIGNED" || shards[1].UnassignedReason != "INDEX_CREATED" {
		t.Fatalf("unexpected shards: %+v", shards)
	}

	nodes, err := c.CatNodes(ctx)
	if err != nil {
		t.Fatalf("CatNodes failed: %v", err)
	}
	if len(nodes) != 1 || !nodes[0].Master || nodes[0].DiskUsedPercent != 42.5 {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}

	tasks, err := c.CatTasks(ctx)
	if err != nil {
		t.Fatalf("CatTasks failed: %v", err)
	}
	if len(tasks) != 2 || tasks[0].RunningTime != "1.5s" {
		t.Fatalf("expected longest task first, got: %+v", tasks)
	}
}

func assertFlavorExtendedEndpoints(ctx context.Context, t *testing.T, c *Client) {
	t.Helper()

	aliases, err := c.CatAliases(ctx, "")
	if err != nil {
		t.Fatalf("CatAliases failed: %v", err)
	}
	if len(aliases) != 2 || aliases[0].Alias != "logs-read" || !aliases[0].HasFilter || !aliases[1].IsWriteIndex {
		t.Fatalf("unexpected aliases: %+v", aliases)
	}

	filteredAliases, err := c.CatAliases(ctx, "pay*")
	if err != nil || len(filteredAliases) != 1 || filteredAliases[0].Alias != "payments-write" {
		t.Fatalf("unexpected filtered aliases: %+v err=%v", filteredAliases, err)
	}

	pools, err := c.CatThreadPool(ctx, "es-node-1")
	if err != nil {
		t.Fatalf("CatThreadPool failed: %v", err)
	}
	if len(pools) != 1 || pools[0].Rejected != 5 || pools[0].Queue != 4 {
		t.Fatalf("unexpected thread pools: %+v", pools)
	}

	hot, err := c.NodeHotThreads(ctx, "es-node-1")
	if err != nil {
		t.Fatalf("NodeHotThreads failed: %v", err)
	}
	if len(hot.Sections) != 1 || hot.Sections[0].Node != "es-node-1" || !strings.Contains(hot.Sections[0].Body, "82.4%") {
		t.Fatalf("unexpected hot threads: %+v", hot)
	}

	exp, err := c.AllocationExplain(ctx, nil)
	if err != nil {
		t.Fatalf("AllocationExplain failed: %v", err)
	}
	if exp.NodeAllocationDecisions[0].Deciders[0].Decider != "same_shard" {
		t.Fatalf("unexpected decider: %+v", exp)
	}

	searchRes, err := c.Search(ctx, "app-logs", "status:500", nil, 5, "", nil)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if searchRes.TotalHits != 1 || len(searchRes.Hits) != 1 {
		t.Fatalf("unexpected search results: %+v", searchRes)
	}
}

func TestAuthAndErrorMapping(t *testing.T) {
	ctx := context.Background()

	t.Run("basic auth and 401", func(t *testing.T) {
		srv := newMockClusterServer(mockClusterOpts{
			HeaderCheck: func(r *http.Request) int {
				u, p, ok := r.BasicAuth()
				if !ok || u != "elastic" || p != "secret" {
					return http.StatusUnauthorized
				}
				return 0
			},
		})
		defer srv.Close()

		badClient, _ := New(config.Resolved{URL: srv.URL, User: "elastic", Password: "wrong", Timeout: 5 * time.Second})
		_, err := badClient.Info(ctx)
		if exitcode.CodeOf(err) != exitcode.Auth {
			t.Fatalf("expected Auth exit code 4, got %d (%v)", exitcode.CodeOf(err), err)
		}

		okClient, _ := New(config.Resolved{URL: srv.URL, User: "elastic", Password: "secret", Timeout: 5 * time.Second})
		if _, err := okClient.Info(ctx); err != nil {
			t.Fatalf("expected basic auth success, got %v", err)
		}
	})

	t.Run("api key id:secret auto-base64", func(t *testing.T) {
		wantHeader := "ApiKey " + base64.StdEncoding.EncodeToString([]byte("id123:keysecret"))
		srv := newMockClusterServer(mockClusterOpts{
			HeaderCheck: func(r *http.Request) int {
				if r.Header.Get("Authorization") != wantHeader {
					return http.StatusForbidden
				}
				return 0
			},
		})
		defer srv.Close()

		c, _ := New(config.Resolved{URL: srv.URL, APIKey: "id123:keysecret", Timeout: 5 * time.Second})
		if _, err := c.Info(ctx); err != nil {
			t.Fatalf("expected API key auth success, got %v", err)
		}
	})

	t.Run("bearer token", func(t *testing.T) {
		srv := newMockClusterServer(mockClusterOpts{
			HeaderCheck: func(r *http.Request) int {
				if r.Header.Get("Authorization") != "Bearer tok-xyz" {
					return http.StatusUnauthorized
				}
				return 0
			},
		})
		defer srv.Close()

		c, _ := New(config.Resolved{URL: srv.URL, Bearer: "tok-xyz", Timeout: 5 * time.Second})
		if _, err := c.Info(ctx); err != nil {
			t.Fatalf("expected Bearer auth success, got %v", err)
		}
	})

	t.Run("no unassigned shards", func(t *testing.T) {
		srv := newMockClusterServer(mockClusterOpts{Unassigned: 0})
		defer srv.Close()

		c, _ := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		_, err := c.AllocationExplain(ctx, nil)
		if err != ErrNoUnassignedShards {
			t.Fatalf("expected ErrNoUnassignedShards, got %v", err)
		}
	})

	t.Run("write guard blocks DELETE unless allowWrite", func(t *testing.T) {
		srv := newMockClusterServer(mockClusterOpts{})
		defer srv.Close()

		roClient, _ := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: false})
		_, err := roClient.RawRequest(ctx, "DELETE", "/app-logs", nil)
		if exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest (5), got %d (%v)", exitcode.CodeOf(err), err)
		}

		rwClient, _ := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: true})
		resp, err := rwClient.RawRequest(ctx, "DELETE", "/app-logs", nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("expected DELETE success with allowWrite, got resp=%+v err=%v", resp, err)
		}
	})
}

func TestTLSAndHTTPUnusedCert(t *testing.T) {
	ctx := context.Background()

	// Unused CACert path must be ignored for plain http:// URLs.
	httpSrv := newMockClusterServer(mockClusterOpts{})
	defer httpSrv.Close()

	httpClient, err := New(config.Resolved{
		URL:     httpSrv.URL,
		CACert:  "/nonexistent/path/ca.crt",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("http client should ignore CACert: %v", err)
	}
	if _, err := httpClient.Info(ctx); err != nil {
		t.Fatalf("http Info failed: %v", err)
	}

	// Self-signed TLS server: reject by default (exit 3), allow with --insecure or --cacert.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"tls-es","version":{"number":"8.17.0"}}`))
	}))
	defer tlsSrv.Close()

	strictClient, err := New(config.Resolved{URL: tlsSrv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strictClient.Info(ctx); exitcode.CodeOf(err) != exitcode.Connection {
		t.Fatalf("expected Connection exit 3 for untrusted TLS, got %d (%v)", exitcode.CodeOf(err), err)
	}

	insecureClient, err := New(config.Resolved{URL: tlsSrv.URL, Insecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insecureClient.Info(ctx); err != nil {
		t.Fatalf("expected --insecure TLS success, got %v", err)
	}

	// Export server cert to temp PEM file and test --cacert.
	cert := tlsSrv.Certificate()
	x509Cert, err := x509.ParseCertificate(cert.Raw)
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(t.TempDir(), "ca.pem")
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: x509Cert.Raw})
	if err := os.WriteFile(pemPath, pemData, 0o600); err != nil {
		t.Fatal(err)
	}

	caClient, err := New(config.Resolved{URL: tlsSrv.URL, CACert: pemPath, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("caClient init failed: %v", err)
	}
	info, err := caClient.Info(ctx)
	if err != nil {
		t.Fatalf("expected --cacert TLS success, got %v", err)
	}
	if info.ClusterName != "tls-es" {
		t.Fatalf("unexpected cluster name: %q", info.ClusterName)
	}
}

func TestRedirectsAreBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://evil.example.com/", http.StatusFound)
	}))
	defer srv.Close()

	c, _ := New(config.Resolved{URL: srv.URL, Bearer: "super-secret", Timeout: 5 * time.Second})
	_, err := c.Info(context.Background())
	if exitcode.CodeOf(err) != exitcode.Connection {
		t.Fatalf("expected Connection exit 3 on redirect, got %d (%v)", exitcode.CodeOf(err), err)
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("secret leaked in redirect error: %v", err)
	}
}

func TestWriteGuardSanitizesPath(t *testing.T) {
	err := CheckWriteGuard("DELETE", "/app-logs\x1b[31m\n?token=secret123", false)
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest, got %d (%v)", exitcode.CodeOf(err), err)
	}
	msg := err.Error()
	if strings.Contains(msg, "\x1b") || strings.Contains(msg, "\n") || strings.Contains(msg, "secret123") {
		t.Fatalf("write guard leaked control chars or secret: %q", msg)
	}
	if !strings.Contains(msg, "token=[REDACTED]") {
		t.Fatalf("expected redacted query token in write guard error: %q", msg)
	}
}

func TestClientHelpers(t *testing.T) {
	c, err := New(config.Resolved{URL: "http://localhost:9200", Timeout: 12 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout() != 12*time.Second {
		t.Fatalf("Timeout() = %v, want 12s", c.Timeout())
	}
	if !IsSystemIndex(".security-7") || !IsSystemIndex(".kibana") {
		t.Fatal("expected dot-prefixed index to be system index")
	}
	for _, sysDS := range []string{
		".ds-.fleet-actions-results-2026.01.01-000001",
		".ds-.logs-deprecation.elasticsearch-default-2026.01.01-000001",
		".ds-.slm-history-7-2026.01.01-000001",
		".ds-ilm-history-5-2026.01.01-000001",
		"top_queries-2026.04.19-01234",
	} {
		if !IsSystemIndex(sysDS) {
			t.Fatalf("expected IsSystemIndex(%q) = true", sysDS)
		}
	}
	if IsSystemIndex(".ds-logs-2026.01.01-000001") || IsSystemIndex("app-logs") || IsSystemIndex("top_queries") {
		t.Fatal("unexpected IsSystemIndex=true for data stream or normal index")
	}
	encoded, err := json.Marshal(HotThreadsResult{
		Raw:      "secret-raw-dump",
		Sections: []HotThreadSection{{Node: "n1", Header: "::: {n1}", Body: "80% cpu"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-raw-dump") || strings.Contains(string(encoded), `"raw"`) {
		t.Fatalf("HotThreadsResult.Raw leaked into JSON: %s", encoded)
	}
}

func TestResponseSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := bytes.Repeat([]byte("a"), 1<<20)
		for i := 0; i < 33; i++ {
			_, _ = w.Write(chunk)
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CatIndices(context.Background(), "")
	if exitcode.CodeOf(err) != exitcode.Connection {
		t.Fatalf("expected Connection exit 3 for >32 MiB response, got %d (%v)", exitcode.CodeOf(err), err)
	}
	if !strings.Contains(err.Error(), "exceeded 32 MiB limit") {
		t.Fatalf("unexpected overflow error: %v", err)
	}
}

func TestOpenSearchClusterManagerFallback(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		cols := r.URL.Query().Get("h")
		if strings.Contains(cols, ",master,") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"illegal_argument_exception","reason":"No known column header [master]"}}`))
			return
		}
		if !strings.Contains(cols, ",cluster_manager,") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"reason":"missing cluster_manager column"}}`))
			return
		}
		_, _ = w.Write([]byte(`[{"name":"os3-cm","ip":"10.0.0.1","node.role":"cluster_manager,data","cluster_manager":"*","cpu":"5","load_1m":"0.1","heap.percent":"30","ram.percent":"40","disk.used_percent":"20","disk.avail":"100","disk.total":"500"}]`))
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	nodes, err := c.CatNodes(ctx)
	if err != nil {
		t.Fatalf("first CatNodes failed: %v", err)
	}
	if len(nodes) != 1 || !nodes[0].Master || nodes[0].Name != "os3-cm" {
		t.Fatalf("unexpected nodes on fallback: %+v", nodes)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 calls on initial fallback, got %d", calls.Load())
	}

	nodes2, err := c.CatNodes(ctx)
	if err != nil {
		t.Fatalf("second CatNodes failed: %v", err)
	}
	if len(nodes2) != 1 || !nodes2[0].Master {
		t.Fatalf("unexpected nodes on second call: %+v", nodes2)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 total calls (cached cluster_manager), got %d", calls.Load())
	}
}

func TestScrubAndErrorSanitization(t *testing.T) {
	ctx := context.Background()
	basicB64 := base64.StdEncoding.EncodeToString([]byte("elastic:my-pass"))
	apiKeyB64 := base64.StdEncoding.EncodeToString([]byte("key1:key-secret"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"reason":"bad\u001b[31m\n\u202eheader ` + basicB64 + ` and ` + apiKeyB64 + `"}}`))
	}))
	defer srv.Close()

	cBasic, _ := New(config.Resolved{URL: srv.URL, User: "elastic", Password: "my-pass", Timeout: 5 * time.Second})
	_, _, err := cBasic.Do(ctx, "GET", "/_cluster/health?token=url-tok", nil)
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "bad header") {
		t.Fatalf("expected sanitized reason in error: %q", msg)
	}
	if strings.Contains(msg, basicB64) || strings.Contains(msg, "my-pass") || strings.Contains(msg, "url-tok") {
		t.Fatalf("basic secret leaked in error: %q", msg)
	}
	if strings.ContainsAny(msg, "\x1b\n\r\u202e") {
		t.Fatalf("terminal/bidi escapes leaked in error: %q", msg)
	}

	cKey, _ := New(config.Resolved{URL: srv.URL, APIKey: "key1:key-secret", Timeout: 5 * time.Second})
	_, _, err2 := cKey.Do(ctx, "GET", "/_cluster/health", nil)
	if err2 == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err2.Error(), apiKeyB64) || strings.Contains(err2.Error(), "key-secret") {
		t.Fatalf("apiKey secret leaked in error: %q", err2.Error())
	}
}

func TestWildcardPatternsAndSearchShardsAggs(t *testing.T) {
	ctx := context.Background()
	var seenCatIdxURI, seenCatShardURI, seenWildcardSearchURI, seenSingleSearchURI string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			seenCatIdxURI = r.RequestURI
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"payments-1","pri":"1","rep":"0","docs.count":"1","docs.deleted":"0","store.size":"100"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			seenCatShardURI = r.RequestURI
			_, _ = w.Write([]byte(`[{"index":"payments-1","shard":"0","prirep":"p","state":"STARTED","docs":"1","store":"100","node":"n1"}]`))
		case strings.HasSuffix(r.URL.Path, "/_search"):
			if strings.Contains(r.URL.Path, "*") {
				seenWildcardSearchURI = r.RequestURI
				_, _ = w.Write([]byte(`{
					"took":4,
					"_shards":{"total":3,"successful":2,"skipped":0,"failed":1,"failures":[{"shard":0,"index":"broken-idx","node":"n1","reason":{"type":"no_shard_available_action_exception","reason":"No shard\u001b[31m available"}}]},
					"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"payments-1","_id":"1","_source":{"status":200}}]},
					"aggregations":{"by_status":{"buckets":[{"key":200,"doc_count":1}]}}
				}`))
				return
			}
			seenSingleSearchURI = r.RequestURI
			_, _ = w.Write([]byte(`{"took":1,"_shards":{"total":1,"successful":1,"failed":0},"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`))
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.CatIndices(ctx, "payments*"); err != nil {
		t.Fatalf("CatIndices wildcard failed: %v", err)
	}
	if !strings.HasPrefix(seenCatIdxURI, "/_cat/indices/payments*?") {
		t.Fatalf("wildcard escaped unexpectedly: %s", seenCatIdxURI)
	}

	if _, err := c.CatShards(ctx, "payments*"); err != nil {
		t.Fatalf("CatShards wildcard failed: %v", err)
	}
	if !strings.HasPrefix(seenCatShardURI, "/_cat/shards/payments*?") {
		t.Fatalf("shard wildcard escaped unexpectedly: %s", seenCatShardURI)
	}

	res, err := c.Search(ctx, "payments*,logs*", "*", nil, 10, "", nil)
	if err != nil {
		t.Fatalf("Search wildcard failed: %v", err)
	}
	if !strings.HasPrefix(seenWildcardSearchURI, "/payments*,logs*/_search?") || !strings.Contains(seenWildcardSearchURI, "expand_wildcards=open") || !strings.Contains(seenWildcardSearchURI, "ignore_unavailable=true") {
		t.Fatalf("unexpected wildcard search URI: %s", seenWildcardSearchURI)
	}
	if res.Shards == nil || res.Shards.Failed != 1 || len(res.Shards.Failures) != 1 || strings.Contains(res.Shards.Failures[0].Reason, "\x1b") {
		t.Fatalf("expected sanitized shard failure metadata, got %+v", res.Shards)
	}
	if len(res.Aggregations) == 0 {
		t.Fatal("expected Aggregations to be preserved")
	}

	if _, err := c.Search(ctx, "payments-1", "*", nil, 10, "", nil); err != nil {
		t.Fatalf("single index Search failed: %v", err)
	}
	if strings.Contains(seenSingleSearchURI, "expand_wildcards") {
		t.Fatalf("single index search should not force expand_wildcards=open: %s", seenSingleSearchURI)
	}

	if got := escapeIndexPattern("idx with space,payments*"); got != "idx%20with%20space,payments*" {
		t.Fatalf("escapeIndexPattern = %q", got)
	}
}

func TestPrecisionPreservationAndRawPathRedaction(t *testing.T) {
	ctx := context.Background()
	var seenDSL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_search"):
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r.Body)
			seenDSL = buf.String()
			_, _ = w.Write([]byte(`{"took":1,"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_index":"logs","_id":"1","_source":{"trace_id":1734468010123456789}}]}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	sr, err := c.Search(ctx, "<logs-{now/d}>", "", []byte(`{"query":{"term":{"trace_id":1734468010123456789}}}`), 5, "", nil)
	if err != nil {
		t.Fatalf("date-math POST Search failed: %v", err)
	}
	if !strings.Contains(seenDSL, "1734468010123456789") {
		t.Fatalf("outbound 64-bit integer lost precision: %s", seenDSL)
	}
	encodedHits, _ := json.Marshal(sr.Hits)
	if !strings.Contains(string(encodedHits), "1734468010123456789") {
		t.Fatalf("inbound 64-bit integer lost precision: %s", encodedHits)
	}

	rawResp, err := c.RawRequest(ctx, "GET", "/_cluster/health?api_key=topsecret123", nil)
	if err != nil {
		t.Fatalf("RawRequest failed: %v", err)
	}
	if strings.Contains(rawResp.Path, "topsecret123") || !strings.Contains(rawResp.Path, "[REDACTED]") {
		t.Fatalf("RawResponse.Path leaked query secret: %q", rawResp.Path)
	}
}

type ephemeralMTLSFiles struct {
	caCertPath     string
	clientCertPath string
	clientKeyPath  string
	serverCert     tls.Certificate
	caPool         *x509.CertPool
}

func generateEphemeralMTLS(t *testing.T) ephemeralMTLSFiles {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "es9s-test-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(caPEM)

	// Sign server certificate for 127.0.0.1 and localhost.
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srvKeyBytes, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		t.Fatal(err)
	}
	srvPair, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyBytes}),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Sign client certificate.
	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "es9s-mtls-operator"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cliKeyBytes, err := x509.MarshalECPrivateKey(cliKey)
	if err != nil {
		t.Fatal(err)
	}
	cliCertPath := filepath.Join(dir, "client.crt")
	cliKeyPath := filepath.Join(dir, "client.key")
	if err := os.WriteFile(cliCertPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cliKeyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyBytes}), 0o600); err != nil {
		t.Fatal(err)
	}

	return ephemeralMTLSFiles{
		caCertPath:     caPath,
		clientCertPath: cliCertPath,
		clientKeyPath:  cliKeyPath,
		serverCert:     srvPair,
		caPool:         caPool,
	}
}

func TestMTLSHandshakeWithEphemeralCA(t *testing.T) {
	ctx := context.Background()
	pki := generateEphemeralMTLS(t)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.TLS.PeerCertificates[0].Subject.CommonName != "es9s-mtls-operator" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"mtls-node","cluster_name":"es9s-mtls-operator","version":{"number":"8.17.0"}}`))
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.caPool,
	}
	srv.StartTLS()
	defer srv.Close()

	// 1. Asymmetric Cert without Key must fail immediately with BadRequest.
	if _, err := New(config.Resolved{URL: srv.URL, Cert: pki.clientCertPath, Timeout: 5 * time.Second}); exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for asymmetric Cert without Key, got %v", err)
	}

	// 2. Client with CACert only (no client cert) must fail mTLS handshake with Connection exit code.
	noClientCert, err := New(config.Resolved{
		URL:     srv.URL,
		CACert:  pki.caCertPath,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer noClientCert.Close()
	if _, err := noClientCert.Info(ctx); exitcode.CodeOf(err) != exitcode.Connection {
		t.Fatalf("expected Connection exit 3 when mTLS client cert is omitted, got %d (%v)", exitcode.CodeOf(err), err)
	}

	// 3. Full verified mTLS (CACert + Cert + Key) succeeds.
	strictMTLS, err := New(config.Resolved{
		URL:     srv.URL,
		CACert:  pki.caCertPath,
		Cert:    pki.clientCertPath,
		Key:     pki.clientKeyPath,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("strict mTLS client init failed: %v", err)
	}
	defer strictMTLS.Close()
	info, err := strictMTLS.Info(ctx)
	if err != nil || info.ClusterName != "es9s-mtls-operator" {
		t.Fatalf("strict mTLS Info failed: info=%+v err=%v", info, err)
	}

	// 4. Insecure=true + Cert + Key must still load and present client certificates to mTLS servers.
	insecureMTLS, err := New(config.Resolved{
		URL:      srv.URL,
		Insecure: true,
		Cert:     pki.clientCertPath,
		Key:      pki.clientKeyPath,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("insecure mTLS client init failed: %v", err)
	}
	defer insecureMTLS.Close()
	info2, err := insecureMTLS.Info(ctx)
	if err != nil || info2.ClusterName != "es9s-mtls-operator" {
		t.Fatalf("insecure mTLS failed to send client cert: info=%+v err=%v", info2, err)
	}
}

func TestCustomHeadersCloudIDEnvSecretsAndStdin(t *testing.T) {
	ctx := context.Background()
	const (
		proxySecret = "cf-access-token-xyz-98765"
		envAPIKey   = "keyid:env-api-secret-value"
		stdinAPIKey = "stdinid:stdin-api-secret-value"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Access-Token") != proxySecret || r.Header.Get("X-Tenant") != "override-tenant" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"reason":"bad proxy header ` + proxySecret + `"}}`))
			return
		}
		auth := r.Header.Get("Authorization")
		wantEnvAuth := "ApiKey " + base64.StdEncoding.EncodeToString([]byte(envAPIKey))
		wantStdinAuth := "ApiKey " + base64.StdEncoding.EncodeToString([]byte(stdinAPIKey))
		if auth != wantEnvAuth && auth != wantStdinAuth {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"reason":"bad api key ` + proxySecret + `"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"n1","cluster_name":"enterprise-es","version":{"number":"8.17.0"}}`))
	}))
	defer srv.Close()

	// 1. Profile with APIKeyEnv + custom headers + CLI -H override.
	cfgFile := &config.File{
		Profiles: map[string]config.Profile{
			"ent": {
				URL:       srv.URL,
				APIKeyEnv: "ENT_ES_API_KEY",
				Headers: map[string]string{
					"CF-Access-Token": proxySecret,
					"x-tenant":        "initial-tenant",
				},
			},
		},
	}
	resolved, err := config.Resolve(cfgFile, func(k string) string {
		if k == "ENT_ES_API_KEY" {
			return envAPIKey
		}
		return ""
	}, config.Overrides{
		Profile: "ent",
		Headers: []string{"X-Tenant: override-tenant"},
	})
	if err != nil {
		t.Fatalf("config.Resolve failed: %v", err)
	}

	c, err := New(resolved)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	if c.Config().Headers["CF-Access-Token"] != redact.RedactedValue || c.Config().Headers["X-Tenant"] != redact.RedactedValue {
		t.Fatalf("Client.Config() failed to redact custom headers: %+v", c.Config().Headers)
	}
	if scrubbed := c.Scrub("failed with " + proxySecret + " and " + envAPIKey); strings.Contains(scrubbed, proxySecret) || strings.Contains(scrubbed, "env-api-secret-value") {
		t.Fatalf("Client.Scrub leaked custom header or APIKeyEnv secret: %q", scrubbed)
	}
	if info, err := c.Info(ctx); err != nil || info.ClusterName != "enterprise-es" {
		t.Fatalf("Info with custom headers + APIKeyEnv failed: info=%+v err=%v", info, err)
	}

	// 2. --api-key-stdin flow via config.ReadStdinSecret -> Overrides{APIKeySet: true} -> Client.
	readKey, err := config.ReadStdinSecret(strings.NewReader(stdinAPIKey+"\n"), "api-key-stdin", true)
	if err != nil {
		t.Fatalf("ReadStdinSecret failed: %v", err)
	}
	resolvedStdin, err := config.Resolve(cfgFile, nil, config.Overrides{
		Profile:   "ent",
		APIKey:    readKey,
		APIKeySet: true,
		Headers:   []string{"X-Tenant: override-tenant"},
	})
	if err != nil {
		t.Fatalf("Resolve with stdin API key override failed: %v", err)
	}
	cStdin, err := New(resolvedStdin)
	if err != nil {
		t.Fatal(err)
	}
	defer cStdin.Close()
	if info, err := cStdin.Info(ctx); err != nil || info.ClusterName != "enterprise-es" {
		t.Fatalf("Info with --api-key-stdin failed: info=%+v err=%v", info, err)
	}
	if strings.Contains(cStdin.Scrub("key="+stdinAPIKey), "stdin-api-secret-value") {
		t.Fatal("Client.Scrub leaked stdin API key")
	}

	// 3. Cloud ID resolved into Client baseURL cleanly.
	cloudPayload := base64.StdEncoding.EncodeToString([]byte("us-east-1.aws.found.io$4aaf36e15f90474394c1652ccb4bb7e5$41f18cddee104227b6ca4d413e5c900b"))
	resolvedCloud, err := config.Resolve(nil, nil, config.Overrides{
		CloudID: "staging:" + cloudPayload,
		APIKey:  "id:cloudsecret",
	})
	if err != nil {
		t.Fatalf("Resolve CloudID failed: %v", err)
	}
	cCloud, err := New(resolvedCloud)
	if err != nil {
		t.Fatalf("New CloudID client failed: %v", err)
	}
	defer cCloud.Close()
	if cCloud.Config().URL != "https://4aaf36e15f90474394c1652ccb4bb7e5.us-east-1.aws.found.io:443" {
		t.Fatalf("unexpected CloudID client URL: %q", cCloud.Config().URL)
	}
}

func TestCheckWriteGuardWithBodyAndForbiddenBaseURLs(t *testing.T) {
	ctx := context.Background()

	sqlPaths := []string{"/_sql", "/_plugins/_sql", "/_opendistro/_sql", "/%5Fplugins/%5Fsql?format=json"}
	safeBodies := []string{
		`{"query":"SELECT * FROM app-logs LIMIT 5"}`,
		`{"query":"  /* trace=1 */ select count(*) from \"app-logs\"; "}`,
		`{"query":"-- header comment\nSHOW TABLES LIKE 'logs%'"}`,
		`{"query":"DESCRIBE TABLES LIKE 'app-logs'"}`,
		`{"query":"DESC app_logs"}`,
		`{"query":"EXPLAIN SELECT * FROM app-logs"}`,
		`{"query":"WITH recent AS (SELECT * FROM app-logs) SELECT * FROM recent"}`,
		`{"query":"(SELECT 'DELETE; FROM' AS literal)"}`,
		`{"query":"SELECT deleted_at, updated_at, created_at FROM app_logs WHERE action = 'DELETE' AND target = 'INTO'"}`,
		`{"cursor":"dDXF1ZXJ5QW5kRmV0Y2gB"}`,
	}
	blockedBodies := []string{
		`{"query":"DELETE FROM app-logs WHERE status = 500"}`,
		`{"query":"/* SELECT * FROM x */ DELETE FROM app-logs"}`,
		`{"query":"-- SELECT 1\nDELETE FROM app-logs"}`,
		`{"query":"/*!50000 DELETE FROM app-logs */"}`,
		`{"query":"INSERT INTO app-logs VALUES (1)"}`,
		`{"query":"UPDATE app-logs SET status = 200"}`,
		`{"query":"DROP TABLE app-logs"}`,
		`{"query":"WITH t AS (SELECT 1) DELETE FROM app-logs"}`,
		`{"query":"WITH t AS (SELECT 1) UPDATE app-logs SET x = 1"}`,
		`{"query":"EXPLAIN ANALYZE DELETE FROM app-logs"}`,
		`{"query":"SELECT * INTO new_table FROM app-logs"}`,
		`{"query":"EXPLAIN CREATE TABLE evil (id INT)"}`,
		`{"query":"WITH t AS (SELECT 1) MERGE INTO app-logs"}`,
		`{"query":"WITH t AS (SELECT 1) TRUNCATE TABLE app-logs"}`,
		`{"query":"SELECT 1; DELETE FROM app-logs"}`,
		`{"query":"DELETE FROM app-logs","QUERY":"SELECT 1"}`,
		`{}`,
		``,
		`not-json`,
	}

	for _, p := range sqlPaths {
		for _, b := range safeBodies {
			if err := CheckWriteGuardWithBody("POST", p, []byte(b), false); err != nil {
				t.Fatalf("expected safe SQL allowed on %s body=%s, got %v", p, b, err)
			}
		}
		for _, b := range blockedBodies {
			err := CheckWriteGuardWithBody("POST", p, []byte(b), false)
			if exitcode.CodeOf(err) != exitcode.BadRequest {
				t.Fatalf("expected mutating/invalid SQL blocked (exit 5) on %s body=%s, got %v", p, b, err)
			}
			if err := CheckWriteGuardWithBody("POST", p, []byte(b), true); err != nil {
				t.Fatalf("expected allowWrite=true to permit %s body=%s, got %v", p, b, err)
			}
		}
	}

	// translate, _explain, and _ingest/pipeline/_simulate dry-run endpoints are allowed in RO mode.
	for _, explainPath := range []string{
		"/_sql/translate",
		"/_plugins/_sql/_explain",
		"/_opendistro/_sql/_explain",
		"/_ingest/pipeline/_simulate",
		"/_ingest/pipeline/api-events-normalize-v2/_simulate?verbose=true",
	} {
		if err := CheckWriteGuardWithBody("POST", explainPath, []byte(`{"query":"DELETE FROM app-logs"}`), false); err != nil {
			t.Fatalf("expected %s to remain allowed, got %v", explainPath, err)
		}
	}
	for _, blockedPipelinePath := range []string{
		"/_ingest/pipeline/api-events-normalize-v2",
		"/_ingest/pipeline/_all/_simulate",
	} {
		if err := CheckWriteGuardWithBody("POST", blockedPipelinePath, []byte(`{}`), false); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected %s blocked in RO mode, got %v", blockedPipelinePath, err)
		}
	}

	// Non-empty request bodies on GET, HEAD, or OPTIONS are blocked in read-only mode.
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		if err := CheckWriteGuardWithBody(m, "/_sql", []byte(`{"query":"DELETE FROM app-logs"}`), false); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected %s with body blocked in RO mode, got %v", m, err)
		}
		if err := CheckWriteGuardWithBody(m, "/_cluster/health", nil, false); err != nil {
			t.Fatalf("expected %s without body allowed in RO mode, got %v", m, err)
		}
	}

	// POST /_query allows synchronous ES|QL queries and blocks async search persistence options in read-only mode.
	if err := CheckWriteGuardWithBody("POST", "/_query", []byte(`{"query":"FROM app-logs | LIMIT 5"}`), false); err != nil {
		t.Fatalf("expected synchronous ES|QL POST /_query allowed, got %v", err)
	}
	for _, asyncBody := range []string{
		`{"query":"FROM app-logs","keep_on_completion":true}`,
		`{"query":"FROM app-logs","wait_for_completion_timeout":"0s"}`,
		`{"query":"FROM app-logs","keep_alive":"5d"}`,
	} {
		if err := CheckWriteGuardWithBody("POST", "/_query", []byte(asyncBody), false); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected POST /_query body %s blocked in RO mode, got %v", asyncBody, err)
		}
	}

	// End-to-end Client enforcement via doHTTPWithAccept + forbidden base URL segments + multi-segment basePath POST guard.
	var sqlHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sqlHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema":[],"datarows":[]}`))
	}))
	defer srv.Close()

	roClient, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second, AllowWrite: false})
	if err != nil {
		t.Fatal(err)
	}
	defer roClient.Close()

	if _, err := roClient.RawRequest(ctx, "POST", "/_plugins/_sql", []byte(`{"query":"DELETE FROM app-logs"}`)); exitcode.CodeOf(err) != exitcode.BadRequest || sqlHits.Load() != 0 {
		t.Fatalf("expected Client.RawRequest to block OpenSearch SQL DELETE before wire call, hits=%d err=%v", sqlHits.Load(), err)
	}
	if _, err := roClient.RawRequest(ctx, "POST", "/_plugins/_sql", []byte(`{"query":"SELECT * FROM app-logs LIMIT 1"}`)); err != nil || sqlHits.Load() != 1 {
		t.Fatalf("expected Client.RawRequest to allow SELECT on /_plugins/_sql, hits=%d err=%v", sqlHits.Load(), err)
	}

	// 2-segment basePath (/idx/type) + 1-segment _ POST (/_query) blocked in RO mode (ES 7 typed doc indexing split bypass).
	twoSegClient, err := New(config.Resolved{URL: srv.URL + "/idx/type", Timeout: 5 * time.Second, AllowWrite: false})
	if err != nil {
		t.Fatalf("expected 2-segment proxy base URL to construct cleanly, got %v", err)
	}
	defer twoSegClient.Close()
	if _, err := twoSegClient.RawRequest(ctx, "POST", "/_query", []byte(`{"query":"FROM logs"}`)); exitcode.CodeOf(err) != exitcode.BadRequest || sqlHits.Load() != 1 {
		t.Fatalf("expected 2-segment basePath + POST /_query blocked in RO mode, hits=%d err=%v", sqlHits.Load(), err)
	}
	if _, err := twoSegClient.RawRequest(ctx, "POST", "/logs/_search", []byte(`{}`)); err != nil || sqlHits.Load() != 2 {
		t.Fatalf("expected 2-segment basePath + POST /logs/_search allowed, hits=%d err=%v", sqlHits.Load(), err)
	}

	for _, badBase := range []string{
		"http://localhost:9200/_flush",
		"http://localhost:9200/_refresh",
		"http://localhost:9200/app-logs/_refresh/",
		"http://localhost:9200/_synced_flush",
		"http://localhost:9200/_flush/synced",
		"http://localhost:9200/_flush//synced",
		"http://localhost:9200/%5frefresh",
		"http://localhost:9200/_forcemerge",
		"http://localhost:9200/_cache",
		"http://localhost:9200/_cache/clear",
		"http://localhost:9200/_search",
		"http://localhost:9200/_search/scroll",
		"http://localhost:9200/_search/scroll/tok",
		"http://localhost:9200/_doc",
		"http://localhost:9200/idx/_doc",
		"http://localhost:9200/idx/_cache",
		"http://localhost:9200/_sql",
		"http://localhost:9200/_plugins",
		"http://localhost:9200/es%2F_doc",
	} {
		if _, err := New(config.Resolved{URL: badBase, Timeout: 5 * time.Second}); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected client.New to reject base URL %q, got %v", badBase, err)
		}
	}
}

func TestCrossVersionInfoCatNodes(t *testing.T) {
	ctx := context.Background()

	// OpenSearch 2.x/3.x Info pre-sets useClusterManager=true (1 CatNodes call),
	// while OpenSearch 1.x fallback from cluster_manager -> master works cleanly.
	var os3NodeCalls atomic.Int32
	os3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`{"name":"os3","cluster_name":"os3-prod","version":{"distribution":"opensearch","number":"3.0.0"}}`))
		case "/_cat/nodes":
			os3NodeCalls.Add(1)
			if strings.Contains(r.URL.Query().Get("h"), ",master,") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"reason":"No known column header [master]"}}`))
				return
			}
			_, _ = w.Write([]byte(`[{"name":"os3","ip":"10.0.0.1","node.role":"cluster_manager,data","cluster_manager":"*","cpu":"10"}]`))
		}
	}))
	defer os3Srv.Close()

	cOS3, err := New(config.Resolved{URL: os3Srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cOS3.Close()
	if _, err := cOS3.Info(ctx); err != nil {
		t.Fatalf("OS3 Info failed: %v", err)
	}
	if nodes, err := cOS3.CatNodes(ctx); err != nil || len(nodes) != 1 || !nodes[0].Master || os3NodeCalls.Load() != 1 {
		t.Fatalf("expected OS3 Info to pre-enable cluster_manager (1 CatNodes call), calls=%d nodes=%+v err=%v", os3NodeCalls.Load(), nodes, err)
	}

	// OpenSearch 1.x rejecting cluster_manager falls back to master.
	var os1NodeCalls atomic.Int32
	os1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		os1NodeCalls.Add(1)
		if strings.Contains(r.URL.Query().Get("h"), "cluster_manager") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"illegal_argument_exception","reason":"request [/_cat/nodes] contains unrecognized header [cluster_manager]"}}`))
			return
		}
		_, _ = w.Write([]byte(`[{"name":"os1","ip":"10.0.0.2","node.role":"dm","master":"*","cpu":"8"}]`))
	}))
	defer os1Srv.Close()

	cOS1, _ := New(config.Resolved{URL: os1Srv.URL, Timeout: 5 * time.Second})
	defer cOS1.Close()
	cOS1.useClusterManager.Store(true)
	if nodes, err := cOS1.CatNodes(ctx); err != nil || len(nodes) != 1 || !nodes[0].Master || os1NodeCalls.Load() != 2 {
		t.Fatalf("expected OS1 CatNodes fallback from cluster_manager to master in 2 calls, calls=%d nodes=%+v err=%v", os1NodeCalls.Load(), nodes, err)
	}
}

func TestIndexMappingsSettingsAndAliasClosedSearch(t *testing.T) {
	ctx := context.Background()

	// IndexMappings/IndexSettings ?expand_wildcards=all and SearchWithOptions comma + closed-alias retry.
	var lastMappingQuery, lastSettingsQuery, lastCommaSearchQuery string
	var aliasCalls, closedCalls atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_mapping"):
			lastMappingQuery = r.URL.RawQuery
			if r.URL.Path == "/closed-only-*/_mapping" && r.URL.Query().Get("expand_wildcards") == "open" {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"idx":{"mappings":{}}}`))
		case strings.HasSuffix(r.URL.Path, "/_settings"):
			lastSettingsQuery = r.URL.RawQuery
			if r.URL.Path == "/closed-only-*/_settings" && r.URL.Query().Get("expand_wildcards") == "open" {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"idx":{"settings":{"secret_key":"RawSecretSetting123","number_of_shards":"1"}}}`))
		case r.URL.Path == "/idx-a,idx-b/_search":
			lastCommaSearchQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"took":1,"_shards":{"total":2,"successful":2,"failed":0},"hits":{"total":{"value":1,"relation":"eq"},"hits":[]}}`))
		case r.URL.Path == "/logs-mixed-alias/_search":
			aliasCalls.Add(1)
			if r.URL.Query().Get("ignore_unavailable") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"type":"index_closed_exception","reason":"closed","index":"logs-2025-closed"},"status":400}`))
				return
			}
			if r.URL.Query().Get("expand_wildcards") != "open,hidden" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"missing expand_wildcards=open,hidden"}`))
				return
			}
			_, _ = w.Write([]byte(`{"took":2,"_shards":{"total":3,"successful":3,"failed":0},"hits":{"total":{"value":5,"relation":"eq"},"hits":[{"_index":"logs-2026-open","_id":"1","_source":{"ok":true}}]}}`))
		case r.URL.Path == "/single-closed-idx/_search":
			closedCalls.Add(1)
			if r.URL.Query().Get("ignore_unavailable") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"type":"index_closed_exception","reason":"closed","index":"single-closed-idx"},"status":400}`))
				return
			}
			// ES returns 200 with _shards.total=0 when all targets are closed and ignore_unavailable=true.
			_, _ = w.Write([]byte(`{"took":0,"_shards":{"total":0,"successful":0,"failed":0},"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`))
		}
	}))
	defer apiSrv.Close()

	cAPI, _ := New(config.Resolved{URL: apiSrv.URL, Timeout: 5 * time.Second})
	defer cAPI.Close()

	for _, pat := range []string{".kibana", "app-logs,.security"} {
		if _, err := cAPI.IndexMappings(ctx, pat); err != nil || lastMappingQuery != "expand_wildcards=all" {
			t.Fatalf("IndexMappings(%q) query=%q err=%v, want expand_wildcards=all", pat, lastMappingQuery, err)
		}
		if _, err := cAPI.IndexSettings(ctx, pat); err != nil || lastSettingsQuery != "expand_wildcards=all" {
			t.Fatalf("IndexSettings(%q) query=%q err=%v, want expand_wildcards=all", pat, lastSettingsQuery, err)
		}
	}
	if _, err := cAPI.IndexMappings(ctx, "logs-*"); err != nil || lastMappingQuery != "expand_wildcards=open" {
		t.Fatalf("IndexMappings(logs-*) query=%q err=%v, want expand_wildcards=open", lastMappingQuery, err)
	}
	settingsOut, err := cAPI.IndexSettings(ctx, "logs-*")
	if err != nil || lastSettingsQuery != "expand_wildcards=open" {
		t.Fatalf("IndexSettings(logs-*) query=%q err=%v, want expand_wildcards=open", lastSettingsQuery, err)
	}
	encodedSettings, _ := json.Marshal(settingsOut)
	if strings.Contains(string(encodedSettings), "RawSecretSetting123") || !strings.Contains(string(encodedSettings), "[REDACTED]") {
		t.Fatalf("expected IndexSettings to scrub sensitive JSON keys, got %s", encodedSettings)
	}
	if _, err := cAPI.IndexMappings(ctx, "closed-only-*"); err != nil || lastMappingQuery != "expand_wildcards=open,closed" {
		t.Fatalf("IndexMappings(closed-only-*) expected fallback to expand_wildcards=open,closed, got query=%q err=%v", lastMappingQuery, err)
	}
	if _, err := cAPI.IndexSettings(ctx, "closed-only-*"); err != nil || lastSettingsQuery != "expand_wildcards=open,closed" {
		t.Fatalf("IndexSettings(closed-only-*) expected fallback to expand_wildcards=open,closed, got query=%q err=%v", lastSettingsQuery, err)
	}
	if _, err := cAPI.IndexMappings(ctx, "plain-idx"); err != nil || lastMappingQuery != "" {
		t.Fatalf("IndexMappings(plain-idx) unexpected query=%q err=%v", lastMappingQuery, err)
	}

	if _, err := cAPI.Search(ctx, "idx-a,idx-b", "", nil, 5, "", nil); err != nil {
		t.Fatalf("comma Search failed: %v", err)
	}
	if !strings.Contains(lastCommaSearchQuery, "ignore_unavailable=true") || !strings.Contains(lastCommaSearchQuery, "expand_wildcards=open") {
		t.Fatalf("expected comma Search to include ignore_unavailable=true and expand_wildcards=open, got %q", lastCommaSearchQuery)
	}

	mixedRes, err := cAPI.Search(ctx, "logs-mixed-alias", "", []byte(`{"query":{"match_all":{}}}`), 5, "", nil)
	if err != nil || mixedRes.TotalHits != 5 || aliasCalls.Load() != 2 {
		t.Fatalf("expected mixed open+closed alias retry to succeed in 2 calls, calls=%d res=%+v err=%v", aliasCalls.Load(), mixedRes, err)
	}

	_, closedErr := cAPI.Search(ctx, "single-closed-idx", "", nil, 5, "", nil)
	if exitcode.CodeOf(closedErr) != exitcode.BadRequest || !strings.Contains(closedErr.Error(), "closed") || closedCalls.Load() != 2 {
		t.Fatalf("expected single closed index with 0 open shards to return original 400 error, calls=%d err=%v", closedCalls.Load(), closedErr)
	}
}

func TestLightweightClientMethodsAndRawRequestMetadataRedaction(t *testing.T) {
	ctx := context.Background()
	var seenShardsQuery, seenAliasURI string
	var pplPaths []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_cat/shards/payments-*":
			seenShardsQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`[{"index":"payments-1","shard":"0","prirep":"p","state":"STARTED","node":"es-1","unassigned.reason":null}]`))
		case "/payments/_alias":
			seenAliasURI = r.RequestURI
			_, _ = w.Write([]byte(`{
				"payments": {
					"aliases": {
						"payments-write": {"is_write_index": true, "index_routing": "r-in", "search_routing": "r-out"},
						"payments-filtered": {"filter": {"term": {"tenant": "acme"}}}
					}
				}
			}`))
		case "/_plugins/_ppl":
			pplPaths = append(pplPaths, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no handler found for uri [/_plugins/_ppl]"}`))
		case "/_opendistro/_ppl":
			pplPaths = append(pplPaths, r.URL.Path)
			_, _ = w.Write([]byte(`{"schema":[{"name":"status","type":"integer"}],"datarows":[[200]]}`))
		case "/_snapshot":
			_, _ = w.Write([]byte(`{"s3-repo":{"type":"s3","settings":{"bucket":"b1","secret_key":"TopSecretS3Key","access_key":"AKIA12345"}}}`))
		case "/_cluster/settings":
			_, _ = w.Write([]byte(`{"persistent":{"xpack.notification.slack.account.ops.url":"https://hooks.slack.com/services/T1/B2/SecretSlackHook","xpack.security.authc.realms.ldap.l1.secure_bind_password":"LdapSecretPassword"}}`))
		case "/logs/_search":
			_, _ = w.Write([]byte(`{"hits":{"hits":[{"_index":"logs","_id":"1","_source":{"password":"user-doc-value-untouched","secret_key":"user-doc-secret-untouched"}}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	shards, err := c.CatShardsRouting(ctx, "payments-*")
	if err != nil || len(shards) != 1 || !shards[0].Primary || shards[0].Node != "es-1" {
		t.Fatalf("CatShardsRouting failed: shards=%+v err=%v", shards, err)
	}
	if seenShardsQuery != "format=json&h=index,shard,prirep,state,node,unassigned.reason" {
		t.Fatalf("CatShardsRouting query = %q", seenShardsQuery)
	}

	aliases, err := c.IndexAliases(ctx, "payments")
	if err != nil || len(aliases) != 2 {
		t.Fatalf("IndexAliases failed: aliases=%+v err=%v", aliases, err)
	}
	if seenAliasURI != "/payments/_alias?expand_wildcards=open,closed&ignore_unavailable=true" {
		t.Fatalf("IndexAliases URI = %q", seenAliasURI)
	}
	if aliases[0].Alias != "payments-filtered" || !aliases[0].HasFilter {
		t.Fatalf("unexpected first alias: %+v", aliases[0])
	}
	if aliases[1].Alias != "payments-write" || !aliases[1].IsWriteIndex || aliases[1].RoutingIndex != "r-in" || aliases[1].RoutingSearch != "r-out" {
		t.Fatalf("unexpected second alias: %+v", aliases[1])
	}

	pplOut, err := c.ExecutePPL(ctx, "source=payments | head 5")
	if err != nil || !strings.Contains(string(pplOut), `"datarows"`) {
		t.Fatalf("ExecutePPL failed: out=%s err=%v", pplOut, err)
	}
	if strings.Join(pplPaths, ",") != "/_plugins/_ppl,/_opendistro/_ppl" {
		t.Fatalf("unexpected ExecutePPL fallback sequence: %v", pplPaths)
	}

	snapResp, err := c.RawRequest(ctx, "GET", "/_snapshot", nil)
	if err != nil || strings.Contains(string(snapResp.Body), "TopSecretS3Key") || strings.Contains(string(snapResp.Body), "AKIA12345") {
		t.Fatalf("RawRequest GET /_snapshot leaked repo secrets: body=%s err=%v", snapResp.Body, err)
	}

	settingsResp, err := c.RawRequest(ctx, "GET", "/_cluster/settings", nil)
	if err != nil || strings.Contains(string(settingsResp.Body), "SecretSlackHook") || strings.Contains(string(settingsResp.Body), "LdapSecretPassword") {
		t.Fatalf("RawRequest GET /_cluster/settings leaked secrets: body=%s err=%v", settingsResp.Body, err)
	}

	searchResp, err := c.RawRequest(ctx, "GET", "/logs/_search", nil)
	if err != nil || !strings.Contains(string(searchResp.Body), "user-doc-value-untouched") || !strings.Contains(string(searchResp.Body), "user-doc-secret-untouched") {
		t.Fatalf("RawRequest GET /logs/_search unexpectedly altered user documents: body=%s err=%v", searchResp.Body, err)
	}
}

func TestLeastPrivilegeRBACCatIndicesAndShardsFallbacks(t *testing.T) {
	ctx := context.Background()

	t.Run("Role A with cluster:monitor and read,view_index_metadata falls back from 403 _cat to _resolve/index and level=shards", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasPrefix(r.URL.Path, "/_cat/indices"), strings.HasPrefix(r.URL.Path, "/_cat/shards"):
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"action [indices:monitor/stats] is unauthorized"}}`))
			case r.URL.Path == "/_resolve/index/*" && r.URL.Query().Get("expand_wildcards") == "open,closed":
				_, _ = w.Write([]byte(`{"indices":[
					{"name":"payments-000001","attributes":["open"]},
					{"name":"payments-closed","attributes":["closed"]}
				],"aliases":[],"data_streams":[]}`))
			case r.URL.Path == "/_resolve/index/payments-read":
				_, _ = w.Write([]byte(`{"indices":[],"aliases":[{"name":"payments-read","indices":["payments-000001"]}],"data_streams":[]}`))
			case r.URL.Path == "/_resolve/index/payments-000001":
				_, _ = w.Write([]byte(`{"indices":[{"name":"payments-000001","attributes":["open"]}],"aliases":[],"data_streams":[]}`))
			case r.URL.Path == "/*/_settings" || r.URL.Path == "/payments-read/_settings":
				_, _ = w.Write([]byte(`{
					"payments-000001":{"settings":{"index.number_of_shards":"2","index.number_of_replicas":"1"}},
					"payments-closed":{"settings":{"index.number_of_shards":"1","index.number_of_replicas":"0"}}
				}`))
			case (r.URL.Path == "/_cluster/health/*" || r.URL.Path == "/_cluster/health/payments-read") && r.URL.Query().Get("level") == "indices":
				_, _ = w.Write([]byte(`{"status":"yellow","indices":{
					"payments-000001":{"status":"yellow","number_of_shards":2,"number_of_replicas":1},
					"payments-closed":{"status":"green","number_of_shards":1,"number_of_replicas":0}
				}}`))
			case (r.URL.Path == "/_cluster/health" || r.URL.Path == "/_cluster/health/payments-000001") && r.URL.Query().Get("level") == "shards":
				_, _ = w.Write([]byte(`{"status":"red","indices":{"payments-000001":{"shards":{
					"1":{"status":"red","primary_active":false,"active_shards":0,"relocating_shards":0,"initializing_shards":0,"unassigned_shards":2},
					"0":{"status":"yellow","primary_active":true,"active_shards":2,"relocating_shards":0,"initializing_shards":0,"unassigned_shards":1}
				}}}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		idxList, err := c.CatIndices(ctx, "")
		if err != nil || len(idxList) != 2 {
			t.Fatalf("CatIndices RBAC fallback failed: list=%+v err=%v", idxList, err)
		}
		if idxList[0].Index != "payments-000001" || idxList[0].Status != "open" || idxList[0].Health != "yellow" || idxList[0].Primary != 2 || idxList[0].Replica != 1 {
			t.Fatalf("unexpected open index from fallback: %+v", idxList[0])
		}
		if idxList[1].Index != "payments-closed" || idxList[1].Status != "close" || idxList[1].Health != "" || idxList[1].Primary != 1 || idxList[1].Replica != 0 {
			t.Fatalf("unexpected closed index from fallback: %+v", idxList[1])
		}

		aliasIdx, err := c.CatIndices(ctx, "payments-read")
		if err != nil || len(aliasIdx) != 1 || aliasIdx[0].Index != "payments-000001" || aliasIdx[0].Primary != 2 {
			t.Fatalf("expected alias pattern to resolve backing index via fallback, got %+v err=%v", aliasIdx, err)
		}

		shards, err := c.CatShardsRouting(ctx, "payments-000001")
		if err != nil || len(shards) != 5 {
			t.Fatalf("expected 5 synthesized shards (3 on shard 0 + 2 on shard 1), got len=%d shards=%+v err=%v", len(shards), shards, err)
		}
		// Shard 0: 1 STARTED primary + 1 STARTED replica + 1 UNASSIGNED replica.
		if shards[0].Shard != 0 || !shards[0].Primary || shards[0].State != "STARTED" ||
			shards[1].Shard != 0 || shards[1].Primary || shards[1].State != "STARTED" ||
			shards[2].Shard != 0 || shards[2].Primary || shards[2].State != "UNASSIGNED" {
			t.Fatalf("unexpected shard 0 synthesis: %+v", shards[:3])
		}
		// Shard 1 (primary_active=false, unassigned=2): 1 UNASSIGNED primary + 1 UNASSIGNED replica.
		if shards[3].Shard != 1 || !shards[3].Primary || shards[3].State != "UNASSIGNED" ||
			shards[4].Shard != 1 || shards[4].Primary || shards[4].State != "UNASSIGNED" {
			t.Fatalf("unexpected shard 1 synthesis: %+v", shards[3:])
		}
	})

	t.Run("Role B without cluster:monitor succeeds on CatIndices with empty Health and returns original 403 on CatShards", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/_resolve/index/payments-*":
				_, _ = w.Write([]byte(`{"indices":[{"name":"payments-000001","attributes":["open"]}],"aliases":[],"data_streams":[]}`))
			case "/payments-*/_settings":
				_, _ = w.Write([]byte(`{"payments-000001":{"settings":{"index.number_of_shards":"1","index.number_of_replicas":"1"}}}`))
			default:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"unauthorized"}}`))
			}
		}))
		defer srv.Close()

		c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		idxList, err := c.CatIndices(ctx, "payments-*")
		if err != nil || len(idxList) != 1 || idxList[0].Status != "open" || idxList[0].Health != "" || idxList[0].Primary != 1 || idxList[0].Replica != 1 {
			t.Fatalf("expected Role B CatIndices to succeed with Health='', got %+v err=%v", idxList, err)
		}

		_, serr := c.CatShards(ctx, "payments-*")
		if !IsHTTPForbidden(serr) || !strings.Contains(serr.Error(), "/_cat/shards") {
			t.Fatalf("expected original _cat/shards 403 error when level=shards is also forbidden, got %v", serr)
		}
	})
}

func TestReadOnlyGuardSQLQuotesSourceQueryPPLAndMalformedJSON(t *testing.T) {
	// SQL quote-escape differentials must be blocked in both ANSI and backslash-escape directions.
	quoteBypassBodies := []string{
		`{"query":"SELECT 'x\\'; DELETE FROM logs; -- '"}`,
		`{"query":"SELECT 'x\\''; DELETE FROM logs; -- '"}`,
		`{"query":"SELECT \"x\\\"; DELETE FROM logs; -- \""}`,
		`{"query":"SELECT \"x\\\"\"\"; DELETE FROM logs; -- \""}`,
	}
	for _, body := range quoteBypassBodies {
		if err := CheckWriteGuardWithBody("POST", "/_sql", []byte(body), false); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected SQL quote-escape payload blocked: body=%s err=%v", body, err)
		}
	}
	// Legitimate ANSI doubled single quotes and escaped backslashes remain allowed.
	for _, safeBody := range []string{
		`{"query":"SELECT 'it''s fine' FROM logs"}`,
		`{"query":"SELECT 'C:\\\\temp\\\\' FROM logs"}`,
	} {
		if err := CheckWriteGuardWithBody("POST", "/_sql", []byte(safeBody), false); err != nil {
			t.Fatalf("expected safe SQL body allowed: body=%s err=%v", safeBody, err)
		}
	}

	// GET/POST ?source= validation and endpoint restrictions.
	sourceCases := []struct {
		method string
		path   string
		body   string
		allow  bool
	}{
		{"GET", "/_search?source=%7B%22query%22%3A%7B%22match_all%22%3A%7B%7D%7D%7D", "", true},
		{"GET", "/logs/_count?source=%7B%22query%22%3A%7B%22match_all%22%3A%7B%7D%7D%7D", "", true},
		{"GET", "/_resolve/index/logs*?source=%7B%7D", "", true},
		{"GET", "/_sql?source=%7B%22query%22%3A%22SELECT+1%22%7D", "", true},
		{"GET", "/_plugins/_ppl?source=%7B%22query%22%3A%22source%3Dlogs-*+%7C+head+5%22%7D", "", true},
		{"GET", "/_query?source=%7B%22query%22%3A%22FROM+logs-+*+%7C+LIMIT+5%22%7D", "", true},
		{"GET", "/app-logs/_doc?source=%7B%22a%22%3A1%7D", "", false},
		{"GET", "/_bulk?source=%7B%7D", "", false},
		{"GET", "/_cluster/settings?source=%7B%7D", "", false},
		{"GET", "/_sql?source=%7B%22query%22%3A%22DELETE+FROM+logs%22%7D", "", false},
		{"GET", "/_sql?source=%ZZ", "", false},
		{"GET", "/_search?source=%7B%22keep_on_completion%22%3Atrue%7D", "", false},
		{"GET", "/_search?source=%7B%22keep_alive%22%3A%225m%22%7D", "", false},
		{"GET", "/_query?source=%7B%22query%22%3A%22FROM+logs%22%2C%22keep_on_completion%22%3Atrue%7D", "", false},
		{"GET", "/_plugins/_ppl?source=%7B%22query%22%3A%22source%3Dlogs%22%2C%22keep_alive%22%3A%221m%22%7D", "", false},
		{"POST", "/_sql?source=%7B%22query%22%3A%22DELETE+FROM+logs%22%7D", `{"query":"SELECT 1"}`, false},
		{"POST", "/_sql?source=%7B%22query%22%3A%22SELECT+1%22%7D", `{"query":"DELETE FROM logs"}`, false},
		{"POST", "/_sql?source=%7B%22query%22%3A%22SELECT+1%22%7D", "", true},
		{"GET", "/_search?keep_on_completion=true", "", false},
		{"GET", "/_search?wait_for_completion_timeout=1s", "", false},
		{"POST", "/_sql", `{"query":"SELECT 1","keep_on_completion":true}`, false},
		{"POST", "/_sql", `{"query":"SELECT 1","wait_for_completion_timeout":"1s"}`, false},
		{"POST", "/_sql", `{"query":"SELECT 1","keep_alive":"5m"}`, false},
		{"POST", "/_plugins/_ppl", `{"query":"source=logs-* | where status >= 500 | stats count() by service | head 10"}`, true},
		{"POST", "/_opendistro/_ppl", `{"query":"source=logs-* | head 5"}`, true},
		{"POST", "/_ppl", `{"query":"source=logs-* | head 5"}`, true},
		{"POST", "/_plugins/_ppl", `{"query":""}`, false},
		{"POST", "/_plugins/_ppl", `{}`, false},
		{"POST", "/_plugins/_ppl", `{"query":"source=logs-*","keep_on_completion":true}`, false},
		{"POST", "/_plugins/_ppl", `{"query":"source=logs-*","keep_alive":"5m"}`, false},
		{"POST", "/_plugins/_ppl", `{"query":"source=logs-*","wait_for_completion_timeout":"1s"}`, false},
	}
	for _, tc := range sourceCases {
		err := CheckWriteGuardWithBody(tc.method, tc.path, []byte(tc.body), false)
		if tc.allow && err != nil {
			t.Fatalf("expected allowed %s %s body=%s, got %v", tc.method, tc.path, tc.body, err)
		}
		if !tc.allow && exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for %s %s body=%s, got %v", tc.method, tc.path, tc.body, err)
		}
	}

	// Malformed JSON bodies return "invalid JSON request body" rather than a mutating-query policy error.
	malformedCases := []struct {
		method string
		path   string
		body   string
	}{
		{"POST", "/_sql", "{not-json"},
		{"POST", "/_plugins/_sql", "plain-text"},
		{"POST", "/_query", "{bad"},
		{"POST", "/_plugins/_ppl", "[1,2,3]"},
		{"GET", "/_sql?source=not-json", ""},
		{"GET", "/_query?source=%7Bbad", ""},
		{"GET", "/_ppl?source=%7Bbad", ""},
	}
	for _, tc := range malformedCases {
		err := CheckWriteGuardWithBody(tc.method, tc.path, []byte(tc.body), false)
		if exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for malformed JSON %s %s, got %v", tc.method, tc.path, err)
		}
		if !strings.Contains(err.Error(), "invalid JSON request body") {
			t.Fatalf("expected malformed JSON error message for %s %s, got %q", tc.method, tc.path, err.Error())
		}
	}
}

func TestSearchAndRawRequestSecretRedaction(t *testing.T) {
	ctx := context.Background()
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyMSJ9.secretJwtSig12345"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/logs/_search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"took": 2,
				"hits": {
					"total": {"value": 1, "relation": "eq"},
					"hits": [{
						"_index": "logs",
						"_id": "1",
						"_source": {
							"trace_id": 1734468010123456789,
							"stripe_key": "sk-live-secret99887766",
							"aws_key": "AKIAIOSFODNN7EXAMPLE",
							"auth_header": "Bearer ` + jwt + `",
							"dsn": "https://dbadmin:SuperSecretDB@pg.internal:5432/app",
							"slack": "https://hooks.slack.com/services/T111/B222/SlackSecretHook999"
						}
					}]
				}
			}`))
		case r.URL.Path == "/logs/_doc/1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"_index":"logs","_id":"1","_source":{"token":"sk-live-docsecret12345","aws":"AKIAIOSFODNN7EXAMPLE"}}`))
		case r.URL.Path == "/_cluster/state" && r.URL.Query().Get("format") == "yaml":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte("metadata:\n  settings:\n    s3.client.default.secret_key: YamlClusterSecret\n    webhook: https://hooks.slack.com/services/T1/B2/YamlSlackSecret\n    auth: Bearer " + jwt + "\n"))
		case r.URL.Path == "/_all/_settings":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"logs":{"settings":{"index":{"secret_key":"AllSettingsSecret"}}}}`))
		case r.URL.Path == "/_ingest/pipeline":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"p1":{"processors":[{"set":{"field":"api_key","value":"sk-live-pipelineSecret99"}}]}}`))
		case r.URL.Path == "/_plugins/_alerting/monitors":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"monitors":[{"webhook":{"url":"https://hooks.slack.com/services/T1/B2/AlertSecret"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	sr, err := c.Search(ctx, "logs", "*", nil, 10, "", nil)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(sr.Hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(sr.Hits))
	}
	encodedSource, _ := json.Marshal(sr.Hits[0].Source)
	for _, leaked := range []string{"secret99887766", "AKIAIOSFODNN7EXAMPLE", "secretJwtSig12345", "SuperSecretDB", "SlackSecretHook999"} {
		if strings.Contains(string(encodedSource), leaked) {
			t.Fatalf("SearchHit.Source leaked %q: %s", leaked, encodedSource)
		}
		if strings.Contains(string(sr.RawResponse), leaked) {
			t.Fatalf("SearchResponse.RawResponse leaked %q: %s", leaked, sr.RawResponse)
		}
	}
	if !strings.Contains(string(encodedSource), "1734468010123456789") {
		t.Fatalf("SearchHit.Source lost 64-bit integer precision: %s", encodedSource)
	}
	var validCheck map[string]any
	if err := json.Unmarshal(sr.RawResponse, &validCheck); err != nil {
		t.Fatalf("scrubbed SearchResponse.RawResponse is invalid JSON: %v", err)
	}

	rawDoc, err := c.RawRequest(ctx, "GET", "/logs/_doc/1", nil)
	if err != nil {
		t.Fatalf("RawRequest /logs/_doc/1 failed: %v", err)
	}
	if strings.Contains(string(rawDoc.Body), "docsecret12345") || strings.Contains(string(rawDoc.Body), "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("RawRequest /logs/_doc/1 leaked secret: %s", rawDoc.Body)
	}
	if err := json.Unmarshal(rawDoc.Body, &validCheck); err != nil {
		t.Fatalf("scrubbed /logs/_doc/1 body is invalid JSON: %v", err)
	}

	rawYAML, err := c.RawRequest(ctx, "GET", "/_cluster/state?format=yaml", nil)
	if err != nil {
		t.Fatalf("RawRequest YAML failed: %v", err)
	}
	for _, leaked := range []string{"YamlClusterSecret", "YamlSlackSecret", "secretJwtSig12345"} {
		if strings.Contains(string(rawYAML.Body), leaked) {
			t.Fatalf("RawRequest YAML leaked %q: %s", leaked, rawYAML.Body)
		}
	}

	for _, ep := range []struct {
		path string
		leak string
	}{
		{"/_all/_settings", "AllSettingsSecret"},
		{"/_ingest/pipeline", "pipelineSecret99"},
		{"/_plugins/_alerting/monitors", "AlertSecret"},
	} {
		resp, rerr := c.RawRequest(ctx, "GET", ep.path, nil)
		if rerr != nil {
			t.Fatalf("RawRequest %s failed: %v", ep.path, rerr)
		}
		if strings.Contains(string(resp.Body), ep.leak) {
			t.Fatalf("RawRequest %s leaked %q: %s", ep.path, ep.leak, resp.Body)
		}
		if err := json.Unmarshal(resp.Body, &validCheck); err != nil {
			t.Fatalf("RawRequest %s produced invalid JSON: %v", ep.path, err)
		}
	}
}

func TestBoundedShardSynthesisAndContentLengthPreallocCap(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/_cat/shards") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"forbidden"}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/_cluster/health") {
			_, _ = w.Write([]byte(`{"indices":{"bomb":{"shards":{"0":{"unassigned_shards":1000000000}}}}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	shards, err := c.CatShards(ctx, "bomb")
	if err != nil {
		t.Fatalf("CatShards fallback failed: %v", err)
	}
	if len(shards) != maxSynthesizedShardsPerCluster {
		t.Fatalf("expected synthesized shards capped at %d, got %d", maxSynthesizedShardsPerCluster, len(shards))
	}

	got, err := readBoundedResponseBody(strings.NewReader("hello"), maxResponseBytes)
	if err != nil {
		t.Fatalf("readBoundedResponseBody failed: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("readBoundedResponseBody = %q, want %q", got, "hello")
	}
}
