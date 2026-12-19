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

func TestResolveSidesCrossOriginSecurity(t *testing.T) {
	t.Run("default localhost origin scrubs CLI and ambient auth on cross-origin --right-url", func(t *testing.T) {
		envMap := map[string]string{
			"ES_API_KEY":             "ambient-local-key",
			"ES9S_AWS_PROFILE":       "local-aws-prof",
			"AWS_PROFILE":            "ambient-aws-prof",
			"ES9S_AWS_REGION":        "us-west-2",
			"ES9S_AWS_SERVICE":       "aoss",
			"ES9S_CERT":              "/tmp/local.crt",
			"ES9S_KEY":               "/tmp/local.key",
			"ES9S_CACERT":            "/tmp/es9s-ca.pem",
			"ES_CACERT":              "/tmp/es-ca.pem",
			"ELASTICSEARCH_CACERT":   "/tmp/elastic-ca.pem",
			"OPENSEARCH_CACERT":      "/tmp/os-ca.pem",
			"ES_INSECURE":            "true",
			"ES9S_INSECURE":          "true",
			"ELASTICSEARCH_INSECURE": "true",
			"OPENSEARCH_INSECURE":    "true",
		}
		env := func(k string) string { return envMap[k] }
		ov := config.Overrides{
			APIKey:      "cli-local-key",
			APIKeySet:   true,
			AWSProfile:  "cli-aws-prof",
			Cert:        "/tmp/cli.crt",
			Key:         "/tmp/cli.key",
			Insecure:    true,
			InsecureSet: true,
			Headers:     []string{"X-Local-Secret: top-secret"},
		}
		left, right, err := ResolveSides(nil, env, ov,
			SideInput{SideName: "left", RawTarget: "orders"},
			SideInput{SideName: "right", RawTarget: "orders", URLFlag: "https://remote.example.com:9200"},
		)
		if err != nil {
			t.Fatalf("ResolveSides failed: %v", err)
		}
		if left.Config.APIKey != "cli-local-key" || len(left.Config.Headers) != 1 || !left.Config.Insecure {
			t.Fatalf("expected left default localhost side to keep CLI overrides: %+v", left.Config)
		}
		if right.Config.APIKey != "" || right.Config.AWSProfile != "" || right.Config.AWSRegion != "" || right.Config.Cert != "" || right.Config.Key != "" || right.Config.CACert != "" || right.Config.Insecure || len(right.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: auth/TLS/headers leaked to cross-origin --right-url: %+v", right.Config)
		}
	})

	t.Run("both --left-url and --right-url on different origins scrub any side not matching globOrig", func(t *testing.T) {
		ambientEnv := func(k string) string {
			if k == "ES_API_KEY" {
				return "local-only-key"
			}
			return ""
		}
		ov := config.Overrides{
			Headers: []string{"X-Auth: local"},
		}
		// One matches DefaultURL (http://localhost:9200), the other is http://localhost:9201.
		l1, r1, err := ResolveSides(nil, ambientEnv, ov,
			SideInput{SideName: "left", RawTarget: "idx", URLFlag: "http://localhost:9200"},
			SideInput{SideName: "right", RawTarget: "idx", URLFlag: "http://localhost:9201"},
		)
		if err != nil {
			t.Fatalf("ResolveSides failed: %v", err)
		}
		if l1.Config.APIKey != "local-only-key" || len(l1.Config.Headers) != 1 {
			t.Fatalf("expected localhost:9200 side to match DefaultURL globOrig: %+v", l1.Config)
		}
		if r1.Config.APIKey != "" || len(r1.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: localhost:9200 auth leaked to localhost:9201: %+v", r1.Config)
		}

		// Neither matches DefaultURL -> both sides scrub ambient env and headers.
		l2, r2, err := ResolveSides(nil, ambientEnv, ov,
			SideInput{SideName: "left", RawTarget: "idx", URLFlag: "https://cluster-a.internal:9200"},
			SideInput{SideName: "right", RawTarget: "idx", URLFlag: "https://cluster-b.internal:9200"},
		)
		if err != nil {
			t.Fatalf("ResolveSides failed: %v", err)
		}
		if l2.Config.APIKey != "" || r2.Config.APIKey != "" || len(l2.Config.Headers) != 0 || len(r2.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: auth leaked when neither side matched globOrig: left=%+v right=%+v", l2.Config, r2.Config)
		}

		// Explicit --url http://localhost:9200 disambiguates explicit CLI --api-key.
		ovAnchored := config.Overrides{
			URL:       "http://localhost:9200",
			APIKey:    "local-only-key",
			APIKeySet: true,
			Headers:   []string{"X-Auth: local"},
		}
		l3, r3, err := ResolveSides(nil, nil, ovAnchored,
			SideInput{SideName: "left", RawTarget: "idx", URLFlag: "https://cluster-a.internal:9200"},
			SideInput{SideName: "right", RawTarget: "idx", URLFlag: "https://cluster-b.internal:9200"},
		)
		if err != nil {
			t.Fatalf("ResolveSides with explicit --url anchor failed: %v", err)
		}
		if l3.Config.APIKey != "" || r3.Config.APIKey != "" || len(l3.Config.Headers) != 0 || len(r3.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: anchored auth leaked when neither side matched --url: left=%+v right=%+v", l3.Config, r3.Config)
		}
	})
}

func TestResolveSidesPairURLDisambiguation(t *testing.T) {
	t.Run("same-origin --left-url/--right-url preserves CLI auth and -k while cross-origin rejects ambiguous CLI auth", func(t *testing.T) {
		file, env := sampleProfilesFile() // ActiveProfile is "prod" (https://prod.es.internal:9200)
		cliOv := config.Overrides{
			User:        "elastic",
			UserSet:     true,
			Password:    "s3cr3t",
			PasswordSet: true,
			Insecure:    true,
			InsecureSet: true,
		}

		// Same origin on --left-url and --right-url without --url preserves -k -u -p on both sides
		// and does NOT leak unrelated ActiveProfile ("prod") APIKey or Headers.
		sameL, sameR, err := ResolveSides(file, env, cliOv,
			SideInput{SideName: "left", RawTarget: "payments-v1", URLFlag: "https://127.0.0.1:19390"},
			SideInput{SideName: "right", RawTarget: "payments-v2", URLFlag: "https://127.0.0.1:19390"},
		)
		if err != nil {
			t.Fatalf("same-origin ResolveSides failed: %v", err)
		}
		for _, side := range []ResolvedSide{sameL, sameR} {
			if side.Config.User != "elastic" || side.Config.Password != "s3cr3t" || !side.Config.Insecure {
				t.Fatalf("expected same-origin side to preserve -k -u -p, got %+v", side.Config)
			}
			if side.Config.APIKey != "" || len(side.Config.Headers) != 0 || side.Profile != "" {
				t.Fatalf("CRITICAL: unrelated ActiveProfile leaked into same-origin --left-url/--right-url: %+v", side)
			}
		}

		// Conflicting explicit --url still prevents auth leak even when --left-url and --right-url share an origin.
		conflictOv := cliOv
		conflictOv.URL = "https://other-anchor.internal:9200"
		confL, confR, err := ResolveSides(nil, nil, conflictOv,
			SideInput{SideName: "left", RawTarget: "payments-v1", URLFlag: "https://127.0.0.1:19390"},
			SideInput{SideName: "right", RawTarget: "payments-v2", URLFlag: "https://127.0.0.1:19390"},
		)
		if err != nil {
			t.Fatalf("conflicting --url ResolveSides failed: %v", err)
		}
		if confL.Config.Password != "" || confR.Config.Password != "" || confL.Config.Insecure || confR.Config.Insecure {
			t.Fatalf("CRITICAL: conflicting --url auth leaked to shared side origin: left=%+v right=%+v", confL.Config, confR.Config)
		}

		// Cross-origin --left-url and --right-url with explicit CLI credentials and no --url anchor fails fast with BadRequest.
		_, _, err = ResolveSides(file, env, cliOv,
			SideInput{SideName: "left", RawTarget: "payments", URLFlag: "https://es9.internal:9200"},
			SideInput{SideName: "right", RawTarget: "payments", URLFlag: "http://os3.internal:9200"},
		)
		if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), "ambiguous CLI credentials with cross-origin --left-url and --right-url") {
			t.Fatalf("expected BadRequest for ambiguous cross-origin CLI credentials, got: %v", err)
		}

		// Passing --url matching the authenticated side disambiguates cleanly without leaking to the other side.
		disambigOv := cliOv
		disambigOv.URL = "https://es9.internal:9200"
		disL, disR, err := ResolveSides(file, env, disambigOv,
			SideInput{SideName: "left", RawTarget: "payments", URLFlag: "https://es9.internal:9200"},
			SideInput{SideName: "right", RawTarget: "payments", URLFlag: "http://os3.internal:9200"},
		)
		if err != nil {
			t.Fatalf("disambiguated cross-origin ResolveSides failed: %v", err)
		}
		if disL.Config.User != "elastic" || disL.Config.Password != "s3cr3t" || !disL.Config.Insecure {
			t.Fatalf("expected anchored left side to keep -k -u -p, got %+v", disL.Config)
		}
		if disR.Config.User != "" || disR.Config.Password != "" || disR.Config.Insecure || disR.Config.APIKey != "" {
			t.Fatalf("CRITICAL: credentials leaked to unanchored right side: %+v", disR.Config)
		}
	})

	t.Run("globalTargetOrigin fails closed on missing or invalid profile", func(t *testing.T) {
		brokenFile := &config.File{
			ActiveProfile: "broken",
			Profiles: map[string]config.Profile{
				"broken": {URL: "://not-a-valid-url"},
			},
		}
		orig, has := globalTargetOrigin(brokenFile, func(string) string { return "" }, config.Overrides{})
		if !has || orig != "" {
			t.Fatalf("expected fail-closed (\"\", true) for invalid ActiveProfile URL, got (%q, %v)", orig, has)
		}
		orig2, has2 := globalTargetOrigin(brokenFile, func(string) string { return "" }, config.Overrides{Profile: "missing"})
		if !has2 || orig2 != "" {
			t.Fatalf("expected fail-closed (\"\", true) for missing -P profile, got (%q, %v)", orig2, has2)
		}

		side, err := ResolveSide(brokenFile, nil, config.Overrides{
			APIKey:    "should-not-leak",
			APIKeySet: true,
			Headers:   []string{"X-Secret: val"},
		}, SideInput{SideName: "right", RawTarget: "orders", URLFlag: "http://localhost:9200"})
		if err != nil {
			t.Fatalf("ResolveSide failed: %v", err)
		}
		if side.Config.APIKey != "" || len(side.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: fail-closed broken profile leaked CLI auth to localhost: %+v", side.Config)
		}
	})
}

func TestResolveSidesShorthandEnvIsolation(t *testing.T) {
	t.Run("profile:index shorthand masks ambient env and CLI auth unless keepEnvKeys or matching explicit global URL", func(t *testing.T) {
		file := &config.File{
			ActiveProfile: "prod",
			Profiles: map[string]config.Profile{
				"staging": {
					URL:       "http://localhost:9200",
					APIKeyEnv: "ES_API_KEY",
				},
				"prod": {
					URL:        "https://prod.es.internal:9200",
					APIKey:     "saved-prod-key",
					AWSProfile: "prod-pinned-aws",
				},
			},
		}
		envMap := map[string]string{
			"ES_API_KEY":       "shared-env-api-key",
			"ES_PASSWORD":      "ambient-pass",
			"ES_BEARER_TOKEN":  "ambient-bearer",
			"ES9S_AWS_SIGV4":   "true",
			"ES9S_AWS_PROFILE": "ambient-es9s-aws",
			"AWS_PROFILE":      "ambient-aws",
			"ES9S_AWS_REGION":  "eu-central-1",
			"ES9S_AWS_SERVICE": "es",
			"ES9S_CERT":        "/tmp/ambient.crt",
			"ES9S_KEY":         "/tmp/ambient.key",
			"ES_CACERT":        "/tmp/ambient-ca.pem",
			"ES_INSECURE":      "true",
		}
		env := func(k string) string { return envMap[k] }
		ov := config.Overrides{
			Bearer:      "cli-bearer-leak",
			BearerSet:   true,
			AWSProfile:  "cli-aws-leak",
			Cert:        "/tmp/cli.crt",
			Key:         "/tmp/cli.key",
			Insecure:    true,
			InsecureSet: true,
			Headers:     []string{"X-CLI-Header: leak"},
		}

		left, right, err := ResolveSides(file, env, ov,
			SideInput{SideName: "left", RawTarget: "staging:payments"},
			SideInput{SideName: "right", RawTarget: "prod:payments"},
		)
		if err != nil {
			t.Fatalf("ResolveSides shorthand failed: %v", err)
		}
		// staging explicitly references APIKeyEnv "ES_API_KEY", so keepEnvKeys preserves ES_API_KEY
		// while masking ES_INSECURE, ES_CACERT, ES9S_AWS_SIGV4, ES9S_CERT/KEY, and CLI bearer/headers.
		if left.Config.APIKey != "shared-env-api-key" || left.Config.Bearer != "" || left.Config.AWSSigV4 || left.Config.Cert != "" || left.Config.CACert != "" || left.Config.Insecure || len(left.Config.Headers) != 0 {
			t.Fatalf("unexpected staging shorthand config: %+v", left.Config)
		}
		// prod does not reference ES_API_KEY; despite ActiveProfile=="prod", ambient env and CLI overrides are masked.
		if right.Config.APIKey != "saved-prod-key" || right.Config.Bearer != "" || right.Config.AWSSigV4 || right.Config.AWSProfile != "prod-pinned-aws" || right.Config.Cert != "" || right.Config.CACert != "" || right.Config.Insecure || len(right.Config.Headers) != 0 {
			t.Fatalf("CRITICAL: ambient env or CLI auth leaked into prod:payments shorthand: %+v", right.Config)
		}

		// When an explicit global --url matching prod's origin is passed, CLI override applies ONLY to prod.
		ovExplicit := config.Overrides{
			URL:       "https://prod.es.internal:9200",
			APIKey:    "explicit-prod-override",
			APIKeySet: true,
		}
		left2, right2, err := ResolveSides(file, env, ovExplicit,
			SideInput{SideName: "left", RawTarget: "staging:payments"},
			SideInput{SideName: "right", RawTarget: "prod:payments"},
		)
		if err != nil {
			t.Fatalf("ResolveSides explicit URL failed: %v", err)
		}
		if left2.Config.APIKey != "shared-env-api-key" {
			t.Fatalf("expected staging to keep its own ES_API_KEY, got %+v", left2.Config)
		}
		if right2.Config.APIKey != "explicit-prod-override" {
			t.Fatalf("expected prod matching explicit --url to accept CLI override, got %+v", right2.Config)
		}
	})
}

func TestFlattenMappingsSanitizationAndES7TypedRuntime(t *testing.T) {
	raw := map[string]any{
		"es7-idx": map[string]any{
			"mappings": map[string]any{
				"_doc": map[string]any{
					"runtime": map[string]any{
						"day_of_week\x1b]52;c;pwn\x07": map[string]any{"type": "keyword\x1b[31m"},
					},
					"properties": map[string]any{
						"grp\x1b[2J": map[string]any{
							"type": "nested",
							"properties": map[string]any{
								"title": map[string]any{
									"type":     "text",
									"analyzer": "english\x1b]0;evil\x07",
									"fields": map[string]any{
										"raw\x1b[31m": map[string]any{
											"type":       "keyword\u202e",
											"normalizer": "lower\x1b[1m",
										},
									},
								},
							},
						},
						"ptr": map[string]any{
							"type": "alias",
							"path": "grp.title\x1b]52;c;leak\x07",
						},
					},
				},
			},
		},
	}

	flat := FlattenMappings(raw)
	if len(flat) != 4 {
		t.Fatalf("expected 4 flattened fields (including ES7 _doc.runtime), got %+v", flat)
	}
	for _, f := range flat {
		for _, s := range append([]string{f.Path, f.Type, f.NestedParent, f.Meta}, f.Subfields...) {
			if strings.ContainsAny(s, "\x1b\x07") || strings.ContainsRune(s, '\u202e') {
				t.Fatalf("unsanitized terminal escape in FieldMapping %+v", f)
			}
		}
	}
	if flat[0].Path != "day_of_week" || flat[0].Type != "keyword" {
		t.Fatalf("expected ES7 typed runtime field day_of_week:keyword, got %+v", flat[0])
	}
	if flat[2].Path != "grp.title" || flat[2].NestedParent != "grp" || flat[2].Subfields[0] != "raw:keyword(lower)" {
		t.Fatalf("unexpected sanitized nested field: %+v", flat[2])
	}
	if flat[3].Path != "ptr" || flat[3].Type != "alias->grp.title" {
		t.Fatalf("unexpected sanitized alias field: %+v", flat[3])
	}
}

func TestVectorSemanticMetadataAndMultiIndexNewestSettings(t *testing.T) {
	leftMap := map[string]any{
		"idx-left": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"body":      map[string]any{"type": "semantic_text", "inference_id": ".elser-2-es"},
					"env":       map[string]any{"type": "constant_keyword", "value": "staging"},
					"dense_def": map[string]any{"type": "dense_vector", "dims": 768, "element_type": "float"},
					"dense_q": map[string]any{
						"type":          "dense_vector",
						"dims":          768,
						"element_type":  "byte",
						"index_options": map[string]any{"type": "int8_hnsw"},
					},
					"knn_same_space": map[string]any{
						"type": "knn_vector",
						"dims": 512,
						"method": map[string]any{
							"engine":     "faiss",
							"name":       "hnsw",
							"space_type": "cosinesimil",
						},
					},
					"knn_drift": map[string]any{
						"type":              "knn_vector",
						"dimension":         1024,
						"space_type":        "l2",
						"data_type":         "float",
						"compression_level": "1x",
						"mode":              "in_memory",
						"method":            map[string]any{"engine": "nmslib", "name": "hnsw"},
					},
				},
			},
		},
	}

	rightMap := map[string]any{
		"idx-right": map[string]any{
			"mappings": map[string]any{
				"properties": map[string]any{
					"body":      map[string]any{"type": "semantic_text", "inference_id": "e5-small"},
					"env":       map[string]any{"type": "constant_keyword", "value": "prod"},
					"dense_def": map[string]any{"type": "dense_vector", "dims": 768},
					"dense_q": map[string]any{
						"type":          "dense_vector",
						"dims":          768,
						"index":         false,
						"index_options": map[string]any{"type": "bbq_hnsw"},
					},
					"knn_same_space": map[string]any{
						"type":       "knn_vector",
						"dimension":  512,
						"space_type": "cosinesimil",
						"method": map[string]any{
							"engine": "faiss",
							"name":   "hnsw",
						},
					},
					"knn_drift": map[string]any{
						"type":              "knn_vector",
						"dimension":         1024,
						"space_type":        "innerproduct",
						"data_type":         "byte",
						"compression_level": "16x",
						"mode":              "on_disk",
						"method":            map[string]any{"engine": "faiss", "name": "ivf"},
					},
				},
			},
		},
	}

	// Left settings: rolled-over logs-000001 has read_only_allow_delete=true, newest logs-000002 does not.
	// Both sides also contain volatile store.snapshot.* and shrink.source.* settings plus real store.snapshot.type / cache.*.
	leftSettings := map[string]any{
		"logs-000001": map[string]any{
			"settings": map[string]any{
				"index": map[string]any{
					"number_of_shards": "1",
					"blocks":           map[string]any{"read_only_allow_delete": "true"},
				},
			},
		},
		"logs-000002": map[string]any{
			"settings": map[string]any{
				"index": map[string]any{
					"number_of_shards": "1",
					"shrink":           map[string]any{"source": map[string]any{"name": "logs-raw", "uuid": "u-shrink"}},
					"store": map[string]any{
						"snapshot": map[string]any{
							"snapshot_name":   "snap-2026-01",
							"repository_name": "s3-repo",
							"type":            "full_copy",
							"cache":           map[string]any{"prewarm": map[string]any{"enabled": "true"}},
						},
					},
				},
			},
		},
	}
	rightSettings := map[string]any{
		"logs-prod": map[string]any{
			"settings": map[string]any{
				"index": map[string]any{
					"number_of_shards": "1",
					"store": map[string]any{
						"snapshot": map[string]any{
							"snapshot_name":   "snap-2026-02",
							"repository_name": "gcs-repo",
							"type":            "full_copy",
							"cache":           map[string]any{"prewarm": map[string]any{"enabled": "false"}},
						},
					},
				},
			},
		},
	}

	rep := CompareRaw(
		TargetSummary{Label: "left", Index: "logs-*"},
		TargetSummary{Label: "right", Index: "logs-prod"},
		leftMap, leftSettings, rightMap, rightSettings, Options{},
	)

	// dense_def (float vs omitted) and knn_same_space (dims+method.space_type vs dimension+space_type) must NOT diff.
	// body, env, dense_q, knn_drift must all be MappingMetaChanged with SeverityBreaking.
	if len(rep.MappingDiffs) != 4 {
		t.Fatalf("expected 4 breaking vector/semantic mapping diffs, got %d: %+v", len(rep.MappingDiffs), rep.MappingDiffs)
	}
	for _, md := range rep.MappingDiffs {
		if md.Kind != MappingMetaChanged || md.Severity != SeverityBreaking {
			t.Fatalf("expected SeverityBreaking MappingMetaChanged for %s, got %+v", md.Path, md)
		}
	}

	// Only index.store.snapshot.cache.prewarm.enabled should diff; old logs-000001 read_only_allow_delete,
	// shrink.source.*, and store.snapshot.{snapshot_name,repository_name} must not appear in SettingDiffs.
	if len(rep.SettingDiffs) != 1 || rep.SettingDiffs[0].Key != "index.store.snapshot.cache.prewarm.enabled" {
		t.Fatalf("expected only store.snapshot.cache.prewarm.enabled setting diff, got %+v", rep.SettingDiffs)
	}
	foundReadOnlyWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "index.blocks.read_only_allow_delete") && strings.Contains(w, "logs-000002=<unset>") {
			foundReadOnlyWarn = true
		}
	}
	if !foundReadOnlyWarn {
		t.Fatalf("expected intra-side warning noting logs-000002=<unset>, got %+v", rep.Warnings)
	}
}

func TestLinearMergeAndTwoPointerDiffFieldMappings(t *testing.T) {
	merged := mergeFieldMappings([]FieldMapping{
		{Path: "z", Type: "keyword", Subfields: []string{"raw:keyword"}},
		{Path: "a", Type: "integer", Meta: "ignore_above:100"},
		{Path: "z", Type: "text|keyword", Subfields: []string{"raw:keyword", "en:text(english)"}},
	})
	if len(merged) != 2 || merged[0].Path != "a" || merged[1].Path != "z" {
		t.Fatalf("unexpected linear merge order: %+v", merged)
	}
	if merged[1].Type != "keyword|text" || len(merged[1].Subfields) != 2 || merged[1].Subfields[0] != "en:text(english)" {
		t.Fatalf("unexpected merged multi-index field: %+v", merged[1])
	}

	// Two-pointer diff handles unsorted direct inputs as well as trailing left/right runs.
	left := []FieldMapping{
		{Path: "m", Type: "integer"},
		{Path: "a", Type: "keyword"},
		{Path: "y", Type: "long"},
	}
	right := []FieldMapping{
		{Path: "z", Type: "boolean"},
		{Path: "m", Type: "keyword"},
		{Path: "a", Type: "keyword"},
	}
	diffs := diffFieldMappings(left, right)
	if len(diffs) != 3 {
		t.Fatalf("expected 3 diffs (m mismatch, y removed, z added), got %+v", diffs)
	}
	if diffs[0].Path != "m" || diffs[0].Kind != MappingTypeMismatch ||
		diffs[1].Path != "y" || diffs[1].Kind != MappingRemoved ||
		diffs[2].Path != "z" || diffs[2].Kind != MappingAdded {
		t.Fatalf("unexpected two-pointer diff output: %+v", diffs)
	}
}

func TestRootMappingOptionsAndTypeMismatchMetaPreservation(t *testing.T) {
	leftMap := map[string]any{
		"staging": map[string]any{
			"mappings": map[string]any{
				"dynamic": "true",
				"_source": map[string]any{"excludes": []any{"embedding"}},
				"properties": map[string]any{
					"query_vector": map[string]any{
						"type":       "dense_vector",
						"dims":       384,
						"similarity": "cosine",
					},
					"price": map[string]any{
						"type":           "scaled_float",
						"scaling_factor": 100,
					},
				},
			},
		},
	}
	rightMap := map[string]any{
		"prod": map[string]any{
			"mappings": map[string]any{
				"dynamic": "strict",
				"properties": map[string]any{
					"query_vector": map[string]any{
						"type":       "dense_vector",
						"dims":       512,
						"similarity": "dot_product",
					},
					"price": map[string]any{
						"type":           "scaled_float",
						"scaling_factor": 1000,
					},
				},
			},
		},
	}

	rep := CompareRaw(
		TargetSummary{Label: "staging", Index: "staging"},
		TargetSummary{Label: "prod", Index: "prod"},
		leftMap, nil, rightMap, nil,
		Options{MappingsOnly: true},
	)
	if rep.Summary.MappingChanges != 4 || rep.Summary.Breaking != 3 || rep.Summary.Warning != 1 {
		t.Fatalf("expected 4 mapping changes (3 breaking, 1 warning), got summary=%+v diffs=%+v", rep.Summary, rep.MappingDiffs)
	}

	byPath := make(map[string]FieldDiff, len(rep.MappingDiffs))
	for _, d := range rep.MappingDiffs {
		byPath[d.Path] = d
	}
	if d, ok := byPath["_dynamic"]; !ok || d.Severity != SeverityBreaking || d.LeftType != "true" || d.RightType != "strict" {
		t.Fatalf("expected breaking _dynamic true->strict diff, got %+v", d)
	}
	if d, ok := byPath["_source"]; !ok || d.Severity != SeverityWarning || !strings.Contains(d.Detail, "excludes:[embedding]") {
		t.Fatalf("expected warning _source excludes diff, got %+v", d)
	}
	if d, ok := byPath["query_vector"]; !ok || d.LeftMeta != "cosine" || d.RightMeta != "dot_product" || !strings.Contains(d.Detail, "similarity cosine -> dot_product") {
		t.Fatalf("expected query_vector type_mismatch to preserve similarity cosine->dot_product, got %+v", d)
	}
	if d, ok := byPath["price"]; !ok || d.Severity != SeverityBreaking || !strings.Contains(d.Detail, "scaling_factor:100") {
		t.Fatalf("expected breaking scaled_float scaling_factor diff, got %+v", d)
	}
}

func TestZeroWildcardMatchFieldMappingJSONAndSubfieldRootSettingsParity(t *testing.T) {
	t.Run("FieldMapping JSON tags serialize snake_case public fields and omit internal analysis fields", func(t *testing.T) {
		fm := FieldMapping{
			Path:           "event.action",
			Type:           "text",
			Subfields:      []string{"keyword:keyword(ignore_above=256)"},
			NestedParent:   "event",
			Meta:           "analyzer:english",
			Analyzer:       "english",
			SearchAnalyzer: "standard",
			Normalizer:     "lc",
			Similarity:     "BM25",
		}
		raw, err := json.Marshal(fm)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		for _, want := range []string{`"path":"event.action"`, `"type":"text"`, `"subfields":["keyword:keyword(ignore_above=256)"]`, `"meta":"analyzer:english"`} {
			if !strings.Contains(s, want) {
				t.Fatalf("FieldMapping JSON missing %s: %s", want, s)
			}
		}
		for _, forbidden := range []string{"NestedParent", "Analyzer", "SearchAnalyzer", "Normalizer", "Similarity"} {
			if strings.Contains(s, forbidden) {
				t.Fatalf("FieldMapping JSON leaked internal field %s: %s", forbidden, s)
			}
		}
	})

	t.Run("live Compare returns BadRequest when wildcard matches 0 indices on either side", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/missing-*/_mapping", "/missing-*/_settings":
				_, _ = w.Write([]byte(`{}`))
			case "/orders/_mapping":
				_, _ = w.Write([]byte(`{"orders":{"mappings":{"properties":{"id":{"type":"keyword"}}}}}`))
			case "/orders/_settings":
				_, _ = w.Write([]byte(`{"orders":{"settings":{"index":{"number_of_shards":"1"}}}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c, err := client.New(config.Resolved{URL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		for _, opts := range []Options{{}, {MappingsOnly: true}, {SettingsOnly: true}} {
			_, err := Compare(context.Background(),
				Target{Client: c, Index: "missing-*"},
				Target{Client: c, Index: "orders"},
				opts,
			)
			if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), `no indices matched "missing-*"`) {
				t.Fatalf("expected BadRequest for 0-index left wildcard with opts=%+v, got %v", opts, err)
			}
			_, err = Compare(context.Background(),
				Target{Client: c, Index: "orders"},
				Target{Client: c, Index: "missing-*", Profile: "prod"},
				opts,
			)
			if exitcode.CodeOf(err) != exitcode.BadRequest || !strings.Contains(err.Error(), `no indices matched "missing-*"`) {
				t.Fatalf("expected BadRequest for 0-index right wildcard with opts=%+v, got %v", opts, err)
			}
		}
	})

	t.Run("subfield metadata, root dynamic detection/templates, date_nanos, creation_date, and default blocks=false", func(t *testing.T) {
		leftMap := map[string]any{
			"idx-l": map[string]any{
				"mappings": map[string]any{
					"date_detection":       true,
					"numeric_detection":    false,
					"dynamic_date_formats": []any{"strict_date_optional_time", "yyyy/MM/dd HH:mm:ss Z||yyyy/MM/dd Z"},
					"dynamic_templates": []any{
						map[string]any{
							"strings_as_keywords": map[string]any{
								"match_mapping_type": "string",
								"mapping":            map[string]any{"type": "keyword", "ignore_above": 256},
							},
						},
					},
					"properties": map[string]any{
						"host": map[string]any{
							"type": "text",
							"fields": map[string]any{
								"keyword": map[string]any{"type": "keyword", "normalizer": "lc", "ignore_above": 256},
								"short":   map[string]any{"type": "keyword", "ignore_above": 256},
								"plain":   map[string]any{"type": "keyword"},
								"vec":     map[string]any{"type": "dense_vector", "dims": 384},
							},
						},
						"audit_field": map[string]any{
							"type": "text",
							"fields": map[string]any{
								"raw": map[string]any{"type": "keyword", "index": false, "doc_values": false},
								"num": map[string]any{"type": "scaled_float", "scaling_factor": 100},
							},
						},
						"ts_nano": map[string]any{
							"type":   "date_nanos",
							"format": "strict_date_optional_time_nanos",
						},
					},
				},
			},
		}
		rightMap := map[string]any{
			"idx-r": map[string]any{
				"mappings": map[string]any{
					"date_detection":       false,
					"numeric_detection":    true,
					"dynamic_date_formats": []any{"epoch_millis"},
					"dynamic_templates": []any{
						map[string]any{
							"strings_as_keywords": map[string]any{
								"match_mapping_type": "string",
								"mapping":            map[string]any{"type": "keyword", "ignore_above": 8191},
							},
						},
						map[string]any{
							"metrics_float": map[string]any{
								"match":   "metric_*",
								"mapping": map[string]any{"type": "float"},
							},
						},
					},
					"properties": map[string]any{
						"host": map[string]any{
							"type": "text",
							"fields": map[string]any{
								"keyword": map[string]any{"type": "keyword", "normalizer": "lc", "ignore_above": 8191},
								"short":   map[string]any{"type": "keyword", "ignore_above": 8191},
								"plain":   map[string]any{"type": "keyword"},
								"vec":     map[string]any{"type": "dense_vector", "dims": 384},
							},
						},
						"audit_field": map[string]any{
							"type": "text",
							"fields": map[string]any{
								"raw": map[string]any{"type": "keyword"},
								"num": map[string]any{"type": "scaled_float", "scaling_factor": 1000},
							},
						},
						"ts_nano": map[string]any{
							"type":   "date_nanos",
							"format": "epoch_nanos",
						},
					},
				},
			},
		}

		// Multi-index left settings: payments-9 is older (creation_date=100, replicas=3),
		// payments-10 is newer (creation_date=200, replicas=1) despite "payments-10" < "payments-9" lexicographically.
		// Also includes default blocks.read_only_allow_delete="false" and volatile lifecycle.indexing_complete/origination_date.
		leftSet := map[string]any{
			"payments-9": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{
						"creation_date":      "100",
						"number_of_replicas": "3",
					},
				},
			},
			"payments-10": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{
						"creation_date":      "200",
						"number_of_replicas": "1",
						"blocks":             map[string]any{"read_only_allow_delete": "false"},
						"lifecycle": map[string]any{
							"name":              "payments-ilm",
							"indexing_complete": "true",
							"origination_date":  "1700000000000",
						},
					},
				},
			},
		}
		rightSet := map[string]any{
			"payments-prod": map[string]any{
				"settings": map[string]any{
					"index": map[string]any{
						"creation_date":      "300",
						"number_of_replicas": "1",
						"lifecycle": map[string]any{
							"name": "payments-ilm",
						},
					},
				},
			},
		}

		rep := CompareRaw(
			TargetSummary{Label: "left", Index: "payments-*"},
			TargetSummary{Label: "right", Index: "payments-prod"},
			leftMap, leftSet, rightMap, rightSet, Options{},
		)

		// Settings must have 0 diffs: payments-10 won by numeric creation_date, blocks=false and volatile lifecycle fields were stripped.
		if len(rep.SettingDiffs) != 0 {
			t.Fatalf("expected 0 setting diffs (newest creation_date + blocks=false + volatile ILM stripped), got %+v", rep.SettingDiffs)
		}

		byPath := make(map[string]FieldDiff, len(rep.MappingDiffs))
		for _, d := range rep.MappingDiffs {
			byPath[d.Path] = d
		}
		hostDiff, ok := byPath["host"]
		if !ok || hostDiff.Severity != SeverityWarning ||
			!strings.Contains(hostDiff.Detail, "keyword(normalizer=lc,ignore_above=256)") ||
			!strings.Contains(hostDiff.Detail, "keyword(normalizer=lc,ignore_above=8191)") ||
			!strings.Contains(hostDiff.Detail, "short:keyword(ignore_above=256)") ||
			!strings.Contains(hostDiff.Detail, "short:keyword(ignore_above=8191)") ||
			!strings.Contains(hostDiff.Detail, "vec:dense_vector[384]") ||
			!strings.Contains(hostDiff.Detail, "plain:keyword, ") {
			t.Fatalf("expected subfield ignore_above diff with clean plain subfield formatting, got %+v", hostDiff)
		}
		auditDiff, ok := byPath["audit_field"]
		if !ok || auditDiff.Severity != SeverityBreaking ||
			!strings.Contains(auditDiff.Detail, "raw:keyword(index=false,doc_values=false)") ||
			!strings.Contains(auditDiff.Detail, "num:scaled_float(scaling_factor=100)") {
			t.Fatalf("expected breaking subfield index/doc_values/scaling_factor diff, got %+v", auditDiff)
		}
		nanoDiff, ok := byPath["ts_nano"]
		if !ok || nanoDiff.Severity != SeverityWarning || strings.Contains(nanoDiff.Detail, "similarity") {
			t.Fatalf("expected date_nanos format change to be SeverityWarning without false similarity diff, got %+v", nanoDiff)
		}
		for _, rootPath := range []string{"_date_detection", "_numeric_detection", "_dynamic_date_formats", "_dynamic_template.strings_as_keywords", "_dynamic_template.metrics_float"} {
			if _, exists := byPath[rootPath]; !exists {
				t.Fatalf("expected root mapping diff on %s, got %+v", rootPath, rep.MappingDiffs)
			}
		}
	})
}
