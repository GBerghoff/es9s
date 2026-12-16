# Roadmap

## v0.1.0 - v0.2.0 (Shipped)

Focus: fast cluster diagnosis, read-safe inspection, instant local demo, and agent-friendly JSON output across Elasticsearch (7/8/9) and OpenSearch (2/3).

- Zero-dependency `net/http` REST client with Elasticsearch and OpenSearch auto-detection
- Auth and TLS support: Basic, API Key, Bearer token, custom CA, `--insecure`, and profile storage in `~/.config/es9s/config.yaml` (symlink-safe)
- Read-only by default across both TUI and CLI (`--allow-write` required for mutating requests)
- Diagnostic doctor engine translating cluster health, disk/heap thresholds, and `_cluster/allocation/explain` output into plain-English findings and concrete fixes
- Built-in simulated Elasticsearch 8.17 cluster (`es9s demo` / `es9s demo --serve`) with live in-memory settings mutations and 67 structured documents
- Interactive `k9s`-style Bubble Tea TUI with seven views (`Doctor`, `Indices`, `Shards`, `Nodes`, `Tasks`, `Query`, `Aliases`), live `/` filtering, `:` command palette, live `:ctx` profile switching, node thread-pool/hot-threads drill-downs, and session query history
- Headless CLI subcommands (`doctor`, `indices`, `aliases`, `nodes`, `explain`, `inspect`, `query`, `req`, `profile`, `demo`) with `--json`, piped auto-JSON, semantic exit codes (`0` to `5`), and a bundled `skills/es9s/SKILL.md`

## v0.3.0 (Planned)

- Data streams and ILM/ISM policy state views in both TUI and CLI
- Saved query recipes persisted per profile
- Snapshot and repository status view (`_snapshot/_status`, repository verification)
- Index template and component template diffing

## Explicit Non-Goals

- Kibana or OpenSearch Dashboards replacement (no Vega charts, Lens visualizations, or saved object management)
- Bulk ETL, log shipping, or reindex migration orchestrator
- Embedded full-featured IDE or multi-file query notebook
