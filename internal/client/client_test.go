package client

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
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
		{"POST", "/app-logs/_count", true},
		{"POST", "/app-logs/_explain/1", true},
		{"POST", "/_sql", true},
		{"POST", "/_plugins/_ppl", true},
		{"POST", "/_cluster/allocation/explain", true},
		{"POST", "/app-logs/_validate/query", true},
		{"POST", "/_render/search_template", true},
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
		})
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
