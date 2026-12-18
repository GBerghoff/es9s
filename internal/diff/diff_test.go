package diff

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
)

func sampleProfilesFile() (*config.File, func(string) string) {
	file := &config.File{
		ActiveProfile: "prod",
		Profiles: map[string]config.Profile{
			"staging": {
				URL:       "https://staging.es.internal:9200",
				APIKeyEnv: "ES_STAGING_KEY",
			},
			"prod": {
				URL:    "https://prod.es.internal:9200",
				APIKey: "super-secret-prod-key",
				Headers: map[string]string{
					"X-Prod-Auth": "prod-header-secret",
				},
			},
		},
	}
	envMap := map[string]string{
		"ES_STAGING_KEY": "staging-env-key",
	}
	return file, func(k string) string { return envMap[k] }
}

func TestResolveSidesShorthandAndCCS(t *testing.T) {
	file, env := sampleProfilesFile()

	left, right, err := ResolveSides(file, env, config.Overrides{},
		SideInput{SideName: "left", RawTarget: "staging:payments-write"},
		SideInput{SideName: "right", RawTarget: "prod:payments-write"},
	)
	if err != nil {
		t.Fatalf("ResolveSides failed: %v", err)
	}
	if left.Profile != "staging" || left.Index != "payments-write" || left.Label != "staging:payments-write" {
		t.Fatalf("unexpected left side: %+v", left)
	}
	if left.Config.URL != "https://staging.es.internal:9200" || left.Config.APIKey != "staging-env-key" {
		t.Fatalf("unexpected left config: %+v", left.Config)
	}
	if right.Profile != "prod" || right.Index != "payments-write" || right.Label != "prod:payments-write" {
		t.Fatalf("unexpected right side: %+v", right)
	}
	if right.Config.URL != "https://prod.es.internal:9200" || right.Config.APIKey != "super-secret-prod-key" {
		t.Fatalf("unexpected right config: %+v", right.Config)
	}

	ccsLeft, ccsRight, err := ResolveSides(file, env, config.Overrides{},
		SideInput{SideName: "left", RawTarget: "remote_eu:payments"},
		SideInput{SideName: "right", RawTarget: "staging:payments", CCS: true},
	)
	if err != nil {
		t.Fatalf("ResolveSides CCS failed: %v", err)
	}
	if ccsLeft.Index != "remote_eu:payments" || ccsLeft.UnmatchedCCSPrefix != "remote_eu" || ccsLeft.Profile != "prod" {
		t.Fatalf("expected unknown prefix to pass through as CCS on active profile, got %+v", ccsLeft)
	}
	if ccsRight.Index != "staging:payments" || ccsRight.UnmatchedCCSPrefix != "" || ccsRight.Profile != "prod" {
		t.Fatalf("expected --ccs to pass staging:payments through as CCS on active profile, got %+v", ccsRight)
	}

	for _, bad := range []string{"", ":payments", "staging:"} {
		if _, err := ResolveSide(file, env, config.Overrides{}, SideInput{SideName: "left", RawTarget: bad}); exitcode.CodeOf(err) != exitcode.BadRequest {
			t.Fatalf("expected BadRequest for %q, got %v", bad, err)
		}
	}
	_, err = ResolveSide(file, env, config.Overrides{}, SideInput{
		SideName:    "left",
		RawTarget:   "staging:payments",
		ProfileFlag: "prod",
	})
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for conflicting --left-profile and inline profile:index, got %v", err)
	}
}

func TestResolveSidesZeroCredentialLeak(t *testing.T) {
	file, env := sampleProfilesFile()

	// Implicit active_profile credentials never leak to --right-url cross-origin.
	left, right, err := ResolveSides(file, env, config.Overrides{},
		SideInput{SideName: "left", RawTarget: "payments"},
		SideInput{SideName: "right", RawTarget: "payments", URLFlag: "http://other-cluster.local:9200"},
	)
	if err != nil {
		t.Fatalf("ResolveSides failed: %v", err)
	}
	if left.Config.APIKey != "super-secret-prod-key" || left.Profile != "prod" {
		t.Fatalf("expected left to use active prod profile, got %+v", left)
	}
	if right.Config.APIKey != "" || right.Profile != "" || len(right.Config.Headers) != 0 {
		t.Fatalf("CRITICAL: prod credentials leaked to cross-origin --right-url: %+v", right.Config)
	}
	if right.Label != "other-cluster.local:9200/payments" {
		t.Fatalf("unexpected right label: %q", right.Label)
	}

	// Explicit global -P prod credentials never leak to --right-url without --right-profile.
	_, right2, err := ResolveSides(file, env, config.Overrides{Profile: "prod"},
		SideInput{SideName: "left", RawTarget: "payments"},
		SideInput{SideName: "right", RawTarget: "payments", URLFlag: "http://sandbox.local:9200"},
	)
	if err != nil {
		t.Fatalf("ResolveSides -P prod failed: %v", err)
	}
	if right2.Config.APIKey != "" || right2.Profile != "" || len(right2.Config.Headers) != 0 {
		t.Fatalf("CRITICAL: -P prod credentials leaked to cross-origin --right-url: %+v", right2.Config)
	}

	// Global --url + --api-key never leaks to cross-origin --left-url.
	left3, right3, err := ResolveSides(nil, nil, config.Overrides{
		URL:       "https://cluster-a.local:9200",
		APIKey:    "cluster-a-secret",
		APIKeySet: true,
		Headers:   []string{"X-Cluster-A: secret-a"},
	},
		SideInput{SideName: "left", RawTarget: "orders", URLFlag: "http://cluster-b.local:9200"},
		SideInput{SideName: "right", RawTarget: "orders"},
	)
	if err != nil {
		t.Fatalf("ResolveSides global --url failed: %v", err)
	}
	if left3.Config.APIKey != "" || len(left3.Config.Headers) != 0 {
		t.Fatalf("CRITICAL: global --url auth leaked to cross-origin --left-url: %+v", left3.Config)
	}
	if right3.Config.APIKey != "cluster-a-secret" {
		t.Fatalf("expected right to retain global --url auth, got %+v", right3.Config)
	}

	// Explicit --right-profile prod paired with --right-url port-forward keeps profile auth.
	_, right4, err := ResolveSides(file, env, config.Overrides{},
		SideInput{SideName: "left", RawTarget: "staging:payments"},
		SideInput{SideName: "right", RawTarget: "payments", ProfileFlag: "prod", URLFlag: "https://127.0.0.1:19200"},
	)
	if err != nil {
		t.Fatalf("ResolveSides port-forward failed: %v", err)
	}
	if right4.Config.URL != "https://127.0.0.1:19200" || right4.Config.APIKey != "super-secret-prod-key" {
		t.Fatalf("expected port-forwarded prod side to keep prod APIKey, got %+v", right4.Config)
	}
}

func TestCompareRawSemanticMappingsAndSettings(t *testing.T) {
	leftMappings := map[string]any{
		"payments-v1": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"status": map[string]any{"type": "integer"},
					"embedding": map[string]any{
						"type": "dense_vector",
						"dims": json.Number("64"),
					},
					"items": map[string]any{
						"type": "nested",
						"properties": map[string]any{
							"sku": map[string]any{"type": "keyword"},
						},
					},
					"title": map[string]any{
						"type":     "text",
						"analyzer": "english",
					},
					"error_msg": map[string]any{
						"type": "text",
						"fields": map[string]any{
							"keyword": map[string]any{"type": "keyword"},
						},
					},
					"legacy_id": map[string]any{"type": "long"},
					"unchanged": map[string]any{"type": "keyword"},
				},
			},
		},
	}

	rightMappings := map[string]any{
		"payments-v2": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"status": map[string]any{"type": "keyword"},
					"embedding": map[string]any{
						"type": "dense_vector",
						"dims": json.Number("768"),
					},
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"sku": map[string]any{"type": "keyword"},
						},
					},
					"title":     map[string]any{"type": "text"},
					"error_msg": map[string]any{"type": "text"},
					"trace_id":  map[string]any{"type": "keyword"},
					"unchanged": map[string]any{"type": "keyword"},
				},
			},
		},
	}

	leftSettings := map[string]any{
		"payments-v1": map[string]any{
			"settings": map[string]any{
				"index": map[string]any{
					"uuid":               "uuid-left-111",
					"creation_date":      "1700000000000",
					"provided_name":      "payments-v1",
					"number_of_shards":   "2",
					"number_of_replicas": "1",
					"refresh_interval":   "1s",
					"codec":              "default",
					"version": map[string]any{
						"created":  "8150099",
						"upgraded": "8170099",
					},
					"history": map[string]any{
						"uuid": "hist-left",
					},
					"resize": map[string]any{
						"source": map[string]any{"name": "old"},
					},
					"routing": map[string]any{
						"allocation": map[string]any{
							"initial_recovery": map[string]any{"_id": "node-1"},
						},
					},
					"analysis": map[string]any{
						"analyzer": map[string]any{
							"custom_en": map[string]any{"type": "english"},
						},
					},
				},
			},
		},
	}

	rightSettings := map[string]any{
		"payments-v2": map[string]any{
			"settings": map[string]any{
				"index": map[string]any{
					"uuid":               "uuid-right-999",
					"creation_date":      "1710000000000",
					"provided_name":      "payments-v2",
					"number_of_shards":   "1",
					"number_of_replicas": "1",
					"refresh_interval":   "30s",
					"codec":              "best_compression",
					"blocks": map[string]any{
						"read_only_allow_delete": "true",
					},
					"version": map[string]any{
						"created": "8170099",
					},
				},
			},
		},
	}

	rep := CompareRaw(
		TargetSummary{Label: "payments-v1", Index: "payments-v1"},
		TargetSummary{Label: "payments-v2", Index: "payments-v2"},
		leftMappings, leftSettings,
		rightMappings, rightSettings,
		Options{},
	)

	if rep.Identical || rep.ExitCode != exitcode.Warning {
		t.Fatalf("expected non-identical ExitCode=1, got identical=%v exit=%d", rep.Identical, rep.ExitCode)
	}
	if rep.Left.FieldCount != 8 || rep.Right.FieldCount != 8 {
		t.Fatalf("expected 8 flattened fields on each side, got left=%d right=%d", rep.Left.FieldCount, rep.Right.FieldCount)
	}

	// Verify volatile keys were completely stripped.
	for _, sd := range rep.SettingDiffs {
		for _, volatile := range []string{"uuid", "creation_date", "provided_name", "version.", "history.uuid", "resize.", "initial_recovery"} {
			if strings.Contains(sd.Key, volatile) {
				t.Fatalf("volatile setting key was not stripped: %+v", sd)
			}
		}
	}

	// Expected mapping diffs:
	// Breaking (5): embedding (dense_vector[64]->dense_vector[768]), items (nested->object), items.sku (nested_parent items->""), status (integer->keyword), title (meta_changed analyzer english->default)
	// Warning (2): error_msg (meta_changed subfields [keyword]->[]), legacy_id (removed)
	// Info (1): trace_id (added)
	if len(rep.MappingDiffs) != 8 {
		t.Fatalf("expected 8 mapping diffs, got %d: %+v", len(rep.MappingDiffs), rep.MappingDiffs)
	}

	byPath := make(map[string]FieldDiff, len(rep.MappingDiffs))
	for _, d := range rep.MappingDiffs {
		byPath[d.Path] = d
	}

	if d := byPath["status"]; d.Kind != MappingTypeMismatch || d.Severity != SeverityBreaking || d.LeftType != "integer" || d.RightType != "keyword" {
		t.Fatalf("unexpected status diff: %+v", d)
	}
	if d := byPath["embedding"]; d.Kind != MappingTypeMismatch || d.Severity != SeverityBreaking || d.LeftType != "dense_vector[64]" || d.RightType != "dense_vector[768]" {
		t.Fatalf("unexpected embedding diff: %+v", d)
	}
	if d := byPath["items.sku"]; d.Kind != MappingTypeMismatch || d.Severity != SeverityBreaking || !strings.Contains(d.Detail, "nested(items) -> object") {
		t.Fatalf("unexpected items.sku nested scope diff: %+v", d)
	}
	if d := byPath["title"]; d.Kind != MappingMetaChanged || d.Severity != SeverityBreaking || d.Detail != "analyzer english -> default" {
		t.Fatalf("unexpected title analyzer diff: %+v", d)
	}
	if d := byPath["error_msg"]; d.Kind != MappingMetaChanged || d.Severity != SeverityWarning || d.Detail != "subfields [keyword] -> []" {
		t.Fatalf("unexpected error_msg subfield diff: %+v", d)
	}
	if d := byPath["legacy_id"]; d.Kind != MappingRemoved || d.Severity != SeverityWarning {
		t.Fatalf("unexpected legacy_id diff: %+v", d)
	}
	if d := byPath["trace_id"]; d.Kind != MappingAdded || d.Severity != SeverityInfo {
		t.Fatalf("unexpected trace_id diff: %+v", d)
	}

	// Expected setting diffs:
	// Breaking (2): index.analysis.analyzer.custom_en.type (only_left), index.blocks.read_only_allow_delete (only_right)
	// Warning (2): index.number_of_shards (2->1), index.refresh_interval (1s->30s)
	// Info (1): index.codec (default->best_compression)
	if len(rep.SettingDiffs) != 5 {
		t.Fatalf("expected 5 setting diffs, got %d: %+v", len(rep.SettingDiffs), rep.SettingDiffs)
	}
	if rep.Summary.Breaking != 7 || rep.Summary.Warning != 4 || rep.Summary.Info != 2 {
		t.Fatalf("unexpected summary counts: %+v", rep.Summary)
	}
}

func TestCompareIdenticalAndMultiIndexConflicts(t *testing.T) {
	t.Run("identical schemas with different volatile settings produce empty slices and exit 0", func(t *testing.T) {
		mp1 := map[string]any{
			"idx-a": map[string]any{
				"mappings": map[string]any{
					"_doc": map[string]any{
						"properties": map[string]any{
							"id": map[string]any{"type": "keyword"},
						},
					},
				},
			},
		}
		mp2 := map[string]any{
			"idx-b": map[string]any{
				"mappings": map[string]any{
					"properties": map[string]any{
						"id": map[string]any{"type": "keyword"},
					},
				},
			},
		}
		st1 := map[string]any{
			"idx-a": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{
						"uuid":             "u1",
						"creation_date":    "100",
						"number_of_shards": "1",
					},
				},
			},
		}
		st2 := map[string]any{
			"idx-b": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{
						"uuid":             "u2",
						"creation_date":    "200",
						"number_of_shards": "1",
					},
				},
			},
		}

		rep := CompareRaw(
			TargetSummary{Label: "idx-a", Index: "idx-a"},
			TargetSummary{Label: "idx-b", Index: "idx-b"},
			mp1, st1, mp2, st2, Options{},
		)
		if !rep.Identical || rep.ExitCode != exitcode.OK {
			t.Fatalf("expected identical exit 0, got %+v", rep)
		}
		if rep.MappingDiffs == nil || rep.SettingDiffs == nil || len(rep.MappingDiffs) != 0 || len(rep.SettingDiffs) != 0 {
			t.Fatalf("expected non-nil empty slices, got mapping=%v setting=%v", rep.MappingDiffs, rep.SettingDiffs)
		}
	})

	t.Run("multi-index disagreements within one side emit warnings", func(t *testing.T) {
		multiMappings := map[string]any{
			"payments-000001": map[string]any{
				"mappings": map[string]any{
					"properties": map[string]any{"amount": map[string]any{"type": "float"}},
				},
			},
			"payments-000002": map[string]any{
				"mappings": map[string]any{
					"properties": map[string]any{"amount": map[string]any{"type": "scaled_float"}},
				},
			},
		}
		multiSettings := map[string]any{
			"payments-000001": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{"refresh_interval": "30s"},
				},
			},
			"payments-000002": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{"refresh_interval": "1s"},
				},
			},
		}
		singleMappings := map[string]any{
			"payments-prod": map[string]any{
				"mappings": map[string]any{
					"properties": map[string]any{"amount": map[string]any{"type": "scaled_float"}},
				},
			},
		}
		singleSettings := map[string]any{
			"payments-prod": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{"refresh_interval": "1s"},
				},
			},
		}

		rep := CompareRaw(
			TargetSummary{Label: "payments-*", Index: "payments-*"},
			TargetSummary{Label: "payments-prod", Index: "payments-prod"},
			multiMappings, multiSettings, singleMappings, singleSettings, Options{},
		)
		if len(rep.Warnings) < 2 {
			t.Fatalf("expected both mapping and setting conflict warnings on left, got %+v", rep.Warnings)
		}
	})
}

func TestCompareLiveConcurrentAndCCSHint(t *testing.T) {
	var mapHits, setHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/orders-v1/_mapping", "/orders-v2/_mapping":
			mapHits.Add(1)
			_, _ = w.Write([]byte(`{"orders":{"mappings":{"properties":{"id":{"type":"keyword"}}}}}`))
		case "/orders-v1/_settings", "/orders-v2/_settings":
			setHits.Add(1)
			_, _ = w.Write([]byte(`{"orders":{"settings":{"index":{"number_of_shards":"1"}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index"}}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(config.Resolved{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Both --mappings-only and --settings-only must fail validation.
	_, err = Compare(context.Background(),
		Target{Client: c, Index: "orders-v1"},
		Target{Client: c, Index: "orders-v2"},
		Options{MappingsOnly: true, SettingsOnly: true},
	)
	if exitcode.CodeOf(err) != exitcode.BadRequest {
		t.Fatalf("expected BadRequest for mutually exclusive flags, got %v", err)
	}

	// MappingsOnly performs only 2 _mapping requests and 0 _settings requests.
	rep, err := Compare(context.Background(),
		Target{Client: c, Index: "orders-v1"},
		Target{Client: c, Index: "orders-v2"},
		Options{MappingsOnly: true},
	)
	if err != nil || !rep.Identical {
		t.Fatalf("Compare MappingsOnly failed: rep=%+v err=%v", rep, err)
	}
	if mapHits.Load() != 2 || setHits.Load() != 0 {
		t.Fatalf("expected 2 mapping hits and 0 setting hits, got map=%d set=%d", mapHits.Load(), setHits.Load())
	}

	// Unmatched CCS prefix returning 404 gets enriched with helpful profile/CCS hint.
	_, err = Compare(context.Background(),
		Target{Client: c, Index: "typo_prof:orders-v1", UnmatchedCCSPrefix: "typo_prof"},
		Target{Client: c, Index: "orders-v2"},
		Options{},
	)
	if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "not a saved profile") {
		t.Fatalf("expected helpful CCS/profile hint on 404, got: %v", err)
	}
}
