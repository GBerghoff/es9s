# Architecture

## Overview

`es9s` shares one REST client, profile resolver, redaction layer, and diagnostic engine across its interactive Bubble Tea v2 TUI and headless CLI subcommands.

```
                         +---------------------------+
                         |        cmd/es9s           |
                         |  Cobra CLI + flags + TTY  |
                         +------------+--------------+
                                      |
            +-------------------------+-------------------------+
            v                                                   v
+---------------------------+                       +---------------------------+
|       internal/tui        |                       |     internal/render       |
|  Bubble Tea v2 workspaces |                       | Text, short, JSON, tables |
+-------------+-------------+                       +-------------+-------------+
              |                                                   |
              +------------+-------------------------+------------+
                           v                         v
              +---------------------------+  +---------------------------+
              |     internal/doctor       |  |       internal/diff       |
              | Health, ILM/ISM, breakers |  |  Mapping & settings diff  |
              +-------------+-------------+  +-------------+-------------+
                            |                              |
                            +--------------+---------------+
                                           v
                              +---------------------------+
                              |     internal/client       |
                              | net/http, SigV4, RO guard |
                              +------------+--------------+
                                           |
                           +---------------+---------------+
                           v                               v
              +---------------------------+   +---------------------------+
              |     internal/config       |   |     internal/redact       |
              |  Profiles, Cloud ID, env  |   |  Secrets + ANSI sanitize  |
              +---------------------------+   +---------------------------+
```

## Package Layout

- `cmd/es9s/`: Cobra entry point, output flag validation (`--short`, `--text`, `--json`, `-c`/`--compact`), `charmbracelet/x/term` TTY detection, subcommands (`doctor`, `indices`, `shards`, `aliases`, `nodes`, `tasks`, `explain`, `inspect`, `query`, `req`, `snapshots`, `diff`, `profile`, `completion`), and non-interactive TUI launch guard.
- `internal/exitcode/`: Typed `CodedError` mapping outcomes to stable exit codes (`0` OK, `1` warning/yellow/drift, `2` critical/red/5xx, `3` connection/TLS/redirect/size-limit, `4` auth, `5` bad request or blocked write).
- `internal/redact/`: Fast pre-screened secret scrubbing (checking sentinel prefixes and markers before invoking regular expressions) for URLs (userinfo, signed-URL query parameters, and webhook path tokens), HTTP headers (including AWS SigV4), PEM blocks, cluster/snapshot/security JSON settings, and error strings, plus `SanitizeTerminal`, `SanitizeInline`, and `EscapeJSONControls` to strip or escape ANSI/C1/DCS/APC/OSC sequences, C0/DEL controls, and Unicode BiDi overrides.
- `internal/config/`: Profile persistence (`~/.config/es9s/config.yaml`), base-URL path validation, Elastic Cloud ID decoding (`<name>:<base64>`), env-backed credentials (`password_env`, `api_key_env`, `bearer_env`), bounded single-line stdin secrets, cross-origin credential and TLS-flag isolation, and precedence resolution (`CLI flags > env vars > selected/active profile > defaults`).
- `internal/client/`: Raw JSON `net/http` client (`client.go`, `api.go`), Elasticsearch (7/8/9) and OpenSearch (2/3) flavor detection, stdlib AWS SigV4 request signing for `es` and `aoss` (`sigv4.go`), lightweight routing-only shard queries, ILM/ISM lifecycle error, index operational state (`_settings` + `_alias`), JVM circuit breaker, Elasticsearch SLM (`/_slm/policy`) and OpenSearch Snapshot Management (`/_plugins/_sm/policies`) policy inspection, and bounded snapshot detail inspection (`lifecycle.go`), master-timeout `?local=true` resilient fallback, `.ds-*` user vs system data-stream classification, route-shape + SQL/ES|QL body read-only guard (`guard.go`), 32 MiB bounded response reads, and lazy TLS/mTLS setup.
- `internal/doctor/`: Cluster diagnostics (`doctor.go`, `rules.go`, `lifecycle.go`) shared by `es9s doctor` and TUI `1 Triage`, combining `_cluster/health`, `_cat/nodes`, routing-only `_cat/shards`, `_cluster/allocation/explain`, flavor-targeted ILM/ISM errors, active rollover generation & template checks, multi-write alias detection, closed indices, write blocks, and JVM circuit breakers into deduplicated findings.
- `internal/diff/`: Canonical mapping flattener (`FlattenMappings`, shared with `internal/render`) and concurrent schema/settings comparison across indices, aliases, saved profiles (`staging:idx prod:idx`), Cross-Cluster Search (`--ccs`), or cluster URLs (`--left-url` / `--right-url`).
- `internal/ui/`: Shared Lipgloss v2 color palette and status styles.
- `internal/render/`: Compact `--short` summaries (`short.go`), display-column-aware tables (`render.go`), diff and snapshot formatters (`diff.go`, `snapshots.go`), syntax-colored JSON (`jsoncolor.go`), normalized ES|QL and OpenSearch PPL tabular grids, pruned allocation explain payloads, and streaming numeric vector compaction (`>32` elements) used by default across `inspect`, `query`, and `req` (`--raw` opts out).
- `internal/tui/`: Modular Bubble Tea v2 workspace (`model.go`, `views.go`, `triage.go`, `polling.go`, `inspector.go`, `query_workbench.go`, `editor.go`, `chords.go`, `keys.go`, `table.go`, `cache.go`) spanning seven views (`Triage`, `Nodes`, `Indices`, `Aliases`, `Shards`, `Tasks`, `Query`) with throttled background polling, live thread-pool rejection rates (`rej/s`), synchronized Split Inspector, multi-dialect Query Workbench (`DSL`, `ES|QL`, `PPL`, `Lucene`, `REST`), `which-key` chord menus, and viewport-virtualized tables.

## Design Decisions

1. **Raw `net/http` and stdlib SigV4 over vendor SDKs.**
   Elastic's Go client sends and validates `X-Elastic-Product` headers, rejecting OpenSearch clusters, while `aws-sdk-go-v2` adds large transitive dependencies. Using `net/http` and `crypto/hmac` directly supports Elasticsearch 7/8/9, OpenSearch 2/3, Elastic Cloud, Amazon OpenSearch Service (`es`), and OpenSearch Serverless (`aoss`) in one static binary.

2. **Cluster-state-light diagnostics on multi-thousand-index clusters.**
   Fetching `GET /*` deserializes `MappingMetadata` across every index in `ClusterState`, and requesting `docs,store` in `/_cat/shards` broadcasts `IndicesStatsAction` RPCs across every data node. `es9s` queries targeted `_settings`/`_alias` routes for operational checks, uses routing-only `_cat/shards` headers (`index,shard,prirep,state,node,unassigned.reason`) when diagnosing unassigned shards, caps snapshot detail enrichment to the newest displayed window, and throttles TUI shard polling on `>2,000`-shard clusters when health counters are steady.

3. **Client-side read-only guardrail with origin isolation.**
   Both TUI and CLI block mutating methods, `GET` bodies, mutating `GET` routes, state-persisting scroll/async parameters, mutating SQL verbs (including inside CTEs), `_`-prefixed base-URL path splits, and non-allowlisted `POST` routes unless `--allow-write` is set. HTTP redirects are disabled, and cross-origin flags or TUI profile switches never inherit ambient credentials or `ES*_INSECURE` overrides. Because client-side `[RO]` is a UX guardrail rather than a server boundary, production deployments should pair `es9s` with a read-only RBAC role or API key.

4. **Symlink-safe atomic `0600` config and history writes.**
   `config.Save` resolves dotfile symlink chains via `os.Lstat` and `os.Readlink` and writes `0600` temp files with `fsync` and atomic rename in the target directory.

5. **Lazy TLS/mTLS initialization and master-timeout `?local=true` resilience.**
   CA and client certificates are loaded only for `https://` endpoints, and `HealthResilient`, `CatIndicesResilient`, and `CatShardsResilient` automatically retry with `?local=true` on master/cluster-manager timeouts (`503`/`504`) so the TUI remains usable during master elections.

6. **Visible-row TUI slicing, streaming vector compaction, and fast secret pre-screening.**
   TUI tables maintain stable entity-key cursor locking (`SyncRows`) and slice collections to visible terminal rows before cell formatting or ANSI styling. CLI formatters (`--text`, `--short`, `--json`, `-c`) prune `YES` allocation deciders, deduplicate shard/ILM/breaker findings, collapse `>32`-element numeric vectors to `[<numeric_array len=N>]` via streaming compaction across `inspect`, `query`, and `req` (unless `--raw` is passed), and pre-screen payloads for secret markers before running regex scrubbers.
