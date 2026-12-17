# Architecture

## Overview

`es9s` shares one REST client, config resolver, and diagnostic engine between its interactive Bubble Tea TUI and its headless CLI subcommands.

```
                  +---------------------------+
                  |        cmd/es9s           |
                  |  Cobra CLI + flags + TTY  |
                  +------------+--------------+
                               |
              +----------------+----------------+
              v                                 v
+---------------------------+     +---------------------------+
|       internal/tui        |     |     internal/render       |
|  Bubble Tea v2 views/keys |     | Text, short, JSON, schema |
+-------------+-------------+     +-------------+-------------+
              |                                 |
              +----------------+----------------+
                               v
                  +---------------------------+
                  |     internal/doctor       |
                  |  Health + Explain rules   |
                  +------------+--------------+
                               |
                               v
                  +---------------------------+
                  |     internal/client       |
                  |  Raw net/http + RO guard  |
                  +------------+--------------+
                               |
              +----------------+----------------+
              v                                 v
+---------------------------+     +---------------------------+
|     internal/config       |     |     internal/redact       |
|  Profiles, env, symlinks  |     |  Secrets + ANSI sanitize  |
+---------------------------+     +---------------------------+
```

## Package Layout

- `cmd/es9s/`: Cobra entry point, flag resolution, `charmbracelet/x/term` TTY detection, `--short` / `--json` / `--text` output handling with JSON error envelopes, subcommands (`doctor`, `indices`, `shards`, `aliases`, `nodes`, `tasks`, `explain`, `inspect`, `query`, `req`, `profile`), and TUI launch guard.
- `internal/exitcode/`: Typed `CodedError` mapping outcomes to exit codes (`0` OK, `1` warning/yellow, `2` critical/red/5xx, `3` connection/TLS/size-limit, `4` auth, `5` bad request or blocked write).
- `internal/redact/`: Secret scrubbing for URLs (userinfo and sensitive query parameters), HTTP headers, Authorization tokens, and error messages, plus `SanitizeTerminal` and `SanitizeInline` to strip ANSI/C1/DCS/APC/OSC escape sequences, C0/DEL/C1 controls, and BiDi overrides.
- `internal/config/`: Profile loading/saving (`~/.config/es9s/config.yaml`) and precedence resolution (`CLI flags > env vars > active profile > defaults`).
- `internal/client/`: Raw JSON `net/http` client, Elasticsearch/OpenSearch detection (including OpenSearch 3.0 `cluster_manager` fallback), tolerant `_cat` JSON decoding, `.ds-*` data stream awareness (`IsSystemIndex`), plain-text `_nodes/hot_threads` parsing, strict route-shape read-only guard, bounded response reads, and lazy TLS setup.
- `internal/doctor/`: Cluster diagnostics combining `_cluster/health`, `_cat/nodes`, `_cat/shards`, and `_cluster/allocation/explain` via `Diagnose` and `DiagnoseSnapshot` into deduped findings with remediation fixes.
- `internal/ui/`: Shared Lipgloss v2 color tokens and badge styles.
- `internal/render/`: Compact `--short` summaries, fixed-width display-column-aware tables, syntax-colored JSON, pruned allocation explain payloads, compacted vector hits, and deduplicated flattened mappings.
- `internal/tui/`: Seven-view Bubble Tea v2 application (`Doctor`, `Indices`, `Shards`, `Nodes`, `Tasks`, `Query`, `Aliases`) with concurrent snapshot polling (`DiagnoseSnapshot`), request sequence guards, live filtering, sorting, command palette, profile switcher (resetting write mode to `[RO]`), query history, and scrollable overlays.

## Design Decisions

1. **Raw `net/http` over Elastic's official Go client.**
   Elastic's Go client sends and validates Elastic product headers (`X-Elastic-Product`), which rejects OpenSearch clusters. Talking plain JSON over `net/http` supports Elasticsearch 7/8/9 and OpenSearch 2/3 through one codebase, avoids generated model bloat, and handles `_cat` quirks (mixed string/number/`null` fields, OpenSearch `cluster_manager` vs `master`) cleanly.

2. **Read-only by default with strict route-shape allowlisting.**
   Both TUI and CLI block `PUT`, `DELETE`, `PATCH`, and mutating `POST` requests unless `--allow-write` is set. `POST` is permitted in read-only mode only for explicit route shapes (`_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_ppl`, `_query` ES|QL, `_analyze`, `_field_caps`, `_rank_eval`, `_search_shards`, `_terms_enum`, `_validate/query`, `_cluster/allocation/explain`, `_render/search_template`), while rejecting percent-encoded paths, `;`, `\`, `..`, and typeless `_doc` write collisions. Redirects are disabled so `Authorization` headers cannot leak across hosts.

3. **Symlink-safe atomic config writes.**
   Tools that overwrite `~/.config/.../config.yaml` by writing a temp file and renaming directly onto the config path replace symlinks with regular files. `config.Save` inspects `os.Lstat`, resolves symlinks with `filepath.EvalSymlinks`, and performs the atomic `0600` temp-file rename against the target file.

4. **Lazy TLS initialization.**
   CA certificate files are only loaded when the cluster scheme is `https` and `--insecure` is false. Connecting to `http://localhost:9200` never fails on missing cert paths even if an environment variable or inactive profile references a CA file.

5. **Deduped allocation diagnostics, `.ds-*` visibility, and compact agent outputs.**
   `doctor` groups unassigned shards by index, primary/replica role, and `unassigned.reason`, explaining up to five distinct groups. `IsSystemIndex` keeps `.ds-*` data stream backing indices visible while hiding `.security`/`.kibana` metadata indices. `inspect --mappings` deduplicates across backing indices into sorted `field -> type` rows, `explain --json` prunes `YES` deciders unless `--raw` is passed, and `query`/`inspect` summarize large numeric vector arrays unless `--raw` is passed.

6. **Terminal output sanitization and credential scrubbing.**
   Untrusted server strings pass through `SanitizeTerminal` / `SanitizeInline` before terminal rendering, and errors scrub raw passwords, bearer tokens, API keys, and derived base64 Basic/ApiKey header payloads.
