package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/diff"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
	"github.com/GBerghoff/es9s/internal/render"
)

func runTestDiffCLIWithEnv(cfgPath string, envMap map[string]string, tty bool, args ...string) (stdout string, stderr string, code int) {
	var outBuf, errBuf bytes.Buffer
	rt := &cliRuntime{
		stdin:  strings.NewReader(""),
		stdout: &outBuf,
		stderr: &errBuf,
		env: func(k string) string {
			if envMap == nil {
				return ""
			}
			return envMap[k]
		},
		isTTY: func(any) bool { return tty },
	}

	cw := &countingWriter{w: rt.stdout}
	rt.out = cw
	defer func() { rt.out = nil }()

	root := newRootCmd(rt)
	hasDiff := false
	for _, sub := range root.Commands() {
		if sub.Name() == "diff" {
			hasDiff = true
			break
		}
	}
	if !hasDiff {
		root.AddCommand(newDiffCmd(rt))
	}

	fullArgs := append([]string{"--config", cfgPath}, args...)
	root.SetArgs(fullArgs)
	err := root.Execute()
	if err != nil {
		var ce *exitcode.CodedError
		if !errors.As(err, &ce) {
			err = exitcode.New(exitcode.BadRequest, err.Error(), nil)
		}
		if rt.useJSON() && cw.n == 0 && err.Error() != "" {
			_ = render.WriteJSON(cw, map[string]any{
				"error":     true,
				"exit_code": exitcode.CodeOf(err),
				"message":   redact.SanitizeInline(err.Error()),
			})
		}
		if msg := err.Error(); msg != "" {
			_, _ = fmt.Fprintln(&errBuf, redact.SanitizeInline(msg))
		}
	}
	return outBuf.String(), errBuf.String(), exitcode.CodeOf(err)
}

func newDiffClusterMock(t *testing.T, expectedAuth string, indices map[string][2]string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var seenAuthCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth := r.Header.Get("Authorization")
		if gotAuth != "" {
			seenAuthCount.Add(1)
		}
		if expectedAuth != "" && gotAuth != expectedAuth {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"missing or wrong auth"}}`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		for idx, payloads := range indices {
			switch trimmed {
			case idx + "/_mapping":
				_, _ = w.Write([]byte(payloads[0]))
				return
			case idx + "/_settings":
				_, _ = w.Write([]byte(payloads[1]))
				return
			}
		}

		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index"}}`))
	}))
	return srv, &seenAuthCount
}

func newPaymentsDiffServer(t *testing.T) *httptest.Server {
	t.Helper()
	v1Mapping := `{"payments-v1":{"mappings":{"properties":{
		"status":{"type":"integer"},
		"error_msg":{"type":"text","fields":{"keyword":{"type":"keyword"}}},
		"legacy_id":{"type":"long"},
		"embedding":{"type":"dense_vector","dims":64}
	}}}}`
	v1Settings := `{"payments-v1":{"settings":{"index":{
		"uuid":"uuid-v1-aaaa",
		"creation_date":"1700000001111",
		"provided_name":"payments-v1",
		"version":{"created":"8160099","upgraded":"8170099"},
		"history":{"uuid":"hist-1"},
		"routing":{"allocation":{"initial_recovery":{"_id":"n1"}}},
		"number_of_shards":"2",
		"number_of_replicas":"1",
		"refresh_interval":"1s"
	}}}}`

	v1CloneMapping := `{"payments-v1-clone":{"mappings":{"properties":{
		"status":{"type":"integer"},
		"error_msg":{"type":"text","fields":{"keyword":{"type":"keyword"}}},
		"legacy_id":{"type":"long"},
		"embedding":{"type":"dense_vector","dims":64}
	}}}}`
	v1CloneSettings := `{"payments-v1-clone":{"settings":{"index":{
		"uuid":"uuid-clone-zzzz",
		"creation_date":"1755555559999",
		"provided_name":"payments-v1-clone",
		"version":{"created":"8170099"},
		"history":{"uuid":"hist-clone"},
		"resize":{"source":{"name":"payments-v1"}},
		"number_of_shards":"2",
		"number_of_replicas":"1",
		"refresh_interval":"1s"
	}}}}`

	v2Mapping := `{"payments-v2":{"mappings":{"properties":{
		"status":{"type":"keyword"},
		"error_msg":{"type":"text"},
		"trace_id":{"type":"keyword"},
		"embedding":{"type":"dense_vector","dims":768}
	}}}}`
	v2Settings := `{"payments-v2":{"settings":{"index":{
		"uuid":"uuid-v2-bbbb",
		"creation_date":"1722222223333",
		"provided_name":"payments-v2",
		"version":{"created":"8170099"},
		"number_of_shards":"1",
		"number_of_replicas":"1",
		"refresh_interval":"30s"
	}}}}`

	srv, _ := newDiffClusterMock(t, "", map[string][2]string{
		"payments-v1":       {v1Mapping, v1Settings},
		"payments-v1-clone": {v1CloneMapping, v1CloneSettings},
		"payments-v2":       {v2Mapping, v2Settings},
	})
	return srv
}

func TestCLIDiffIdenticalAndOutputModes(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "missing.yaml")
	srv := newPaymentsDiffServer(t)
	defer srv.Close()

	// Identical indices ignore volatile settings and exit 0.
	out, errOut, code := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v1-clone", "--url", srv.URL,
	)
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("expected exit 0 and empty stderr, got code=%d stderr=%q out=%s", code, errOut, out)
	}
	var idRep diff.Report
	if err := json.Unmarshal([]byte(out), &idRep); err != nil {
		t.Fatalf("invalid JSON report: %v\n%s", err, out)
	}
	if !idRep.Identical || idRep.ExitCode != 0 || len(idRep.MappingDiffs) != 0 || len(idRep.SettingDiffs) != 0 {
		t.Fatalf("expected identical report with 0 diffs, got %+v", idRep)
	}
	if !strings.Contains(out, `"mapping_diffs": []`) || !strings.Contains(out, `"setting_diffs": []`) {
		t.Fatalf("expected empty JSON arrays [] instead of null:\n%s", out)
	}

	// --json on drifted indices exits 1.
	jsonOut, errOut, code := runTestDiffCLIWithEnv(cfgPath, nil, true,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--json",
	)
	if code != exitcode.Warning || errOut != "" {
		t.Fatalf("expected exit 1 and empty stderr, got code=%d stderr=%q", code, errOut)
	}
	var rep diff.Report
	if err := json.Unmarshal([]byte(jsonOut), &rep); err != nil {
		t.Fatalf("invalid JSON report on exit 1: %v\n%s", err, jsonOut)
	}
	if rep.Identical || rep.ExitCode != exitcode.Warning {
		t.Fatalf("expected identical=false exit_code=1, got %+v", rep)
	}
	if rep.Summary.Breaking != 2 || rep.Summary.Warning != 4 || rep.Summary.Info != 1 {
		t.Fatalf("unexpected summary counts: %+v", rep.Summary)
	}
	for _, sd := range rep.SettingDiffs {
		if strings.Contains(sd.Key, "uuid") || strings.Contains(sd.Key, "creation_date") {
			t.Fatalf("volatile key leaked into SettingDiffs: %+v", sd)
		}
	}

	// --short
	shortOut, shortErr, shortCode := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--short", "--no-color",
	)
	if shortCode != exitcode.Warning || shortErr != "" {
		t.Fatalf("expected exit 1 on --short, got code=%d stderr=%q", shortCode, shortErr)
	}
	if !strings.Contains(shortOut, "diff: payments-v1 -> payments-v2") ||
		!strings.Contains(shortOut, "status: DRIFT (breaking=2 warn=4 info=1)") ||
		!strings.Contains(shortOut, "! status: integer -> keyword [BREAKING]") {
		t.Fatalf("unexpected --short output:\n%s", shortOut)
	}

	// --text
	textOut, textErr, textCode := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--text", "--no-color",
	)
	if textCode != exitcode.Warning || textErr != "" {
		t.Fatalf("expected exit 1 on --text, got code=%d stderr=%q", textCode, textErr)
	}
	for _, want := range []string{
		"MAPPING DRIFT",
		"! status: integer -> keyword [BREAKING]",
		"! embedding: dense_vector[64] -> dense_vector[768] [BREAKING]",
		"~ error_msg: subfields [keyword] -> [] [WARN]",
		"- legacy_id (long) [REMOVED]",
		"+ trace_id (keyword) [ADDED]",
		"SETTINGS DRIFT",
		"~ index.number_of_shards: 2 -> 1",
		"~ index.refresh_interval: 1s -> 30s",
	} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("--text output missing %q:\n%s", want, textOut)
		}
	}
}

func TestCLIDiffExitZeroAndSectionFlags(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "missing.yaml")
	srv := newPaymentsDiffServer(t)
	defer srv.Close()

	// --exit-zero exits 0 even when differences exist.
	out, errOut, code := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--exit-zero", "--json",
	)
	if code != exitcode.OK || errOut != "" {
		t.Fatalf("expected exit 0 with --exit-zero, got code=%d stderr=%q", code, errOut)
	}
	var rep diff.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if rep.Identical || rep.ExitCode != exitcode.OK || len(rep.MappingDiffs) == 0 {
		t.Fatalf("expected Identical=false, ExitCode=0, and populated diffs: %+v", rep)
	}

	// --mappings-only
	mOut, _, mCode := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--mappings-only", "--json",
	)
	if mCode != exitcode.Warning {
		t.Fatalf("expected exit 1 for --mappings-only, got %d", mCode)
	}
	var mRep diff.Report
	if err := json.Unmarshal([]byte(mOut), &mRep); err != nil {
		t.Fatal(err)
	}
	if len(mRep.MappingDiffs) == 0 || len(mRep.SettingDiffs) != 0 {
		t.Fatalf("expected only mapping diffs, got mappings=%d settings=%d", len(mRep.MappingDiffs), len(mRep.SettingDiffs))
	}

	// --settings-only
	sOut, _, sCode := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--settings-only", "--json",
	)
	if sCode != exitcode.Warning {
		t.Fatalf("expected exit 1 for --settings-only, got %d", sCode)
	}
	var sRep diff.Report
	if err := json.Unmarshal([]byte(sOut), &sRep); err != nil {
		t.Fatal(err)
	}
	if len(sRep.MappingDiffs) != 0 || len(sRep.SettingDiffs) == 0 {
		t.Fatalf("expected only setting diffs, got mappings=%d settings=%d", len(sRep.MappingDiffs), len(sRep.SettingDiffs))
	}

	// Mutually exclusive --mappings-only --settings-only
	_, bothErr, bothCode := runTestDiffCLIWithEnv(cfgPath, nil, false,
		"diff", "payments-v1", "payments-v2", "--url", srv.URL, "--mappings-only", "--settings-only",
	)
	if bothCode != exitcode.BadRequest || !strings.Contains(bothErr, "cannot be combined") {
		t.Fatalf("expected exit 5 BadRequest when combining --mappings-only and --settings-only, got code=%d err=%q", bothCode, bothErr)
	}
}

func TestCLIDiffCrossProfileAndZeroCredentialLeak(t *testing.T) {
	stagingSrv, _ := newDiffClusterMock(t, "Bearer staging-token", map[string][2]string{
		"payments": {
			`{"payments-0001":{"mappings":{"properties":{"status":{"type":"integer"}}}}}`,
			`{"payments-0001":{"settings":{"index":{"uuid":"u-stg","number_of_shards":"1"}}}}`,
		},
	})
	defer stagingSrv.Close()

	prodSrv, _ := newDiffClusterMock(t, "Bearer prod-token", map[string][2]string{
		"payments": {
			`{"payments-0009":{"mappings":{"properties":{"status":{"type":"keyword"}}}}}`,
			`{"payments-0009":{"settings":{"index":{"uuid":"u-prd","number_of_shards":"1"}}}}`,
		},
	})
	defer prodSrv.Close()

	unauthSrv, unauthSeenAuth := newDiffClusterMock(t, "", map[string][2]string{
		"payments": {
			`{"payments-local":{"mappings":{"properties":{"status":{"type":"keyword"}}}}}`,
			`{"payments-local":{"settings":{"index":{"uuid":"u-loc","number_of_shards":"1"}}}}`,
		},
	})
	defer unauthSrv.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfgFile := &config.File{
		ActiveProfile: "prod",
		Profiles: map[string]config.Profile{
			"staging": {
				URL:    stagingSrv.URL,
				Bearer: "staging-token",
			},
			"prod": {
				URL:    prodSrv.URL,
				Bearer: "prod-token",
			},
		},
	}
	if err := config.Save(cfgPath, cfgFile); err != nil {
		t.Fatal(err)
	}

	t.Run("cross-profile shorthand staging:payments prod:payments across two clusters", func(t *testing.T) {
		shortOut, errOut, code := runTestDiffCLIWithEnv(cfgPath, nil, false,
			"diff", "staging:payments", "prod:payments", "--short", "--no-color",
		)
		if code != exitcode.Warning || errOut != "" {
			t.Fatalf("expected exit 1 with empty stderr, got code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(shortOut, "diff: staging:payments -> prod:payments") ||
			!strings.Contains(shortOut, "status: DRIFT (breaking=1 warn=0 info=0)") ||
			!strings.Contains(shortOut, "! status: integer -> keyword [BREAKING]") {
			t.Fatalf("unexpected cross-profile --short output:\n%s", shortOut)
		}
	})

	t.Run("explicit --left-profile and --right-profile flags", func(t *testing.T) {
		out, errOut, code := runTestDiffCLIWithEnv(cfgPath, nil, false,
			"diff", "payments", "payments", "--left-profile", "staging", "--right-profile", "prod", "--json",
		)
		if code != exitcode.Warning || errOut != "" {
			t.Fatalf("expected exit 1, got code=%d stderr=%q", code, errOut)
		}
		var rep diff.Report
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatal(err)
		}
		if rep.Left.Profile != "staging" || rep.Right.Profile != "prod" || rep.Summary.Breaking != 1 {
			t.Fatalf("unexpected report: %+v", rep)
		}
	})

	t.Run("zero-credential-leak on --right-url when active_profile, -P prod, or ES9S_PROFILE=prod has bearer token", func(t *testing.T) {
		out, errOut, code := runTestDiffCLIWithEnv(cfgPath, map[string]string{"ES9S_PROFILE": "prod"}, false,
			"-P", "prod", "diff", "payments", "payments", "--right-url", unauthSrv.URL, "--json",
		)
		if code != exitcode.OK || errOut != "" {
			t.Fatalf("expected identical exit 0, got code=%d stderr=%q out=%s", code, errOut, out)
		}
		if unauthSeenAuth.Load() != 0 {
			t.Fatalf("CRITICAL: Authorization header was leaked %d time(s) to --right-url server!", unauthSeenAuth.Load())
		}
	})
}
