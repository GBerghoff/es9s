---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, inspect index mappings and sample documents, explain unassigned shards, check tasks and node saturation, and run read-safe search or ES|QL queries from the CLI without blowing up context.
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
2. Connection settings resolve from CLI flags (`--url`, `-u`, `-p`, `--api-key`, `--bearer`, `--cacert`, `-k`, `-P`), environment variables (`ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`, `ES_API_KEY`, `ES_INSECURE`), or profiles in `~/.config/es9s/config.yaml`.
3. Start with `--short --no-color` (~60 tokens) for quick triage, and switch to `--json` when you need full fields. Never invoke bare `es9s` without a subcommand in a non-interactive shell.

## Common Commands

| Task | Command |
|---|---|
| Quick cluster health triage (~60 tokens) | `es9s doctor --short --no-color` |
| Full cluster health, thresholds, and explain JSON | `es9s doctor --json` |
| List indices (includes `.ds-*` data streams; hides `.system` indices) | `es9s indices --unhealthy --sort size --json` |
| List unassigned shards and reasons | `es9s shards --unassigned --json` |
| List alias mappings and write-index flags | `es9s aliases --json` |
| Inspect node metrics, thread-pool rejections, or hot threads | `es9s nodes --thread-pools --json` / `es9s nodes --hot-threads --json` |
| List active cluster tasks (longest-running first) | `es9s tasks --json` |
| Explain why an unassigned shard cannot allocate | `es9s explain --index <idx> --json` |
| Inspect flattened mappings before querying | `es9s inspect <idx> --mappings --json` |
| Inspect settings and 3 sample documents | `es9s inspect <idx> --settings --sample 3 --json` |
| Run a bounded Lucene or Query DSL search | `es9s query <idx> -q 'status:500' --size 10 --json` |
| Run an ES\|QL query (Elasticsearch 8/9) or read-only REST call | `es9s req POST /_query -d '{"query":"FROM <idx> \| LIMIT 10"}' --json` |

## Exit Codes

- `0`: Cluster green / request succeeded
- `1`: Cluster yellow or warning threshold hit (single-node replica, `>= 85%` disk/heap)
- `2`: Cluster red, critical finding, or HTTP 5xx
- `3`: Connection, timeout, TLS verification, or response-size limit error (check tunnel or `--cacert` / `-k`)
- `4`: Authentication or authorization failure (HTTP 401/403)
- `5`: Bad flags, HTTP 4xx, or write blocked by read-only guard

## Rules for Safe, Low-Token Use

1. Start with `es9s doctor --short --no-color` or `es9s doctor --json` instead of pulling `/_cluster/state`.
2. Inspect schemas with `es9s inspect <index> --mappings --json` first so field names and `.keyword` subfields are exact before running `query`.
3. Keep `--size` small (`5` to `20`) and use `--fields` to project only needed fields; large vector arrays are summarized automatically unless `--raw` is passed.
4. Never pass `--allow-write` to `es9s req` without explicit confirmation from the user. Credentials in URLs, headers, and error messages are redacted as `[REDACTED]`.
