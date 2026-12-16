# es9s

A `k9s`-style terminal UI and agent-friendly CLI for Elasticsearch (7/8/9) and OpenSearch (2/3). Built for terminal debugging over SSH or `kubectl port-forward`, and for coding agents that need deterministic JSON diagnostics without pulling megabytes of raw cluster state.

## Install

Build locally with Go 1.25+:

```sh
CGO_ENABLED=0 go build ./cmd/es9s
```

Or install into `GOBIN`:

```sh
CGO_ENABLED=0 go install ./cmd/es9s
```

## Quick Start

```sh
# Instant simulated cluster + interactive TUI (no Docker required)
es9s demo

# Serve the simulated cluster on localhost to test CLI commands in another terminal
es9s demo --serve --addr 127.0.0.1:19200

# Connect to a real cluster (defaults to http://localhost:9200)
es9s
es9s --url https://localhost:9200 -u elastic -p changeme --insecure

# Run headless cluster diagnostics
es9s doctor
es9s doctor --json
```

## CLI Subcommands

| Command | Purpose |
|---------|---------|
| `es9s` | Launch interactive TUI (requires a TTY) |
| `es9s demo` | Start an in-process simulated Elasticsearch 8.17 cluster (`--serve`, `--addr`, `--doctor`) |
| `es9s doctor` | Diagnose cluster health, node thresholds, and unassigned shards with plain-English fixes |
| `es9s indices` | List indices (`--pattern`, `--unhealthy`, `--include-system`, `--sort name\|docs\|size\|health`) |
| `es9s aliases` | List alias-to-index mappings (`--pattern`, `--write-only`) |
| `es9s nodes` | List nodes (`--node`), thread-pool queues/rejections (`--thread-pools`), and `--hot-threads` |
| `es9s explain` | Explain unassigned shard allocation (`--index`, `--shard`, `--primary`) |
| `es9s inspect <index>` | Show flattened field mappings (`--mappings`), settings (`--settings`), and sample docs (`--sample N`) |
| `es9s query [index]` | Search via Lucene (`-q`) or JSON DSL (`-d`), bounded by `--size` (default 10) and `--fields` |
| `es9s req <METHOD> <PATH>` | Send a REST request (`-d`); mutating requests blocked unless `--allow-write` is passed |
| `es9s profile <subcommand>` | Manage profiles (`list`, `show`, `add`, `use`) in `~/.config/es9s/config.yaml` |

Stdout automatically switches to JSON when piped unless `--text` is passed.

### Connection Precedence

`CLI flags > environment variables > active profile > http://localhost:9200`

Supported environment variables:
- `ES9S_URL`, `ES_URL`, `ELASTICSEARCH_URL`, `OPENSEARCH_URL`
- `ES9S_USER`, `ES_USER`, `ELASTICSEARCH_USER`, `OPENSEARCH_USER`
- `ES9S_PASSWORD`, `ES_PASSWORD`, `ELASTICSEARCH_PASSWORD`, `OPENSEARCH_PASSWORD`
- `ES9S_API_KEY`, `ES_API_KEY`, `ELASTICSEARCH_API_KEY`
- `ES9S_BEARER_TOKEN`, `ES_BEARER_TOKEN`, `OPENSEARCH_BEARER_TOKEN`
- `ES9S_CACERT`, `ES_CACERT`, `ELASTICSEARCH_CACERT`
- `ES9S_INSECURE`, `ES_INSECURE`
- `ES9S_PROFILE`, `ES9S_CONFIG`, `ES9S_TIMEOUT`

CA certificate files are only loaded for `https://` URLs when `--insecure` is false. Config saves resolve symlinks first so dotfiles links stay intact.

### Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Cluster green / request succeeded |
| `1` | Cluster yellow or warnings found |
| `2` | Cluster red, critical diagnosis, or HTTP 5xx |
| `3` | Connection, timeout, or TLS error |
| `4` | Authentication or authorization error (HTTP 401/403) |
| `5` | Invalid input, HTTP 4xx, or write blocked by read-only mode |

## TUI Keybindings

| Key | Action |
|-----|--------|
| `1`-`7` | Switch views: Doctor, Indices, Shards, Nodes, Tasks, Query, Aliases |
| `:` | Open command palette (`:health`, `:indices`, `:shards`, `:nodes`, `:tasks`, `:query`, `:aliases`, `:ctx`, `:q`) |
| `c` | Open live profile/context switcher without restarting |
| `/` | Live filter current view |
| `j`/`k`, `g`/`G`, `PgUp`/`PgDn` | Navigate rows or scroll detail/doctor text |
| `o` / `O` | Cycle sort column / reverse sort direction |
| `r` | Refresh now (auto-refreshes every 5s when idle) |
| `Enter` / `d`, `m`, `s`, `h`, `.` | Indices: sample docs, mappings, settings, jump to shards, toggle `.system` |
| `Enter` / `e`, `u` | Shards: live allocation explain, toggle unassigned-only |
| `Enter` / `p`, `t` | Nodes: thread-pool queues/rejections (`p`), hot threads (`t`) |
| `Enter`, `d`, `m` | Aliases: jump to target index, sample docs, or mappings |
| `i`, `m`, `Ctrl+R`, `Alt+Up/Dn`, `[`/`]` | Query: edit inputs, toggle Search/REST mode, execute, cycle session history |
| `?` / `q` | Toggle help / quit |

## Read-Only Safety

`es9s` runs in read-only mode (`[RO]`) by default across both TUI and CLI. `GET`, `HEAD`, `OPTIONS`, and allowlisted read-only `POST` endpoints (`_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_ppl`, `_analyze`, `_field_caps`, `_validate/query`, `_cluster/allocation/explain`, `_render/search_template`) are permitted. `PUT`, `DELETE`, `PATCH`, and mutating `POST` operations such as `_delete_by_query`, `_bulk`, or `_reindex` fail with exit code `5` unless `--allow-write` (or `--read-write`) is passed. HTTP redirects are not followed so credentials cannot leak across hosts.

## Coding Agent Snippet (`AGENTS.md` / `CLAUDE.md`)

Add this snippet to teach coding agents to use `es9s` safely:

```markdown
### Searching and debugging Elasticsearch / OpenSearch
Use `es9s` with `--json` instead of raw `curl` or dumping full index states:
1. Run `es9s doctor --json` first to check cluster status (exit 0 green, 1 yellow, 2 red) and shard allocation root causes.
2. Run `es9s aliases --json` and `es9s inspect <index> --mappings --json` to resolve write aliases and field types before writing queries.
3. Check node saturation with `es9s nodes --thread-pools --json` or `es9s nodes --hot-threads --json`.
4. Query bounded logs with `es9s query <index> -q '<lucene>' --size 10 --json`.
5. Never pass `--allow-write` to `es9s req` without explicit user approval.
```

See [skills/es9s/SKILL.md](skills/es9s/SKILL.md) for the full agent skill.
