---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, inspect index mappings and sample documents, explain unassigned shards, and run read-safe search queries from the CLI without blowing up context.
license: MIT
---

# es9s

`es9s` talks directly to Elasticsearch and OpenSearch clusters over REST JSON. It is read-only by default and enforces a write guard on mutating endpoints.

## Before You Start

Check availability with `es9s --version`. Connection settings resolve automatically from CLI flags (`--url`, `--user`, `--password`, `--api-key`, `--bearer`, `--cacert`, `--insecure`), environment variables (`ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`, `ES_API_KEY`, `ES_INSECURE`), or saved profiles in `~/.config/es9s/config.yaml`.

Always pass `--json` (stdout auto-switches to JSON when piped) and never invoke bare `es9s` without a subcommand in a non-interactive shell.

## Pick the Command

| Task | Command |
|------|---------|
| Run diagnostics against built-in demo cluster | `es9s demo --doctor --json` |
| Diagnose cluster health, disk/heap watermarks, and unassigned shards | `es9s doctor --json` |
| List indices (excludes `.system` indices by default) | `es9s indices --json` |
| Show only yellow or red indices sorted by size | `es9s indices --unhealthy --sort size --json` |
| List alias-to-index mappings and write-index flags | `es9s aliases --json` |
| Inspect node metrics, thread-pool rejections, or hot threads | `es9s nodes --thread-pools --json` / `es9s nodes --hot-threads --json` |
| Explain why an unassigned shard will not allocate | `es9s explain --index <idx> --json` |
| Inspect flattened mappings before writing a query | `es9s inspect <idx> --mappings --json` |
| Inspect settings and 3 sample documents | `es9s inspect <idx> --settings --sample 3 --json` |
| Run a Lucene query with bounded output | `es9s query <idx> -q 'status:500' --size 10 --json` |
| Run a JSON Query DSL search | `es9s query <idx> -d '{"query":{"term":{"level":"error"}}}' --size 10 --json` |
| Query a safe read-only REST endpoint | `es9s req GET /_cat/nodes?v --json` |

## Exit Codes

| Exit | Meaning | Action |
|------|---------|--------|
| `0` | Cluster green / request OK | Report findings |
| `1` | Cluster yellow or warning threshold hit (e.g. single-node replica, >= 85% disk/heap) | Report `findings` and suggested `fix` |
| `2` | Cluster red, critical finding, or HTTP 5xx | Highlight unassigned primaries or flood-stage watermarks immediately |
| `3` | Connection, timeout, or TLS verification error | Check tunnel/port-forward or pass `--cacert` / `--insecure` for local self-signed TLS |
| `4` | Authentication or authorization failure (HTTP 401/403) | Ask the user for credentials or profile selection |
| `5` | Bad query, invalid flags, HTTP 4xx, or write blocked by read-only guard | Fix query syntax or stop before mutating |

## Rules for Safe, Low-Token Use

1. Start with `es9s doctor --json` instead of fetching raw `/_cluster/state` or `/_cat/shards`.
2. Inspect schemas with `es9s inspect <index> --mappings --json` first so you know exact field names and `.keyword` subfields before running `query`.
3. Keep `--size` small (`5` to `20`) and use `--fields` to project only needed fields.
4. Never pass `--allow-write` or `--read-write` on `es9s req` without explicit confirmation from the user.
