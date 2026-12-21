package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/GBerghoff/es9s/internal/exitcode"
	"github.com/GBerghoff/es9s/internal/redact"
)

var canonicalBreakers = []string{
	"parent",
	"fielddata",
	"request",
	"inflight_requests",
	"in_flight_requests",
	"accounting",
	"eql_sequence",
	"model_inference",
	"knn",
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

// SnapshotShardFailure captures a single shard-level failure recorded on a PARTIAL or FAILED snapshot.
type SnapshotShardFailure struct {
	Index   string `json:"index"`
	ShardID int    `json:"shard_id"`
	Reason  string `json:"reason"`
	Status  string `json:"status,omitempty"`
}

// SnapshotInfo represents a parsed snapshot entry from `/_cat/snapshots/<repo>` enriched with snapshot detail metadata.
type SnapshotInfo struct {
	Repository         string                 `json:"repository"`
	ID                 string                 `json:"id"`
	Status             string                 `json:"status"`
	StartEpoch         int64                  `json:"start_epoch"`
	StartTime          string                 `json:"start_time,omitempty"`
	EndTime            string                 `json:"end_time,omitempty"`
	Duration           string                 `json:"duration,omitempty"`
	Indices            int                    `json:"indices"`
	IndexNames         []string               `json:"index_names,omitempty"`
	DataStreams        []string               `json:"data_streams,omitempty"`
	IncludeGlobalState *bool                  `json:"include_global_state,omitempty"`
	SuccessfulShards   int                    `json:"successful_shards"`
	FailedShards       int                    `json:"failed_shards"`
	TotalShards        int                    `json:"total_shards"`
	FailedIndices      []string               `json:"failed_indices,omitempty"`
	Failures           []SnapshotShardFailure `json:"failures,omitempty"`
}

// SLMPolicyInfo summarizes a single Elasticsearch SLM or OpenSearch Snapshot Management policy.
type SLMPolicyInfo struct {
	Name                string   `json:"name"`
	Schedule            string   `json:"schedule,omitempty"`
	Repository          string   `json:"repository,omitempty"`
	Indices             []string `json:"indices,omitempty"`
	Enabled             *bool    `json:"enabled,omitempty"`
	Source              string   `json:"source,omitempty"`
	LastExecutionStatus string   `json:"last_execution_status,omitempty"`
	LastExecutionTime   int64    `json:"last_execution_time,omitempty"`
}

// SnapshotPolicyInfo is an alias for SLMPolicyInfo covering Elasticsearch SLM
// and OpenSearch Snapshot Management policies.
type SnapshotPolicyInfo = SLMPolicyInfo

// SLMInfo describes Elasticsearch SLM or OpenSearch Snapshot Management operational status and policies.
type SLMInfo struct {
	OperationMode string          `json:"operation_mode"`
	Source        string          `json:"source,omitempty"`
	Warning       string          `json:"warning,omitempty"`
	PolicyCount   *int            `json:"policy_count,omitempty"`
	Policies      []SLMPolicyInfo `json:"policies,omitempty"`
}

// IndexAliasBinding captures an alias attached to an index and its explicit is_write_index state.
type IndexAliasBinding struct {
	Alias        string
	Index        string
	IsWriteIndex *bool
}

// IndexRolloverConfig captures ILM or ISM rollover configuration attached to an index.
type IndexRolloverConfig struct {
	Index              string
	Source             string // "ilm" or "ism"
	Policy             string
	RolloverAlias      string
	PolicyHasRollover  bool
	RolloverConditions string
	IndexingComplete   bool
	RolloverSkip       bool
}

// IndexOperationalSnapshot bundles user index open/close states, write blocks, aliases,
// immutability markers, rollover lifecycle configs, and template patterns for cluster-wide operational checks.
type IndexOperationalSnapshot struct {
	Indices          []IndexInfo
	Aliases          []IndexAliasBinding
	WriteBlocks      map[string][]string
	ImmutableIndices map[string]bool
	RolloverConfigs  []IndexRolloverConfig
	TemplatePatterns []string
	TemplatesChecked bool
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

func (c *Client) doISMExplain(ctx context.Context, method, basePath string, body []byte) (int, []byte, error) {
	sizedPath := basePath + "?size=1000"
	status, _, respBytes, _, err := c.doHTTP(ctx, method, sizedPath, body)
	if err == nil && status == http.StatusBadRequest {
		var plainStatus int
		var plainBytes []byte
		var plainErr error
		plainStatus, _, plainBytes, _, plainErr = c.doHTTP(ctx, method, basePath, body)
		if plainErr != nil || plainStatus != http.StatusBadRequest {
			return plainStatus, plainBytes, plainErr
		}
	}
	return status, respBytes, err
}

func (c *Client) fetchISMErrorsWithMatch(ctx context.Context) ([]LifecycleError, bool, error) {
	attempts := []ismExplainAttempt{
		{method: "POST", path: "/_plugins/_ism/explain", body: []byte(`{"filter":{"failed":true}}`)},
		{method: "GET", path: "/_plugins/_ism/explain"},
		{method: "GET", path: "/_opendistro/_ism/explain"},
	}
	for _, att := range attempts {
		status, respBytes, err := c.doISMExplain(ctx, att.method, att.path, att.body)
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
	canonicalSet := make(map[string]struct{}, len(canonicalBreakers))
	for _, bName := range canonicalBreakers {
		canonicalSet[bName] = struct{}{}
	}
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
		var extraNames []string
		for bName, b := range n.Breakers {
			if _, isCanon := canonicalSet[bName]; isCanon {
				continue
			}
			if parseInt64(b.Tripped) > 0 || parseInt64(b.LimitBytes) > 0 {
				extraNames = append(extraNames, bName)
			}
		}
		sort.Strings(extraNames)
		for _, bName := range extraNames {
			b := n.Breakers[bName]
			out = append(out, CircuitBreakerStat{
				NodeName:       nodeName,
				Name:           redact.SanitizeInline(c.scrub(strings.TrimSpace(bName))),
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
	repoNames := make([]string, 0, len(repos))
	for _, r := range repos {
		if name := strings.TrimSpace(r.Name); name != "" {
			repoNames = append(repoNames, name)
		}
	}
	if len(repoNames) == 0 {
		return []SnapshotInfo{}, nil
	}

	results := make([][]SnapshotInfo, len(repoNames))
	if len(repoNames) == 1 {
		snaps, err := c.fetchCatSnapshots(ctx, repoNames[0])
		if err != nil {
			return nil, err
		}
		results[0] = snaps
	} else {
		errs := make([]error, len(repoNames))
		subCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i, name := range repoNames {
			wg.Add(1)
			go func(idx int, repoName string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-subCtx.Done():
					return
				}
				defer func() { <-sem }()

				snaps, err := c.fetchCatSnapshots(subCtx, repoName)
				if err != nil {
					errs[idx] = err
					cancel()
					return
				}
				results[idx] = snaps
			}(i, name)
		}
		wg.Wait()

		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
	}

	total := 0
	for _, snaps := range results {
		total += len(snaps)
	}
	if total == 0 {
		return []SnapshotInfo{}, nil
	}

	merged := make([]SnapshotInfo, 0, total)
	seen := make(map[string]bool, total)
	for _, snaps := range results {
		for _, s := range snaps {
			key := s.Repository + "\x00" + s.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, s)
		}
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
	SortSnapshotsNewestFirst(out)
	if len(out) > 0 && defaultRepo != "" {
		c.enrichSnapshotsFromDetail(ctx, escaped, out)
	}
	return out, nil
}

const (
	maxSnapshotDetailAllThreshold = 25
	maxSnapshotDetailFailedExtra  = 10
	snapshotDetailQueryParams     = "?ignore_unavailable=true&filter_path=snapshots.snapshot,snapshots.indices,snapshots.data_streams,snapshots.include_global_state,snapshots.failures"
)

func selectSnapshotDetailTarget(snaps []SnapshotInfo) string {
	if len(snaps) <= maxSnapshotDetailAllThreshold {
		return "_all"
	}
	escapedIDs := make([]string, 0, maxSnapshotDetailAllThreshold+maxSnapshotDetailFailedExtra)
	seen := make(map[string]bool, maxSnapshotDetailAllThreshold+maxSnapshotDetailFailedExtra)
	addID := func(id string) bool {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || strings.Contains(trimmed, redact.RedactedValue) || seen[trimmed] {
			return false
		}
		seen[trimmed] = true
		escapedIDs = append(escapedIDs, url.PathEscape(trimmed))
		return true
	}

	for i := 0; i < maxSnapshotDetailAllThreshold && i < len(snaps); i++ {
		addID(snaps[i].ID)
	}
	extraFailed := 0
	for i := maxSnapshotDetailAllThreshold; i < len(snaps) && extraFailed < maxSnapshotDetailFailedExtra; i++ {
		st := snaps[i].Status
		if st == "FAILED" || st == "PARTIAL" || snaps[i].FailedShards > 0 {
			if addID(snaps[i].ID) {
				extraFailed++
			}
		}
	}
	return strings.Join(escapedIDs, ",")
}

func (c *Client) enrichSnapshotsFromDetail(ctx context.Context, escapedRepo string, snaps []SnapshotInfo) {
	target := selectSnapshotDetailTarget(snaps)
	if target == "" {
		return
	}
	reqPath := "/_snapshot/" + escapedRepo + "/" + target + snapshotDetailQueryParams
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err == nil && status == http.StatusBadRequest && target == "_all" {
		status, _, respBytes, _, err = c.doHTTP(ctx, "GET", "/_snapshot/"+escapedRepo+"/_all", nil)
	}
	if err != nil || status != http.StatusOK || isEmptyJSONPayload(respBytes) {
		return
	}
	var detail struct {
		Snapshots []struct {
			Snapshot           string   `json:"snapshot"`
			Indices            []string `json:"indices"`
			DataStreams        []string `json:"data_streams"`
			IncludeGlobalState *bool    `json:"include_global_state"`
			Failures           []struct {
				Index   string     `json:"index"`
				ShardID FlexString `json:"shard_id"`
				Reason  string     `json:"reason"`
				Status  string     `json:"status"`
			} `json:"failures"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal(respBytes, &detail); err != nil || len(detail.Snapshots) == 0 {
		return
	}
	byID := make(map[string]int, len(snaps))
	for i := range snaps {
		byID[snaps[i].ID] = i
	}
	for _, ds := range detail.Snapshots {
		id := redact.SanitizeInline(c.scrub(strings.TrimSpace(ds.Snapshot)))
		idx, ok := byID[id]
		if !ok {
			continue
		}
		if len(ds.Indices) > 0 {
			names := c.cleanSortedNames(ds.Indices)
			snaps[idx].IndexNames = names
			if snaps[idx].Indices == 0 {
				snaps[idx].Indices = len(names)
			}
		}
		if len(ds.DataStreams) > 0 {
			snaps[idx].DataStreams = c.cleanSortedNames(ds.DataStreams)
		}
		if ds.IncludeGlobalState != nil {
			v := *ds.IncludeGlobalState
			snaps[idx].IncludeGlobalState = &v
		}
		if len(ds.Failures) > 0 {
			failedSet := make(map[string]struct{}, len(ds.Failures))
			for _, f := range ds.Failures {
				cleanIdx := redact.SanitizeInline(c.scrub(strings.TrimSpace(f.Index)))
				if cleanIdx != "" {
					failedSet[cleanIdx] = struct{}{}
				}
			}
			if len(failedSet) > 0 {
				failedIndices := make([]string, 0, len(failedSet))
				for fi := range failedSet {
					failedIndices = append(failedIndices, fi)
				}
				sort.Strings(failedIndices)
				snaps[idx].FailedIndices = failedIndices
			}

			limit := min(len(ds.Failures), 10)
			failures := make([]SnapshotShardFailure, 0, limit)
			for i := 0; i < limit; i++ {
				f := ds.Failures[i]
				failures = append(failures, SnapshotShardFailure{
					Index:   redact.SanitizeInline(c.scrub(strings.TrimSpace(f.Index))),
					ShardID: parseInt(f.ShardID),
					Reason:  redact.SanitizeInline(c.scrub(strings.TrimSpace(f.Reason))),
					Status:  redact.SanitizeInline(c.scrub(strings.TrimSpace(f.Status))),
				})
			}
			snaps[idx].Failures = failures
		}
	}
}

func (c *Client) cleanSortedNames(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(item)))
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	sort.Strings(out)
	return out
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

// SLMDetails queries Elasticsearch SLM (`/_slm/status` and `/_slm/policy`), falling back
// to OpenSearch Snapshot Management (`/_plugins/_sm/policies`) when SLM is unavailable.
func (c *Client) SLMDetails(ctx context.Context) (*SLMInfo, error) {
	return c.SLMDetailsForFlavor(ctx, FlavorUnknown)
}

// SLMDetailsForFlavor queries Elasticsearch SLM or OpenSearch Snapshot Management policies
// tailored to the known cluster flavor.
func (c *Client) SLMDetailsForFlavor(ctx context.Context, flavor Flavor) (*SLMInfo, error) {
	if flavor == FlavorOpenSearch {
		return c.fetchOpenSearchSMDetails(ctx)
	}

	var (
		info     *SLMInfo
		infoErr  error
		policies []SLMPolicyInfo
		hasPol   bool
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		info, infoErr = c.SLMStatus(ctx)
	}()
	go func() {
		defer wg.Done()
		policies, hasPol = c.fetchSLMPolicies(ctx)
	}()
	wg.Wait()

	if infoErr != nil {
		if flavor == FlavorUnknown && (IsHTTPForbidden(infoErr) || exitcode.CodeOf(infoErr) == exitcode.Auth) {
			smInfo, smErr := c.fetchOpenSearchSMDetails(ctx)
			if smErr != nil || smInfo != nil {
				return smInfo, smErr
			}
		}
		if IsHTTPForbidden(infoErr) {
			return nil, nil
		}
		return nil, infoErr
	}
	if info == nil && !hasPol {
		if flavor == FlavorElasticsearch {
			return nil, nil
		}
		return c.fetchOpenSearchSMDetails(ctx)
	}
	if info == nil {
		info = &SLMInfo{OperationMode: "UNKNOWN"}
	}
	info.Source = "slm"
	if hasPol {
		cnt := len(policies)
		info.PolicyCount = &cnt
		info.Policies = policies
	}
	return info, nil
}

func (c *Client) fetchSLMPolicies(ctx context.Context) ([]SLMPolicyInfo, bool) {
	const reqPath = "/_slm/policy"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil || status != http.StatusOK {
		return nil, false
	}
	trimmed := bytes.TrimSpace(respBytes)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	if bytes.Equal(trimmed, []byte("{}")) {
		return []SLMPolicyInfo{}, true
	}
	var raw map[string]struct {
		Policy struct {
			Schedule   string `json:"schedule"`
			Repository string `json:"repository"`
			Config     struct {
				Indices []string `json:"indices"`
			} `json:"config"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, false
	}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]SLMPolicyInfo, 0, len(names))
	for _, name := range names {
		entry := raw[name].Policy
		var idxs []string
		for _, ix := range entry.Config.Indices {
			clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(ix)))
			if clean != "" {
				idxs = append(idxs, clean)
			}
		}
		out = append(out, SLMPolicyInfo{
			Name:       redact.SanitizeInline(c.scrub(strings.TrimSpace(name))),
			Schedule:   redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Schedule))),
			Repository: redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Repository))),
			Indices:    idxs,
			Source:     "slm",
		})
	}
	return out, true
}

func (c *Client) fetchOpenSearchSMDetails(ctx context.Context) (*SLMInfo, error) {
	const reqPath = "/_plugins/_sm/policies"
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil {
		return nil, err
	}
	if isUnsupportedStatus(status) {
		return nil, nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return &SLMInfo{
			OperationMode: "UNKNOWN",
			Source:        "sm",
			Warning:       fmt.Sprintf("insufficient permissions for %s (HTTP %d)", reqPath, status),
		}, nil
	}
	if err := c.mapHTTPError(status, respBytes, reqPath); err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(respBytes) {
		zero := 0
		return &SLMInfo{OperationMode: "RUNNING", Source: "sm", PolicyCount: &zero, Policies: []SLMPolicyInfo{}}, nil
	}

	policies, ok := c.parseOpenSearchSMPolicies(respBytes)
	if !ok {
		return nil, nil
	}
	mode := "RUNNING"
	if len(policies) > 0 {
		anyEnabled := false
		for _, p := range policies {
			if p.Enabled == nil || *p.Enabled {
				anyEnabled = true
				break
			}
		}
		if !anyEnabled {
			mode = "STOPPED"
		}
	}
	cnt := len(policies)
	return &SLMInfo{
		OperationMode: mode,
		Source:        "sm",
		PolicyCount:   &cnt,
		Policies:      policies,
	}, nil
}

type smExecutionMeta struct {
	Status    string     `json:"status"`
	StartTime FlexString `json:"start_time"`
	EndTime   FlexString `json:"end_time"`
}

func (c *Client) parseOpenSearchSMPolicies(respBytes []byte) ([]SLMPolicyInfo, bool) {
	var raw struct {
		Policies []struct {
			ID              string           `json:"_id"`
			PolicyID        string           `json:"policy_id"`
			LatestExecution *smExecutionMeta `json:"latest_execution"`
			LastExecution   *smExecutionMeta `json:"last_execution"`
			SMPolicy        *struct {
				Name            string     `json:"name"`
				Enabled         *bool      `json:"enabled"`
				LastUpdatedTime FlexString `json:"last_updated_time"`
				Creation        struct {
					Schedule        json.RawMessage  `json:"schedule"`
					LatestExecution *smExecutionMeta `json:"latest_execution"`
					LastExecution   *smExecutionMeta `json:"last_execution"`
				} `json:"creation"`
				SnapshotConfig struct {
					Indices    json.RawMessage `json:"indices"`
					Repository string          `json:"repository"`
				} `json:"snapshot_config"`
				LatestExecution *smExecutionMeta `json:"latest_execution"`
				LastExecution   *smExecutionMeta `json:"last_execution"`
			} `json:"sm_policy"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(respBytes, &raw); err != nil || raw.Policies == nil {
		return nil, false
	}

	out := make([]SLMPolicyInfo, 0, len(raw.Policies))
	for _, item := range raw.Policies {
		name := strings.TrimSpace(item.PolicyID)
		if name == "" {
			name = strings.TrimSpace(item.ID)
		}
		var (
			enabled    *bool
			schedule   string
			repository string
			indices    []string
			execMeta   = firstNonNilSMExec(item.LatestExecution, item.LastExecution)
		)
		if item.SMPolicy != nil {
			if n := strings.TrimSpace(item.SMPolicy.Name); n != "" {
				name = n
			}
			if item.SMPolicy.Enabled != nil {
				v := *item.SMPolicy.Enabled
				enabled = &v
			}
			schedule = parseSMSchedule(item.SMPolicy.Creation.Schedule)
			repository = strings.TrimSpace(item.SMPolicy.SnapshotConfig.Repository)
			indices = c.parseSMIndices(item.SMPolicy.SnapshotConfig.Indices)
			execMeta = firstNonNilSMExec(
				item.SMPolicy.Creation.LatestExecution,
				item.SMPolicy.Creation.LastExecution,
				item.SMPolicy.LatestExecution,
				item.SMPolicy.LastExecution,
				execMeta,
			)
		}
		if name == "" {
			continue
		}
		var lastStatus string
		var lastTime int64
		if execMeta != nil {
			lastStatus = strings.ToUpper(redact.SanitizeInline(c.scrub(strings.TrimSpace(execMeta.Status))))
			lastTime = parseInt64(execMeta.EndTime)
			if lastTime == 0 {
				lastTime = parseInt64(execMeta.StartTime)
			}
		}
		out = append(out, SLMPolicyInfo{
			Name:                redact.SanitizeInline(c.scrub(name)),
			Schedule:            redact.SanitizeInline(c.scrub(schedule)),
			Repository:          redact.SanitizeInline(c.scrub(repository)),
			Indices:             indices,
			Enabled:             enabled,
			Source:              "sm",
			LastExecutionStatus: lastStatus,
			LastExecutionTime:   lastTime,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, true
}

func firstNonNilSMExec(items ...*smExecutionMeta) *smExecutionMeta {
	for _, it := range items {
		if it != nil {
			return it
		}
	}
	return nil
}

func parseSMSchedule(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var sched struct {
		Cron *struct {
			Expression string `json:"expression"`
			Timezone   string `json:"timezone"`
		} `json:"cron"`
		Interval *struct {
			Period FlexString `json:"period"`
			Unit   string     `json:"unit"`
		} `json:"interval"`
	}
	if json.Unmarshal(trimmed, &sched) != nil {
		return ""
	}
	if sched.Cron != nil && strings.TrimSpace(sched.Cron.Expression) != "" {
		expr := strings.TrimSpace(sched.Cron.Expression)
		if tz := strings.TrimSpace(sched.Cron.Timezone); tz != "" {
			return expr + " (" + tz + ")"
		}
		return expr
	}
	if sched.Interval != nil && strings.TrimSpace(string(sched.Interval.Period)) != "" {
		return strings.TrimSpace("every " + string(sched.Interval.Period) + " " + sched.Interval.Unit)
	}
	return ""
}

func (c *Client) parseSMIndices(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var patterns []string
	switch trimmed[0] {
	case '"':
		var csv string
		if json.Unmarshal(trimmed, &csv) == nil {
			for _, part := range strings.Split(csv, ",") {
				if clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(part))); clean != "" {
					patterns = append(patterns, clean)
				}
			}
		}
	case '[':
		var arr []string
		if json.Unmarshal(trimmed, &arr) == nil {
			for _, item := range arr {
				for _, part := range strings.Split(item, ",") {
					if clean := redact.SanitizeInline(c.scrub(strings.TrimSpace(part))); clean != "" {
						patterns = append(patterns, clean)
					}
				}
			}
		}
	}
	return patterns
}

// MatchSnapshotIndexPatterns reports whether indexName is covered by an Elasticsearch SLM
// or OpenSearch SM index pattern list (supporting wildcards and leading '-' exclusions).
func MatchSnapshotIndexPatterns(indexName string, patterns []string) bool {
	if indexName == "" || len(patterns) == 0 {
		return false
	}
	matched := false
	for _, rawPat := range patterns {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			continue
		}
		if strings.HasPrefix(pat, "-") {
			excl := strings.TrimSpace(pat[1:])
			if excl != "" && matchSnapshotGlob(indexName, excl) {
				matched = false
			}
			continue
		}
		if pat == "*" || pat == "_all" || matchSnapshotGlob(indexName, pat) {
			matched = true
		}
	}
	return matched
}

func matchSnapshotGlob(name, pattern string) bool {
	if pattern == "*" || pattern == "_all" || name == pattern {
		return true
	}
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

// UncoveredUserIndices returns sorted user indices that are neither backed by a successful/partial
// snapshot nor matched by any enabled SLM or OpenSearch Snapshot Management policy.
func UncoveredUserIndices(indices []IndexInfo, snaps []SnapshotInfo, policies []SnapshotPolicyInfo) []string {
	if len(indices) == 0 {
		return nil
	}
	var userIndices []string
	for _, idx := range indices {
		name := strings.TrimSpace(idx.Index)
		if name == "" || IsSystemIndex(name) {
			continue
		}
		userIndices = append(userIndices, name)
	}
	if len(userIndices) == 0 {
		return nil
	}

	var enabledPolicies []SnapshotPolicyInfo
	for _, p := range policies {
		if (p.Enabled == nil || *p.Enabled) && len(p.Indices) > 0 {
			enabledPolicies = append(enabledPolicies, p)
		}
	}

	hasAnySnapDetail := false
	covered := make(map[string]bool)
	coveredStreams := make(map[string]bool)
	for _, s := range snaps {
		if len(s.IndexNames) > 0 || len(s.DataStreams) > 0 {
			hasAnySnapDetail = true
		}
		upper := strings.ToUpper(strings.TrimSpace(s.Status))
		if upper != "SUCCESS" && upper != "PARTIAL" {
			continue
		}
		failedInSnap := make(map[string]bool, len(s.Failures)+len(s.FailedIndices))
		for _, f := range s.Failures {
			failedInSnap[strings.TrimSpace(f.Index)] = true
		}
		for _, fi := range s.FailedIndices {
			failedInSnap[strings.TrimSpace(fi)] = true
		}
		for _, idxName := range s.IndexNames {
			if !failedInSnap[idxName] {
				covered[idxName] = true
			}
		}
		for _, ds := range s.DataStreams {
			if cleanDS := strings.TrimSpace(ds); cleanDS != "" {
				coveredStreams[cleanDS] = true
			}
		}
	}

	if len(snaps) > 0 && !hasAnySnapDetail && len(enabledPolicies) == 0 {
		return nil
	}

	var uncovered []string
	for _, name := range userIndices {
		if covered[name] || isBackedByCoveredDataStreamName(name, coveredStreams) {
			continue
		}
		policyCovered := false
		for _, p := range enabledPolicies {
			if MatchSnapshotIndexPatterns(name, p.Indices) {
				policyCovered = true
				break
			}
		}
		if !policyCovered {
			uncovered = append(uncovered, name)
		}
	}
	sort.Strings(uncovered)
	return uncovered
}

func isBackedByCoveredDataStreamName(indexName string, coveredStreams map[string]bool) bool {
	if len(coveredStreams) == 0 || !strings.HasPrefix(indexName, ".ds-") {
		return false
	}
	for ds := range coveredStreams {
		if strings.HasPrefix(indexName, ".ds-"+ds+"-") {
			return true
		}
	}
	return false
}

const (
	operationalWildcardParams = "expand_wildcards=open,closed&ignore_unavailable=true&allow_no_indices=true"
	operationalSettingsFilter = "filter_path=*.settings.index.blocks,*.settings.index.lifecycle,*.settings.index.plugins.index_state_management,*.settings.index.opendistro.index_state_management,*.settings.index.routing.allocation.include._tier_preference,*.settings.index.store.snapshot"
	allOperationalSettings    = "/*/_settings?" + operationalWildcardParams + "&" + operationalSettingsFilter
	allOperationalAliases     = "/*/_alias?" + operationalWildcardParams
	legacyOperationalMetaPath = "/*?expand_wildcards=open,closed&filter_path=*.aliases,*.settings.index.blocks,*.settings.index.lifecycle,*.settings.index.plugins.index_state_management,*.settings.index.opendistro.index_state_management"
	maxScopedFallbackIndices  = 150
)

// IndexOperationalStates fetches lightweight open/closed user index state, write blocks,
// alias bindings, immutability markers, and rollover policy/template configurations.
func (c *Client) IndexOperationalStates(ctx context.Context, flavor Flavor) (*IndexOperationalSnapshot, error) {
	var (
		catIdx         []IndexInfo
		catErr         error
		settingsStatus int
		settingsBytes  []byte
		settingsErr    error
		aliasStatus    int
		aliasBytes     []byte
		aliasErr       error
		ismPolicies    map[string]string
		wg             sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		catIdx, catErr = c.CatIndices(ctx, "")
	}()
	go func() {
		defer wg.Done()
		settingsStatus, _, settingsBytes, _, settingsErr = c.doHTTP(ctx, "GET", allOperationalSettings, nil)
	}()
	go func() {
		defer wg.Done()
		aliasStatus, _, aliasBytes, _, aliasErr = c.doHTTP(ctx, "GET", allOperationalAliases, nil)
	}()
	if flavor == FlavorOpenSearch || flavor == FlavorUnknown {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ismPolicies = c.fetchISMManagedPolicyMap(ctx)
		}()
	}
	wg.Wait()

	for _, err := range []error{catErr, settingsErr, aliasErr} {
		if err != nil && exitcode.CodeOf(err) == exitcode.Connection {
			return nil, err
		}
	}

	snap := &IndexOperationalSnapshot{
		Indices:          catIdx,
		WriteBlocks:      make(map[string][]string),
		ImmutableIndices: make(map[string]bool),
	}
	rolloverByIdx := make(map[string]IndexRolloverConfig)
	ismSkipByIdx := make(map[string]bool)

	if err := c.loadOperationalMetaIntoSnapshot(
		ctx, catIdx,
		settingsStatus, settingsBytes, settingsErr,
		aliasStatus, aliasBytes, aliasErr,
		snap, rolloverByIdx, ismSkipByIdx,
	); err != nil {
		return nil, err
	}

	for idxName, polID := range ismPolicies {
		if strings.HasPrefix(idxName, ".") || IsSystemIndex(idxName) {
			continue
		}
		rc, exists := rolloverByIdx[idxName]
		if !exists {
			rc = IndexRolloverConfig{
				Index:        idxName,
				Source:       "ism",
				Policy:       polID,
				RolloverSkip: ismSkipByIdx[idxName],
			}
		} else if rc.Policy == "" {
			rc.Source = "ism"
			rc.Policy = polID
			rc.PolicyHasRollover = polID != "" && rc.RolloverAlias != ""
			rc.RolloverSkip = rc.RolloverSkip || ismSkipByIdx[idxName]
		}
		rolloverByIdx[idxName] = rc
	}

	if len(rolloverByIdx) == 0 {
		return snap, nil
	}

	c.populateRolloverPolicyDetails(ctx, rolloverByIdx, snap)
	return snap, nil
}

func (c *Client) loadOperationalMetaIntoSnapshot(
	ctx context.Context,
	catIdx []IndexInfo,
	settingsStatus int, settingsBytes []byte, settingsErr error,
	aliasStatus int, aliasBytes []byte, aliasErr error,
	snap *IndexOperationalSnapshot,
	rolloverByIdx map[string]IndexRolloverConfig,
	ismSkipByIdx map[string]bool,
) error {
	if settingsErr == nil && aliasErr == nil && settingsStatus == http.StatusNotFound && aliasStatus == http.StatusNotFound {
		metaStatus, _, metaBytes, _, metaErr := c.doHTTP(ctx, "GET", legacyOperationalMetaPath, nil)
		if metaErr != nil && exitcode.CodeOf(metaErr) == exitcode.Connection {
			return metaErr
		}
		if metaErr == nil && metaStatus == http.StatusOK && !isEmptyJSONPayload(metaBytes) {
			c.parseIndexOperationalAliases(metaBytes, snap)
			c.parseIndexOperationalSettings(metaBytes, snap, rolloverByIdx, ismSkipByIdx)
		}
		return nil
	}

	needSettingsRetry := settingsErr == nil && settingsStatus == http.StatusForbidden
	needAliasRetry := aliasErr == nil && aliasStatus == http.StatusForbidden
	if needSettingsRetry || needAliasRetry {
		if scoped := collectAuthorizedNonDotIndices(catIdx); len(scoped) > 0 {
			escapedScoped := escapeIndexPattern(strings.Join(scoped, ","))
			if needSettingsRetry {
				scopedSettingsPath := "/" + escapedScoped + "/_settings?" + operationalWildcardParams + "&" + operationalSettingsFilter
				settingsStatus, _, settingsBytes, _, settingsErr = c.doHTTP(ctx, "GET", scopedSettingsPath, nil)
				if settingsErr != nil && exitcode.CodeOf(settingsErr) == exitcode.Connection {
					return settingsErr
				}
			}
			if needAliasRetry {
				scopedAliasPath := "/" + escapedScoped + "/_alias?" + operationalWildcardParams
				aliasStatus, _, aliasBytes, _, aliasErr = c.doHTTP(ctx, "GET", scopedAliasPath, nil)
				if aliasErr != nil && exitcode.CodeOf(aliasErr) == exitcode.Connection {
					return aliasErr
				}
			}
		}
	}

	if aliasErr == nil && aliasStatus == http.StatusOK && !isEmptyJSONPayload(aliasBytes) {
		c.parseIndexOperationalAliases(aliasBytes, snap)
	}
	if settingsErr == nil && settingsStatus == http.StatusOK && !isEmptyJSONPayload(settingsBytes) {
		c.parseIndexOperationalSettings(settingsBytes, snap, rolloverByIdx, ismSkipByIdx)
	}
	return nil
}

func collectAuthorizedNonDotIndices(catIdx []IndexInfo) []string {
	if len(catIdx) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(catIdx))
	out := make([]string, 0, min(len(catIdx), maxScopedFallbackIndices+1))
	for _, info := range catIdx {
		name := strings.TrimSpace(info.Index)
		if name == "" || strings.HasPrefix(name, ".") || IsSystemIndex(name) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
		if len(out) > maxScopedFallbackIndices {
			return nil
		}
	}
	sort.Strings(out)
	return out
}

func isImmutableTierPreference(pref string) bool {
	trimmed := strings.TrimSpace(pref)
	if trimmed == "" {
		return false
	}
	hasImmutableTier := false
	for _, part := range strings.Split(trimmed, ",") {
		tier := strings.ToLower(strings.TrimSpace(part))
		if tier == "" {
			continue
		}
		switch tier {
		case "data_warm", "data_cold", "data_frozen":
			hasImmutableTier = true
		default:
			return false
		}
	}
	return hasImmutableTier
}

func (c *Client) parseIndexOperationalAliases(aliasBytes []byte, snap *IndexOperationalSnapshot) {
	var raw map[string]struct {
		Aliases map[string]struct {
			IsWriteIndex *bool `json:"is_write_index"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(aliasBytes, &raw); err != nil {
		return
	}

	idxNames := make([]string, 0, len(raw))
	for k := range raw {
		idxNames = append(idxNames, k)
	}
	sort.Strings(idxNames)

	for _, rawIdx := range idxNames {
		entry := raw[rawIdx]
		cleanIdx := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawIdx)))
		if cleanIdx == "" || len(entry.Aliases) == 0 {
			continue
		}
		aliasNames := make([]string, 0, len(entry.Aliases))
		for a := range entry.Aliases {
			aliasNames = append(aliasNames, a)
		}
		sort.Strings(aliasNames)
		for _, rawAlias := range aliasNames {
			cleanAlias := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawAlias)))
			if cleanAlias == "" {
				continue
			}
			var isWrite *bool
			if entry.Aliases[rawAlias].IsWriteIndex != nil {
				v := *entry.Aliases[rawAlias].IsWriteIndex
				isWrite = &v
			}
			snap.Aliases = append(snap.Aliases, IndexAliasBinding{
				Alias:        cleanAlias,
				Index:        cleanIdx,
				IsWriteIndex: isWrite,
			})
		}
	}
}

func (c *Client) parseIndexOperationalSettings(
	settingsBytes []byte,
	snap *IndexOperationalSnapshot,
	rolloverByIdx map[string]IndexRolloverConfig,
	ismSkipByIdx map[string]bool,
) {
	var raw map[string]struct {
		Settings struct {
			Index struct {
				Blocks    map[string]FlexString `json:"blocks"`
				Lifecycle struct {
					Name             string     `json:"name"`
					RolloverAlias    string     `json:"rollover_alias"`
					IndexingComplete FlexString `json:"indexing_complete"`
					RolloverSkip     FlexString `json:"rollover_skip"`
				} `json:"lifecycle"`
				Plugins struct {
					ISM struct {
						PolicyID      string     `json:"policy_id"`
						RolloverAlias string     `json:"rollover_alias"`
						RolloverSkip  FlexString `json:"rollover_skip"`
					} `json:"index_state_management"`
				} `json:"plugins"`
				OpenDistro struct {
					ISM struct {
						PolicyID      string     `json:"policy_id"`
						RolloverAlias string     `json:"rollover_alias"`
						RolloverSkip  FlexString `json:"rollover_skip"`
					} `json:"index_state_management"`
				} `json:"opendistro"`
				Routing struct {
					Allocation struct {
						Include struct {
							TierPreference string `json:"_tier_preference"`
						} `json:"include"`
					} `json:"allocation"`
				} `json:"routing"`
				Store struct {
					Snapshot map[string]json.RawMessage `json:"snapshot"`
				} `json:"store"`
			} `json:"index"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(settingsBytes, &raw); err != nil {
		return
	}

	idxNames := make([]string, 0, len(raw))
	for k := range raw {
		idxNames = append(idxNames, k)
	}
	sort.Strings(idxNames)

	for _, rawIdx := range idxNames {
		entry := raw[rawIdx].Settings.Index
		cleanIdx := redact.SanitizeInline(c.scrub(strings.TrimSpace(rawIdx)))
		if cleanIdx == "" {
			continue
		}

		indexingComplete := strings.EqualFold(strings.TrimSpace(string(entry.Lifecycle.IndexingComplete)), "true")
		if indexingComplete || len(entry.Store.Snapshot) > 0 || isImmutableTierPreference(entry.Routing.Allocation.Include.TierPreference) {
			snap.ImmutableIndices[cleanIdx] = true
		}

		if strings.HasPrefix(cleanIdx, ".") || IsSystemIndex(cleanIdx) {
			continue
		}

		for _, blk := range []string{"read_only_allow_delete", "read_only", "write"} {
			if strings.EqualFold(strings.TrimSpace(string(entry.Blocks[blk])), "true") {
				snap.WriteBlocks[cleanIdx] = append(snap.WriteBlocks[cleanIdx], blk)
			}
		}

		ilmPol := redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Lifecycle.Name)))
		ilmAlias := redact.SanitizeInline(c.scrub(strings.TrimSpace(entry.Lifecycle.RolloverAlias)))
		ilmSkip := strings.EqualFold(strings.TrimSpace(string(entry.Lifecycle.RolloverSkip)), "true")

		ismPol := redact.SanitizeInline(c.scrub(firstNonEmptyTrimmed(
			entry.Plugins.ISM.PolicyID,
			entry.OpenDistro.ISM.PolicyID,
		)))
		ismAlias := redact.SanitizeInline(c.scrub(firstNonEmptyTrimmed(
			entry.Plugins.ISM.RolloverAlias,
			entry.OpenDistro.ISM.RolloverAlias,
		)))
		ismSkip := strings.EqualFold(strings.TrimSpace(string(entry.Plugins.ISM.RolloverSkip)), "true") ||
			strings.EqualFold(strings.TrimSpace(string(entry.OpenDistro.ISM.RolloverSkip)), "true")
		if ismSkip {
			ismSkipByIdx[cleanIdx] = true
		}

		switch {
		case ilmPol != "" || ilmAlias != "":
			rolloverByIdx[cleanIdx] = IndexRolloverConfig{
				Index:             cleanIdx,
				Source:            "ilm",
				Policy:            ilmPol,
				RolloverAlias:     ilmAlias,
				PolicyHasRollover: ilmPol != "" && ilmAlias != "",
				IndexingComplete:  indexingComplete,
				RolloverSkip:      ilmSkip,
			}
		case ismPol != "" || ismAlias != "":
			rolloverByIdx[cleanIdx] = IndexRolloverConfig{
				Index:             cleanIdx,
				Source:            "ism",
				Policy:            ismPol,
				RolloverAlias:     ismAlias,
				PolicyHasRollover: ismPol != "" && ismAlias != "",
				IndexingComplete:  indexingComplete,
				RolloverSkip:      ismSkip,
			}
		}
	}
}

func (c *Client) fetchISMManagedPolicyMap(ctx context.Context) map[string]string {
	for _, reqPath := range []string{"/_plugins/_ism/explain", "/_opendistro/_ism/explain"} {
		status, respBytes, err := c.doISMExplain(ctx, "GET", reqPath, nil)
		if err != nil || status != http.StatusOK || isEmptyJSONPayload(respBytes) {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(respBytes, &raw); err != nil {
			continue
		}
		out := make(map[string]string)
		for k, v := range raw {
			if k == "total_managed_indices" {
				continue
			}
			var entry struct {
				PolicyID       FlexString `json:"policy_id"`
				PluginPolicyID FlexString `json:"index.plugins.index_state_management.policy_id"`
				ODPolicyID     FlexString `json:"index.opendistro.index_state_management.policy_id"`
			}
			if json.Unmarshal(v, &entry) != nil {
				continue
			}
			pol := firstNonEmptyTrimmed(string(entry.PolicyID), string(entry.PluginPolicyID), string(entry.ODPolicyID))
			if pol != "" {
				cleanIdx := redact.SanitizeInline(c.scrub(strings.TrimSpace(k)))
				out[cleanIdx] = redact.SanitizeInline(c.scrub(pol))
			}
		}
		return out
	}
	return nil
}

type policyRolloverResult struct {
	hasRollover bool
	conditions  string
	confirmed   bool
}

type ilmPolicyDefinition struct {
	Policy struct {
		Phases map[string]struct {
			Actions map[string]json.RawMessage `json:"actions"`
		} `json:"phases"`
	} `json:"policy"`
}

func (c *Client) populateRolloverPolicyDetails(
	ctx context.Context,
	rolloverByIdx map[string]IndexRolloverConfig,
	snap *IndexOperationalSnapshot,
) {
	ilmToCheck := make(map[string]bool)
	ismToCheck := make(map[string]bool)
	for _, rc := range rolloverByIdx {
		if rc.Policy == "" {
			continue
		}
		if rc.Source == "ism" {
			ismToCheck[rc.Policy] = true
		} else {
			ilmToCheck[rc.Policy] = true
		}
	}

	var (
		ilmResults map[string]policyRolloverResult
		ismResults map[string]policyRolloverResult
		patterns   []string
		checked    bool
		wg         sync.WaitGroup
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		patterns, checked = c.fetchAllTemplatePatterns(ctx)
	}()

	if len(ilmToCheck) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ilmResults = c.fetchILMPolicyRolloverMap(ctx, ilmToCheck)
		}()
	}
	if len(ismToCheck) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ismResults = c.fetchISMPolicyRolloverMap(ctx, ismToCheck)
		}()
	}
	wg.Wait()

	snap.TemplatePatterns = patterns
	snap.TemplatesChecked = checked

	idxNames := make([]string, 0, len(rolloverByIdx))
	for k := range rolloverByIdx {
		idxNames = append(idxNames, k)
	}
	sort.Strings(idxNames)
	for _, k := range idxNames {
		rc := rolloverByIdx[k]
		if rc.Policy == "" {
			rc.PolicyHasRollover = false
			rc.RolloverConditions = ""
			snap.RolloverConfigs = append(snap.RolloverConfigs, rc)
			continue
		}
		var res policyRolloverResult
		if rc.Source == "ism" {
			res = ismResults[rc.Policy]
		} else {
			res = ilmResults[rc.Policy]
		}
		if res.confirmed {
			rc.PolicyHasRollover = res.hasRollover
			if res.hasRollover {
				rc.RolloverConditions = res.conditions
			} else {
				rc.RolloverConditions = ""
			}
		}
		snap.RolloverConfigs = append(snap.RolloverConfigs, rc)
	}
}

func (c *Client) fetchILMPolicyRolloverMap(ctx context.Context, policies map[string]bool) map[string]policyRolloverResult {
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", "/_ilm/policy", nil)
	if err == nil && status == http.StatusOK && !isEmptyJSONPayload(respBytes) {
		var bulk map[string]ilmPolicyDefinition
		if json.Unmarshal(respBytes, &bulk) == nil && len(bulk) > 0 {
			out := make(map[string]policyRolloverResult, len(policies))
			for pol := range policies {
				if def, ok := bulk[pol]; ok {
					hasRoll, cond := c.extractILMPolicyRollover(def)
					out[pol] = policyRolloverResult{hasRollover: hasRoll, conditions: cond, confirmed: true}
				} else {
					out[pol] = policyRolloverResult{hasRollover: false, confirmed: true}
				}
			}
			return out
		}
	}

	out := make(map[string]policyRolloverResult, len(policies))
	if status != http.StatusOK && status != http.StatusForbidden && status != http.StatusNotFound && status != 0 {
		return out
	}

	var mu sync.Mutex
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for pol := range policies {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			hasRoll, cond, confirmed := c.ilmPolicyRolloverInfo(ctx, p)
			if confirmed {
				mu.Lock()
				out[p] = policyRolloverResult{hasRollover: hasRoll, conditions: cond, confirmed: true}
				mu.Unlock()
			}
		}(pol)
	}
	wg.Wait()
	return out
}

func (c *Client) fetchISMPolicyRolloverMap(ctx context.Context, policies map[string]bool) map[string]policyRolloverResult {
	out := make(map[string]policyRolloverResult, len(policies))
	var mu sync.Mutex
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for pol := range policies {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			hasRoll, cond, confirmed := c.ismPolicyRolloverInfo(ctx, p)
			if confirmed {
				mu.Lock()
				out[p] = policyRolloverResult{hasRollover: hasRoll, conditions: cond, confirmed: true}
				mu.Unlock()
			}
		}(pol)
	}
	wg.Wait()
	return out
}

func (c *Client) extractILMPolicyRollover(def ilmPolicyDefinition) (bool, string) {
	for _, ph := range def.Policy.Phases {
		if actRaw, ok := ph.Actions["rollover"]; ok {
			return true, redact.SanitizeInline(c.scrub(summarizeFlatActionJSON(actRaw)))
		}
	}
	return false, ""
}

func (c *Client) ilmPolicyRolloverInfo(ctx context.Context, policy string) (bool, string, bool) {
	reqPath := "/_ilm/policy/" + url.PathEscape(policy)
	status, _, respBytes, _, err := c.doHTTP(ctx, "GET", reqPath, nil)
	if err != nil || status != http.StatusOK {
		return false, "", false
	}
	var raw map[string]ilmPolicyDefinition
	if json.Unmarshal(respBytes, &raw) != nil {
		return false, "", false
	}
	for _, def := range raw {
		if hasRoll, cond := c.extractILMPolicyRollover(def); hasRoll {
			return true, cond, true
		}
	}
	return false, "", true
}

func (c *Client) ismPolicyRolloverInfo(ctx context.Context, policy string) (bool, string, bool) {
	escaped := url.PathEscape(policy)
	for _, pref := range []string{"/_plugins/_ism/policies/", "/_opendistro/_ism/policies/"} {
		status, _, respBytes, _, err := c.doHTTP(ctx, "GET", pref+escaped, nil)
		if err != nil || status != http.StatusOK {
			continue
		}
		var raw struct {
			Policy struct {
				States []struct {
					Actions []map[string]json.RawMessage `json:"actions"`
				} `json:"states"`
			} `json:"policy"`
		}
		if json.Unmarshal(respBytes, &raw) != nil {
			continue
		}
		for _, st := range raw.Policy.States {
			for _, act := range st.Actions {
				if actRaw, ok := act["rollover"]; ok {
					return true, redact.SanitizeInline(c.scrub(summarizeFlatActionJSON(actRaw))), true
				}
			}
		}
		return false, "", true
	}
	return false, "", false
}

func summarizeFlatActionJSON(raw json.RawMessage) string {
	var m map[string]FlexString
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if k == "copy_alias" && strings.EqualFold(string(m[k]), "false") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if v := strings.TrimSpace(string(m[k])); v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, ", ")
}

func (c *Client) fetchAllTemplatePatterns(ctx context.Context) ([]string, bool) {
	var (
		compStatus int
		compBytes  []byte
		compErr    error
		legStatus  int
		legBytes   []byte
		legErr     error
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		compStatus, _, compBytes, _, compErr = c.doHTTP(ctx, "GET", "/_index_template?filter_path=index_templates.name,index_templates.index_template.index_patterns,index_templates.index_template.data_stream", nil)
	}()
	go func() {
		defer wg.Done()
		legStatus, _, legBytes, _, legErr = c.doHTTP(ctx, "GET", "/_template?filter_path=*.index_patterns,*.template", nil)
	}()
	wg.Wait()

	var patterns []string
	checked := false
	if compErr == nil && compStatus == http.StatusOK {
		checked = true
		var comp struct {
			IndexTemplates []struct {
				Name          string `json:"name"`
				IndexTemplate struct {
					IndexPatterns []string        `json:"index_patterns"`
					DataStream    json.RawMessage `json:"data_stream"`
				} `json:"index_template"`
			} `json:"index_templates"`
		}
		if json.Unmarshal(compBytes, &comp) == nil {
			for _, t := range comp.IndexTemplates {
				ds := bytes.TrimSpace(t.IndexTemplate.DataStream)
				if len(ds) > 0 && !bytes.Equal(ds, []byte("null")) {
					continue
				}
				for _, p := range t.IndexTemplate.IndexPatterns {
					if clean := strings.TrimSpace(p); clean != "" {
						patterns = append(patterns, clean)
					}
				}
			}
		}
	}
	if legErr == nil && legStatus == http.StatusOK {
		checked = true
		var leg map[string]struct {
			IndexPatterns []string `json:"index_patterns"`
			Template      string   `json:"template"`
		}
		if json.Unmarshal(legBytes, &leg) == nil {
			for _, t := range leg {
				for _, p := range t.IndexPatterns {
					if clean := strings.TrimSpace(p); clean != "" {
						patterns = append(patterns, clean)
					}
				}
				if clean := strings.TrimSpace(t.Template); clean != "" {
					patterns = append(patterns, clean)
				}
			}
		}
	}
	return patterns, checked
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
