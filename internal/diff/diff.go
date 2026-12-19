// Package diff compares index schemas (mappings) and effective settings across
// indices, aliases, profiles, or clusters.
package diff

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/GBerghoff/es9s/internal/client"
	"github.com/GBerghoff/es9s/internal/config"
	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

// Severity classifies the operational impact of a schema or setting difference.
type Severity string

const (
	SeverityBreaking Severity = "breaking"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// MappingChangeKind categorizes a flattened field mapping difference.
type MappingChangeKind string

const (
	MappingTypeMismatch MappingChangeKind = "type_mismatch"
	MappingMetaChanged  MappingChangeKind = "meta_changed"
	MappingRemoved      MappingChangeKind = "removed"
	MappingAdded        MappingChangeKind = "added"
)

// SettingChangeKind categorizes an index setting difference.
type SettingChangeKind string

const (
	SettingChanged   SettingChangeKind = "changed"
	SettingOnlyLeft  SettingChangeKind = "only_left"
	SettingOnlyRight SettingChangeKind = "only_right"
)

// Options controls section filtering and exit-code behavior for Compare.
type Options struct {
	MappingsOnly bool
	SettingsOnly bool
	ExitZero     bool
}

// Validate checks for mutually exclusive comparison options.
func (o Options) Validate() error {
	if o.MappingsOnly && o.SettingsOnly {
		return exitcode.New(exitcode.BadRequest, "--mappings-only and --settings-only cannot be combined", nil)
	}
	return nil
}

// Target describes one live cluster endpoint and index/alias pattern to fetch.
type Target struct {
	Client             *client.Client
	Label              string
	Profile            string
	Index              string
	UnmatchedCCSPrefix string
}

// TargetSummary identifies one side of a comparison in a Report.
type TargetSummary struct {
	Label      string `json:"label"`
	Profile    string `json:"profile,omitempty"`
	Index      string `json:"index"`
	FieldCount int    `json:"field_count"`
}

// DiffSummary aggregates counts by severity and section.
type DiffSummary struct {
	Breaking       int `json:"breaking"`
	Warning        int `json:"warning"`
	Info           int `json:"info"`
	MappingChanges int `json:"mapping_changes"`
	SettingChanges int `json:"setting_changes"`
}

// FieldDiff describes a single field mapping drift between left and right.
type FieldDiff struct {
	Path           string            `json:"path"`
	Kind           MappingChangeKind `json:"kind"`
	Severity       Severity          `json:"severity"`
	LeftType       string            `json:"left_type,omitempty"`
	RightType      string            `json:"right_type,omitempty"`
	LeftSubfields  []string          `json:"left_subfields,omitempty"`
	RightSubfields []string          `json:"right_subfields,omitempty"`
	LeftMeta       string            `json:"left_meta,omitempty"`
	RightMeta      string            `json:"right_meta,omitempty"`
	LeftNested     string            `json:"left_nested_parent,omitempty"`
	RightNested    string            `json:"right_nested_parent,omitempty"`
	Detail         string            `json:"detail,omitempty"`
}

// SettingDiff describes a single effective setting drift between left and right.
type SettingDiff struct {
	Key        string            `json:"key"`
	Kind       SettingChangeKind `json:"kind"`
	Severity   Severity          `json:"severity"`
	LeftValue  string            `json:"left_value,omitempty"`
	RightValue string            `json:"right_value,omitempty"`
}

// Report is the structured diff output across mappings and settings.
type Report struct {
	Left              TargetSummary `json:"left"`
	Right             TargetSummary `json:"right"`
	Identical         bool          `json:"identical"`
	ExitCode          int           `json:"exit_code"`
	Summary           DiffSummary   `json:"summary"`
	MappingDiffs      []FieldDiff   `json:"mapping_diffs"`
	SettingDiffs      []SettingDiff `json:"setting_diffs"`
	UnchangedFields   []string      `json:"unchanged_fields,omitempty"`
	UnchangedSettings []string      `json:"unchanged_settings,omitempty"`
	UnchangedRoot     string        `json:"unchanged_root,omitempty"`
	Warnings          []string      `json:"warnings,omitempty"`
}

// FieldMapping represents one flattened field extracted from a raw _mapping response.
type FieldMapping struct {
	Path           string   `json:"path"`
	Type           string   `json:"type"`
	Subfields      []string `json:"subfields,omitempty"`
	NestedParent   string   `json:"-"`
	Meta           string   `json:"meta,omitempty"`
	Analyzer       string   `json:"-"`
	SearchAnalyzer string   `json:"-"`
	Normalizer     string   `json:"-"`
	Similarity     string   `json:"-"`
}

// SideInput carries CLI target arguments and side-specific flags for resolution.
type SideInput struct {
	SideName    string
	RawTarget   string
	ProfileFlag string
	URLFlag     string
	CCS         bool
}

// ResolvedSide bundles a side's resolved connection settings and parsed index target.
type ResolvedSide struct {
	Config             config.Resolved
	Profile            string
	Index              string
	Label              string
	UnmatchedCCSPrefix string
}

// ResolveSides independently resolves left and right connection settings and target labels
// while enforcing zero-credential-leak isolation across distinct origins.
func ResolveSides(
	file *config.File,
	env func(string) string,
	globalOv config.Overrides,
	leftIn, rightIn SideInput,
) (ResolvedSide, ResolvedSide, error) {
	if env == nil {
		env = func(string) string { return "" }
	}
	effectiveOv, err := preparePairOverrides(file, env, globalOv, leftIn, rightIn)
	if err != nil {
		return ResolvedSide{}, ResolvedSide{}, err
	}
	leftSide, err := ResolveSide(file, env, effectiveOv, leftIn)
	if err != nil {
		return ResolvedSide{}, ResolvedSide{}, err
	}
	rightSide, err := ResolveSide(file, env, effectiveOv, rightIn)
	if err != nil {
		return ResolvedSide{}, ResolvedSide{}, err
	}
	leftSide.Label, rightSide.Label = formatPairLabels(leftSide, rightSide)
	return leftSide, rightSide, nil
}

func hasExplicitCLICredentials(ov config.Overrides) bool {
	return ov.UserSet || ov.PasswordSet || ov.APIKeySet || ov.BearerSet || ov.AWSSigV4Set
}

func preparePairOverrides(
	file *config.File,
	env func(string) string,
	globalOv config.Overrides,
	leftIn, rightIn SideInput,
) (config.Overrides, error) {
	leftProf, _, _, err := parseTargetSpec(file, firstNonEmptyStr(leftIn.SideName, "target"), leftIn.RawTarget, leftIn.ProfileFlag, leftIn.CCS)
	if err != nil {
		return config.Overrides{}, err
	}
	rightProf, _, _, err := parseTargetSpec(file, firstNonEmptyStr(rightIn.SideName, "target"), rightIn.RawTarget, rightIn.ProfileFlag, rightIn.CCS)
	if err != nil {
		return config.Overrides{}, err
	}

	leftURL := strings.TrimSpace(leftIn.URLFlag)
	rightURL := strings.TrimSpace(rightIn.URLFlag)
	if leftURL == "" || rightURL == "" {
		return globalOv, nil
	}
	if _, hasExplicit := explicitGlobalOrigin(env, globalOv); hasExplicit {
		return globalOv, nil
	}

	leftOrig, hasLeftOrig := parseOriginURL(leftURL)
	rightOrig, hasRightOrig := parseOriginURL(rightURL)
	if !hasLeftOrig || !hasRightOrig {
		return globalOv, nil
	}

	if strings.EqualFold(leftOrig, rightOrig) {
		explicitProf := firstNonEmptyStr(globalOv.Profile, env("ES9S_PROFILE"))
		if explicitProf != "" && !hasExplicitCLICredentials(globalOv) {
			if profOrig, ok := lookupProfileOrigin(file, explicitProf); !ok || !strings.EqualFold(profOrig, leftOrig) {
				return globalOv, nil
			}
		}
		ov := globalOv
		ov.URL = leftOrig
		return ov, nil
	}

	if leftProf == "" && rightProf == "" && hasExplicitCLICredentials(globalOv) {
		return config.Overrides{}, exitcode.New(
			exitcode.BadRequest,
			"ambiguous CLI credentials with cross-origin --left-url and --right-url: use saved profiles ('es9s profile add') or pass --url matching the authenticated side",
			nil,
		)
	}
	return globalOv, nil
}

// ResolveSide resolves one comparison side (left or right) via config.Resolve.
func ResolveSide(
	file *config.File,
	env func(string) string,
	globalOv config.Overrides,
	in SideInput,
) (ResolvedSide, error) {
	if env == nil {
		env = func(string) string { return "" }
	}
	sideName := in.SideName
	if sideName == "" {
		sideName = "target"
	}

	sideProf, indexTarget, unmatchedCCS, err := parseTargetSpec(file, sideName, in.RawTarget, in.ProfileFlag, in.CCS)
	if err != nil {
		return ResolvedSide{}, err
	}
	sideURL := strings.TrimSpace(in.URLFlag)

	ov, sideEnv := isolateSideOverrides(file, env, globalOv, sideProf, sideURL)
	resolved, err := config.Resolve(file, sideEnv, ov)
	if err != nil {
		return ResolvedSide{}, err
	}

	return ResolvedSide{
		Config:             resolved,
		Profile:            resolved.ProfileName,
		Index:              indexTarget,
		Label:              defaultSingleLabel(resolved.ProfileName, indexTarget),
		UnmatchedCCSPrefix: unmatchedCCS,
	}, nil
}

func parseTargetSpec(
	file *config.File,
	sideName, rawTarget, profileFlag string,
	ccs bool,
) (profile string, index string, unmatchedCCS string, err error) {
	raw := strings.TrimSpace(rawTarget)
	if raw == "" {
		return "", "", "", exitcode.New(exitcode.BadRequest, fmt.Sprintf("%s index or target is required", sideName), nil)
	}
	sideProf := strings.TrimSpace(profileFlag)

	prefix, rest, hasColon := strings.Cut(raw, ":")
	if !hasColon {
		return sideProf, raw, "", nil
	}

	prefix = strings.TrimSpace(prefix)
	rest = strings.TrimSpace(rest)
	if prefix == "" || rest == "" {
		return "", "", "", exitcode.New(
			exitcode.BadRequest,
			fmt.Sprintf("invalid %s target %q: expected '<profile>:<index>' or '<index>'", sideName, redact.SanitizeInline(raw)),
			nil,
		)
	}

	if ccs {
		return sideProf, prefix + ":" + rest, "", nil
	}

	var isSavedProfile bool
	if file != nil {
		_, isSavedProfile = file.Profiles[prefix]
	}
	if isSavedProfile {
		if sideProf != "" && sideProf != prefix {
			return "", "", "", exitcode.New(
				exitcode.BadRequest,
				fmt.Sprintf("conflicting %s profile: --%s-profile=%q cannot be combined with inline %q (pass --ccs for Cross-Cluster Search)", sideName, sideName, sideProf, redact.SanitizeInline(raw)),
				nil,
			)
		}
		return prefix, rest, "", nil
	}

	return sideProf, prefix + ":" + rest, prefix, nil
}

func isolateSideOverrides(
	file *config.File,
	env func(string) string,
	globalOv config.Overrides,
	sideProf, sideURL string,
) (config.Overrides, func(string) string) {
	if sideProf == "" && sideURL == "" {
		return globalOv, env
	}

	ov := globalOv
	sideEnv := env

	if sideProf != "" && sideURL == "" {
		ov.Profile = sideProf
		ov.URL = ""
		ov.CloudID = ""
		profOrig, hasProfOrig := lookupProfileOrigin(file, sideProf)
		keepEnvKeys := lookupProfileSecretEnvKeys(file, sideProf)
		explicitOrig, hasExplicitOrig := explicitGlobalOrigin(env, globalOv)
		if !hasExplicitOrig || !hasProfOrig || !strings.EqualFold(explicitOrig, profOrig) {
			clearOverridesAuth(&ov)
			sideEnv = maskCrossOriginEnv(env, true, keepEnvKeys)
		} else {
			sideEnv = maskCrossOriginEnv(env, false, keepEnvKeys)
		}
		return ov, sideEnv
	}

	if sideProf == "" && sideURL != "" {
		ov.URL = sideURL
		ov.CloudID = ""
		sideOrig, hasSideOrig := parseOriginURL(sideURL)
		globOrig, hasGlobOrig := globalTargetOrigin(file, env, globalOv)

		inheritedProf := firstNonEmptyStr(globalOv.Profile, env("ES9S_PROFILE"))
		if inheritedProf != "" {
			profOrig, hasProfOrig := lookupProfileOrigin(file, inheritedProf)
			if !hasSideOrig || !hasProfOrig || !strings.EqualFold(sideOrig, profOrig) {
				ov.Profile = ""
				sideEnv = withoutProfileEnv(sideEnv)
			}
		}
		if hasGlobOrig && (!hasSideOrig || !strings.EqualFold(sideOrig, globOrig)) {
			clearOverridesAuth(&ov)
			sideEnv = maskCrossOriginEnv(sideEnv, true, nil)
		}
		return ov, sideEnv
	}

	// Both sideProf != "" and sideURL != "" (explicit profile + URL override on the same side, e.g. port-forward).
	ov.Profile = sideProf
	ov.URL = sideURL
	ov.CloudID = ""
	keepEnvKeys := lookupProfileSecretEnvKeys(file, sideProf)
	sideOrig, hasSideOrig := parseOriginURL(sideURL)
	explicitOrig, hasExplicitOrig := explicitGlobalOrigin(env, globalOv)
	if !hasExplicitOrig || !hasSideOrig || !strings.EqualFold(sideOrig, explicitOrig) {
		clearOverridesAuth(&ov)
		sideEnv = maskCrossOriginEnv(env, true, keepEnvKeys)
	} else {
		sideEnv = maskCrossOriginEnv(env, false, keepEnvKeys)
	}
	return ov, sideEnv
}

func lookupProfileSecretEnvKeys(file *config.File, profName string) map[string]bool {
	if file == nil || profName == "" {
		return nil
	}
	p, ok := file.Profiles[profName]
	if !ok {
		return nil
	}
	return profileSecretEnvKeys(p)
}

func profileSecretEnvKeys(p config.Profile) map[string]bool {
	out := make(map[string]bool, 3)
	for _, k := range []string{p.PasswordEnv, p.APIKeyEnv, p.BearerEnv} {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

func withoutProfileEnv(env func(string) string) func(string) string {
	return func(k string) string {
		if k == "ES9S_PROFILE" {
			return ""
		}
		return env(k)
	}
}

func maskCrossOriginEnv(env func(string) string, scrubAuth bool, keep map[string]bool) func(string) string {
	return func(k string) string {
		if keep[k] {
			return env(k)
		}
		switch k {
		case "ES9S_PROFILE",
			"ES9S_URL", "ES_URL", "ELASTICSEARCH_URL", "OPENSEARCH_URL",
			"ES9S_CLOUD_ID", "ELASTIC_CLOUD_ID":
			return ""
		}
		if scrubAuth {
			switch k {
			case "ES9S_USER", "ES_USER", "ELASTICSEARCH_USER", "OPENSEARCH_USER",
				"ES9S_PASSWORD", "ES_PASSWORD", "ELASTICSEARCH_PASSWORD", "OPENSEARCH_PASSWORD",
				"ES9S_API_KEY", "ES_API_KEY", "ELASTICSEARCH_API_KEY", "OPENSEARCH_API_KEY",
				"ES9S_BEARER_TOKEN", "ES_BEARER_TOKEN", "ELASTICSEARCH_BEARER_TOKEN", "OPENSEARCH_BEARER_TOKEN",
				"ES9S_AWS_SIGV4",
				"ES9S_AWS_PROFILE", "AWS_PROFILE",
				"ES9S_AWS_REGION", "ES9S_AWS_SERVICE",
				"ES9S_CERT", "ES9S_KEY",
				"ES9S_CACERT", "ES_CACERT", "ELASTICSEARCH_CACERT", "OPENSEARCH_CACERT",
				"ES9S_INSECURE", "ES_INSECURE", "ELASTICSEARCH_INSECURE", "OPENSEARCH_INSECURE":
				return ""
			}
		}
		return env(k)
	}
}

func clearOverridesAuth(ov *config.Overrides) {
	ov.User = ""
	ov.UserSet = false
	ov.Password = ""
	ov.PasswordSet = false
	ov.APIKey = ""
	ov.APIKeySet = false
	ov.Bearer = ""
	ov.BearerSet = false
	ov.AWSSigV4 = false
	ov.AWSSigV4Set = false
	ov.AWSProfile = ""
	ov.Cert = ""
	ov.Key = ""
	ov.Insecure = false
	ov.InsecureSet = false
	ov.Headers = nil
}

func explicitGlobalOrigin(env func(string) string, ov config.Overrides) (string, bool) {
	if strings.TrimSpace(ov.URL) != "" {
		if orig, ok := parseOriginURL(ov.URL); ok {
			return orig, true
		}
		return "", true
	}
	if strings.TrimSpace(ov.CloudID) != "" {
		if parsed, err := config.ParseCloudID(ov.CloudID); err == nil {
			if orig, ok := parseOriginURL(parsed); ok {
				return orig, true
			}
		}
		return "", true
	}
	if envURL := firstNonEmptyStr(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); envURL != "" {
		if orig, ok := parseOriginURL(envURL); ok {
			return orig, true
		}
		return "", true
	}
	if envCID := firstNonEmptyStr(env("ES9S_CLOUD_ID"), env("ELASTIC_CLOUD_ID")); envCID != "" {
		if parsed, err := config.ParseCloudID(envCID); err == nil {
			if orig, ok := parseOriginURL(parsed); ok {
				return orig, true
			}
		}
		return "", true
	}
	return "", false
}

func globalTargetOrigin(file *config.File, env func(string) string, ov config.Overrides) (string, bool) {
	if orig, hasExplicit := explicitGlobalOrigin(env, ov); hasExplicit {
		return orig, true
	}
	profName := firstNonEmptyStr(ov.Profile, env("ES9S_PROFILE"))
	if profName == "" && file != nil {
		profName = strings.TrimSpace(file.ActiveProfile)
	}
	if profName != "" {
		if orig, ok := lookupProfileOrigin(file, profName); ok {
			return orig, true
		}
		return "", true
	}
	return parseOriginURL(config.DefaultURL)
}

func lookupProfileOrigin(file *config.File, profName string) (string, bool) {
	if file == nil || profName == "" {
		return "", false
	}
	prof, ok := file.Profiles[profName]
	if !ok {
		return "", false
	}
	if strings.TrimSpace(prof.URL) != "" {
		return parseOriginURL(prof.URL)
	}
	if strings.TrimSpace(prof.CloudID) != "" {
		if parsed, err := config.ParseCloudID(prof.CloudID); err == nil {
			return parseOriginURL(parsed)
		}
	}
	return "", false
}

func parseOriginURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
}

func defaultSingleLabel(profile, index string) string {
	if profile != "" {
		return profile + ":" + index
	}
	return index
}

func formatPairLabels(left, right ResolvedSide) (string, string) {
	sameURL := strings.EqualFold(strings.TrimRight(left.Config.URL, "/"), strings.TrimRight(right.Config.URL, "/"))
	formatOne := func(s ResolvedSide) string {
		if s.Profile != "" {
			return s.Profile + ":" + s.Index
		}
		if sameURL {
			return s.Index
		}
		if host := compactEndpointHost(s.Config.URL); host != "" {
			return host + "/" + s.Index
		}
		return s.Index
	}
	return formatOne(left), formatOne(right)
}

func compactEndpointHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(redact.URL(rawURL)))
	if err != nil || u.Host == "" {
		return ""
	}
	cleanPath := strings.Trim(u.Path, "/")
	if cleanPath != "" {
		return u.Host + "/" + cleanPath
	}
	return u.Host
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// Compare fetches mappings and/or settings for left and right concurrently (up to 4 HTTP requests)
// and computes a semantic schema and settings diff Report.
func Compare(ctx context.Context, left, right Target, opts Options) (*Report, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if left.Client == nil || right.Client == nil {
		return nil, errors.New("diff target client is nil")
	}
	if strings.TrimSpace(left.Index) == "" || strings.TrimSpace(right.Index) == "" {
		return nil, exitcode.New(exitcode.BadRequest, "both left and right index targets are required", nil)
	}

	needMappings := !opts.SettingsOnly
	needSettings := !opts.MappingsOnly

	var (
		leftMappings  map[string]any
		leftMapErr    error
		leftSettings  map[string]any
		leftSetErr    error
		rightMappings map[string]any
		rightMapErr   error
		rightSettings map[string]any
		rightSetErr   error
		wg            sync.WaitGroup
	)

	if needMappings {
		wg.Add(2)
		go func() {
			defer wg.Done()
			leftMappings, leftMapErr = left.Client.IndexMappings(ctx, left.Index)
		}()
		go func() {
			defer wg.Done()
			rightMappings, rightMapErr = right.Client.IndexMappings(ctx, right.Index)
		}()
	}
	if needSettings {
		wg.Add(2)
		go func() {
			defer wg.Done()
			leftSettings, leftSetErr = left.Client.IndexSettings(ctx, left.Index)
		}()
		go func() {
			defer wg.Done()
			rightSettings, rightSetErr = right.Client.IndexSettings(ctx, right.Index)
		}()
	}
	wg.Wait()

	if leftMapErr != nil {
		return nil, wrapCCSHintError(left, leftMapErr)
	}
	if rightMapErr != nil {
		return nil, wrapCCSHintError(right, rightMapErr)
	}
	if leftSetErr != nil {
		return nil, wrapCCSHintError(left, leftSetErr)
	}
	if rightSetErr != nil {
		return nil, wrapCCSHintError(right, rightSetErr)
	}

	leftLabel := left.Label
	if leftLabel == "" {
		leftLabel = defaultSingleLabel(left.Profile, left.Index)
	}
	rightLabel := right.Label
	if rightLabel == "" {
		rightLabel = defaultSingleLabel(right.Profile, right.Index)
	}
	if len(leftMappings) == 0 && len(leftSettings) == 0 {
		return nil, noIndicesMatchedErr(left.Index, leftLabel)
	}
	if len(rightMappings) == 0 && len(rightSettings) == 0 {
		return nil, noIndicesMatchedErr(right.Index, rightLabel)
	}

	leftSummary := TargetSummary{Label: leftLabel, Profile: left.Profile, Index: left.Index}
	rightSummary := TargetSummary{Label: rightLabel, Profile: right.Profile, Index: right.Index}
	return CompareRaw(leftSummary, rightSummary, leftMappings, leftSettings, rightMappings, rightSettings, opts), nil
}

func noIndicesMatchedErr(indexTarget, label string) error {
	cleanIdx := redact.SanitizeInline(strings.TrimSpace(indexTarget))
	cleanLabel := redact.SanitizeInline(strings.TrimSpace(label))
	if cleanLabel != "" && cleanLabel != cleanIdx {
		return exitcode.New(exitcode.BadRequest, fmt.Sprintf("no indices matched %q (%s)", cleanIdx, cleanLabel), nil)
	}
	return exitcode.New(exitcode.BadRequest, fmt.Sprintf("no indices matched %q", cleanIdx), nil)
}

func wrapCCSHintError(t Target, err error) error {
	if err == nil || t.UnmatchedCCSPrefix == "" {
		return err
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.Contains(msg, "(HTTP 404)") || strings.Contains(lower, "no_such_remote_cluster") || strings.Contains(lower, "no such remote cluster") || strings.Contains(lower, "index_not_found") {
		safePref := redact.SanitizeInline(t.UnmatchedCCSPrefix)
		safeIdx := redact.SanitizeInline(t.Index)
		hint := fmt.Sprintf(" (hint: %q is not a saved profile in config, so %q was queried as a Cross-Cluster Search target; check 'es9s profile list' or verify remote cluster %q)", safePref, safeIdx, safePref)
		return exitcode.New(exitcode.CodeOf(err), msg+hint, nil)
	}
	return err
}

// CompareRaw builds a diff Report from pre-fetched raw _mapping and _settings JSON maps.
func CompareRaw(
	leftSummary, rightSummary TargetSummary,
	leftRawMappings, leftRawSettings map[string]any,
	rightRawMappings, rightRawSettings map[string]any,
	opts Options,
) *Report {
	needMappings := !opts.SettingsOnly
	needSettings := !opts.MappingsOnly

	rep := &Report{
		Left:         leftSummary,
		Right:        rightSummary,
		MappingDiffs: []FieldDiff{},
		SettingDiffs: []SettingDiff{},
	}

	if needMappings {
		if len(leftRawMappings) == 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("left target %q matched 0 indices in _mapping response", leftSummary.Label))
		}
		if len(rightRawMappings) == 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("right target %q matched 0 indices in _mapping response", rightSummary.Label))
		}
		leftFlat := FlattenMappings(leftRawMappings)
		rightFlat := FlattenMappings(rightRawMappings)
		rep.Left.FieldCount = len(leftFlat)
		rep.Right.FieldCount = len(rightFlat)
		rep.Warnings = append(rep.Warnings, collectMappingConflictWarnings("left", leftFlat)...)
		rep.Warnings = append(rep.Warnings, collectMappingConflictWarnings("right", rightFlat)...)
		rep.MappingDiffs = diffFieldMappings(leftFlat, rightFlat)
		rep.UnchangedFields = collectUnchangedFields(leftFlat, rightFlat)
		if len(leftRawMappings) > 0 && len(rightRawMappings) > 0 {
			rootDiffs, unchangedRoot := diffRootMappingOptionsWithUnchanged(leftRawMappings, rightRawMappings)
			rep.UnchangedRoot = unchangedRoot
			if len(rootDiffs) > 0 {
				rep.MappingDiffs = append(rep.MappingDiffs, rootDiffs...)
				sortFieldDiffs(rep.MappingDiffs)
			}
		}
	}

	if needSettings {
		if !needMappings {
			if len(leftRawSettings) == 0 {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("left target %q matched 0 indices in _settings response", leftSummary.Label))
			}
			if len(rightRawSettings) == 0 {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("right target %q matched 0 indices in _settings response", rightSummary.Label))
			}
		}
		leftEff, leftWarns := ExtractSettings("left", leftRawSettings)
		rightEff, rightWarns := ExtractSettings("right", rightRawSettings)
		rep.Warnings = append(rep.Warnings, leftWarns...)
		rep.Warnings = append(rep.Warnings, rightWarns...)
		rep.SettingDiffs = diffEffectiveSettings(leftEff, rightEff)
		rep.UnchangedSettings = collectUnchangedSettings(leftEff, rightEff)
	}

	tallyReportSummary(rep, opts.ExitZero)
	return rep
}

func collectMappingConflictWarnings(side string, fields []FieldMapping) []string {
	var warns []string
	for _, f := range fields {
		if strings.Contains(f.Type, "|") {
			warns = append(warns, fmt.Sprintf("%s mapping conflict on field %q across backing indices: %s", side, f.Path, f.Type))
		}
	}
	return warns
}

func tallyReportSummary(rep *Report, exitZero bool) {
	rep.Summary.MappingChanges = len(rep.MappingDiffs)
	rep.Summary.SettingChanges = len(rep.SettingDiffs)

	for _, d := range rep.MappingDiffs {
		addSeverityCount(&rep.Summary, d.Severity)
	}
	for _, d := range rep.SettingDiffs {
		addSeverityCount(&rep.Summary, d.Severity)
	}

	rep.Identical = len(rep.MappingDiffs) == 0 && len(rep.SettingDiffs) == 0
	if rep.Identical || exitZero {
		rep.ExitCode = exitcode.OK
	} else {
		rep.ExitCode = exitcode.Warning
	}
}

func addSeverityCount(s *DiffSummary, sev Severity) {
	switch sev {
	case SeverityBreaking:
		s.Breaking++
	case SeverityWarning:
		s.Warning++
	default:
		s.Info++
	}
}

// FlattenMappings extracts nested mapping properties into sorted, deduplicated dot-delimited FieldMappings.
func FlattenMappings(raw map[string]any) []FieldMapping {
	if len(raw) == 0 {
		return nil
	}
	idxNames := sortedStringKeys(raw)
	var collected []FieldMapping
	for _, idxName := range idxNames {
		collectIndexMappings(raw[idxName], &collected)
	}
	return mergeFieldMappings(collected)
}

func collectIndexMappings(idxVal any, out *[]FieldMapping) {
	idxMap, ok := idxVal.(map[string]any)
	if !ok {
		return
	}
	mappingsObj, ok := idxMap["mappings"].(map[string]any)
	if !ok {
		return
	}
	foundDirect := false
	if runtimeProps, ok := mappingsObj["runtime"].(map[string]any); ok {
		walkMappingProperties("", "", runtimeProps, out)
		foundDirect = true
	}
	if props, ok := mappingsObj["properties"].(map[string]any); ok {
		walkMappingProperties("", "", props, out)
		foundDirect = true
	}
	if foundDirect {
		return
	}

	// Elasticsearch 7 compatibility where a single mapping type wraps properties.
	typeNames := make([]string, 0, len(mappingsObj))
	for k := range mappingsObj {
		if strings.HasPrefix(k, "_") && k != "_doc" {
			continue
		}
		typeNames = append(typeNames, k)
	}
	sort.Strings(typeNames)
	for _, typeName := range typeNames {
		typeMap, ok := mappingsObj[typeName].(map[string]any)
		if !ok {
			continue
		}
		if runtimeProps, ok := typeMap["runtime"].(map[string]any); ok {
			walkMappingProperties("", "", runtimeProps, out)
		}
		if props, ok := typeMap["properties"].(map[string]any); ok {
			walkMappingProperties("", "", props, out)
		}
	}
}

func walkMappingProperties(prefix, nestedParent string, props map[string]any, out *[]FieldMapping) {
	keys := sortedStringKeys(props)
	cleanNested := redact.SanitizeInline(nestedParent)
	for _, name := range keys {
		cleanName := redact.SanitizeInline(name)
		fullPath := cleanName
		if prefix != "" {
			fullPath = prefix + "." + cleanName
		}
		def, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		rawTypStr, _ := def["type"].(string)
		rawTyp := redact.SanitizeInline(strings.TrimSpace(rawTypStr))
		subProps, hasNested := def["properties"].(map[string]any)
		typ := rawTyp
		if typ == "" {
			typ = "object"
		}
		typ = decorateMappingType(typ, def)
		meta, an, searchAn, norm, sim := extractMappingMeta(rawTyp, def)

		*out = append(*out, FieldMapping{
			Path:           fullPath,
			Type:           typ,
			Subfields:      extractMappingSubfields(def),
			NestedParent:   cleanNested,
			Meta:           meta,
			Analyzer:       an,
			SearchAnalyzer: searchAn,
			Normalizer:     norm,
			Similarity:     sim,
		})
		if hasNested {
			childNested := cleanNested
			if rawTyp == "nested" {
				childNested = fullPath
			}
			walkMappingProperties(fullPath, childNested, subProps, out)
		}
	}
}

func decorateMappingType(typ string, def map[string]any) string {
	switch typ {
	case "dense_vector":
		if dims := redact.SanitizeInline(formatMappingInt(def["dims"])); dims != "" {
			return fmt.Sprintf("dense_vector[%s]", dims)
		}
	case "knn_vector":
		dims := formatMappingInt(def["dimension"])
		if dims == "" {
			dims = formatMappingInt(def["dims"])
		}
		if cleanDims := redact.SanitizeInline(dims); cleanDims != "" {
			return fmt.Sprintf("knn_vector[%s]", cleanDims)
		}
	case "alias":
		if target := cleanMappingStr(def["path"]); target != "" {
			return "alias->" + target
		}
	}
	return redact.SanitizeInline(typ)
}

func extractMappingMeta(rawTyp string, def map[string]any) (meta, analyzer, searchAnalyzer, normalizer, similarity string) {
	var parts []string
	if sim := cleanMappingStr(def["similarity"]); sim != "" {
		similarity = sim
		parts = append(parts, similarity)
	}
	if an := cleanMappingStr(def["analyzer"]); an != "" {
		analyzer = an
		parts = append(parts, "analyzer:"+analyzer)
	}
	if san := cleanMappingStr(def["search_analyzer"]); san != "" {
		searchAnalyzer = san
		parts = append(parts, "search_analyzer:"+searchAnalyzer)
	}
	if norm := cleanMappingStr(def["normalizer"]); norm != "" {
		normalizer = norm
		parts = append(parts, "norm:"+normalizer)
	}
	if ig := redact.SanitizeInline(formatMappingInt(def["ignore_above"])); ig != "" {
		parts = append(parts, "ignore_above:"+ig)
	}
	if isMappingExplicitFalse(def["index"]) {
		parts = append(parts, "index=false")
	}
	if isMappingExplicitFalse(def["doc_values"]) {
		parts = append(parts, "doc_values=false")
	}
	if isMappingExplicitFalse(def["enabled"]) {
		parts = append(parts, "enabled=false")
	}
	if isMappingExplicitTrue(def["fielddata"]) {
		parts = append(parts, "fielddata=true")
	}
	if isMappingExplicitTrue(def["store"]) {
		parts = append(parts, "store=true")
	}
	if isMappingExplicitFalse(def["coerce"]) {
		parts = append(parts, "coerce=false")
	}
	if nv := cleanMappingScalar(def["null_value"]); nv != "" {
		parts = append(parts, "null_value:"+nv)
	}
	if ct := formatCopyToMeta(def["copy_to"]); ct != "" {
		parts = append(parts, "copy_to:"+ct)
	}
	parts = appendTypeSpecificMeta(parts, rawTyp, def)
	meta = redact.SanitizeInline(strings.Join(parts, " · "))
	return meta, analyzer, searchAnalyzer, normalizer, similarity
}

func appendTypeSpecificMeta(parts []string, rawTyp string, def map[string]any) []string {
	switch rawTyp {
	case "date", "date_nanos":
		if fmtStr := cleanMappingStr(def["format"]); fmtStr != "" {
			parts = append(parts, fmtStr)
		}
	case "scaled_float":
		if sf := cleanMappingScalar(def["scaling_factor"]); sf != "" {
			parts = append(parts, "scaling_factor:"+sf)
		}
	case "semantic_text":
		if infID := cleanMappingStr(def["inference_id"]); infID != "" {
			parts = append(parts, "inference_id:"+infID)
		}
	case "constant_keyword":
		if val, ok := formatConstantKeywordValue(def); ok {
			parts = append(parts, "value:"+val)
		}
	case "dense_vector":
		parts = appendDenseVectorMeta(parts, def)
	case "knn_vector":
		parts = appendKNNVectorMeta(parts, def)
	}
	return parts
}

func formatConstantKeywordValue(def map[string]any) (string, bool) {
	raw, exists := def["value"]
	if !exists || raw == nil {
		return "", false
	}
	if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
		return `""`, true
	}
	val := cleanMappingScalar(raw)
	if val == "" {
		return "", false
	}
	return val, true
}

func appendDenseVectorMeta(parts []string, def map[string]any) []string {
	if elemType := cleanMappingStr(def["element_type"]); elemType != "" && !strings.EqualFold(elemType, "float") {
		parts = append(parts, "element_type:"+elemType)
	}
	if idxOpts, ok := def["index_options"].(map[string]any); ok {
		if optType := cleanMappingStr(idxOpts["type"]); optType != "" {
			parts = append(parts, "index_options.type:"+optType)
		}
	}
	return parts
}

func appendKNNVectorMeta(parts []string, def map[string]any) []string {
	methodMap, _ := def["method"].(map[string]any)
	if methodMap != nil {
		if eng := cleanMappingStr(methodMap["engine"]); eng != "" {
			parts = append(parts, "method.engine:"+eng)
		}
		if mn := cleanMappingStr(methodMap["name"]); mn != "" {
			parts = append(parts, "method.name:"+mn)
		}
	}
	spaceType := cleanMappingStr(def["space_type"])
	if spaceType == "" && methodMap != nil {
		spaceType = cleanMappingStr(methodMap["space_type"])
	}
	if spaceType != "" {
		parts = append(parts, "space_type:"+spaceType)
	}
	if dt := cleanMappingStr(def["data_type"]); dt != "" {
		parts = append(parts, "data_type:"+dt)
	}
	if cl := cleanMappingScalar(def["compression_level"]); cl != "" {
		parts = append(parts, "compression_level:"+cl)
	}
	if mode := cleanMappingStr(def["mode"]); mode != "" {
		parts = append(parts, "mode:"+mode)
	}
	return parts
}

func cleanMappingStr(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return redact.SanitizeInline(strings.TrimSpace(s))
}

func cleanMappingScalar(v any) string {
	switch val := v.(type) {
	case string:
		return redact.SanitizeInline(strings.TrimSpace(val))
	case json.Number:
		return redact.SanitizeInline(val.String())
	case bool:
		return strconv.FormatBool(val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return ""
	}
}

func isMappingExplicitFalse(v any) bool {
	switch val := v.(type) {
	case bool:
		return !val
	case string:
		return strings.EqualFold(strings.TrimSpace(val), "false")
	default:
		return false
	}
}

func isMappingExplicitTrue(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return strings.EqualFold(strings.TrimSpace(val), "true")
	default:
		return false
	}
}

func formatCopyToMeta(v any) string {
	switch val := v.(type) {
	case string:
		return redact.SanitizeInline(strings.TrimSpace(val))
	case []any:
		var items []string
		for _, item := range val {
			if s := cleanMappingStr(item); s != "" {
				items = append(items, s)
			}
		}
		items = sortDedupStrings(items)
		return strings.Join(items, ",")
	default:
		return ""
	}
}

type rootMappingOptions struct {
	dynamicMode      string
	sourceDesc       string
	routingDesc      string
	dateDetection    string
	numericDetection string
	dynamicDateFmts  string
	dynamicTemplates map[string]dynamicTemplateSpec
}

type dynamicTemplateSpec struct {
	targetType string
	canonical  string
}

func diffRootMappingOptionsWithUnchanged(leftRaw, rightRaw map[string]any) ([]FieldDiff, string) {
	lOpt := extractAllRootMappingOptions(leftRaw)
	rOpt := extractAllRootMappingOptions(rightRaw)

	var out []FieldDiff
	var same []string
	if lOpt.dynamicMode != rOpt.dynamicMode {
		out = append(out, FieldDiff{
			Path:      "_dynamic",
			Kind:      MappingTypeMismatch,
			Severity:  SeverityBreaking,
			LeftType:  lOpt.dynamicMode,
			RightType: rOpt.dynamicMode,
			Detail:    fmt.Sprintf("root dynamic mapping %s -> %s", lOpt.dynamicMode, rOpt.dynamicMode),
		})
	} else {
		same = append(same, "_dynamic="+lOpt.dynamicMode)
	}
	if lOpt.sourceDesc != rOpt.sourceDesc {
		sev := SeverityWarning
		if strings.Contains(lOpt.sourceDesc, "disabled") || strings.Contains(rOpt.sourceDesc, "disabled") {
			sev = SeverityBreaking
		}
		out = append(out, FieldDiff{
			Path:      "_source",
			Kind:      MappingMetaChanged,
			Severity:  sev,
			LeftMeta:  lOpt.sourceDesc,
			RightMeta: rOpt.sourceDesc,
			Detail:    fmt.Sprintf("_source %s -> %s", lOpt.sourceDesc, rOpt.sourceDesc),
		})
	} else {
		same = append(same, "_source="+lOpt.sourceDesc)
	}
	if lOpt.routingDesc != rOpt.routingDesc {
		out = append(out, FieldDiff{
			Path:      "_routing",
			Kind:      MappingTypeMismatch,
			Severity:  SeverityBreaking,
			LeftType:  lOpt.routingDesc,
			RightType: rOpt.routingDesc,
			Detail:    fmt.Sprintf("_routing %s -> %s", lOpt.routingDesc, rOpt.routingDesc),
		})
	}
	if lOpt.dateDetection != rOpt.dateDetection {
		out = append(out, FieldDiff{
			Path:      "_date_detection",
			Kind:      MappingMetaChanged,
			Severity:  SeverityWarning,
			LeftMeta:  lOpt.dateDetection,
			RightMeta: rOpt.dateDetection,
			Detail:    fmt.Sprintf("date_detection %s -> %s", lOpt.dateDetection, rOpt.dateDetection),
		})
	}
	if lOpt.numericDetection != rOpt.numericDetection {
		out = append(out, FieldDiff{
			Path:      "_numeric_detection",
			Kind:      MappingMetaChanged,
			Severity:  SeverityWarning,
			LeftMeta:  lOpt.numericDetection,
			RightMeta: rOpt.numericDetection,
			Detail:    fmt.Sprintf("numeric_detection %s -> %s", lOpt.numericDetection, rOpt.numericDetection),
		})
	}
	if lOpt.dynamicDateFmts != rOpt.dynamicDateFmts {
		out = append(out, FieldDiff{
			Path:      "_dynamic_date_formats",
			Kind:      MappingMetaChanged,
			Severity:  SeverityWarning,
			LeftMeta:  lOpt.dynamicDateFmts,
			RightMeta: rOpt.dynamicDateFmts,
			Detail:    fmt.Sprintf("dynamic_date_formats %s -> %s", lOpt.dynamicDateFmts, rOpt.dynamicDateFmts),
		})
	}
	out = append(out, diffDynamicTemplates(lOpt.dynamicTemplates, rOpt.dynamicTemplates)...)
	return out, strings.Join(same, ", ")
}

func diffDynamicTemplates(leftDT, rightDT map[string]dynamicTemplateSpec) []FieldDiff {
	if len(leftDT) == 0 && len(rightDT) == 0 {
		return nil
	}
	names := make(map[string]bool, len(leftDT)+len(rightDT))
	for k := range leftDT {
		names[k] = true
	}
	for k := range rightDT {
		names[k] = true
	}
	sortedNames := sortedBoolMapKeys(names)
	var out []FieldDiff
	for _, name := range sortedNames {
		lSpec, inL := leftDT[name]
		rSpec, inR := rightDT[name]
		path := "_dynamic_template." + name
		switch {
		case inL && !inR:
			out = append(out, FieldDiff{
				Path:     path,
				Kind:     MappingRemoved,
				Severity: SeverityWarning,
				LeftType: lSpec.targetType,
				LeftMeta: lSpec.canonical,
				Detail:   fmt.Sprintf("dynamic_template %q removed", name),
			})
		case !inL && inR:
			out = append(out, FieldDiff{
				Path:      path,
				Kind:      MappingAdded,
				Severity:  SeverityInfo,
				RightType: rSpec.targetType,
				RightMeta: rSpec.canonical,
				Detail:    fmt.Sprintf("dynamic_template %q added", name),
			})
		default:
			if lSpec.canonical == rSpec.canonical {
				continue
			}
			kind := MappingMetaChanged
			sev := SeverityWarning
			if lSpec.targetType != rSpec.targetType {
				kind = MappingTypeMismatch
				sev = SeverityBreaking
			}
			out = append(out, FieldDiff{
				Path:      path,
				Kind:      kind,
				Severity:  sev,
				LeftType:  lSpec.targetType,
				RightType: rSpec.targetType,
				LeftMeta:  lSpec.canonical,
				RightMeta: rSpec.canonical,
				Detail:    fmt.Sprintf("dynamic_template %q %s -> %s", name, lSpec.canonical, rSpec.canonical),
			})
		}
	}
	return out
}

// DescribeRootMappingOptions returns a compact "dynamic=<mode> · _source=<desc>" summary for inspect.
func DescribeRootMappingOptions(raw map[string]any) string {
	if len(raw) == 0 {
		return ""
	}
	dyn, src, rout := extractRootMappingOptions(raw)
	parts := []string{"dynamic=" + dyn, "_source=" + src}
	if rout != "optional" {
		parts = append(parts, "_routing="+rout)
	}
	return strings.Join(parts, " · ")
}

func collectUnchangedFields(left, right []FieldMapping) []string {
	left = ensureSortedFieldMappings(left)
	right = ensureSortedFieldMappings(right)
	var same []string
	i, j := 0, 0
	for i < len(left) && j < len(right) {
		lf, rf := left[i], right[j]
		switch {
		case lf.Path < rf.Path:
			i++
		case lf.Path > rf.Path:
			j++
		default:
			if _, changed := compareSingleField(lf, rf); !changed {
				same = append(same, lf.Path+":"+lf.Type)
			}
			i++
			j++
		}
	}
	return same
}

func collectUnchangedSettings(left, right map[string]string) []string {
	if len(left) == 0 || len(right) == 0 {
		return nil
	}
	keys := make([]string, 0, len(left))
	for k := range left {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var same []string
	for _, k := range keys {
		if rv, ok := right[k]; ok && left[k] == rv {
			same = append(same, k+"="+rv)
		}
	}
	return same
}

func extractRootMappingOptions(raw map[string]any) (dynamicMode, sourceDesc, routingDesc string) {
	opt := extractAllRootMappingOptions(raw)
	return opt.dynamicMode, opt.sourceDesc, opt.routingDesc
}

func extractAllRootMappingOptions(raw map[string]any) rootMappingOptions {
	idxNames := sortedStringKeys(raw)
	var dyns, srcs, routs, dateDets, numDets, dateFmts []string
	dtTypesByName := make(map[string][]string)
	dtCanonByName := make(map[string][]string)

	for _, idxName := range idxNames {
		idxMap, ok := raw[idxName].(map[string]any)
		if !ok {
			continue
		}
		mappingsObj, ok := idxMap["mappings"].(map[string]any)
		if !ok {
			continue
		}
		target := resolveRootMappingContainer(mappingsObj)
		dyns = append(dyns, normalizeRootDynamic(target["dynamic"]))
		srcs = append(srcs, normalizeRootSource(target["_source"]))
		routs = append(routs, normalizeRootRouting(target["_routing"]))
		dateDets = append(dateDets, normalizeRootBool(target["date_detection"], true))
		numDets = append(numDets, normalizeRootBool(target["numeric_detection"], false))
		dateFmts = append(dateFmts, normalizeDynamicDateFormats(target["dynamic_date_formats"]))
		collectIndexDynamicTemplates(target["dynamic_templates"], dtTypesByName, dtCanonByName)
	}

	var dtOut map[string]dynamicTemplateSpec
	if len(dtCanonByName) > 0 {
		dtOut = make(map[string]dynamicTemplateSpec, len(dtCanonByName))
		for name, canons := range dtCanonByName {
			dtOut[name] = dynamicTemplateSpec{
				targetType: joinDistinctOrDefault(dtTypesByName[name], "dynamic_template"),
				canonical:  joinDistinctOrDefault(canons, "{}"),
			}
		}
	}

	return rootMappingOptions{
		dynamicMode:      joinDistinctOrDefault(dyns, "true"),
		sourceDesc:       joinDistinctOrDefault(srcs, "enabled"),
		routingDesc:      joinDistinctOrDefault(routs, "optional"),
		dateDetection:    joinDistinctOrDefault(dateDets, "true"),
		numericDetection: joinDistinctOrDefault(numDets, "false"),
		dynamicDateFmts:  joinDistinctOrDefault(dateFmts, "default"),
		dynamicTemplates: dtOut,
	}
}

func resolveRootMappingContainer(mappingsObj map[string]any) map[string]any {
	for _, k := range []string{
		"properties", "runtime", "dynamic", "_source", "_routing",
		"date_detection", "numeric_detection", "dynamic_date_formats", "dynamic_templates",
	} {
		if _, exists := mappingsObj[k]; exists {
			return mappingsObj
		}
	}
	for _, k := range sortedStringKeys(mappingsObj) {
		if strings.HasPrefix(k, "_") && k != "_doc" {
			continue
		}
		if sub, ok := mappingsObj[k].(map[string]any); ok {
			return sub
		}
	}
	return mappingsObj
}

func normalizeRootBool(v any, defaultVal bool) string {
	switch {
	case isMappingExplicitTrue(v):
		return "true"
	case isMappingExplicitFalse(v):
		return "false"
	default:
		return strconv.FormatBool(defaultVal)
	}
}

func normalizeDynamicDateFormats(v any) string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return "default"
	}
	fmts := make([]string, 0, len(arr))
	for _, item := range arr {
		if s := cleanMappingStr(item); s != "" {
			fmts = append(fmts, s)
		}
	}
	if len(fmts) == 0 {
		return "default"
	}
	if len(fmts) == 2 && fmts[0] == "strict_date_optional_time" && fmts[1] == "yyyy/MM/dd HH:mm:ss Z||yyyy/MM/dd Z" {
		return "default"
	}
	return "[" + strings.Join(fmts, ", ") + "]"
}

func collectIndexDynamicTemplates(raw any, typesByName, canonByName map[string][]string) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return
	}
	for _, elem := range items {
		entryMap, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		for _, rawName := range sortedStringKeys(entryMap) {
			name := redact.SanitizeInline(strings.TrimSpace(rawName))
			if name == "" {
				continue
			}
			specVal := entryMap[rawName]
			typesByName[name] = append(typesByName[name], extractDynamicTemplateTargetType(specVal))
			canonByName[name] = append(canonByName[name], canonicalizeDynamicTemplateSpec(specVal))
		}
	}
}

func extractDynamicTemplateTargetType(specVal any) string {
	specMap, ok := specVal.(map[string]any)
	if !ok {
		return "dynamic_template"
	}
	mappingMap, ok := specMap["mapping"].(map[string]any)
	if !ok {
		return "dynamic_template"
	}
	typ := cleanMappingStr(mappingMap["type"])
	if typ == "" {
		if _, isRuntime := specMap["runtime"]; isRuntime {
			return "runtime"
		}
		return "dynamic_template"
	}
	return decorateMappingType(typ, mappingMap)
}

func canonicalizeDynamicTemplateSpec(v any) string {
	norm := normalizeJSONTree(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(norm); err != nil {
		return redact.SanitizeInline(fmt.Sprintf("%v", norm))
	}
	return redact.SanitizeInline(strings.TrimSpace(buf.String()))
}

func normalizeJSONTree(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, sub := range val {
			out[redact.SanitizeInline(k)] = normalizeJSONTree(sub)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, sub := range val {
			out[i] = normalizeJSONTree(sub)
		}
		return out
	case string:
		return redact.SanitizeInline(val)
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return i
		}
		if f, err := val.Float64(); err == nil {
			return f
		}
		return redact.SanitizeInline(val.String())
	case float64:
		if val == float64(int64(val)) {
			return int64(val)
		}
		return val
	case int:
		return int64(val)
	default:
		return val
	}
}

func normalizeRootDynamic(v any) string {
	switch val := v.(type) {
	case nil:
		return "true"
	case bool:
		if val {
			return "true"
		}
		return "false"
	case string:
		s := strings.ToLower(strings.TrimSpace(redact.SanitizeInline(val)))
		if s == "" || s == "true" {
			return "true"
		}
		return s
	default:
		return "true"
	}
}

func normalizeRootSource(v any) string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return "enabled"
	}
	if isMappingExplicitFalse(m["enabled"]) {
		return "disabled"
	}
	var parts []string
	if inc := formatCopyToMeta(m["includes"]); inc != "" {
		parts = append(parts, "includes:["+inc+"]")
	}
	if exc := formatCopyToMeta(m["excludes"]); exc != "" {
		parts = append(parts, "excludes:["+exc+"]")
	}
	if len(parts) == 0 {
		return "enabled"
	}
	return strings.Join(parts, " · ")
}

func normalizeRootRouting(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return "optional"
	}
	if isMappingExplicitTrue(m["required"]) {
		return "required"
	}
	return "optional"
}

func joinDistinctOrDefault(vals []string, def string) string {
	dedup := sortDedupStrings(vals)
	if len(dedup) == 0 {
		return def
	}
	return strings.Join(dedup, "|")
}

func extractMappingSubfields(def map[string]any) []string {
	fieldsObj, ok := def["fields"].(map[string]any)
	if !ok || len(fieldsObj) == 0 {
		return nil
	}
	sfKeys := sortedStringKeys(fieldsObj)
	subfields := make([]string, 0, len(sfKeys))
	for _, sf := range sfKeys {
		cleanSF := redact.SanitizeInline(sf)
		sfDef, ok := fieldsObj[sf].(map[string]any)
		if !ok {
			subfields = append(subfields, cleanSF)
			continue
		}
		sfTypeRaw, _ := sfDef["type"].(string)
		sfTypeBase := redact.SanitizeInline(strings.TrimSpace(sfTypeRaw))
		if sfTypeBase == "" {
			subfields = append(subfields, cleanSF)
			continue
		}
		sfType := decorateMappingType(sfTypeBase, sfDef)
		entry := cleanSF + ":" + sfType + formatSubfieldAttrs(sfDef)
		subfields = append(subfields, entry)
	}
	return sortDedupStrings(subfields)
}

func formatSubfieldAttrs(sfDef map[string]any) string {
	sfAn := cleanMappingStr(sfDef["analyzer"])
	sfSan := cleanMappingStr(sfDef["search_analyzer"])
	sfNorm := cleanMappingStr(sfDef["normalizer"])
	sfSim := cleanMappingStr(sfDef["similarity"])

	var extra []string
	if sfSan != "" {
		extra = append(extra, "search_analyzer="+sfSan)
	}
	if sfSim != "" {
		extra = append(extra, "similarity="+sfSim)
	}
	if ig := redact.SanitizeInline(formatMappingInt(sfDef["ignore_above"])); ig != "" {
		extra = append(extra, "ignore_above="+ig)
	}
	if isMappingExplicitFalse(sfDef["index"]) {
		extra = append(extra, "index=false")
	}
	if isMappingExplicitFalse(sfDef["doc_values"]) {
		extra = append(extra, "doc_values=false")
	}
	if fmtStr := cleanMappingStr(sfDef["format"]); fmtStr != "" {
		extra = append(extra, "format="+fmtStr)
	}
	if sf := cleanMappingScalar(sfDef["scaling_factor"]); sf != "" {
		extra = append(extra, "scaling_factor="+sf)
	}

	if len(extra) == 0 {
		if sfAn != "" && sfNorm == "" {
			return "(" + sfAn + ")"
		}
		if sfNorm != "" && sfAn == "" {
			return "(" + sfNorm + ")"
		}
		if sfAn == "" && sfNorm == "" {
			return ""
		}
	}

	attrs := make([]string, 0, 2+len(extra))
	if sfAn != "" {
		attrs = append(attrs, "analyzer="+sfAn)
	}
	if sfNorm != "" {
		attrs = append(attrs, "normalizer="+sfNorm)
	}
	attrs = append(attrs, extra...)
	return "(" + strings.Join(attrs, ",") + ")"
}

func formatMappingInt(v any) string {
	switch n := v.(type) {
	case json.Number:
		return n.String()
	case float64:
		return fmt.Sprintf("%.0f", n)
	case int:
		return strconv.Itoa(n)
	case int64:
		return strconv.FormatInt(n, 10)
	default:
		return ""
	}
}

func mergeFieldMappings(entries []FieldMapping) []FieldMapping {
	if len(entries) == 0 {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	out := make([]FieldMapping, 0, len(entries))
	for i := 0; i < len(entries); {
		j := i + 1
		for j < len(entries) && entries[j].Path == entries[i].Path {
			j++
		}
		if j == i+1 && !strings.Contains(entries[i].Type, "|") {
			out = append(out, entries[i])
		} else {
			out = append(out, mergeFieldMappingRun(entries[i:j]))
		}
		i = j
	}
	return out
}

func mergeFieldMappingRun(run []FieldMapping) FieldMapping {
	return FieldMapping{
		Path:           run[0].Path,
		Type:           mergeRunPipeField(run, func(m FieldMapping) string { return m.Type }),
		Subfields:      mergeRunSubfields(run),
		NestedParent:   mergeRunPipeField(run, func(m FieldMapping) string { return m.NestedParent }),
		Meta:           mergeRunPipeField(run, func(m FieldMapping) string { return m.Meta }),
		Analyzer:       mergeRunPipeField(run, func(m FieldMapping) string { return m.Analyzer }),
		SearchAnalyzer: mergeRunPipeField(run, func(m FieldMapping) string { return m.SearchAnalyzer }),
		Normalizer:     mergeRunPipeField(run, func(m FieldMapping) string { return m.Normalizer }),
		Similarity:     mergeRunPipeField(run, func(m FieldMapping) string { return m.Similarity }),
	}
}

func mergeRunPipeField(run []FieldMapping, get func(FieldMapping) string) string {
	first := ""
	var extra []string
	for _, m := range run {
		v := get(m)
		if v == "" || v == first {
			continue
		}
		if first == "" && !strings.Contains(v, "|") {
			first = v
			continue
		}
		if extra == nil && first != "" {
			extra = append(extra, first)
		}
		for _, part := range strings.Split(v, "|") {
			if part != "" {
				extra = append(extra, part)
			}
		}
	}
	if extra == nil {
		return first
	}
	return strings.Join(sortDedupStrings(extra), "|")
}

func mergeRunSubfields(run []FieldMapping) []string {
	var base []string
	var combined []string
	for _, m := range run {
		if len(m.Subfields) == 0 {
			continue
		}
		if base == nil && combined == nil {
			base = m.Subfields
			continue
		}
		if combined == nil {
			if equalStringSlices(base, m.Subfields) {
				continue
			}
			combined = make([]string, 0, len(base)+len(m.Subfields))
			combined = append(combined, base...)
		}
		combined = append(combined, m.Subfields...)
	}
	if combined != nil {
		return sortDedupStrings(combined)
	}
	return sortDedupStrings(base)
}

func sortDedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	if len(in) == 1 {
		if in[0] == "" {
			return nil
		}
		return in
	}
	sort.Strings(in)
	w := 0
	for _, s := range in {
		if s == "" {
			continue
		}
		if w == 0 || in[w-1] != s {
			in[w] = s
			w++
		}
	}
	if w == 0 {
		return nil
	}
	return in[:w]
}

func ensureSortedFieldMappings(fields []FieldMapping) []FieldMapping {
	sorted := sort.SliceIsSorted(fields, func(i, j int) bool {
		return fields[i].Path < fields[j].Path
	})
	if sorted {
		return fields
	}
	cp := make([]FieldMapping, len(fields))
	copy(cp, fields)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Path < cp[j].Path
	})
	return cp
}

func diffFieldMappings(left, right []FieldMapping) []FieldDiff {
	left = ensureSortedFieldMappings(left)
	right = ensureSortedFieldMappings(right)

	diffs := make([]FieldDiff, 0)
	i, j := 0, 0
	for i < len(left) && j < len(right) {
		lf, rf := left[i], right[j]
		switch {
		case lf.Path < rf.Path:
			diffs = append(diffs, newRemovedFieldDiff(lf))
			i++
		case lf.Path > rf.Path:
			diffs = append(diffs, newAddedFieldDiff(rf))
			j++
		default:
			if fd, changed := compareSingleField(lf, rf); changed {
				diffs = append(diffs, fd)
			}
			i++
			j++
		}
	}
	for ; i < len(left); i++ {
		diffs = append(diffs, newRemovedFieldDiff(left[i]))
	}
	for ; j < len(right); j++ {
		diffs = append(diffs, newAddedFieldDiff(right[j]))
	}

	sortFieldDiffs(diffs)
	return diffs
}

func sortFieldDiffs(diffs []FieldDiff) {
	sort.Slice(diffs, func(a, b int) bool {
		if sr1, sr2 := severityRank(diffs[a].Severity), severityRank(diffs[b].Severity); sr1 != sr2 {
			return sr1 < sr2
		}
		if kr1, kr2 := mappingKindRank(diffs[a].Kind), mappingKindRank(diffs[b].Kind); kr1 != kr2 {
			return kr1 < kr2
		}
		return diffs[a].Path < diffs[b].Path
	})
}

func newRemovedFieldDiff(lf FieldMapping) FieldDiff {
	return FieldDiff{
		Path:          lf.Path,
		Kind:          MappingRemoved,
		Severity:      SeverityWarning,
		LeftType:      lf.Type,
		LeftSubfields: lf.Subfields,
		LeftMeta:      lf.Meta,
		LeftNested:    lf.NestedParent,
	}
}

func newAddedFieldDiff(rf FieldMapping) FieldDiff {
	return FieldDiff{
		Path:           rf.Path,
		Kind:           MappingAdded,
		Severity:       SeverityInfo,
		RightType:      rf.Type,
		RightSubfields: rf.Subfields,
		RightMeta:      rf.Meta,
		RightNested:    rf.NestedParent,
	}
}

func compareSingleField(lf, rf FieldMapping) (FieldDiff, bool) {
	subChanged := !equalStringSlices(lf.Subfields, rf.Subfields)
	if lf.Type != rf.Type || lf.NestedParent != rf.NestedParent {
		var detailParts []string
		if lf.NestedParent != rf.NestedParent {
			detailParts = append(detailParts, fmt.Sprintf("nested scope %s -> %s", formatNestedScope(lf.NestedParent), formatNestedScope(rf.NestedParent)))
		}
		if lf.Meta != rf.Meta || subChanged {
			if md := buildMetaDiffDetail(lf, rf, subChanged); md != "" {
				detailParts = append(detailParts, md)
			}
		}
		return FieldDiff{
			Path:           lf.Path,
			Kind:           MappingTypeMismatch,
			Severity:       SeverityBreaking,
			LeftType:       lf.Type,
			RightType:      rf.Type,
			LeftSubfields:  lf.Subfields,
			RightSubfields: rf.Subfields,
			LeftMeta:       lf.Meta,
			RightMeta:      rf.Meta,
			LeftNested:     lf.NestedParent,
			RightNested:    rf.NestedParent,
			Detail:         strings.Join(detailParts, "; "),
		}, true
	}

	if lf.Meta == rf.Meta && !subChanged {
		return FieldDiff{}, false
	}

	sev := classifyMetaChangeSeverity(lf, rf)
	return FieldDiff{
		Path:           lf.Path,
		Kind:           MappingMetaChanged,
		Severity:       sev,
		LeftType:       lf.Type,
		RightType:      rf.Type,
		LeftSubfields:  lf.Subfields,
		RightSubfields: rf.Subfields,
		LeftMeta:       lf.Meta,
		RightMeta:      rf.Meta,
		Detail:         buildMetaDiffDetail(lf, rf, subChanged),
	}, true
}

func formatNestedScope(nestedParent string) string {
	if nestedParent == "" {
		return "object"
	}
	return "nested(" + nestedParent + ")"
}

func classifyMetaChangeSeverity(lf, rf FieldMapping) Severity {
	lAn, lSan, lNorm, lSim := effectiveAnalysisMeta(lf)
	rAn, rSan, rNorm, rSim := effectiveAnalysisMeta(rf)
	if lAn != rAn || lSan != rSan || lNorm != rNorm || lSim != rSim {
		return SeverityBreaking
	}
	if extractBreakingMetaSignature(lf.Meta) != extractBreakingMetaSignature(rf.Meta) {
		return SeverityBreaking
	}
	if subfieldAnalyzerOrTypeChanged(lf.Subfields, rf.Subfields) {
		return SeverityBreaking
	}
	return SeverityWarning
}

var breakingMetaTokenPrefixes = []string{
	"inference_id:",
	"value:",
	"scaling_factor:",
	"element_type:",
	"index=",
	"doc_values=",
	"enabled=",
	"copy_to:",
	"index_options.type:",
	"method.engine:",
	"method.name:",
	"space_type:",
	"data_type:",
	"compression_level:",
	"mode:",
}

func extractBreakingMetaSignature(meta string) string {
	if meta == "" {
		return ""
	}
	branches := strings.Split(meta, "|")
	keptBranches := make([]string, 0, len(branches))
	for _, br := range branches {
		var kept []string
		for _, tok := range strings.Split(br, " · ") {
			tok = strings.TrimSpace(tok)
			if isBreakingMetaToken(tok) {
				kept = append(kept, tok)
			}
		}
		if len(kept) > 0 {
			keptBranches = append(keptBranches, strings.Join(kept, " · "))
		}
	}
	return strings.Join(keptBranches, "|")
}

func isBreakingMetaToken(tok string) bool {
	for _, pref := range breakingMetaTokenPrefixes {
		if strings.HasPrefix(tok, pref) {
			return true
		}
	}
	return false
}

func effectiveAnalysisMeta(f FieldMapping) (analyzer, searchAnalyzer, normalizer, similarity string) {
	analyzer, searchAnalyzer, normalizer, similarity = f.Analyzer, f.SearchAnalyzer, f.Normalizer, f.Similarity
	if f.Meta == "" || (analyzer != "" || searchAnalyzer != "" || normalizer != "" || similarity != "") {
		return analyzer, searchAnalyzer, normalizer, similarity
	}
	for _, tok := range strings.Split(f.Meta, " · ") {
		tok = strings.TrimSpace(tok)
		switch {
		case strings.HasPrefix(tok, "analyzer:"):
			analyzer = strings.TrimPrefix(tok, "analyzer:")
		case strings.HasPrefix(tok, "search_analyzer:"):
			searchAnalyzer = strings.TrimPrefix(tok, "search_analyzer:")
		case strings.HasPrefix(tok, "norm:"):
			normalizer = strings.TrimPrefix(tok, "norm:")
		case strings.HasPrefix(tok, "similarity:"):
			similarity = strings.TrimPrefix(tok, "similarity:")
		case !strings.ContainsAny(tok, ":=") && !strings.Contains(f.Type, "date"):
			similarity = tok
		}
	}
	return analyzer, searchAnalyzer, normalizer, similarity
}

func subfieldAnalyzerOrTypeChanged(leftSF, rightSF []string) bool {
	if len(leftSF) == 0 || len(rightSF) == 0 {
		return false
	}
	leftByName := make(map[string]string, len(leftSF))
	for _, entry := range leftSF {
		name, rest, ok := strings.Cut(entry, ":")
		if ok {
			leftByName[name] = subfieldBreakingSignature(rest)
		}
	}
	for _, entry := range rightSF {
		name, rest, ok := strings.Cut(entry, ":")
		if ok {
			if lSig, exists := leftByName[name]; exists && lSig != subfieldBreakingSignature(rest) {
				return true
			}
		}
	}
	return false
}

func subfieldBreakingSignature(rest string) string {
	openIdx := strings.IndexByte(rest, '(')
	if openIdx < 0 || !strings.HasSuffix(rest, ")") {
		return rest
	}
	baseType := rest[:openIdx]
	inner := rest[openIdx+1 : len(rest)-1]
	var kept []string
	for _, tok := range strings.Split(inner, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" || strings.HasPrefix(tok, "ignore_above=") || strings.HasPrefix(tok, "format=") {
			continue
		}
		tok = strings.TrimPrefix(tok, "analyzer=")
		tok = strings.TrimPrefix(tok, "normalizer=")
		kept = append(kept, tok)
	}
	if len(kept) == 0 {
		return baseType
	}
	return baseType + "(" + strings.Join(kept, ",") + ")"
}

func buildMetaDiffDetail(lf, rf FieldMapping, subChanged bool) string {
	lAn, lSan, lNorm, lSim := effectiveAnalysisMeta(lf)
	rAn, rSan, rNorm, rSim := effectiveAnalysisMeta(rf)

	var parts []string
	if lf.Meta != rf.Meta {
		switch {
		case lAn != rAn && lSan == rSan && lNorm == rNorm && lSim == rSim && onlySingleMetaChange(lf.Meta, rf.Meta, "analyzer:"):
			parts = append(parts, fmt.Sprintf("analyzer %s -> %s", orDefaultWord(lAn), orDefaultWord(rAn)))
		case lSan != rSan && lAn == rAn && lNorm == rNorm && lSim == rSim && onlySingleMetaChange(lf.Meta, rf.Meta, "search_analyzer:"):
			parts = append(parts, fmt.Sprintf("search_analyzer %s -> %s", orDefaultWord(lSan), orDefaultWord(rSan)))
		case lNorm != rNorm && lAn == rAn && lSan == rSan && lSim == rSim && onlySingleMetaChange(lf.Meta, rf.Meta, "norm:"):
			parts = append(parts, fmt.Sprintf("normalizer %s -> %s", orDefaultWord(lNorm), orDefaultWord(rNorm)))
		case lSim != rSim && lAn == rAn && lSan == rSan && lNorm == rNorm && !strings.Contains(lf.Meta, " · ") && !strings.Contains(rf.Meta, " · "):
			parts = append(parts, fmt.Sprintf("similarity %s -> %s", orDefaultWord(lSim), orDefaultWord(rSim)))
		default:
			parts = append(parts, fmt.Sprintf("meta [%s] -> [%s]", orDefaultWord(lf.Meta), orDefaultWord(rf.Meta)))
		}
	}
	if subChanged {
		parts = append(parts, fmt.Sprintf("subfields [%s] -> [%s]", FormatSubfieldsList(lf.Subfields), FormatSubfieldsList(rf.Subfields)))
	}
	return strings.Join(parts, "; ")
}

func onlySingleMetaChange(leftMeta, rightMeta, prefix string) bool {
	check := func(m string) bool {
		return m == "" || (strings.HasPrefix(m, prefix) && !strings.Contains(m, " · "))
	}
	return check(leftMeta) && check(rightMeta)
}

func orDefaultWord(val string) string {
	if strings.TrimSpace(val) == "" {
		return "default"
	}
	return val
}

// FormatSubfieldsList formats flattened subfield entries concisely (simplifying "keyword:keyword" to "keyword").
func FormatSubfieldsList(subfields []string) string {
	if len(subfields) == 0 {
		return ""
	}
	out := make([]string, 0, len(subfields))
	for _, sf := range subfields {
		name, typ, ok := strings.Cut(sf, ":")
		if ok && (name == typ || strings.HasPrefix(typ, name+"(") || strings.HasPrefix(typ, name+"[")) {
			out = append(out, typ)
		} else {
			out = append(out, sf)
		}
	}
	return strings.Join(out, ", ")
}

// ExtractSettings flattens settings.index.* from a raw /<index>/_settings response,
// strips volatile per-index metadata, deterministically picks representative settings
// across multi-index responses, and returns intra-side conflict warnings.
func ExtractSettings(sideName string, raw map[string]any) (map[string]string, []string) {
	if len(raw) == 0 {
		return map[string]string{}, nil
	}
	idxNames := sortedStringKeys(raw)
	perIndex := make([]map[string]string, 0, len(idxNames))
	validIdxNames := make([]string, 0, len(idxNames))
	creationDates := make([]int64, 0, len(idxNames))
	hasCreation := make([]bool, 0, len(idxNames))

	for _, idxName := range idxNames {
		idxObj, ok := raw[idxName].(map[string]any)
		if !ok {
			continue
		}
		flat := make(map[string]string)
		var cDate int64
		var hasCDate bool
		if settingsObj, ok := idxObj["settings"].(map[string]any); ok {
			cDate, hasCDate = extractIndexCreationDate(settingsObj)
			flattenSettingsNode("", settingsObj, flat)
		}
		validIdxNames = append(validIdxNames, idxName)
		perIndex = append(perIndex, flat)
		creationDates = append(creationDates, cDate)
		hasCreation = append(hasCreation, hasCDate)
	}

	if len(perIndex) == 0 {
		return map[string]string{}, nil
	}
	if len(perIndex) == 1 {
		return perIndex[0], nil
	}

	return mergeMultiIndexSettings(sideName, validIdxNames, perIndex, creationDates, hasCreation)
}

func extractIndexCreationDate(settingsObj map[string]any) (int64, bool) {
	var rawVal any
	if idxSub, ok := settingsObj["index"].(map[string]any); ok {
		rawVal = idxSub["creation_date"]
	}
	if rawVal == nil {
		rawVal = settingsObj["index.creation_date"]
	}
	if rawVal == nil {
		rawVal = settingsObj["creation_date"]
	}
	if rawVal == nil {
		return 0, false
	}
	s := strings.TrimSpace(cleanMappingScalar(rawVal))
	if s == "" {
		return 0, false
	}
	ts, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return ts, true
}

func flattenSettingsNode(prefix string, node map[string]any, out map[string]string) {
	keys := sortedStringKeys(node)
	for _, k := range keys {
		val := node[k]
		if val == nil {
			continue
		}
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		if subMap, ok := val.(map[string]any); ok {
			if len(subMap) == 0 {
				storeCanonicalSetting(fullKey, "{}", out)
			} else {
				flattenSettingsNode(fullKey, subMap, out)
			}
			continue
		}
		storeCanonicalSetting(fullKey, formatSettingLeaf(val), out)
	}
}

func storeCanonicalSetting(rawKey, val string, out map[string]string) {
	shortKey := strings.TrimPrefix(strings.TrimSpace(rawKey), "index.")
	if shortKey == "" || isVolatileSetting(shortKey) {
		return
	}
	if shortKey == "blocks" && strings.TrimSpace(val) == "{}" {
		return
	}
	if strings.HasPrefix(shortKey, "blocks.") && strings.EqualFold(strings.TrimSpace(val), "false") {
		return
	}
	out["index."+shortKey] = val
}

func isVolatileSetting(shortKey string) bool {
	switch shortKey {
	case "uuid",
		"creation_date",
		"creation_date_string",
		"version.created",
		"version.created_string",
		"version.upgraded",
		"version.upgraded_string",
		"provided_name",
		"history.uuid",
		"lifecycle.indexing_complete",
		"lifecycle.origination_date":
		return true
	}
	if strings.HasPrefix(shortKey, "store.snapshot.") {
		sub := strings.TrimPrefix(shortKey, "store.snapshot.")
		return sub != "type" && sub != "cache" && !strings.HasPrefix(sub, "cache.")
	}
	return strings.HasPrefix(shortKey, "history.uuid.") ||
		shortKey == "resize" || strings.HasPrefix(shortKey, "resize.") ||
		shortKey == "shrink.source" || strings.HasPrefix(shortKey, "shrink.source.") ||
		shortKey == "routing.allocation.initial_recovery" || strings.HasPrefix(shortKey, "routing.allocation.initial_recovery.")
}

func formatSettingLeaf(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case json.Number:
		return val.String()
	case bool:
		return strconv.FormatBool(val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(val); err == nil {
			return strings.TrimSpace(buf.String())
		}
		return fmt.Sprintf("%v", val)
	}
}

func mergeMultiIndexSettings(
	sideName string,
	idxNames []string,
	perIndex []map[string]string,
	creationDates []int64,
	hasCreation []bool,
) (map[string]string, []string) {
	allKeySet := make(map[string]bool)
	for _, m := range perIndex {
		for k := range m {
			allKeySet[k] = true
		}
	}
	allKeys := sortedBoolMapKeys(allKeySet)

	newestPos := pickNewestSettingsIndex(idxNames, creationDates, hasCreation)
	newestIdx := idxNames[newestPos]
	newest := perIndex[newestPos]
	merged := make(map[string]string, len(newest))
	var warnings []string

	for _, k := range allKeys {
		distinct := make(map[string]bool)
		for _, m := range perIndex {
			if v, ok := m[k]; ok {
				distinct[v] = true
			} else {
				distinct["<unset>"] = true
			}
		}
		repVal := "<unset>"
		if v, ok := newest[k]; ok {
			merged[k] = v
			repVal = v
		}
		if len(distinct) > 1 {
			vals := sortedBoolMapKeys(distinct)
			warnings = append(warnings, fmt.Sprintf(
				"%s settings conflict on %q across %d backing indices (%s; using %s=%s)",
				sideName, k, len(idxNames), strings.Join(vals, " vs "), newestIdx, repVal,
			))
		}
	}
	return merged, warnings
}

func pickNewestSettingsIndex(idxNames []string, creationDates []int64, hasCreation []bool) int {
	best := len(idxNames) - 1
	anyHasCreation := false
	for _, ok := range hasCreation {
		if ok {
			anyHasCreation = true
			break
		}
	}
	if !anyHasCreation {
		return best
	}
	best = -1
	for i := range idxNames {
		if !hasCreation[i] {
			continue
		}
		if best < 0 || creationDates[i] > creationDates[best] || (creationDates[i] == creationDates[best] && idxNames[i] > idxNames[best]) {
			best = i
		}
	}
	if best < 0 {
		return len(idxNames) - 1
	}
	return best
}

func diffEffectiveSettings(left, right map[string]string) []SettingDiff {
	keySet := make(map[string]bool, len(left)+len(right))
	for k := range left {
		keySet[k] = true
	}
	for k := range right {
		keySet[k] = true
	}
	keys := sortedBoolMapKeys(keySet)

	diffs := make([]SettingDiff, 0)
	for _, k := range keys {
		lv, inL := left[k]
		rv, inR := right[k]
		switch {
		case inL && inR:
			if lv != rv {
				diffs = append(diffs, SettingDiff{
					Key:        k,
					Kind:       SettingChanged,
					Severity:   classifySettingSeverity(k),
					LeftValue:  lv,
					RightValue: rv,
				})
			}
		case inL && !inR:
			diffs = append(diffs, SettingDiff{
				Key:       k,
				Kind:      SettingOnlyLeft,
				Severity:  classifySettingSeverity(k),
				LeftValue: lv,
			})
		case !inL && inR:
			diffs = append(diffs, SettingDiff{
				Key:        k,
				Kind:       SettingOnlyRight,
				Severity:   classifySettingSeverity(k),
				RightValue: rv,
			})
		}
	}

	sort.Slice(diffs, func(i, j int) bool {
		if sr1, sr2 := severityRank(diffs[i].Severity), severityRank(diffs[j].Severity); sr1 != sr2 {
			return sr1 < sr2
		}
		if kr1, kr2 := settingKindRank(diffs[i].Kind), settingKindRank(diffs[j].Kind); kr1 != kr2 {
			return kr1 < kr2
		}
		return diffs[i].Key < diffs[j].Key
	})
	return diffs
}

func classifySettingSeverity(canonicalKey string) Severity {
	short := strings.TrimPrefix(canonicalKey, "index.")
	switch {
	case short == "analysis" || strings.HasPrefix(short, "analysis."):
		return SeverityBreaking
	case short == "knn" || strings.HasPrefix(short, "knn.") || strings.HasPrefix(short, "knn_"):
		return SeverityBreaking
	case strings.HasPrefix(short, "blocks.read_only"):
		return SeverityBreaking
	case short == "number_of_shards",
		short == "number_of_replicas",
		short == "refresh_interval",
		short == "max_result_window":
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

func severityRank(sev Severity) int {
	switch sev {
	case SeverityBreaking:
		return 0
	case SeverityWarning:
		return 1
	default:
		return 2
	}
}

func mappingKindRank(kind MappingChangeKind) int {
	switch kind {
	case MappingTypeMismatch:
		return 0
	case MappingMetaChanged:
		return 1
	case MappingRemoved:
		return 2
	default:
		return 3
	}
}

func settingKindRank(kind SettingChangeKind) int {
	switch kind {
	case SettingChanged:
		return 0
	case SettingOnlyLeft:
		return 1
	default:
		return 2
	}
}

func sortedStringKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedBoolMapKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
