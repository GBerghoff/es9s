# Security Policy

## Supported Versions

Security fixes are released on the latest `0.x` minor/patch release of `es9s`.

## Reporting a Vulnerability

Do not open a public GitHub issue for security vulnerabilities.

Use GitHub's private vulnerability reporting on the [Security tab](https://github.com/GBerghoff/es9s/security/advisories/new) ("Report a vulnerability") with reproduction steps and affected versions.

## Threat Model, Read-Only Mode, and Credentials

- **Client-side `[RO]` is an accidental-mutation guardrail, not an authorization boundary.** `es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI, blocking mutating HTTP methods, mutating `GET` routes (`_flush`, `_refresh`, `_cache/clear`, `_forcemerge`), `GET` request bodies, state-persisting async/scroll queries (`?scroll=`, `?keep_alive=`, `POST /_query` async persistence), mutating SQL verbs (including inside `WITH` CTEs), `#` fragments, `;` matrix parameters, `_`-prefixed base-URL path splits, and path traversal/encoding tricks with exit code `5` unless `--allow-write` is passed. Because any process with shell access can pass `--allow-write` or read ambient credentials, always pair `es9s` (and coding agents invoking it) with a **read-only Elasticsearch/OpenSearch RBAC role or scoped API key**.
- **Scope queries on large production clusters.** Read-only HTTP calls can still trigger expensive aggregations or wildcard scans across cold shards. Pass an explicit index or alias target to `es9s query` rather than scanning `_all` on multi-terabyte clusters.
- **Zero-redirect and cross-origin isolation.** HTTP redirects are disabled on cluster clients, and overriding `--url`, `--cloud-id`, `ES*_URL`, `*_CLOUD_ID`, or switching profiles in the TUI does not leak credentials or `ES*_INSECURE` TLS overrides across origins.
- **Secret redaction and terminal sanitization.** URL userinfo, sensitive query parameters (including AWS SigV4 and GCS V4 signed URL parameters), auth headers (`Authorization` Basic/Bearer/ApiKey/AWS SigV4, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-API-Key`, `X-Amz-Security-Token`), webhook URL paths (Slack, Discord, Teams, PagerDuty), PEM private keys, cluster/snapshot/security/watcher settings responses, and error payloads are redacted as `[REDACTED]`. Normal application documents returned by `_search` are not rewritten. Terminal control sequences (ANSI CSI / OSC / DCS, C1 controls, and Unicode BiDi overrides) in untrusted cluster strings are stripped or `\uXXXX`-escaped before rendering.
- **Atomic `0600` profile and history storage.** Saved profiles (`~/.config/es9s/config.yaml`) and TUI query history (`history.jsonl`) are written atomically with `0600` permissions while preserving symlinks, and `es9s profile add` rejects inline credentials in `--url`. Prefer env-backed profile references (`--api-key-env`, `--password-env`, `--bearer-env`) or short-lived environment variables (`ES9S_API_KEY`, `ES9S_BEARER_TOKEN`, `ES9S_PASSWORD`) over storing long-lived credentials on disk.

## Verifying Release Artifacts

Release `checksums.txt` manifests are signed keylessly in GitHub Actions with [Sigstore Cosign](https://docs.sigstore.dev/cosign/verifying/verify/) using the `.sigstore.json` bundle format (`checksums.txt.sigstore.json`), and each archive includes a Syft SBOM (`.sbom.json`). Both `install.sh` and `install.ps1` automatically download `checksums.txt.sigstore.json` and run keyless Cosign verification when `cosign` is available on `PATH`, in addition to mandatory SHA-256 verification.

To verify manually:

```bash
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github\.com/GBerghoff/es9s/\.github/workflows/release\.yml@refs/tags/v.*$' \
  --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
  checksums.txt

sha256sum -c --ignore-missing checksums.txt
```
