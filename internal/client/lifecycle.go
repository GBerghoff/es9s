package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

var canonicalBreakers = []string{
	"parent",
	"fielddata",
	"request",
	"in_flight_requests",
	"accounting",
}

// LifecycleError captures a single index stuck in an ILM (Elasticsearch) or ISM (OpenSearch) error state.
type LifecycleError struct {
	Index     string `json:"index"`
	Policy    string `json:"policy"`
	Phase     string `json:"phase,omitempty"`
	Action    string `json:"action,omitempty"`
	ErrorType string `json:"error_type,omitempty"`
	Reason    string `json:"reason"`
	Source    string `json:"source,omitempty"`
}

// CircuitBreakerStat captures JVM circuit breaker memory usage and trip count for one node.
type CircuitBreakerStat struct {
	NodeName       string  `json:"node_name"`
	Name           string  `json:"name"`
	LimitBytes     int64   `json:"limit_bytes"`
	EstimatedBytes int64   `json:"estimated_bytes"`
	Overhead       float64 `json:"overhead"`
	Tripped        int64   `json:"tripped"`
}

// SnapshotRepo describes a registered snapshot repository from `/_snapshot`.
type SnapshotRepo struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Location string `json:"location,omitempty"`
}

// SnapshotInfo represents a parsed snapshot entry from `/_cat/snapshots/<repo>`.
type SnapshotInfo struct {
	Repository       string `json:"repository"`
	ID               string `json:"id"`
	Status           string `json:"status"`
	StartEpoch       int64  `json:"start_epoch"`
	StartTime        string `json:"start_time,omitempty"`
	EndTime          string `json:"end_time,omitempty"`
	Duration         string `json:"duration,omitempty"`
	Indices          int    `json:"indices"`
	SuccessfulShards int    `json:"successful_shards"`
	FailedShards     int    `json:"failed_shards"`
	TotalShards      int    `json:"total_shards"`
}

// SLMInfo describes Elasticsearch Snapshot Lifecycle Management operational status.
type SLMInfo struct {
	OperationMode string `json:"operation_mode"`
}

func isUnsupportedStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone, http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func isEmptyJSONPayload(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) || bytes.Equal(trimmed, []byte("null"))
}

// LifecycleErrors queries Elasticsearch ILM (`/_all/_ilm/explain?only_errors=true`) or OpenSearch ISM
// (`/_plugins/_ism/explain`, fallback `/_opendistro/_ism/explain`) for indices stuck in lifecycle errors.
func (c *Client) LifecycleErrors(ctx context.Context) ([]LifecycleError, error) {
	return c.LifecycleErrorsForFlavor(ctx, FlavorUnknown)
}

// LifecycleErrorsForFlavor queries lifecycle errors tailored to the known cluster flavor.
func (c *Client) LifecycleErrorsForFlavor(ctx context.Context, flavor Flavor) ([]LifecycleError, error) {
	if flavor == FlavorOpenSearch {
		return c.fetchISMErrors(ctx)
	}

	errs, matchedILM, err := c.fetchILMErrors(ctx)
	if err != nil {
		if flavor == FlavorUnknown && IsHTTPForbidden(err) {
			ismErrs, matchedISM, ismErr := c.fetchISMErrorsWithMatch(ctx)
			if ismErr == nil && matchedISM {
				return ismErrs, nil
			}
			if ismErr != nil && !IsHTTPForbidden(ismErr) {
				return nil, ismErr
			}
		}
		return nil, err
	}
	if matchedILM || flavor == FlavorElasticsearch {
		return errs, nil
	}
	return c.fetchISMErrors(ctx)
}

func (c *Client) fetchILMErrors(ctx context.Context) ([]LifecycleError, bool, error) {
	reqPath := "/_all/_ilm/explain?only_errors=true"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, false, err
	}
	if status == http.StatusNotFound {
		const legacyPath = "/_ilm/explain?only_errors=true"
		lStatus, _, lBytes, _, lErr := c.doHTTP(ctx, "GET", legacyPath, nil)
		if lErr != nil {
			return nil, false, lErr
		}
		reqPath, status, respBytes = legacyPath, lStatus, lBytes
	}
	if isUnsupportedStatus(status) {
		return []LifecycleError{}, false, nil
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, false, err
	}
	if isEmptyJSONPayload(respBytes) {
		return []LifecycleError{}, false, nil
	}

	var raw struct {
		Indices map[string]ilmIndexEntry `json:"indices"`
	}
	if err := json.Unmarshal(respBytes, &raw); err != nil {
		return nil, false, exitcode.New(exitcode.BadRequest, "decode _ilm/explain response", err)
	}
	if raw.Indices == nil {
		return []LifecycleError{}, false, nil
	}

	out := make([]LifecycleError, 0, len(raw.Indices))
	for idxName, entry := range raw.Indices {
		if lcErr, ok := c.convertILMEntry(idxName, entry); ok {
			out = append(out, lcErr)
		}
	}
	sortLifecycleErrors(out)
	return out, true, nil
}

type ilmIndexEntry struct {
	Index      string `json:"index"`
	Managed    bool   `json:"managed"`
	Policy     string `json:"policy"`
	Phase      string `json:"phase"`
	Action     string `json:"action"`
	Step       string `json:"step"`
	FailedStep string `json:"failed_step"`
	StepInfo   struct {
		Type     string `json:"type"`
		Reason   string `json:"reason"`
		Message  string `json:"message"`
		CausedBy *struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		} `json:"caused_by"`
	} `json:"step_info"`
}

func (c *Client) convertILMEntry(keyName string, entry ilmIndexEntry) (LifecycleError, bool) {
	if !entry.Managed {
		return LifecycleError{}, false
	}
	isErrStep := strings.EqualFold(strings.TrimSpace(entry.Step), "ERROR") ||
		strings.TrimSpace(entry.FailedStep) != ""
	if !isErrStep {
		return LifecycleError{}, false
	}

	idx := strings.TrimSpace(entry.Index)
	if idx == "" {
		idx = strings.TrimSpace(keyName)
	}
	reason := firstNonEmptyTrimmed(entry.StepInfo.Reason, entry.StepInfo.Message, entry.StepInfo.Type, entry.FailedStep)
	if entry.StepInfo.CausedBy != nil {
		cause := firstNonEmptyTrimmed(entry.StepInfo.CausedBy.Reason, entry.StepInfo.CausedBy.Type)
		if cause != "" && !strings.Contains(reason, cause) {
			if reason != "" {
				reason += " (caused_by: " + cause + ")"
			} else {
				reason = cause
			}
		}
	}
	errType := firstNonEmptyTrimmed(entry.StepInfo.Type, entry.FailedStep, "ilm_error")

	return LifecycleError{
		Index:     redact.SanitizeInline(c.scrub(idx)),
		Policy:    redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Policy))),
		Phase:     redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Phase))),
		Action:    redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Action))),
		ErrorType: redact.SanitizeInline(c.scrub(errType)),
		Reason:    redact.SanitizeInline(c.scrub(reason)),
		Source:    "ilm",
	}, true
}

type ismExplainAttempt struct {
	method string
	path   string
	body   []byte
}

func (c *Client) fetchISMErrors(ctx context.Context) ([]LifecycleError, error) {
	errs, _, err := c.fetchISMErrorsWithMatch(ctx)
	return errs, err
}

func (c *Client) fetchISMErrorsWithMatch(ctx context.Context) ([]LifecycleError, bool, error) {
	attempts := []ismExplainAttempt{
		{method: "POST", path: "/_plugins/_ism/explain", body: []byte(`{"filter":{"failed":true}}`)},
		{method: "GET", path: "/_plugins/_ism/explain"},
		{method: "GET", path: "/_opendistro/_ism/explain"},
	}
	for _, att := range attempts {
		status, _, respBytes, _, err := c.doHTTP(ctx, att.method, att.path, att.body)
		if err != nil {
			return nil, false, err
		}
		if isUnsupportedStatus(status) {
			continue
		}
		if err := c.mapHTTPError(status, respBytes, att.path); err != nil {
			return nil, false, err
		}
		if len(bytes.TrimSpace(respBytes)) == 0 {
			continue
		}
		if isEmptyJSONPayload(respBytes) {
			return []LifecycleError{}, true, nil
		}
		errs, perr := c.parseISMExplain(respBytes)
		return errs, true, perr
	}
	return []LifecycleError{}, false, nil
}

type ismIndexEntry struct {
	Index          string          `json:"index"`
	PolicyID       FlexString      `json:"policy_id"`
	PluginPolicyID FlexString      `json:"index.plugins.index_state_management.policy_id"`
	ODPolicyID     FlexString      `json:"index.opendistro.index_state_management.policy_id"`
	State          json.RawMessage `json:"state"`
	Action         json.RawMessage `json:"action"`
	Step           json.RawMessage `json:"step"`
	RetryInfo      ismRetryInfo    `json:"retry_info"`
	Info           ismInfoBlock    `json:"info"`
	Enabled        *bool           `json:"enabled"`
}

type ismRetryInfo struct {
	Failed bool `json:"failed"`
}

type ismInfoBlock struct {
	Failed  bool   `json:"failed"`
	Type    string `json:"type"`
	Message string `json:"message"`
	Cause   string `json:"cause"`
}

func (c *Client) parseISMExplain(respBytes []byte) ([]LifecycleError, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(respBytes, &top); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _ism/explain response", err)
	}

	out := make([]LifecycleError, 0, len(top))
	for key, rawVal := range top {
		if key == "total_managed_indices" {
			continue
		}
		trimmed := bytes.TrimSpace(rawVal)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var entry ismIndexEntry
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			continue
		}
		if lcErr, ok := c.convertISMEntry(key, entry); ok {
			out = append(out, lcErr)
		}
	}
	sortLifecycleErrors(out)
	return out, nil
}

func isISMDisabledFailure(entry ismIndexEntry) bool {
	if entry.Enabled == nil || *entry.Enabled {
		return false
	}
	if strings.TrimSpace(entry.Info.Cause) != "" {
		return true
	}
	lowerMsg := strings.ToLower(entry.Info.Message)
	return strings.Contains(lowerMsg, "fail") || strings.Contains(lowerMsg, "missing")
}

func (c *Client) convertISMEntry(keyName string, entry ismIndexEntry) (LifecycleError, bool) {
	actionName, actionFailed := parseISMNameAndFailed(entry.Action)
	stepName, stepFailed := parseISMStep(entry.Step)
	if !entry.Info.Failed && !entry.RetryInfo.Failed && !actionFailed && !stepFailed && !isISMDisabledFailure(entry) {
		return LifecycleError{}, false
	}

	idx := strings.TrimSpace(entry.Index)
	if idx == "" {
		idx = strings.TrimSpace(keyName)
	}
	policy := firstNonEmptyTrimmed(
		string(entry.PolicyID),
		string(entry.PluginPolicyID),
		string(entry.ODPolicyID),
	)
	phase, _ := parseISMNameAndFailed(entry.State)
	action := firstNonEmptyTrimmed(actionName, stepName)

	msg := strings.TrimSpace(entry.Info.Message)
	cause := strings.TrimSpace(entry.Info.Cause)
	reason := msg
	if cause != "" && !strings.Contains(reason, cause) {
		if reason != "" {
			reason += ": " + cause
		} else {
			reason = cause
		}
	}
	if reason == "" {
		reason = firstNonEmptyTrimmed(entry.Info.Type, stepName, "ISM policy execution failed")
	}
	errType := firstNonEmptyTrimmed(entry.Info.Type, stepName, "ism_error")

	return LifecycleError{
		Index:     redact.SanitizeInline(c.scrub(idx)),
		Policy:    redact.SanitizeInline(c.scrub(policy)),
		Phase:     redact.SanitizeInline(c.scrub(phase)),
		Action:    redact.SanitizeInline(c.scrub(action)),
		ErrorType: redact.SanitizeInline(c.scrub(errType)),
		Reason:    redact.SanitizeInline(c.scrub(reason)),
		Source:    "ism",
	}, true
}

func parseISMNameAndFailed(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return strings.TrimSpace(s), false
		}
		return "", false
	}
	if trimmed[0] == '{' {
		var obj struct {
			Name   string `json:"name"`
			Failed bool   `json:"failed"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			return strings.TrimSpace(obj.Name), obj.Failed
		}
	}
	return "", false
}

func parseISMStep(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return strings.TrimSpace(s), false
		}
		return "", false
	}
	if trimmed[0] == '{' {
		var obj struct {
			Name       string `json:"name"`
			StepStatus string `json:"step_status"`
			Status     string `json:"status"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			failed := strings.EqualFold(strings.TrimSpace(obj.StepStatus), "failed") ||
				strings.EqualFold(strings.TrimSpace(obj.Status), "failed")
			return strings.TrimSpace(obj.Name), failed
		}
	}
	return "", false
}

func sortLifecycleErrors(items []LifecycleError) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Index != items[j].Index {
			return items[i].Index < items[j].Index
		}
		if items[i].Policy != items[j].Policy {
			return items[i].Policy < items[j].Policy
		}
		return items[i].Action < items[j].Action
	})
}

// NodeBreakers queries `/_nodes/stats/breaker` for per-node JVM circuit breaker limits, estimates, and trip counts.
func (c *Client) NodeBreakers(ctx context.Context) ([]CircuitBreakerStat, error) {
	const reqPath = "/_nodes/stats/breaker?filter_path=nodes.*.name,nodes.*.breakers"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(respBytes) {
		return []CircuitBreakerStat{}, nil
	}

	var raw struct {
		Nodes map[string]struct {
			Name     string `json:"name"`
			Breakers map[string]struct {
				LimitBytes     FlexString `json:"limit_size_in_bytes"`
				EstimatedBytes FlexString `json:"estimated_size_in_bytes"`
				Overhead       FlexString `json:"overhead"`
				Tripped        FlexString `json:"tripped"`
			} `json:"breakers"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(respBytes, &raw); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _nodes/stats/breaker response", err)
	}
	if len(raw.Nodes) == 0 {
		return []CircuitBreakerStat{}, nil
	}

	nodeIDs := make([]string, 0, len(raw.Nodes))
	for id := range raw.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Slice(nodeIDs, func(i, j int) bool {
		ni := firstNonEmptyTrimmed(raw.Nodes[nodeIDs[i]].Name, nodeIDs[i])
		nj := firstNonEmptyTrimmed(raw.Nodes[nodeIDs[j]].Name, nodeIDs[j])
		if ni != nj {
			return ni < nj
		}
		return nodeIDs[i] < nodeIDs[j]
	})

	out := make([]CircuitBreakerStat, 0, len(nodeIDs)*len(canonicalBreakers))
	for _, id := range nodeIDs {
		n := raw.Nodes[id]
		nodeName := redact.SanitizeInline(c.scrub(firstNonEmptyTrimmed(n.Name, id)))
		for _, bName := range canonicalBreakers {
			b, ok := n.Breakers[bName]
			if !ok {
				continue
			}
			out = append(out, CircuitBreakerStat{
				NodeName:       nodeName,
				Name:           bName,
				LimitBytes:     parseInt64(b.LimitBytes),
				EstimatedBytes: parseInt64(b.EstimatedBytes),
				Overhead:       parseFloat64(b.Overhead),
				Tripped:        parseInt64(b.Tripped),
			})
		}
	}
	return out, nil
}

// SnapshotRepos queries `GET /_snapshot` and returns registered snapshot repositories with secrets scrubbed.
func (c *Client) SnapshotRepos(ctx context.Context) ([]SnapshotRepo, error) {
	const reqPath = "/_snapshot"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return []SnapshotRepo{}, nil
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(respBytes) {
		return []SnapshotRepo{}, nil
	}

	var raw map[string]struct {
		Type     string                     `json:"type"`
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(respBytes, &raw); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _snapshot repositories response", err)
	}

	out := make([]SnapshotRepo, 0, len(raw))
	for name, repo := range raw {
		loc := c.extractRepoLocation(repo.Settings)
		out = append(out, SnapshotRepo{
			Name:     redact.SanitizeInline(c.scrub(strings.TrimSpace(name))),
			Type:     redact.SanitizeInline(c.scrub(strings.TrimSpace(repo.Type))),
			Location: loc,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (c *Client) extractRepoLocation(settings map[string]json.RawMessage) string {
	if len(settings) == 0 {
		return ""
	}
	location := decodeRawSettingString(settings["location"])
	bucket := decodeRawSettingString(settings["bucket"])
	container := decodeRawSettingString(settings["container"])
	repoURL := decodeRawSettingString(settings["url"])
	basePath := decodeRawSettingString(settings["base_path"])

	var rawLoc string
	switch {
	case location != "":
		rawLoc = location
	case bucket != "":
		rawLoc = joinBucketAndBasePath(bucket, basePath)
	case container != "":
		rawLoc = joinBucketAndBasePath(container, basePath)
	case repoURL != "":
		rawLoc = repoURL
	case basePath != "":
		rawLoc = basePath
	}
	if rawLoc == "" {
		return ""
	}

	settingSecrets := collectSensitiveRepoSettings(settings)
	scrubbed := c.scrub(redact.URL(rawLoc))
	scrubbed = redact.ScrubSecrets(scrubbed, settingSecrets...)
	return redact.SanitizeInline(scrubbed)
}

func joinBucketAndBasePath(bucket, basePath string) string {
	cleanBase := strings.Trim(strings.TrimSpace(basePath), "/")
	if cleanBase == "" {
		return bucket
	}
	return bucket + "/" + cleanBase
}

func decodeRawSettingString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] == '{' || trimmed[0] == '[' {
		return ""
	}
	var fs FlexString
	if err := json.Unmarshal(trimmed, &fs); err != nil {
		return ""
	}
	return strings.TrimSpace(string(fs))
}

func collectSensitiveRepoSettings(settings map[string]json.RawMessage) []string {
	var secrets []string
	for k, rawVal := range settings {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "location" || lower == "bucket" || lower == "container" || lower == "base_path" || lower == "url" || lower == "region" || lower == "endpoint" {
			continue
		}
		if isSensitiveRepoSettingKey(lower) {
			if val := decodeRawSettingString(rawVal); val != "" {
				secrets = append(secrets, val)
			}
		}
	}
	return secrets
}

func isSensitiveRepoSettingKey(lower string) bool {
	for _, tok := range []string{"secret", "password", "passwd", "token", "key", "credential", "sas", "auth"} {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// Snapshots queries `GET /_cat/snapshots/<repo>?format=json`.
// When repo is empty, `_all`, `*`, or a multi-repo/wildcard pattern, configured repositories
// from `SnapshotRepos` are filtered, queried per repository, and merged newest-first.
func (c *Client) Snapshots(ctx context.Context, repo string) ([]SnapshotInfo, error) {
	trimmed := strings.TrimSpace(repo)
	if trimmed == "" || trimmed == "_all" || trimmed == "*" || strings.ContainsAny(trimmed, "*?[,") {
		repos, err := c.SnapshotRepos(ctx)
		if err != nil {
			return nil, err
		}
		matched := filterClientSnapshotRepos(repos, trimmed)
		if len(matched) == 0 {
			return []SnapshotInfo{}, nil
		}
		return c.SnapshotsForRepos(ctx, matched)
	}

	out, err := c.fetchCatSnapshots(ctx, trimmed)
	if err != nil {
		return nil, err
	}
	SortSnapshotsNewestFirst(out)
	return out, nil
}

func filterClientSnapshotRepos(repos []SnapshotRepo, target string) []SnapshotRepo {
	if len(repos) == 0 {
		return nil
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || trimmed == "_all" || trimmed == "*" {
		return repos
	}
	patterns := strings.Split(trimmed, ",")
	out := make([]SnapshotRepo, 0, len(repos))
	for _, r := range repos {
		if matchClientRepoPatterns(r.Name, patterns) {
			out = append(out, r)
		}
	}
	return out
}

func matchClientRepoPatterns(repoName string, patterns []string) bool {
	cand := strings.ToLower(strings.TrimSpace(repoName))
	for _, p := range patterns {
		pat := strings.ToLower(strings.TrimSpace(p))
		if pat == "" {
			continue
		}
		if pat == "_all" || pat == "*" || cand == pat {
			return true
		}
		if strings.ContainsAny(pat, "*?[") {
			if ok, err := path.Match(pat, cand); err == nil && ok {
				return true
			}
		}
	}
	return false
}

// SnapshotsForRepos fetches and merges snapshots across the provided repositories, sorted newest-first.
func (c *Client) SnapshotsForRepos(ctx context.Context, repos []SnapshotRepo) ([]SnapshotInfo, error) {
	if len(repos) == 0 {
		return []SnapshotInfo{}, nil
	}
	var merged []SnapshotInfo
	seen := make(map[string]bool)
	for _, r := range repos {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			continue
		}
		snaps, err := c.fetchCatSnapshots(ctx, name)
		if err != nil {
			return nil, err
		}
		for _, s := range snaps {
			key := s.Repository + "\x00" + s.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, s)
		}
	}
	if merged == nil {
		return []SnapshotInfo{}, nil
	}
	SortSnapshotsNewestFirst(merged)
	return merged, nil
}

// SortSnapshotsNewestFirst sorts snapshots by StartEpoch descending, with deterministic tie-breakers.
func SortSnapshotsNewestFirst(snaps []SnapshotInfo) {
	sort.SliceStable(snaps, func(i, j int) bool {
		if snaps[i].StartEpoch != snaps[j].StartEpoch {
			return snaps[i].StartEpoch > snaps[j].StartEpoch
		}
		if snaps[i].StartTime != snaps[j].StartTime {
			return snaps[i].StartTime > snaps[j].StartTime
		}
		if snaps[i].ID != snaps[j].ID {
			return snaps[i].ID > snaps[j].ID
		}
		return snaps[i].Repository < snaps[j].Repository
	})
}

func escapeRepoTarget(target string) string {
	commaParts := strings.Split(strings.TrimSpace(target), ",")
	out := make([]string, 0, len(commaParts))
	for _, part := range commaParts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		starParts := strings.Split(trimmed, "*")
		for i, seg := range starParts {
			starParts[i] = url.PathEscape(seg)
		}
		out = append(out, strings.Join(starParts, "*"))
	}
	return strings.Join(out, ",")
}

func isMissingRepoError(status int, body []byte) bool {
	if status == http.StatusNotFound {
		return true
	}
	if status == http.StatusBadRequest {
		lower := strings.ToLower(string(body))
		return strings.Contains(lower, "repository_missing_exception")
	}
	return false
}

func (c *Client) fetchCatSnapshots(ctx context.Context, repoTarget string) ([]SnapshotInfo, error) {
	escaped := escapeRepoTarget(repoTarget)
	if escaped == "" {
		return []SnapshotInfo{}, nil
	}
	reqPath := "/_cat/snapshots/" + escaped + "?format=json"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if isMissingRepoError(status, respBytes) {
		return []SnapshotInfo{}, nil
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(respBytes) {
		return []SnapshotInfo{}, nil
	}

	var rows []struct {
		Repository       FlexString `json:"repository"`
		ID               FlexString `json:"id"`
		Snapshot         FlexString `json:"snapshot"`
		Status           FlexString `json:"status"`
		StartEpoch       FlexString `json:"start_epoch"`
		StartTime        FlexString `json:"start_time"`
		EndTime          FlexString `json:"end_time"`
		Duration         FlexString `json:"duration"`
		Indices          FlexString `json:"indices"`
		SuccessfulShards FlexString `json:"successful_shards"`
		FailedShards     FlexString `json:"failed_shards"`
		TotalShards      FlexString `json:"total_shards"`
	}
	if err := json.Unmarshal(respBytes, &rows); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _cat/snapshots response", err)
	}

	defaultRepo := ""
	if !strings.ContainsAny(repoTarget, ",*") && repoTarget != "_all" {
		defaultRepo = strings.TrimSpace(repoTarget)
	}

	out := make([]SnapshotInfo, 0, len(rows))
	for _, r := range rows {
		repoName := firstNonEmptyTrimmed(string(r.Repository), defaultRepo)
		snapID := firstNonEmptyTrimmed(string(r.ID), string(r.Snapshot))
		out = append(out, SnapshotInfo{
			Repository:       redact.SanitizeInline(c.scrub(repoName)),
			ID:               redact.SanitizeInline(c.scrub(snapID)),
			Status:           strings.ToUpper(redact.SanitizeInline(c.scrub(strings.TrimSpace(string(r.Status))))),
			StartEpoch:       parseInt64(r.StartEpoch),
			StartTime:        redact.SanitizeInline(normalizeCatDash(string(r.StartTime))),
			EndTime:          redact.SanitizeInline(normalizeCatDash(string(r.EndTime))),
			Duration:         redact.SanitizeInline(normalizeCatDash(string(r.Duration))),
			Indices:          parseInt(r.Indices),
			SuccessfulShards: parseInt(r.SuccessfulShards),
			FailedShards:     parseInt(r.FailedShards),
			TotalShards:      parseInt(r.TotalShards),
		})
	}
	return out, nil
}

// SLMStatus queries `GET /_slm/status` for Elasticsearch Snapshot Lifecycle Management operational mode.
// Clusters without SLM (such as OpenSearch or OSS distributions) return (nil, nil).
func (c *Client) SLMStatus(ctx context.Context) (*SLMInfo, error) {
	const reqPath = "/_slm/status"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if isUnsupportedStatus(status) {
		return nil, nil
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(respBytes) {
		return nil, nil
	}

	var raw struct {
		OperationMode string `json:"operation_mode"`
	}
	if err := json.Unmarshal(respBytes, &raw); err != nil {
		return nil, exitcode.New(exitcode.BadRequest, "decode _slm/status response", err)
	}
	mode := strings.ToUpper(redact.SanitizeInline(c.scrub(strings.TrimSpace(raw.OperationMode))))
	if mode == "" {
		return nil, nil
	}
	return &SLMInfo{OperationMode: mode}, nil
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
