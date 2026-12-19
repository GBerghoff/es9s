<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.png">
  <img alt="es9s: Elasticsearch &amp; OpenSearch in your terminal" src="assets/banner.png">
</picture>

# es9s

[![CI](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml/badge.svg)](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/GBerghoff/es9s)](https://github.com/GBerghoff/es9s/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-linux%20%7C%20macos%20%7C%20windows-lightgrey)](https://github.com/GBerghoff/es9s/releases)

A terminal UI and read-safe diagnostic CLI for Elasticsearch (7/8/9) and OpenSearch (2/3). Built for debugging clusters over SSH or `kubectl port-forward`, and for coding agents that need compact diagnostics instead of megabytes of raw cluster JSON.

![es9s demo](assets/demo.gif)

## Install

```bash
# Homebrew (macOS / Linux)
brew install GBerghoff/tap/es9s

# Shell script (Linux / macOS)
curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | sh
# Rootless install to ~/.local/bin:
curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | INSTALL_DIR="$HOME/.local/bin" sh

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
es9s doctor --short --no-color                             # compact 4-8 line cluster triage (~80 tokens)
es9s doctor --json                                         # full JSON diagnostics
es9s inspect payments-2026 --mappings --json               # flattened field schema (with vector dims)
es9s query payments-write -q 'status:500' --size 10 --json # bounded search
es9s query --esql 'FROM payments-2026 | STATS count=COUNT(*) BY status'
es9s diff staging:payments-write prod:payments-write --short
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
| `es9s doctor` | Diagnose cluster health, node thresholds, unassigned shards, ILM/ISM errors, rollover alias/template gaps, closed indices, write blocks, and JVM circuit breakers |
| `es9s indices [pattern]` | List indices (`--unhealthy`, `--sort name\|docs\|size\|health`, `--include-system`; keeps `.ds-*` by default) |
| `es9s shards [index]` | List shard states and unassigned reasons (`--index`, `--unassigned`, `--include-system`) |
| `es9s aliases [pattern]` | List alias-to-index mappings (`--pattern` matches alias or index, `--write-only`) |
| `es9s nodes [node]` | List nodes (`--node` name or glob), `--thread-pools` (`--active`), and `--hot-threads` |
| `es9s tasks` | List active cluster tasks (`--node` name or glob, `--action`) |
| `es9s explain [index]` | Explain unassigned shard allocation (`--index`, `--shard`, `--primary`, `--raw`) |
| `es9s inspect <index>` | Show summary, aliases, root `dynamic`/`_source` options, flattened `--mappings` (`[meta]`), `--settings`, and `--sample N` docs (`0` skips search; `--raw` keeps vectors) |
| `es9s query [index]` | Search via Lucene (`-q`), JSON DSL (`-d`, `@file`, `-`), ES\|QL (`--esql`), or OpenSearch PPL (`--ppl`), with `--size`, `--sort`, `--fields`, `--raw` |
| `es9s req <METHOD> <PATH>` | Send a REST request (`-d`, `-c`/`--compact` to minify JSON and collapse vector arrays); mutating requests blocked unless `--allow-write` is set |
| `es9s diff <left> <right>` | Compare field mappings, analyzers, vector dims/similarity, root `dynamic`/`_source`, and settings across indices, profiles (`staging:idx prod:idx`), or cluster URLs (`--mappings-only`, `--settings-only`, `--left-profile`/`--right-profile`, `--left-url`/`--right-url`, `--ccs`, `--exit-zero`) |
| `es9s snapshots [repo]` | Audit snapshot repositories, SLM policies, uncovered user indices, and recent/failed snapshots (`--failed`, `--limit`) |
| `es9s profile <subcommand>` | Manage saved profiles (`list`, `show`, `add --use`, `use`, `rm`; supports env-backed `--api-key-env`, `--password-env`, and `--bearer-env`) |
| `es9s completion <shell>` | Generate shell completions (`bash`, `zsh`, `fish`, `powershell`) with dynamic `-P` profile completion |

Global flags: `-P`/`--profile`, `--url`, `--cloud-id`, `-u`/`--user`, `-p`/`--password` (`--password-stdin`), `--api-key` (`--api-key-stdin`), `--bearer` (`--bearer-stdin`), `--aws-sigv4` (`--aws-region`, `--aws-service`, `--aws-profile`), `--cacert`, `--cert`/`--key`, `-H`/`--header`, `-k`/`--insecure`, `--timeout`, `--config`, `--allow-write`, `--short` (`-s`), `--json`, `-c`/`--compact`, `--text`, `--no-color`. Stdout switches to JSON automatically when piped unless `--text` or `--short` is passed.

### Connection Precedence & Exit Codes

Precedence: `CLI flags > environment variables > selected/active profile > http://localhost:9200`. Overriding `--url`, `--cloud-id`, `ES*_URL`, or `*_CLOUD_ID` to a different origin without `-P` does not inherit credentials from `active_profile`.

Supported environment variables:
- `ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`
- `ES9S_USER`, `ES_USER`, `ELASTICSEARCH_USER`, `OPENSEARCH_USER`
- `ES9S_PASSWORD`, `ES_PASSWORD`, `ELASTICSEARCH_PASSWORD`, `OPENSEARCH_PASSWORD`
- `ES9S_API_KEY`, `ES_API_KEY`, `ELASTICSEARCH_API_KEY`, `OPENSEARCH_API_KEY`
- `ES9S_BEARER_TOKEN`, `ES_BEARER_TOKEN`, `ELASTICSEARCH_BEARER_TOKEN`, `OPENSEARCH_BEARER_TOKEN`
- `ES9S_CACERT`, `ES_CACERT`, `ELASTICSEARCH_CACERT`, `OPENSEARCH_CACERT`, `ES9S_CERT`, `ES9S_KEY`
- `ES9S_CLOUD_ID`, `ELASTIC_CLOUD_ID`
- `ES9S_AWS_SIGV4`, `ES9S_AWS_REGION`, `ES9S_AWS_SERVICE`, `ES9S_AWS_PROFILE` (`AWS_REGION`, `AWS_DEFAULT_REGION`, `AWS_PROFILE`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_SHARED_CREDENTIALS_FILE`, `AWS_CONFIG_FILE`)
- `ES9S_INSECURE`, `ES_INSECURE`, `ELASTICSEARCH_INSECURE`, `OPENSEARCH_INSECURE`
- `ES9S_PROFILE`, `ES9S_CONFIG`, `ES9S_TIMEOUT`, `XDG_CONFIG_HOME`, `NO_COLOR`

| Code | Meaning |
|------|---------|
| `0` | Green cluster (`doctor`) or command succeeded |
| `1` | Yellow cluster or warning finding (`doctor`), or schema/setting differences detected (`diff` without `--exit-zero`) |
| `2` | Red cluster, critical finding (`doctor`), or HTTP 5xx |
| `3` | Connection, timeout, TLS, redirect (3xx), or 32 MiB response limit |
| `4` | Authentication or authorization failure (HTTP 401 or 403) |
| `5` | Bad flags, HTTP 4xx, or write blocked by read-only guard |

## TUI Keybindings

| Key | Action |
|-----|--------|
| `1`-`7`, `:`, `c` | Workspaces (`1` Triage, `2` Nodes, `3` Indices, `4` Aliases, `5` Shards, `6` Tasks, `7` Query), live command palette (`:doc`, `:analyze <idx> [field=<f>] <text>`, `:query`), profile switcher (resets to `[RO]`) |
| `/`, `X`, `Esc` / `Backspace` | Multi-token filter (`/yellow logs !kibana`) or text search (`n`/`N`), clear filter (`X`), close popup or pop back through pivot trail (`Esc`) |
| `Space`, `Tab`, `z` | Toggle synchronized Split Inspector (bottom split `<120` cols, right split `>=120` cols), focus Inspector (`Tab`), full-width zoom (`z`) |
| `y`, `s` (`o`/`O`), `r`, `P`, `?`, `q` | `which-key` Yank menu (OSC 52 + OS clipboard: ID, JSON, redacted `curl`, `es9s` CLI), Sort column menu (`s`), refresh (`r`), pause 5s polling (`P`), help (`?`), quit (`q`) |
| `Enter` (Triage) | Pivot directly to the offending Node, Unassigned Shards, or Runaway Task |
| `Enter`/`p`, `H`, `t`, `h` | Nodes: thread pools & live `rej/s` (`p`), hot threads (`H`), pivot to node Tasks (`t`) or Shards (`h`) |
| `Enter`/`h`, `m`, `d`, `i`, `Q`, `.` | Indices: pivot to Shards (`Enter`/`h`), inspect Mappings (`m`), Sample Docs (`d`), Settings (`i`), open Query Workbench (`Q`), toggle `.system` (`.`) |
| `Enter`/`e`, `u`, `n`, `i`, `.` | Shards: live Allocation Explain (`Enter`/`e`), unassigned-only (`u`), jump to Node (`n`) or Index (`i`), toggle `.system` (`.`) |
| `Enter`/`d`, `!`, `n`, `C` | Tasks: task detail (`Enter`/`d`), toggle `<2s` monitor tasks (`!`), jump to Node (`n`), stage `_cancel` in REST (`C`) |
| `i`, `m` (`Alt+1..4`), `Ctrl+R`, `Ctrl+E`, `Ctrl+F`, `Ctrl+B`, `t`/`a`/`J`/`v`/`C`, `[`/`]` | Query Workbench: edit, switch `DSL` / `ES\|QL` or `PPL` / `Lucene` / `REST`, run (`Ctrl+R`), open `$EDITOR` (`Ctrl+E`), format JSON (`Ctrl+F`), schema sidebar (`Ctrl+B`), toggle Hits Table (`t`) / Aggs (`a`) / JSON (`J`), raw vectors (`v`), fold JSON (`C`), persistent history (`[`/`]`) |

## Read-Only Safety & AI Agents

`es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI. Safe `GET`/`HEAD`/`OPTIONS` calls and read-only `POST` endpoints (such as `_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_sql/translate`, `_ppl`, `_plugins/_ppl`, `_plugins/_sql`, `_query` ES|QL, `_analyze`, `_field_caps`, `_rank_eval`, `_search_shards`, `_terms_enum`, `_validate/query`, `_cluster/allocation/explain`, `_search/template`, `_render/search_template`) are allowed. Mutating methods, `_flush`/`_refresh`, `?scroll=`, and path traversal or encoding tricks fail with exit `5` unless `--allow-write` is passed. Redirects are disabled so credentials cannot leak across hosts.

```bash
npx skills add GBerghoff/es9s
```

Start agents with `es9s doctor --text` (or `--short`) instead of raw `curl`. Credentials in URLs, headers, and errors are redacted as `[REDACTED]`, and terminal control sequences in cluster strings are stripped or escaped. See [`skills/es9s/SKILL.md`](skills/es9s/SKILL.md).
