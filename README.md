<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.png">
  <img alt="es9s: Elasticsearch &amp; OpenSearch in your terminal" src="assets/banner.png">
</picture>

# es9s

[![CI](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml/badge.svg)](https://github.com/GBerghoff/es9s/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/GBerghoff/es9s)](https://github.com/GBerghoff/es9s/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-linux%20%7C%20macos%20%7C%20windows-lightgrey)](https://github.com/GBerghoff/es9s/releases)

Terminal UI and CLI for inspecting and debugging Elasticsearch (7/8/9) and OpenSearch (2/3) clusters.

Built for SSH sessions, port-forwards, and outages when Kibana or Dashboards is down. Supports Elastic Cloud, API keys, mTLS, and AWS SigV4, and diffs mappings or settings across clusters.

![es9s demo](assets/demo.gif)

## Install

```bash
# Homebrew (macOS / Linux)
brew install GBerghoff/tap/es9s

# Shell script (Linux / macOS)
curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | sh

# Go
go install github.com/GBerghoff/es9s/cmd/es9s@latest
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/GBerghoff/es9s/main/install.ps1 | iex
```

`install.sh` and `install.ps1` verify archive SHA-256 digests against `checksums.txt` and automatically run keyless Sigstore Cosign verification (`checksums.txt.sigstore.json`) when `cosign` is on `PATH` (see [`.github/SECURITY.md`](.github/SECURITY.md) for manual verification commands).

## Example

```text
$ es9s doctor --short
cluster: prod-search (elasticsearch 8.17.0)
status:  YELLOW (exit=1)
summary: nodes=3(3 data) shards=42(21 pri, 2 unass) heap=62% disk=54.1%
issue:   [WARN] Shard routing, tier, or awareness filter mismatch (ROUTING_OR_TIER_MISMATCH)
fix:     Inspect index tier/routing settings: es9s inspect orders-2026 --settings
```

## Usage

```bash
es9s                                            # launch interactive TUI
es9s doctor                                     # check cluster health, shards, watermarks, ILM/ISM
es9s doctor --short                             # compact 5-8 line summary
es9s doctor --exit-zero                         # exit 0 on warning/critical findings (errors 3-5 still fail)
es9s indices --unhealthy                        # list yellow, red, or closed indices
es9s shards --unassigned                        # list unassigned shards and reasons
es9s explain                                    # explain why a shard is unassigned

# Inspect schema, settings, sample docs, and diff across clusters
es9s inspect orders
es9s diff staging:orders prod:orders
es9s snapshots --failed

# Search via Lucene, Query DSL, ES|QL, or OpenSearch PPL
es9s query orders -q "status:500" --size 10
es9s query orders -d @agg.json
es9s query --esql "FROM orders | STATS count = COUNT(*) BY status"
es9s query --ppl "source=orders | stats count() by status"

# Raw REST request (compacts >32-element numeric vectors by default; pass --raw for full arrays; writes require --allow-write)
es9s req GET /_cluster/settings

# Target a URL directly or save a named profile
es9s --url https://es.internal:9200 --api-key "$ES_API_KEY" doctor
es9s profile add prod --url https://es.internal:9200 --api-key-env ES_PROD_API_KEY --use
```

Run `es9s --help` or `es9s <command> --help` for all flags (`--json`, `--short`, `--cloud-id`, `--aws-sigv4`, `--cacert`, `-u`/`-p`, etc.). Honors `ES9S_*`, `ES_*`, `ELASTICSEARCH_*`, `OPENSEARCH_*`, and `ELASTIC_CLOUD_ID` environment variables.

## Subcommands

| Command | Description |
|---|---|
| `es9s` | Launch the interactive TUI |
| `es9s doctor` | Check cluster health, heap/disk watermarks, unassigned shards, ILM/ISM errors, write blocks, and circuit breakers (`--exit-zero` suppresses exit `1`/`2` on findings) |
| `es9s indices [pattern]` | List indices with health, doc counts, and store sizes |
| `es9s shards [index]` | List shard placement and unassigned reasons |
| `es9s aliases [pattern]` | List aliases, filters, routing, and write targets |
| `es9s nodes [node]` | Show node CPU, heap, disk, thread pools, and hot threads |
| `es9s tasks` | List running cluster tasks |
| `es9s explain [index]` | Explain why an unassigned shard cannot allocate |
| `es9s inspect <index>` | Show index summary, aliases, flattened mappings, settings, and sample docs |
| `es9s query [index]` | Run Lucene, Query DSL, ES\|QL, or OpenSearch PPL queries |
| `es9s diff <left> <right>` | Diff mappings and settings across indices, profiles, or cluster URLs |
| `es9s snapshots [repo]` | Check snapshot repositories, SLM policies, uncovered indices, and failures |
| `es9s req <method> <path>` | Send a raw REST request (compacts `>32`-element numeric vectors unless `--raw` is set; writes require `--allow-write`) |
| `es9s profile <cmd>` | Manage saved connection profiles (`list`, `show`, `add`, `use`, `rm`) |
| `es9s completion <shell>` | Generate shell completions (`bash`, `zsh`, `fish`, `powershell`) |

## TUI keys

| Key | Action |
|---|---|
| `1`-`7` | Switch views (`1` Triage, `2` Nodes, `3` Indices, `4` Aliases, `5` Shards, `6` Tasks, `7` Query) |
| `/` / `X` | Filter rows (`/yellow logs !kibana`) / clear filter |
| `Enter` / `Esc` | Drill into selected item / step back |
| `Space` / `z` | Toggle split inspector / zoom full width |
| `m` / `d` / `i` / `e` | View mappings, sample docs, settings, or allocation explain |
| `:` / `c` / `y` / `?` | Command palette, switch profile, copy/yank menu, or full keybinding help |

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Healthy (`doctor`), `--exit-zero` on `doctor`/`diff`, or command succeeded |
| `1` | Yellow cluster, warning finding (`doctor`), or schema/settings diff found (`diff`) |
| `2` | Red cluster, critical finding (`doctor`), or HTTP 5xx |
| `3` | Connection, timeout, or TLS failure |
| `4` | Authentication or authorization failure (HTTP 401 / 403) |
| `5` | Bad flags, HTTP 4xx, or write blocked by read-only mode |

## AI agents

```bash
npx skills add GBerghoff/es9s
```

`es9s` runs read-only by default and blocks mutating methods, `_flush`/`_refresh`, and scroll contexts unless `--allow-write` is set. HTTP redirects are always refused by the client to prevent SSRF and credential forwarding (`--allow-write` permits mutating HTTP methods and endpoints, not redirects); pair `es9s` with a read-only cluster API key or RBAC role. Piped output defaults to JSON, `--text` and `--short` print compact summaries, long numeric vectors are collapsed automatically across `inspect`, `query`, and `req` (pass `--raw` to keep full arrays), and auth headers or credentials in cluster settings are redacted. Skill source: [`skills/es9s/SKILL.md`](skills/es9s/SKILL.md).
