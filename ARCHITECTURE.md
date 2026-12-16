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
|  Bubble Tea v2 views/keys |     |  Text, JSON, schema flat  |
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
                  |     internal/client       |     +---------------------------+
                  |  Raw net/http + RO guard  |....>|       internal/demo       |
                  +------------+--------------+     |  In-proc ES 8.17 cluster  |
                               |                    +---------------------------+
              +----------------+----------------+
              v                                 v
+---------------------------+     +---------------------------+
|     internal/config       |     |     internal/redact       |
|  Profiles, env, symlinks  |     |  Secrets + ANSI sanitize  |
+---------------------------+     +---------------------------+
```

## Package Layout

- `cmd/es9s/`: Cobra entry point, flag resolution, auto-JSON detection when stdout is piped, subcommands (`doctor`, `indices`, `aliases`, `nodes`, `explain`, `inspect`, `query`, `req`, `profile`, `demo`), and terminal launch guard for bare `es9s`.
- `internal/exitcode/`: Typed `CodedError` mapping outcomes to semantic exit codes (`0` OK, `1` warning/yellow, `2` critical/red/5xx, `3` connection/TLS, `4` auth, `5` bad request or blocked write).
- `internal/redact/`: Secret scrubbing for URLs, HTTP headers, and error messages, plus `SanitizeTerminal` to strip ANSI escape sequences and C0 control characters from cluster payloads.
- `internal/config/`: Profile loading/saving (`~/.config/es9s/config.yaml`) and precedence resolution (`CLI flags > env vars > active profile > defaults`).
- `internal/client/`: Raw JSON `net/http` client, flavor detection, tolerant `_cat` JSON decoding, plain-text `_nodes/hot_threads` parsing, read-only request guard, and TLS setup.
- `internal/doctor/`: Cluster diagnostics combining `_cluster/health`, `_cat/nodes`, `_cat/shards`, and `_cluster/allocation/explain` into deduped findings with fixes.
- `internal/demo/`: Stateful in-process simulated Elasticsearch 8.17 HTTP cluster (`internal/demo`) for zero-Docker TUI and CLI demos (`es9s demo` and `es9s demo --serve`).
- `internal/ui/`: Shared Lipgloss v2 color tokens and badge styles.
- `internal/render/`: Compact text, pretty colored JSON, and flattened mapping schema renderers.
- `internal/tui/`: Seven-view Bubble Tea v2 application (`Doctor`, `Indices`, `Shards`, `Nodes`, `Tasks`, `Query`, `Aliases`) with live filtering, sorting, command palette, profile switcher, query history, and detail overlays.

## Design Decisions

1. **Raw `net/http` over Elastic's official Go client.**
   Elastic's Go client sends and validates Elastic product headers (`X-Elastic-Product`), which rejects OpenSearch clusters. Talking plain JSON over `net/http` supports Elasticsearch 7/8/9 and OpenSearch 2/3 through one codebase, avoids generated model bloat, and lets us handle `_cat` quirks (such as numeric fields serialized as strings or `null`) cleanly.

2. **Read-only by default with explicit endpoint allowlisting.**
   Both TUI and CLI block `PUT`, `DELETE`, `PATCH`, and mutating `POST` requests unless `--allow-write` is set. `POST` is permitted in read-only mode only for explicit read endpoints (`_search`, `_msearch`, `_count`, `_explain`, `_sql`, `_ppl`, `_analyze`, `_field_caps`, `_validate/query`, `_cluster/allocation/explain`, `_render/search_template`). Redirects are never followed so `Authorization` headers cannot leak across hosts.

3. **Symlink-safe atomic config writes.**
   Tools that overwrite `~/.config/.../config.yaml` by writing a temp file and renaming directly onto the config path replace symlinks with regular files (a documented bug in dotfiles setups). `config.Save` inspects `os.Lstat`, resolves symlinks with `filepath.EvalSymlinks`, and performs the atomic `0600` temp-file rename against the target file.

4. **Lazy TLS initialization.**
   CA certificate files are only loaded when the cluster scheme is `https` and `--insecure` is false. Connecting to `http://localhost:9200` never fails on missing system cert paths even if an environment variable or inactive profile references a CA file.

5. **Deduped allocation diagnostics and flattened schemas.**
   A yellow cluster with 500 unassigned shards from one broken index should not trigger 500 `_cluster/allocation/explain` calls or flood an agent's context window. `doctor` groups unassigned shards by index, primary/replica role, and `unassigned.reason`, explaining up to five distinct groups. Similarly, `inspect --mappings` flattens nested `properties` into sorted `field -> type` lines instead of emitting raw mapping boilerplate.

6. **Terminal output sanitization.**
   Cluster names, node names, index names, error messages, hot-threads stacks, and document fields come from external servers. Text renderers and TUI views pass cluster strings through `SanitizeTerminal` so crafted cluster data cannot inject terminal escape sequences.

7. **Negotiated `Accept` headers for plain-text diagnostics.**
   Most cluster endpoints return JSON, but `_nodes/hot_threads` returns `text/plain`. `Client.NodeHotThreads` uses `Accept: text/plain, application/json;q=0.5` and splits `::: {node}` blocks into structured sections alongside raw output.
