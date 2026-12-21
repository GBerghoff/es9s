---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, diff schemas and settings, audit snapshots and lifecycle policies, inspect mappings and vector-compacted sample docs, and run read-safe search, ES|QL, or PPL queries.
license: MIT
---

# es9s

Read-only-by-default CLI for Elasticsearch (7/8/9) and OpenSearch (2/3). Mutating requests are blocked unless `--allow-write` is passed. Never run bare `es9s` in a non-interactive shell (it launches the TUI).

## Usage Notes

- **Target cluster:** Pass `-P <profile>`, `--url <url>`, or set `ES9S_URL`. Connection flags (`--cloud-id`, `-u`/`-p`, `--api-key`, `--bearer`, `--aws-sigv4`, `--cacert`, `-k`) override profile defaults.
- **Output modes:** Stdout defaults to pretty JSON when piped. Pass `--text` or `--short` (`-s`) when reading output directly to avoid verbose JSON framing; pass `-c` (`--compact`) for single-line JSON. Long `>32`-element numeric vectors are collapsed by default across `inspect`, `query`, and `req` (pass `--raw` to keep full arrays).
- **Scope index targets:** On large clusters, filter with `es9s indices <pattern>` or `es9s aliases <pattern>` first and pass specific index/alias targets to `inspect`, `query`, and `diff` rather than scanning `*`.

## Subcommands

| Command | When to Use |
|---|---|
| `es9s doctor --text` | Cluster health, node heap/disk watermarks, unassigned shard allocation reasons, ILM/ISM errors, rollover/alias/template checks, closed indices, write blocks, and JVM circuit breakers (`--exit-zero` returns exit `0` on warnings/critical findings while preserving errors `3`-`5`) |
| `es9s indices [pattern] --text` | List indices (`--unhealthy`, `--sort name\|docs\|size\|health`, `--include-system`; includes `.ds-*` user data streams) |
| `es9s aliases [pattern] --text` | Resolve read/write aliases and `is_write_index` targets (`--write-only`) |
| `es9s inspect <target> --text` | Index summary, aliases, root `dynamic`/`_source` options, flattened `--mappings` (analyzers, normalizers, subfields, `index=false`, vector dims), `--settings` (including `default_pipeline`), and vector-compacted `--sample N` docs (`--sample 0` skips search; `--raw` keeps full vectors) |
| `es9s diff <left> <right> --text` | Compare mappings, subfields, analyzers, root options, and settings across indices, profiles (`staging:idx prod:idx`), or `--left-url` / `--right-url` (`--exit-zero` suppresses exit `1` on drift) |
| `es9s query <target> --text` | Search `<target>` via Lucene (`-q`) or JSON DSL (`-d`, `@file`, `-`; pass `*` for all indices), or run `es9s query --esql` / `--ppl` (`--size`, `--sort`, `--fields`, `--raw`) |
| `es9s snapshots [repo] --text` | Snapshot repositories, SLM status/policies, uncovered user indices, and shard failure details (`--failed`, `--limit`) |
| `es9s shards [index] --text` / `explain [index] --text` | Shard routing states (`--unassigned`) and pruned allocation explain deciders |
| `es9s nodes [node] --text` / `tasks --text` | Node metrics, `--thread-pools` (`--active`), `--hot-threads`, and running cluster tasks (`--action`) |
| `es9s req <METHOD> <PATH> [-d ...] [-c] [--raw]` | Read-safe raw REST call (compacts `>32`-element numeric vectors by default; pass `--raw` for full arrays, `-c` for single-line JSON) for `/_analyze`, `/_ingest/pipeline`, `/_cluster/settings`, `/_search` aggs |

Exit codes: `0` OK/green, `1` warning/yellow/drift, `2` critical/red/5xx, `3` connection/TLS, `4` auth, `5` 4xx or write blocked. Do not pass `--allow-write` without explicit user approval.
