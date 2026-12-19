package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GBerghoff/es9s/internal/config"
)

func TestResilientEndpointsHealthyNoLocalParam(t *testing.T) {
	var sawLocal atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("local") == "true" {
			sawLocal.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_cluster/health":
			_, _ = w.Write([]byte(`{"cluster_name":"prod","status":"green","number_of_nodes":3}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			_, _ = w.Write([]byte(`[{"health":"green","status":"open","index":"logs-1","pri":"1","rep":"1","docs.count":"10","docs.deleted":"0","store.size":"2048","pri.store.size":"1024"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			_, _ = w.Write([]byte(`[{"index":"logs-1","shard":"0","prirep":"p","state":"STARTED","docs":"10","store":"1024","node":"n1","unassigned.reason":null}]`))
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx := context.Background()
	h, hLocal, err := c.HealthResilient(ctx)
	if err != nil || hLocal || h.Status != "green" {
		t.Fatalf("HealthResilient = (%+v, %v, %v)", h, hLocal, err)
	}
	idx, iLocal, err := c.CatIndicesResilient(ctx, "")
	if err != nil || iLocal || len(idx) != 1 || idx[0].Index != "logs-1" {
		t.Fatalf("CatIndicesResilient = (%+v, %v, %v)", idx, iLocal, err)
	}
	sh, sLocal, err := c.CatShardsResilient(ctx, "")
	if err != nil || sLocal || len(sh) != 1 || sh[0].Index != "logs-1" {
		t.Fatalf("CatShardsResilient = (%+v, %v, %v)", sh, sLocal, err)
	}
	if sawLocal.Load() {
		t.Fatal("expected primary requests not to pass local=true when master is healthy")
	}
}

func TestResilientEndpointsHTTP503MasterNotDiscoveredFallback(t *testing.T) {
	var healthCalls, idxCalls, shardCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		isLocal := r.URL.Query().Get("local") == "true"
		switch {
		case r.URL.Path == "/_cluster/health":
			healthCalls.Add(1)
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"master_not_discovered_exception","reason":null},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`{"cluster_name":"choked-es","status":"red","number_of_nodes":5,"unassigned_shards":2}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			idxCalls.Add(1)
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"master_not_discovered_exception","reason":"waited 30s"},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`[{"health":"red","status":"open","index":"orders","pri":"1","rep":"1","docs.count":"50","docs.deleted":"0","store.size":"4096","pri.store.size":"2048"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			shardCalls.Add(1)
			if !isLocal {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"cluster_manager_not_discovered_exception","reason":"master_timeout"},"status":503}`))
				return
			}
			_, _ = w.Write([]byte(`[{"index":"orders","shard":"0","prirep":"p","state":"UNASSIGNED","docs":null,"store":null,"node":null,"unassigned.reason":"NODE_LEFT"}]`))
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx := context.Background()
	h, hLocal, err := c.HealthResilient(ctx)
	if err != nil || !hLocal || h.ClusterName != "choked-es" {
		t.Fatalf("expected HealthResilient local fallback, got (%+v, local=%v, err=%v)", h, hLocal, err)
	}
	indices, iLocal, err := c.CatIndicesResilient(ctx, "")
	if err != nil || !iLocal || len(indices) != 1 || indices[0].Index != "orders" {
		t.Fatalf("expected CatIndicesResilient local fallback, got (%+v, local=%v, err=%v)", indices, iLocal, err)
	}
	shards, sLocal, err := c.CatShardsResilient(ctx, "")
	if err != nil || !sLocal || len(shards) != 1 || shards[0].State != "UNASSIGNED" {
		t.Fatalf("expected CatShardsResilient local fallback, got (%+v, local=%v, err=%v)", shards, sLocal, err)
	}
	if healthCalls.Load() != 2 || idxCalls.Load() != 2 || shardCalls.Load() != 2 {
		t.Fatalf("expected 2 calls each (primary + local retry), got health=%d idx=%d shards=%d",
			healthCalls.Load(), idxCalls.Load(), shardCalls.Load())
	}
}

func TestResilientEndpointsTimeoutAnd504FallbackWithoutRetrying403(t *testing.T) {
	var forbiddenCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		isLocal := r.URL.Query().Get("local") == "true"
		switch {
		case r.URL.Path == "/_cat/indices/forbidden":
			forbiddenCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"forbidden"}}`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices"):
			if !isLocal {
				w.WriteHeader(http.StatusGatewayTimeout)
				_, _ = w.Write([]byte(`{"error":"gateway_timeout"}`))
				return
			}
			_, _ = w.Write([]byte(`[{"health":"yellow","status":"open","index":"events","pri":"1","rep":"1","docs.count":"1","docs.deleted":"0","store.size":"100","pri.store.size":"100"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/shards"):
			if !isLocal {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			_, _ = w.Write([]byte(`[{"index":"events","shard":"0","prirep":"p","state":"STARTED","docs":"1","store":"100","node":"n1"}]`))
		}
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	indices, usedLocal, err := c.CatIndicesResilient(context.Background(), "")
	if err != nil || !usedLocal || len(indices) != 1 {
		t.Fatalf("expected 504 gateway timeout to retry with local=true, got (%+v, %v, %v)", indices, usedLocal, err)
	}

	tCtx, cancel := context.WithTimeout(context.Background(), 360*time.Millisecond)
	defer cancel()
	shards, shLocal, err := c.CatShardsResilient(tCtx, "")
	if err != nil || !shLocal || len(shards) != 1 {
		t.Fatalf("expected hanging master to reserve deadline and succeed via local=true, got (%+v, %v, %v)", shards, shLocal, err)
	}

	_, fbLocal, fbErr := c.CatIndicesResilient(context.Background(), "forbidden")
	if fbErr == nil || fbLocal || forbiddenCalls.Load() != 1 {
		t.Fatalf("expected 403 not to retry with local=true, calls=%d local=%v err=%v", forbiddenCalls.Load(), fbLocal, fbErr)
	}
}

func TestCatThreadPoolTrimmedColumns(t *testing.T) {
	var seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"node_name":"n1","name":"search","active":"3","queue":"1","rejected":"0","completed":"42","size":"8"}]`))
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	pools, err := c.CatThreadPool(context.Background(), "")
	if err != nil || len(pools) != 1 {
		t.Fatalf("CatThreadPool failed: pools=%+v err=%v", pools, err)
	}
	const wantQuery = "format=json&h=node_name,name,active,queue,rejected,completed,size"
	if seenQuery != wantQuery {
		t.Fatalf("CatThreadPool query = %q, want %q", seenQuery, wantQuery)
	}
}

func BenchmarkCatThreadPool1400Pools(b *testing.B) {
	var sb strings.Builder
	sb.WriteByte('[')
	poolNames := []string{"search", "write", "get", "management", "refresh", "flush", "force_merge"}
	for i := 0; i < 1400; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"node_name":"es-data-%03d","name":%q,"active":"%d","queue":"%d","rejected":"%d","completed":"%d","size":"16"}`,
			i/len(poolNames), poolNames[i%len(poolNames)], i%8, i%5, i%3, i*100)
	}
	sb.WriteByte(']')
	payload := []byte(sb.String())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	c, err := New(config.Resolved{URL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pools, err := c.CatThreadPool(ctx, "")
		if err != nil || len(pools) != 1400 {
			b.Fatalf("unexpected err=%v len=%d", err, len(pools))
		}
	}
}

func TestNoClusterManagerLocalFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := []byte(`{"cluster_name":"os-cm","status":"yellow","number_of_nodes":2}`)
		if r.URL.Query().Get("local") != "true" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"type":"no_cluster_manager_block_exception","reason":"no_cluster_manager"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	c, err := New(config.Resolved{
		URL:     srv.URL,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	h, usedLocal, err := c.HealthResilient(context.Background())
	if err != nil || !usedLocal || h.ClusterName != "os-cm" {
		t.Fatalf("expected no_cluster_manager 503 to fallback to local=true, got (%+v, local=%v, err=%v)", h, usedLocal, err)
	}
}

func TestFlexStringUnmarshal(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{`"logs-app-2026.12.18-000042"`, "logs-app-2026.12.18-000042", false},
		{`""`, "", false},
		{`"données-éèê"`, "données-éèê", false},
		{`"line1\nline2\"quoted\"\u0041"`, "line1\nline2\"quoted\"A", false},
		{`null`, "", false},
		{`9876543210`, "9876543210", false},
		{`true`, "true", false},
		{`"unterminated`, "", true},
		{"\"raw\ncontrol\"", "", true},
	}
	for _, tc := range cases {
		var fs FlexString
		err := fs.UnmarshalJSON([]byte(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Fatalf("FlexString.UnmarshalJSON(%q) expected error, got %q", tc.raw, fs)
			}
			continue
		}
		if err != nil || string(fs) != tc.want {
			t.Fatalf("FlexString.UnmarshalJSON(%q) = (%q, %v), want (%q, nil)", tc.raw, fs, err, tc.want)
		}
	}

	sample := []byte(`"logs-app-2026.12.18-000042"`)
	var sink FlexString
	allocs := testing.AllocsPerRun(200, func() {
		if err := sink.UnmarshalJSON(sample); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 1 {
		t.Fatalf("expected FlexString fast-path <= 1 alloc/op, got %.1f", allocs)
	}

	shardsJSON := []byte(`[{"index":"logs-1","shard":"0","prirep":"p","state":"STARTED","docs":"1250","store":"65536","node":"es-data-01","unassigned.reason":null}]`)
	rows, err := decodeCatShards(shardsJSON)
	if err != nil || len(rows) != 1 || rows[0].Docs != 1250 || rows[0].Node != "es-data-01" {
		t.Fatalf("decodeCatShards failed: rows=%+v err=%v", rows, err)
	}

	var wrapper struct {
		Val FlexString `json:"val"`
	}
	if err := json.Unmarshal([]byte(`{"val":"fast-value"}`), &wrapper); err != nil || wrapper.Val != "fast-value" {
		t.Fatalf("json.Unmarshal into FlexString struct failed: val=%q err=%v", wrapper.Val, err)
	}
}

func TestClientScrubSecrets(t *testing.T) {
	c, err := New(config.Resolved{
		URL:      "http://localhost:9200",
		User:     "admin",
		Password: "my-super-secret-password",
		APIKey:   "kid:my-api-key-secret",
		Headers: map[string]string{
			"X-Proxy-Secret": "proxy-secret-val",
			"X-Debug":        "true",
		},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if c.secretReplacer == nil {
		t.Fatal("expected Client.secretReplacer to be pre-compiled at construction time")
	}
	msg := "err my-super-secret-password and proxy-secret-val and kid:my-api-key-secret"
	scrubbed := c.Scrub(msg)
	if strings.Contains(scrubbed, "my-super-secret-password") || strings.Contains(scrubbed, "proxy-secret-val") || strings.Contains(scrubbed, "my-api-key-secret") {
		t.Fatalf("cached Client.Scrub leaked secret: %q", scrubbed)
	}

	// Non-sensitive custom header ("X-Debug: true") and short <4 char password ("1") must not corrupt JSON literals.
	cShort, err := New(config.Resolved{
		URL:      "http://localhost:9200",
		User:     "elastic",
		Password: "1",
		Headers: map[string]string{
			"X-Debug":  "true",
			"X-Auth-K": "123",
		},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cShort.Close()

	const errJSON = `{"error":true,"status":401,"code":123}`
	if got := cShort.Scrub(errJSON); got != errJSON {
		t.Fatalf("short secret or non-sensitive header corrupted JSON error: got %q, want %q", got, errJSON)
	}
}
