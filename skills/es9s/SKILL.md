---
name: es9s
description: Diagnose Elasticsearch (7/8/9) and OpenSearch (2/3) clusters, diff schemas and settings, audit snapshots and rollover lifecycle, inspect mappings and vector-compacted samples, and run read-safe search, ES|QL, or PPL queries with low-token output.
license: MIT
---

# es9s

Read-only-by-default diagnostic CLI for Elasticsearch & OpenSearch. Writes are blocked unless `--allow-write` is passed.

## Agent Rules (Minimal Turns & Tokens)

1. **Pin target once:** Use `-P <profile>` or set `ES9S_URL` (`$env:ES9S_URL='http://...'` / `export ES9S_URL=...`). Flags (`--url`, `--cloud-id`, `-u`/`-p`, `--api-key`, `--bearer`, `--aws-sigv4`, `--cacert`, `-k`) override profiles.
2. **Use `--text` or `--short` (`-s`) when reading output directly** (ANSI colors auto-disable when piped; 3x–4x fewer tokens than JSON). Use `--json -c` (single-line JSON + vector compaction) only when piping into `jq`/`ConvertFrom-Json`. Never run bare `es9s` in non-TTY shells.
3. **Batch all needed checks in 1–2 shell calls & stop once answered:**
   - `doctor --text` already explains unassigned shard deciders, ILM/ISM errors, rollover policy thresholds + alias `is_write_index` + missing `<prefix>-*` index templates, closed indices (and aliases), and write blocks (`doctor` exits `1` on warn/yellow, `2` on red/crit; end multi-command scripts with `; exit 0` if needed).
   - `diff <a> <b> --exit-zero --text` compares **all** field types, subfields, vector dims/`similarity`, analyzers, `scaling_factor`, root `_dynamic`/`_source`/`_routing`, and index settings, and prints an `Unchanged:` footer confirming identical fields/settings. Do not re-inspect or `req` raw `_mapping`/`_settings` after `diff`.
   - `snapshots --text` includes repo locations, SLM mode & policy count, `uncovered` user indices, per-snapshot `indices`, `global_state`, and shard `failure` reasons.
   - `inspect <target> --text` prints summary, aliases (`write=true/false`), `dynamic`/`_source` root options, flattened mappings (`[meta]` + cross-index `type1|type2` warnings), clean `index.*` settings, and vector-compacted samples (`--sample 0` skips search).
   - Once `doctor`, `diff`, `snapshots`, `inspect`, and `query` answer the prompt, write your report immediately without redundant `req` re-verifications.

## Commands

| Task | Command |
|---|---|
| Full cluster, shard, ILM/ISM, rollover, block & closed-index diagnosis | `es9s doctor --text` *(or `-s`)* |
| List indices / shards / aliases / nodes / tasks | `es9s indices [--include-system] --text` · `es9s shards --unassigned --text` · `es9s aliases --text` · `es9s nodes [--thread-pools --active] --text` · `es9s tasks --text` |
| Schema, root `dynamic`/`_source`, aliases, settings & compacted samples | `es9s inspect <target> [--mappings] [--settings] [--sample N] --text` |
| Complete schema + root options + settings diff (with `Unchanged:` footer) | `es9s diff <left> <right> [--left-url U1 --right-url U2] --exit-zero --text` |
| Snapshot repos, SLM policies, uncovered indices & shard failures | `es9s snapshots [--failed] --text` |
| Elasticsearch ES\|QL / OpenSearch PPL analytics (zero JSON quoting) | `es9s query --esql "FROM idx \| STATS c=COUNT(*) BY f" --text` · `es9s query --ppl "source=idx \| stats count() by f" --text` |
| Lucene / DSL search (`--size 0` for aggs; `-d -` stdin on PowerShell) | `es9s query [idx] -q "status:>=500" --size 10 --fields a,b --text` |
| Raw read-safe REST call (`-c` minifies JSON + collapses vectors) | `es9s req GET "/_cluster/settings" -c` |

Exit codes: `0` OK, `1` warn/yellow/drift, `2` crit/red/5xx, `3` conn/TLS, `4` auth, `5` 4xx/write-blocked. Never pass `--allow-write` without explicit user confirmation.
