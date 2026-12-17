<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.png">
  <img alt="es9s: Elasticsearch &amp; OpenSearch in your terminal" src="assets/banner.png">
</picture>

# es9s

[![CI](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml/badge.svg)](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/GBerghoff/es9s)](https://github.com/GBerghoff/es9s/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-linux%20%7C%20macos%20%7C%20windows-lightgrey)](https://github.com/GBerghoff/es9s/releases)

A `k9s`-style terminal UI and read-safe CLI for Elasticsearch (7/8/9) and OpenSearch (2/3). Built for debugging clusters over SSH or `kubectl port-forward`, and for coding agents that need compact diagnostics instead of megabytes of raw cluster JSON.

![es9s demo](assets/demo.gif)

## Install

```bash
# Homebrew (macOS / Linux)
brew install GBerghoff/tap/es9s

# Shell script (Linux / macOS; pass INSTALL_DIR=~/.local/bin for rootless installs)
curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | sh

# Go (1.26+)
CGO_ENABLED=0 go install github.com/GBerghoff/es9s/cmd/es9s@latest
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/GBerghoff/es9s/main/install.ps1 | iex
```

## Quick Start

```bash
es9s                                                       # launch interactive TUI (http://localhost:9200)
es9s --url https://localhost:9200 -u elastic -p changeme --insecure
es9s doctor --short --no-color                             # ~60-token cluster triage
es9s doctor --json                                         # full JSON diagnostics
es9s inspect payments-2026 --mappings --json               # flattened field schema
es9s query payments-write -q 'status:500' --size 10 --json # bounded search
es9s shards --unassigned --short                           # unassigned shard summary
es9s req POST /_query -d '{"query":"FROM payments-2026 | LIMIT 10"}' --json
```

## Example

```text
$ es9s doctor --short --no-color
cluster: prod-search (elasticsearch 8.17.0)
status:  YELLOW (exit=1)
summary: nodes=1(1 data) shards=8(4 pri, 1 unass) heap=62% disk=44.2%
issue:   [WARN] Replica shards unassigned on single-node cluster (SINGLE_NODE_REPLICA)
fix:     Set replicas to 0 for single-node clusters: es9s req PUT /payments-2026/_settings --allow-write -d '{"index":{"number_of_replicas":0}}'
```

## CLI Subcommands

| Command | Purpose |
|---------|---------|
| `es9s` | Launch interactive TUI (requires a TTY) |
| `es9s doctor` | Diagnose cluster health, node thresholds, and unassigned shards with fixes |
| `es9s indices [pattern]` | List indices (shows `.ds-*` data streams; excludes `.system` indices by default) |
| `es9s shards [index]` | List shard states and unassigned reasons (`--index`, `--unassigned`) |
| `es9s aliases [pattern]` | List alias-to-index mappings (`--pattern`, `--write-only`) |
| `es9s nodes` | List nodes (`--node`), `--thread-pools` (`--active`), and `--hot-threads` |
| `es9s tasks` | List active cluster tasks (`--node`, `--action`) |
| `es9s explain [index]` | Explain unassigned shard allocation (`--index`, `--shard`, `--primary`, `--raw`) |
| `es9s inspect <index>` | Show flattened field mappings (`--mappings`), `--settings`, and `--sample N` docs |
| `es9s query [index]` | Search via Lucene (`-q`) or JSON DSL (`-d`, `@file`, or `-`), with `--size` and `--fields` |
| `es9s req <METHOD> <PATH>` | Send a REST request (`-d`); mutating requests blocked unless `--allow-write` is set |
| `es9s profile <subcommand>` | Manage saved profiles (`list`, `show`, `add`, `use`, `rm`) |

Pass `--short` (`-s`) for compact 4-8 line triage output, `--json` for JSON, or `--text` for table output when piped. Stdout switches to JSON automatically when piped unless `--text` or `--short` is passed.

### Connection Precedence & Exit Codes

Precedence: `CLI flags > environment variables > active profile > http://localhost:9200`.

Supported environment variables:
- `ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`
- `ES9S_USER`, `ES_USER`, `ELASTICSEARCH_USER`, `OPENSEARCH_USER`
- `ES9S_PASSWORD`, `ES_PASSWORD`, `ELASTICSEARCH_PASSWORD`, `OPENSEARCH_PASSWORD`
- `ES9S_API_KEY`, `ES_API_KEY`, `ELASTICSEARCH_API_KEY`
- `ES9S_BEARER_TOKEN`, `ES_BEARER_TOKEN`, `OPENSEARCH_BEARER_TOKEN`
- `ES9S_CACERT`, `ES_CACERT`, `ELASTICSEARCH_CACERT`, `ES9S_INSECURE`, `ES_INSECURE`
- `ES9S_PROFILE`, `ES9S_CONFIG`, `ES9S_TIMEOUT`

CA certs load only for `https://` when `--insecure` is false, and config saves preserve symlinks.

| Code | Meaning |
|------|---------|
| `0` / `1` / `2` | Green (OK) / Yellow or warning / Red, critical finding, or HTTP 5xx |
| `3` / `4` / `5` | Connection, TLS, or size limit / HTTP 401 or 403 / Bad flags, HTTP 4xx, or blocked write |

## TUI Keybindings

| Key | Action |
|-----|--------|
| `1`-`7` / `:` / `/` / `c` | Switch views (Doctor, Indices, Shards, Nodes, Tasks, Query, Aliases) / palette / filter / profiles (`[RO]`) |
| `j`/`k`, `g`/`G`, `PgUp`/`PgDn` | Navigate rows or scroll detail, doctor, and help screens |
| `o` / `O` / `r` / `?` / `q` | Cycle sort / reverse sort / refresh (5s auto) / scrollable help / quit |
| `Enter` / `d`, `m`, `s`, `h`, `.` | Indices: sample docs, mappings, settings, jump to shards, toggle `.system` |
| `Enter` / `e`, `u` | Shards: live allocation explain, toggle unassigned-only |
| `Enter` / `p`, `t` | Nodes: thread-pool queues/rejections (`p`), hot threads (`t`) |
| `Enter`, `d`, `m` | Aliases: jump to target index, sample docs, or mappings |
| `i`, `m`, `Ctrl+R`, `[`/`]` | Query: edit inputs, toggle Search/REST mode, execute, cycle session history |

## Read-Only Safety & AI Agents

`es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI. `GET`, `HEAD`, `OPTIONS`, and read-only `POST` endpoints (`_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_ppl`, `_plugins/_ppl`, `_plugins/_sql`, `_query` ES|QL, `_analyze`, `_field_caps`, `_rank_eval`, `_search_shards`, `_terms_enum`, `_validate/query`, `_cluster/allocation/explain`, `_render/search_template`) are allowed. Path encoding/traversal tricks and `PUT`/`DELETE`/`PATCH`/mutating `POST` endpoints fail with exit `5` unless `--allow-write` is passed. Redirects are disabled so credentials cannot leak across hosts.

```bash
npx skills add GBerghoff/es9s
```

Start agents with `es9s doctor --short --no-color` (~60 tokens) or `--json` instead of raw `curl`. Credentials in URLs, headers, and errors are redacted as `[REDACTED]`, and terminal escapes in cluster strings are stripped. See [`skills/es9s/SKILL.md`](skills/es9s/SKILL.md).
