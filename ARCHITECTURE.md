# Architecture

## Overview

`es9s` shares a single REST client, profile resolver, redaction layer, and diagnostic engine across its interactive Bubble Tea v2 TUI and headless CLI subcommands.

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

- `cmd/es9s/`: Cobra entry point, flag/stdin collision validation, `charmbracelet/x/term` TTY detection, `--short` / `--json` / `--text` output routing with JSON error envelopes, subcommands (`doctor`, `indices`, `shards`, `aliases`, `nodes`, `tasks`, `explain`, `inspect`, `query`, `req`, `snapshots`, `diff`, `profile`, `completion`), and non-interactive TUI launch guard.
- `internal/exitcode/`: Typed `CodedError` mapping outcomes to stable exit codes (`0` OK, `1` warning/yellow/drift, `2` critical/red/5xx, `3` connection/TLS/redirect/size-limit, `4` auth, `5` bad request or blocked write).
- `internal/redact/`: Secret scrubbing for URLs (userinfo and sensitive query parameters), HTTP headers, Authorization tokens, AWS keys, snapshot repository settings, and error strings, plus `SanitizeTerminal`, `SanitizeInline`, and `EscapeJSONControls` to strip or escape ANSI/C1/DCS/APC/OSC sequences, C0/DEL controls, and Unicode BiDi overrides.
- `internal/config/`: Profile persistence (`~/.config/es9s/config.yaml`), Elastic Cloud ID decoding (`<name>:<base64>`), env-backed credentials (`password_env`, `api_key_env`, `bearer_env`), bounded single-line stdin secrets, cross-origin credential isolation, and precedence resolution (`CLI flags > env vars > selected/active profile > defaults`).
- `internal/client/`: Raw JSON `net/http` client (`client.go`, `api.go`), Elasticsearch (7/8/9) and OpenSearch (2/3) flavor detection (including OpenSearch 3 `cluster_manager` fallback), stdlib AWS SigV4 request signing for `es` and `aoss` (`sigv4.go`), ILM/ISM lifecycle error, JVM circuit breaker, and snapshot repository inspection (`lifecycle.go`), master-timeout `?local=true` resilient fallback on health/indices/shards, tolerant `_cat` decoding, `.ds-*` data stream awareness, strict route-shape read-only guard (`guard.go`), 32 MiB bounded response reads, and lazy TLS/mTLS setup.
- `internal/doctor/`: Cluster diagnostics (`doctor.go`, `rules.go`, `lifecycle.go`) combining `_cluster/health`, `_cat/nodes`, `_cat/shards`, `_cluster/allocation/explain`, ILM/ISM lifecycle errors, and JVM circuit breakers via `Diagnose` and `DiagnoseSnapshot` into deduplicated findings with copy-pasteable remediation commands.
- `internal/diff/`: Concurrent mapping and effective-setting comparison across indices, aliases, saved profiles (`staging:idx prod:idx`), Cross-Cluster Search (`--ccs`), or arbitrary cluster URLs (`--left-url` / `--right-url`) with cross-origin credential scrubbing.
- `internal/ui/`: Shared Lipgloss v2 color palette and semantic status badges.
- `internal/render/`: Compact `--short` summaries (`short.go`), display-column-aware tables (`render.go`), diff and snapshot formatters (`diff.go`, `snapshots.go`), syntax-colored JSON (`jsoncolor.go`), normalized ES|QL and OpenSearch PPL tabular grids, pruned allocation explain payloads, and numeric vector compaction (`>32` elements).
- `internal/tui/`: Modular Bubble Tea v2 workspace (`model.go`, `views.go`, `triage.go`, `polling.go`, `inspector.go`, `query_workbench.go`, `editor.go`, `chords.go`, `keys.go`, `table.go`) spanning seven views (`Triage`, `Nodes`, `Indices`, `Aliases`, `Shards`, `Tasks`, `Query`) with background snapshot polling, live thread-pool rejection rates (`rej/s`), synchronized Split Inspector, multi-dialect Query Workbench (`DSL`, `ES|QL`, `PPL`, `Lucene`, `REST`), `which-key` chord menus, and viewport-virtualized tables.

## Design Decisions

1. **Raw `net/http` and stdlib SigV4 over vendor SDKs.**
   Elastic's Go client sends and validates `X-Elastic-Product` headers, rejecting OpenSearch clusters, while `aws-sdk-go-v2` adds heavy transitive dependencies. Using `net/http` and `crypto/hmac` directly supports Elasticsearch 7/8/9, OpenSearch 2/3, Elastic Cloud, Amazon OpenSearch Service (`es`), and OpenSearch Serverless (`aoss`) in one small static binary, while handling `_cat` quirks (mixed string/number/`null` fields, Serverless empty health strings, OpenSearch `cluster_manager` vs `master`) cleanly.

2. **Read-only by default with strict route-shape allowlisting and origin isolation.**
   Both TUI and CLI block `PUT`, `DELETE`, `PATCH`, mutating `GET` endpoints (`_flush`, `_refresh`), scroll-allocating queries (`?scroll=`), and non-allowlisted `POST` endpoints unless `--allow-write` is passed. `POST` is permitted in `[RO]` mode only for explicit read-only routes (`_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_sql/translate`, `_ppl`, `_plugins/_ppl`, `_plugins/_sql`, `_query` ES|QL, `_analyze`, `_field_caps`, `_rank_eval`, `_search_shards`, `_terms_enum`, `_validate/query`, `_cluster/allocation/explain`, `_search/template`, `_render/search_template`), while rejecting `#` fragments, `;` matrix parameters, `\`, `..`, percent-encoded traversal, and typeless `_doc` write collisions. HTTP redirects are disabled, and overriding `--url`, `--cloud-id`, or `diff --left-url/--right-url` to a different origin without `-P` never inherits credentials from `active_profile`.

3. **Symlink-safe atomic `0600` config writes.**
   Renaming a temp file directly onto `~/.config/es9s/config.yaml` would overwrite dotfile symlinks with a regular file. `config.Save` walks `os.Lstat` and `os.Readlink` (up to 40 hops, including chains whose final target does not exist yet) and performs the `0600` temp-file write, `fsync`, and atomic rename in the resolved target directory.

4. **Lazy TLS/mTLS initialization and master-timeout `?local=true` resilience.**
   CA and client certificates are loaded only when connecting to an `https://` endpoint (`--cacert` is skipped when `--insecure` is set), so `http://localhost:9200` never fails on stale cert paths. When a cluster's elected master / cluster-manager times out (`503`/`504` or deadline reserve), `HealthResilient`, `CatIndicesResilient`, and `CatShardsResilient` automatically retry with `?local=true` so the TUI remains usable during master elections.

5. **Viewport virtualization for 30,000+ shard clusters.**
   Large clusters routinely carry tens of thousands of shard rows. `internal/tui/table.go` and `views.go` maintain stable entity-key cursor locking (`SyncRows`) and slice filtered/sorted collections to the visible terminal window before computing cell padding, middle-truncation, or Lipgloss ANSI styles—keeping frame rendering O(visible rows).

6. **Low-token diagnostics, terminal sanitization, and secret scrubbing.**
   `doctor` deduplicates unassigned shards into up to five allocation-explain groups and merges ILM/ISM errors by policy/action and circuit-breaker trips by breaker name. `IsSystemIndex` keeps `.ds-*` data stream backing indices visible while hiding `.security`/`.kibana` metadata indices. `explain` prunes `YES` deciders unless `--raw` is passed, `query`/`inspect`/`req --compact` collapse `>32`-element numeric vector embeddings to `[<numeric_array len=N>]`, and all untrusted cluster text passes through terminal control sanitization and credential scrubbing before output.
