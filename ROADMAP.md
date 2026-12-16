# Roadmap

## v0.1.0 (Current)

Focus: fast cluster diagnosis, read-safe inspection, and agent-friendly JSON output across Elasticsearch (7/8/9) and OpenSearch (2/3).

- Zero-dependency `net/http` REST client with Elasticsearch and OpenSearch auto-detection
- Auth and TLS support: Basic, API Key, Bearer token, custom CA, `--insecure`, and profile storage in `~/.config/es9s/config.yaml` (symlink-safe)
- Read-only by default across both TUI and CLI (`--allow-write` required for mutating requests)
- Diagnostic doctor engine translating cluster health, disk/heap thresholds, and `_cluster/allocation/explain` output into plain-English findings and concrete fixes
- Interactive `k9s`-style Bubble Tea TUI with six views (Doctor, Indices, Shards, Nodes, Tasks, Query), live `/` filtering, `:` command palette, and JSON detail overlays
- Headless CLI subcommands (`doctor`, `indices`, `explain`, `inspect`, `query`, `req`, `profile`) with `--json`, piped auto-JSON, semantic exit codes (`0` to `5`), and a bundled `skills/es9s/SKILL.md`

## v0.2.0

- Aliases, data streams, and ILM/ISM policy state views in both TUI and CLI
- Live multi-cluster context switching inside the TUI (`:ctx` / `:profile`)
- Saved query recipes and history in the Query view

## v0.3.0

- Snapshot and repository status view (`_snapshot/_status`, repository verification)
- Node hot threads inspection (`_nodes/hot_threads`) and thread pool queue metrics
- Index template and component template diffing

## Explicit Non-Goals

- Kibana or OpenSearch Dashboards replacement (no Vega charts, Lens visualizations, or saved object management)
- Bulk ETL, log shipping, or reindex migration orchestrator
- Embedded full-featured IDE or multi-file query notebook
