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
	Left         TargetSummary `json:"left"`
	Right        TargetSummary `json:"right"`
	Identical    bool          `json:"identical"`
	ExitCode     int           `json:"exit_code"`
	Summary      DiffSummary   `json:"summary"`
	MappingDiffs []FieldDiff   `json:"mapping_diffs"`
	SettingDiffs []SettingDiff `json:"setting_diffs"`
	Warnings     []string      `json:"warnings,omitempty"`
}

// FieldMapping represents one flattened field extracted from a raw _mapping response.
type FieldMapping struct {
	Path           string
	Type           string
	Subfields      []string
	NestedParent   string
	Meta           string
	Analyzer       string
	SearchAnalyzer string
	Normalizer     string
	Similarity     string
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
	leftSide, err := ResolveSide(file, env, globalOv, leftIn)
	if err != nil {
		return ResolvedSide{}, ResolvedSide{}, err
	}
	rightSide, err := ResolveSide(file, env, globalOv, rightIn)
	if err != nil {
		return ResolvedSide{}, ResolvedSide{}, err
	}
	leftSide.Label, rightSide.Label = formatPairLabels(leftSide, rightSide)
	return leftSide, rightSide, nil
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
	globOrig, hasGlobOrig := globalTargetOrigin(env, globalOv)

	if sideProf != "" && sideURL == "" {
		ov.Profile = sideProf
		ov.URL = ""
		ov.CloudID = ""
		profOrig, hasProfOrig := lookupProfileOrigin(file, sideProf)
		var keepEnvKeys map[string]bool
		if file != nil {
			if p, ok := file.Profiles[sideProf]; ok {
				keepEnvKeys = profileSecretEnvKeys(p)
			}
		}
		if hasGlobOrig && (!hasProfOrig || !strings.EqualFold(globOrig, profOrig)) {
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
	var keepEnvKeys map[string]bool
	if file != nil {
		if p, ok := file.Profiles[sideProf]; ok {
			keepEnvKeys = profileSecretEnvKeys(p)
		}
	}
	sideOrig, hasSideOrig := parseOriginURL(sideURL)
	if hasGlobOrig && (!hasSideOrig || !strings.EqualFold(sideOrig, globOrig)) {
		clearOverridesAuth(&ov)
		sideEnv = maskCrossOriginEnv(env, true, keepEnvKeys)
	} else {
		sideEnv = maskCrossOriginEnv(env, false, keepEnvKeys)
	}
	return ov, sideEnv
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
				"ES9S_AWS_SIGV4":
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
	ov.Headers = nil
}

func globalTargetOrigin(env func(string) string, ov config.Overrides) (string, bool) {
	if strings.TrimSpace(ov.URL) != "" {
		return parseOriginURL(ov.URL)
	}
	if strings.TrimSpace(ov.CloudID) != "" {
		if parsed, err := config.ParseCloudID(ov.CloudID); err == nil {
			return parseOriginURL(parsed)
		}
		return "", true
	}
	if envURL := firstNonEmptyStr(env("ES9S_URL"), env("ES_URL"), env("ELASTICSEARCH_URL"), env("OPENSEARCH_URL")); envURL != "" {
		return parseOriginURL(envURL)
	}
	if envCID := firstNonEmptyStr(env("ES9S_CLOUD_ID"), env("ELASTIC_CLOUD_ID")); envCID != "" {
		if parsed, err := config.ParseCloudID(envCID); err == nil {
			return parseOriginURL(parsed)
		}
		return "", true
	}
	return "", false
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

	leftSummary := TargetSummary{Label: leftLabel, Profile: left.Profile, Index: left.Index}
	rightSummary := TargetSummary{Label: rightLabel, Profile: right.Profile, Index: right.Index}
	return CompareRaw(leftSummary, rightSummary, leftMappings, leftSettings, rightMappings, rightSettings, opts), nil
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
		if props, ok := typeMap["properties"].(map[string]any); ok {
			walkMappingProperties("", "", props, out)
		}
	}
}

func walkMappingProperties(prefix, nestedParent string, props map[string]any, out *[]FieldMapping) {
	keys := sortedStringKeys(props)
	for _, name := range keys {
		fullPath := name
		if prefix != "" {
			fullPath = prefix + "." + name
		}
		def, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		rawTyp, _ := def["type"].(string)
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
			NestedParent:   nestedParent,
			Meta:           meta,
			Analyzer:       an,
			SearchAnalyzer: searchAn,
			Normalizer:     norm,
			Similarity:     sim,
		})
		if hasNested {
			childNested := nestedParent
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
		if dims := formatMappingInt(def["dims"]); dims != "" {
			return fmt.Sprintf("dense_vector[%s]", dims)
		}
	case "knn_vector":
		if dims := formatMappingInt(def["dimension"]); dims != "" {
			return fmt.Sprintf("knn_vector[%s]", dims)
		}
	case "alias":
		if target, ok := def["path"].(string); ok && strings.TrimSpace(target) != "" {
			return "alias->" + strings.TrimSpace(target)
		}
	}
	return typ
}

func extractMappingMeta(rawTyp string, def map[string]any) (meta, analyzer, searchAnalyzer, normalizer, similarity string) {
	var parts []string
	if sim, ok := def["similarity"].(string); ok && strings.TrimSpace(sim) != "" {
		similarity = redact.SanitizeInline(strings.TrimSpace(sim))
		parts = append(parts, similarity)
	}
	if an, ok := def["analyzer"].(string); ok && strings.TrimSpace(an) != "" {
		analyzer = redact.SanitizeInline(strings.TrimSpace(an))
		parts = append(parts, "analyzer:"+analyzer)
	}
	if san, ok := def["search_analyzer"].(string); ok && strings.TrimSpace(san) != "" {
		searchAnalyzer = redact.SanitizeInline(strings.TrimSpace(san))
		parts = append(parts, "search_analyzer:"+searchAnalyzer)
	}
	if norm, ok := def["normalizer"].(string); ok && strings.TrimSpace(norm) != "" {
		normalizer = redact.SanitizeInline(strings.TrimSpace(norm))
		parts = append(parts, "norm:"+normalizer)
	}
	if ig := formatMappingInt(def["ignore_above"]); ig != "" {
		parts = append(parts, "ignore_above:"+ig)
	}
	if rawTyp == "date" {
		if fmtStr, ok := def["format"].(string); ok && strings.TrimSpace(fmtStr) != "" {
			parts = append(parts, redact.SanitizeInline(strings.TrimSpace(fmtStr)))
		}
	}
	meta = strings.Join(parts, " · ")
	return meta, analyzer, searchAnalyzer, normalizer, similarity
}

func extractMappingSubfields(def map[string]any) []string {
	fieldsObj, ok := def["fields"].(map[string]any)
	if !ok || len(fieldsObj) == 0 {
		return nil
	}
	sfKeys := sortedStringKeys(fieldsObj)
	subfields := make([]string, 0, len(sfKeys))
	for _, sf := range sfKeys {
		sfDef, ok := fieldsObj[sf].(map[string]any)
		if !ok {
			subfields = append(subfields, sf)
			continue
		}
		sfType, _ := sfDef["type"].(string)
		if sfType == "" {
			subfields = append(subfields, sf)
			continue
		}
		entry := sf + ":" + sfType
		if sfAn, ok := sfDef["analyzer"].(string); ok && strings.TrimSpace(sfAn) != "" {
			entry += "(" + redact.SanitizeInline(strings.TrimSpace(sfAn)) + ")"
		} else if sfNorm, ok := sfDef["normalizer"].(string); ok && strings.TrimSpace(sfNorm) != "" {
			entry += "(" + redact.SanitizeInline(strings.TrimSpace(sfNorm)) + ")"
		}
		subfields = append(subfields, entry)
	}
	return subfields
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

type fieldAccumulator struct {
	types         map[string]bool
	subfields     map[string]bool
	nestedParents map[string]bool
	metas         map[string]bool
	analyzers     map[string]bool
	searchAnalyz  map[string]bool
	normalizers   map[string]bool
	similarities  map[string]bool
}

func newFieldAccumulator() *fieldAccumulator {
	return &fieldAccumulator{
		types:         make(map[string]bool),
		subfields:     make(map[string]bool),
		nestedParents: make(map[string]bool),
		metas:         make(map[string]bool),
		analyzers:     make(map[string]bool),
		searchAnalyz:  make(map[string]bool),
		normalizers:   make(map[string]bool),
		similarities:  make(map[string]bool),
	}
}

func mergeFieldMappings(entries []FieldMapping) []FieldMapping {
	if len(entries) == 0 {
		return nil
	}
	byPath := make(map[string]*fieldAccumulator, len(entries))
	for _, m := range entries {
		acc, ok := byPath[m.Path]
		if !ok {
			acc = newFieldAccumulator()
			byPath[m.Path] = acc
		}
		for _, part := range strings.Split(m.Type, "|") {
			if part != "" {
				acc.types[part] = true
			}
		}
		for _, sf := range m.Subfields {
			if sf != "" {
				acc.subfields[sf] = true
			}
		}
		addNonEmptySet(acc.nestedParents, m.NestedParent)
		addNonEmptySet(acc.metas, m.Meta)
		addNonEmptySet(acc.analyzers, m.Analyzer)
		addNonEmptySet(acc.searchAnalyz, m.SearchAnalyzer)
		addNonEmptySet(acc.normalizers, m.Normalizer)
		addNonEmptySet(acc.similarities, m.Similarity)
	}

	out := make([]FieldMapping, 0, len(byPath))
	for path, acc := range byPath {
		out = append(out, FieldMapping{
			Path:           path,
			Type:           strings.Join(sortedBoolMapKeys(acc.types), "|"),
			Subfields:      sortedBoolMapKeys(acc.subfields),
			NestedParent:   strings.Join(sortedBoolMapKeys(acc.nestedParents), "|"),
			Meta:           strings.Join(sortedBoolMapKeys(acc.metas), "|"),
			Analyzer:       strings.Join(sortedBoolMapKeys(acc.analyzers), "|"),
			SearchAnalyzer: strings.Join(sortedBoolMapKeys(acc.searchAnalyz), "|"),
			Normalizer:     strings.Join(sortedBoolMapKeys(acc.normalizers), "|"),
			Similarity:     strings.Join(sortedBoolMapKeys(acc.similarities), "|"),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func addNonEmptySet(set map[string]bool, val string) {
	if val != "" {
		set[val] = true
	}
}

func diffFieldMappings(left, right []FieldMapping) []FieldDiff {
	leftMap := make(map[string]FieldMapping, len(left))
	for _, f := range left {
		leftMap[f.Path] = f
	}
	rightMap := make(map[string]FieldMapping, len(right))
	for _, f := range right {
		rightMap[f.Path] = f
	}

	pathSet := make(map[string]bool, len(left)+len(right))
	for _, f := range left {
		pathSet[f.Path] = true
	}
	for _, f := range right {
		pathSet[f.Path] = true
	}
	paths := sortedBoolMapKeys(pathSet)

	diffs := make([]FieldDiff, 0)
	for _, p := range paths {
		lf, inL := leftMap[p]
		rf, inR := rightMap[p]
		if inL && !inR {
			diffs = append(diffs, FieldDiff{
				Path:          p,
				Kind:          MappingRemoved,
				Severity:      SeverityWarning,
				LeftType:      lf.Type,
				LeftSubfields: lf.Subfields,
				LeftMeta:      lf.Meta,
				LeftNested:    lf.NestedParent,
			})
			continue
		}
		if !inL && inR {
			diffs = append(diffs, FieldDiff{
				Path:           p,
				Kind:           MappingAdded,
				Severity:       SeverityInfo,
				RightType:      rf.Type,
				RightSubfields: rf.Subfields,
				RightMeta:      rf.Meta,
				RightNested:    rf.NestedParent,
			})
			continue
		}
		if fd, changed := compareSingleField(lf, rf); changed {
			diffs = append(diffs, fd)
		}
	}

	sort.Slice(diffs, func(i, j int) bool {
		if sr1, sr2 := severityRank(diffs[i].Severity), severityRank(diffs[j].Severity); sr1 != sr2 {
			return sr1 < sr2
		}
		if kr1, kr2 := mappingKindRank(diffs[i].Kind), mappingKindRank(diffs[j].Kind); kr1 != kr2 {
			return kr1 < kr2
		}
		return diffs[i].Path < diffs[j].Path
	})
	return diffs
}

func compareSingleField(lf, rf FieldMapping) (FieldDiff, bool) {
	if lf.Type != rf.Type || lf.NestedParent != rf.NestedParent {
		detail := ""
		if lf.Type == rf.Type && lf.NestedParent != rf.NestedParent {
			detail = fmt.Sprintf("nested scope %s -> %s", formatNestedScope(lf.NestedParent), formatNestedScope(rf.NestedParent))
		}
		return FieldDiff{
			Path:        lf.Path,
			Kind:        MappingTypeMismatch,
			Severity:    SeverityBreaking,
			LeftType:    lf.Type,
			RightType:   rf.Type,
			LeftNested:  lf.NestedParent,
			RightNested: rf.NestedParent,
			Detail:      detail,
		}, true
	}

	subChanged := !equalStringSlices(lf.Subfields, rf.Subfields)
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
	if subfieldAnalyzerOrTypeChanged(lf.Subfields, rf.Subfields) {
		return SeverityBreaking
	}
	return SeverityWarning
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
		case !strings.Contains(tok, ":") && f.Type != "date":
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
			leftByName[name] = rest
		}
	}
	for _, entry := range rightSF {
		name, rest, ok := strings.Cut(entry, ":")
		if ok {
			if lRest, exists := leftByName[name]; exists && lRest != rest {
				return true
			}
		}
	}
	return false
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
		if ok && name == typ {
			out = append(out, name)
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

	for _, idxName := range idxNames {
		idxObj, ok := raw[idxName].(map[string]any)
		if !ok {
			continue
		}
		flat := make(map[string]string)
		if settingsObj, ok := idxObj["settings"].(map[string]any); ok {
			flattenSettingsNode("", settingsObj, flat)
		}
		validIdxNames = append(validIdxNames, idxName)
		perIndex = append(perIndex, flat)
	}

	if len(perIndex) == 0 {
		return map[string]string{}, nil
	}
	if len(perIndex) == 1 {
		return perIndex[0], nil
	}

	return mergeMultiIndexSettings(sideName, validIdxNames, perIndex)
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
		"history.uuid":
		return true
	}
	return strings.HasPrefix(shortKey, "history.uuid.") ||
		shortKey == "resize" || strings.HasPrefix(shortKey, "resize.") ||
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

func mergeMultiIndexSettings(sideName string, idxNames []string, perIndex []map[string]string) (map[string]string, []string) {
	allKeySet := make(map[string]bool)
	for _, m := range perIndex {
		for k := range m {
			allKeySet[k] = true
		}
	}
	allKeys := sortedBoolMapKeys(allKeySet)

	merged := make(map[string]string, len(allKeys))
	var warnings []string

	for _, k := range allKeys {
		distinct := make(map[string]bool)
		repVal := ""
		repIdx := ""
		for i, m := range perIndex {
			if v, ok := m[k]; ok {
				distinct[v] = true
				repVal = v
				repIdx = idxNames[i]
			} else {
				distinct["<unset>"] = true
			}
		}
		merged[k] = repVal
		if len(distinct) > 1 {
			vals := sortedBoolMapKeys(distinct)
			warnings = append(warnings, fmt.Sprintf(
				"%s settings conflict on %q across %d backing indices (%s; using %s=%s)",
				sideName, k, len(idxNames), strings.Join(vals, " vs "), repIdx, repVal,
			))
		}
	}
	return merged, warnings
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
