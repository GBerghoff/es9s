---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, inspect index mappings and sample documents, explain unassigned shards, check tasks and node saturation, and run read-safe search, ES|QL, or PPL queries from the CLI with compact, bounded output.
license: MIT
---

# es9s

`es9s` talks directly to Elasticsearch and OpenSearch clusters over REST JSON. It runs in read-only mode by default and enforces a write guard on mutating requests.

## Usage Rules

1. Check `es9s --version` first. If not installed, ask the user before installing via:
   - macOS / Linux (Homebrew): `brew install GBerghoff/tap/es9s`
   - Linux / macOS (rootless shell): `curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | INSTALL_DIR="$HOME/.local/bin" sh`
   - Windows PowerShell: `irm https://raw.githubusercontent.com/GBerghoff/es9s/main/install.ps1 | iex`
   - Go (`1.26+`): `CGO_ENABLED=0 go install github.com/GBerghoff/es9s/cmd/es9s@latest`
2. Inspect saved clusters with `es9s profile list --json`, then switch targets with `-P <profile>` (`--profile`). Connection flags (`--url`, `--cloud-id`, `-u`/`--user`, `-p`/`--password`, `--password-stdin`, `--api-key`, `--api-key-stdin`, `--bearer`, `--bearer-stdin`, `--aws-sigv4`, `--aws-region`, `--aws-service`, `--aws-profile`, `--cacert`, `--cert`, `--key`, `-H`/`--header`, `-k`/`--insecure`, `--timeout`, `--config`) and env vars (`ES9S_PROFILE`, `ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`, `ES9S_CLOUD_ID`, `ELASTIC_CLOUD_ID`, `ES9S_API_KEY`, `ES_API_KEY`, `OPENSEARCH_API_KEY`, `ES9S_BEARER_TOKEN`, `ES_BEARER_TOKEN`, `ES9S_AWS_SIGV4`, `ES_CACERT`, `ES9S_CERT`, `ES9S_KEY`, `ES_INSECURE`) override profiles. Overriding `--url` or `--cloud-id` to a different origin without `-P` does not inherit `active_profile` credentials.
3. Always pass `--json` explicitly when parsing JSON (protects against PTY-backed agent runners; `--short` emits plain text, so never pipe `--short` to `jq`). Keep JSON stdout separate from stderr (never `2>&1`). Never run bare `es9s` without a subcommand in a non-interactive shell.
4. `es9s doctor` exits `1` on yellow/warning clusters (including `ILM_POLICY_ERROR`, `ISM_POLICY_ERROR`, `CIRCUIT_BREAKER_TRIPPED`) and `2` on red/critical clusters, and `es9s diff` exits `1` when drift is detected (unless `--exit-zero` is passed), while still writing valid JSON to stdout; handle non-zero exit codes in `&&` or `set -e` pipelines.
5. On Windows PowerShell or complex JSON payloads, pipe stdin with `-d -` (`'{"query":...}' | es9s ... -d -`) or pass `-d @file.json` (UTF-8 BOM is stripped automatically).

## Common Commands

| Task | Command |
|---|---|
| Quick cluster health triage (~80 tokens, plain text) | `es9s doctor --short --no-color` |
| Full cluster health and allocation diagnosis | `es9s doctor --json` |
| List indices (keeps `.ds-*`; add `--include-system` for `.kibana`/`.security`) | `es9s indices [pattern] --unhealthy --sort size --json` |
| List unassigned shards (add `--include-system` for `.system` indices) | `es9s shards [index] --unassigned --json` |
| List alias mappings (matches alias or target index; `--write-only`) | `es9s aliases [pattern] --json` |
| Inspect node stats or active/queued/rejecting thread pools | `es9s nodes [--node <name\|glob>] --thread-pools --active --json` |
| Inspect CPU hot threads (scope with `--node` on multi-node clusters) | `es9s nodes --node <name\|glob> --hot-threads --json` |
| List active cluster tasks (longest-running first) | `es9s tasks [--node <name\|glob>] [--action search] --json` |
| Explain unassigned shard (auto-detects primary/replica; `--raw` keeps YES) | `es9s explain [index] [--shard N] [--primary] --json` |
| Inspect flattened mappings (includes vector dims `dense_vector[64]`) | `es9s inspect <idx> --mappings --json` |
| Inspect summary, mappings, settings, and N samples (`0` skips search; `--raw`) | `es9s inspect <idx> --sample 3 --json` |
| Run a bounded Lucene or Query DSL search (`--size 0` for pure `aggs`) | `es9s query [idx] -q 'status:500' --size 10 --sort '@timestamp:desc' --json` |
| Run Elasticsearch ES\|QL query (tabular or JSON, no quote-escaping) | `es9s query --esql 'FROM idx \| STATS c=COUNT(*) BY status' --json` |
| Run OpenSearch PPL query (tabular or JSON) | `es9s query --ppl 'source=idx \| stats count() by status' --json` |
| Compare mappings, analyzers, vector dims, and settings across indices, profiles, or URLs | `es9s diff staging:idx prod:idx [--mappings-only\|--settings-only] [--left-url U1 --right-url U2] [--ccs] [--exit-zero] --json` |
| List snapshot repositories and recent or failed backups | `es9s snapshots [--failed] --json` |
| Send arbitrary read-safe REST call with vector compaction | `es9s req GET /_nodes/stats --compact --json` |

## --json Shapes by Command

- **Errors (`doctor`, `query`, `inspect`, etc.):** `{error: true, exit_code, message}` on stdout plus message on stderr.
- **`profile list`:** `{active_profile, profiles: {<name>: {url?, cloud_id?, user?, password?, password_env?, api_key?, api_key_env?, bearer?, bearer_env?, aws_sigv4?, aws_region?, aws_service?, aws_profile?, cacert?, cert?, key?, headers?, insecure?, timeout?}}}` (inline secrets and header values redacted as `"[REDACTED]"`).
- **`doctor`:** `{cluster_name, flavor, version, status, exit_code, summary: {nodes, data_nodes, active_primary_shards, active_shards, relocating_shards, initializing_shards, unassigned_shards, delayed_shards, pending_tasks, max_heap_percent, max_disk_used_percent}, findings: [{code, severity, title, explanation, fix?, indices?, nodes?, shard_count?, raw_decider?}], warnings?}`.
- **`indices`:** `[{index, health, status, pri, rep, docs_count, docs_deleted, store_bytes, pri_store_bytes}]` (`status` is `"close"` when closed).
- **`shards`:** `[{index, shard, primary, prirep, state, docs, store_bytes, node?, unassigned_reason?}]`.
- **`aliases`:** `[{alias, index, is_write_index, has_filter, routing_index?, routing_search?}]`.
- **`tasks`:** `[{node, task_id, parent_task_id?, action, type, start_time?, running_time, running_time_ns, description?}]`.
- **`nodes`:** `[{name, ip, role, master, cpu_percent, load_1m, heap_percent, ram_percent, disk_used_percent, disk_avail_bytes, disk_total_bytes, shard_count}]`. With `--thread-pools`: `[{node_name, name, active, queue, rejected, completed, size}]` (`--active` keeps pools where `active > 0 || queue > 0 || rejected > 0`). With `--hot-threads`: `{sections: [{node, header, body}]}`. Combining `--thread-pools --hot-threads`: `{nodes, thread_pools, hot_threads}`.
- **`explain`:** `{flavor, raw, diagnosis}` (`diagnosis` is a single `Finding` object or `null` using the `findings[]` item shape; `SHARD_ASSIGNED` is returned when `--shard N` targets an already-started shard).
- **`inspect`:** `{index, summary?, mappings?: [{path, type, subfields?}], settings?, sample_docs?, total_hits?, warnings?, sample_warning?}`.
- **`query`:** `{took, timed_out, total_hits, total_relation?, hits: [{_index, _id, _score?, _source?, fields?}], aggregations?, shards?: {total, successful, skipped?, failed, failures?}}` (`shards` included when `failed > 0`). With `--esql` or `--ppl`: `{dialect, took?, columns: [{name, type}], rows: [[...]], row_count, total_rows?, truncated?}`.
- **`req`:** Valid JSON response bodies (2xx or 4xx/5xx) pass through verbatim with 64-bit integer precision preserved (`--compact` / `-c` collapses `>32`-element numeric vectors to `"[<numeric_array len=N>]"` while preserving valid JSON); non-JSON text bodies emit `{status_code, body}`; empty 2xx bodies (`HEAD`) emit `{method, path, status_code, duration_ms, headers}`.
- **`diff`:** `{left: {label, profile?, index, field_count}, right: {...}, identical, exit_code, summary: {breaking, warning, info, mapping_changes, setting_changes}, mapping_diffs: [{path, kind, severity, left_type?, right_type?, left_subfields?, right_subfields?, left_meta?, right_meta?, left_nested_parent?, right_nested_parent?, detail?}], setting_diffs: [{key, kind, severity, left_value?, right_value?}], warnings?}` (exits `0` if identical, `1` if drift detected unless `--exit-zero`).
- **`snapshots`:** `{repositories: [{name, type, location?}], snapshots: [{repository, id, status, start_epoch, start_time?, end_time?, duration?, indices, successful_shards, failed_shards, total_shards}]}`.

## Exit Codes

- `0`: Cluster green / command succeeded (`indices`, `shards`, `aliases`, `explain`, `query` exit `0` even on unhealthy clusters)
- `1`: `doctor` found yellow cluster or warning finding (`SINGLE_NODE_REPLICA`, `ILM_POLICY_ERROR`, `ISM_POLICY_ERROR`, `CIRCUIT_BREAKER_TRIPPED`, `>= 85%` disk/heap), or `diff` detected schema/setting drift (without `--exit-zero`)
- `2`: `doctor` found red cluster or critical finding, or HTTP 5xx
- `3`: Connection, timeout, TLS verification, HTTP 3xx redirect, or 32 MiB response-size limit error
- `4`: Authentication or authorization failure (HTTP 401/403)
- `5`: Bad flags, HTTP 4xx, or write blocked by read-only guard

## Rules for Safe, Low-Token Use

1. Start with `es9s doctor --short --no-color` or `es9s doctor --json` instead of pulling `/_cluster/state`.
2. Check schemas with `es9s inspect <index> --mappings --json` first so field names, `.keyword` subfields, and vector dimensions (`dense_vector[N]` / `knn_vector[N]`) are exact before running `query`. Cross-index schema conflicts show as `type1|type2` with a warning.
3. Keep `--size` small (`5` to `20`, or `--size 0` for aggregation-only queries) and use `--fields` to project needed fields; numeric vector arrays (`>32` elements) collapse to `[<numeric_array len=N>]` unless `--raw` is passed. Always pass `--compact` on `es9s req` when querying endpoints that may return embeddings or large numeric arrays.
4. Scope `es9s nodes --hot-threads` with `--node <name>` on multi-node clusters to avoid dumping stack traces from every node.
5. Never pass `--allow-write` to `es9s req` without explicit confirmation from the user. Credentials in URLs, headers, and errors redact as `[REDACTED]`.
