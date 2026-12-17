---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, inspect index mappings and sample documents, explain unassigned shards, check tasks and node saturation, and run read-safe search, ES|QL, or PPL queries from the CLI without blowing up context.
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
2. Inspect saved clusters with `es9s profile list --json`, then switch targets with `-P <profile>`. Connection flags (`--url`, `-u`, `-p`, `--api-key`, `--bearer`, `--cacert`, `-k`, `--config`) and env vars (`ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`, `ES_API_KEY`, `ES_INSECURE`) override profiles.
3. Piped/non-TTY stdout emits JSON automatically unless `--short` or `--text` is passed (`--short` cannot combine with `--text`). Never merge `2>&1` when parsing JSON from stdout. Never run bare `es9s` without a subcommand in a non-interactive shell.
4. On Windows PowerShell or complex JSON payloads, pipe stdin with `-d -` (`'{"query":...}' | es9s ... -d -`) or pass `-d @file.json` to avoid shell quote stripping.

## Common Commands

| Task | Command |
|---|---|
| Quick cluster health triage (~100 tokens) | `es9s doctor --short --no-color` |
| Full cluster health and allocation diagnosis | `es9s doctor --json` |
| List indices (includes `.ds-*` data streams; accepts `[pattern]`) | `es9s indices --unhealthy --sort size --json` |
| List unassigned shards and reasons (accepts `[index]`) | `es9s shards --unassigned --json` |
| List alias mappings and write-index flags (accepts `[pattern]`) | `es9s aliases --json` |
| Inspect node stats, active thread pools, or hot threads | `es9s nodes --thread-pools --active --json` / `es9s nodes --hot-threads --json` |
| List active cluster tasks (longest-running first) | `es9s tasks --json` |
| Explain unassigned shard (auto-selects first if index omitted) | `es9s explain [index] --json` |
| Inspect flattened mappings (conflicts appear as `type1\|type2`) | `es9s inspect <idx> --mappings --json` |
| Inspect summary, mappings, settings, and N samples (`0` skips search) | `es9s inspect <idx> --sample 3 --json` |
| Run a bounded Lucene or Query DSL search (supports `aggs`) | `es9s query [idx] -q 'status:500' --size 10 --json` |
| Run Elasticsearch ES\|QL query (read-safe POST) | `es9s req POST /_query -d @esql.json --json` |
| Run OpenSearch PPL or SQL query (read-safe POST) | `es9s req POST /_plugins/_ppl -d @ppl.json --json` |

## --json Shapes by Command

- **Errors (`doctor`, `query`, `inspect`, etc.):** `{error: true, exit_code, message}` on stdout plus message on stderr. `es9s req` passes raw HTTP error bodies through to stdout when non-empty.
- **`profile list`:** `{active_profile, profiles: {<name>: {URL, User, Password, APIKey, Bearer, CACert, Insecure, Timeout}}}` (PascalCase fields inside each profile).
- **`doctor`:** `{cluster_name, flavor, version, status, exit_code, summary: {nodes, data_nodes, active_primary_shards, active_shards, unassigned_shards, max_heap_percent, max_disk_used_percent}, findings: [{code, severity, title, explanation, fix, indices, nodes, shard_count, raw_decider}], warnings?}`.
- **`indices` / `shards` / `aliases` / `tasks`:** bare JSON arrays (`[]`). Note `indices[].status` uses `"close"` for closed indices; `shards[].node` and `unassigned_reason` omit when absent.
- **`nodes`:** bare array `[{name, ip, role, master, cpu_percent, load_1m, heap_percent, ram_percent, disk_used_percent, shard_count}]`. With `--thread-pools`: bare array `[{node_name, name, active, queue, rejected, completed, size}]`. With `--hot-threads`: `{sections: [{node, header, body}]}`.
- **`explain`:** `{flavor, raw, diagnosis}` (same schema as `findings[]`).
- **`inspect`:** `{index, summary?, mappings?: [{path, type, subfields?}], settings?, sample_docs?, total_hits?, warnings?, sample_warning?}`. Default runs cleanly on closed/RED indices (skips/warns on `sample_docs`).
- **`query`:** `{took, timed_out, total_hits, total_relation, hits: [{_index, _id, _score?, _source}], aggregations?, shards?: {total, successful, failed, failures}}`.

## Exit Codes

- `0`: Cluster green / command succeeded (`indices`/`shards`/`aliases` exit `0` even on unhealthy clusters)
- `1`: `doctor` found yellow cluster or warning threshold (single-node replica, `>= 85%` disk/heap)
- `2`: `doctor` found red cluster or critical finding, or HTTP 5xx
- `3`: Connection, timeout, TLS verification, or response-size limit error (check `--cacert` or `-k`)
- `4`: Authentication or authorization failure (HTTP 401/403)
- `5`: Bad flags, HTTP 4xx, or write blocked by read-only guard

## Rules for Safe, Low-Token Use

1. Start with `es9s doctor --short --no-color` or `es9s doctor --json` instead of pulling `/_cluster/state`.
2. Check schemas with `es9s inspect <index> --mappings --json` first so field names and `.keyword` subfields are exact before running `query`. Cross-index schema conflicts show as `type1|type2` with a warning.
3. Keep `--size` small (`5` to `20`) and use `--fields` to project needed fields; numeric vector arrays (`>32` elements) collapse to `[<numeric_array len=N>]` unless `--raw` is passed.
4. For aggregations, `es9s query <idx> -d -` returns `aggregations` in `--json` output (cannot combine `-q` and `-d`).
5. Never pass `--allow-write` to `es9s req` without explicit confirmation from the user. Credentials in URLs, headers, and errors redact as `[REDACTED]`.
