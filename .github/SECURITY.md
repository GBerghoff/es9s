# Security Policy

## Reporting a Vulnerability

Do not open a public GitHub issue for security vulnerabilities.

Use GitHub's private vulnerability reporting on the [Security tab](https://github.com/GBerghoff/es9s/security) ("Report a vulnerability") with reproduction steps and affected versions.

## Read-Only Mode, Credentials, and Untrusted Clusters

- `es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI. Mutating HTTP methods, non-allowlisted `POST` endpoints, and path traversal or encoding tricks fail with exit code `5` unless `--allow-write` is explicitly passed.
- HTTP redirects are disabled on cluster clients so Basic, ApiKey, and Bearer credentials cannot leak across hosts.
- URL userinfo, token-like query parameters, auth headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-API-Key`), and error payloads are redacted as `[REDACTED]` before rendering.
- Saved connection profiles are written with `0600` file permissions while preserving symlinks. Avoid storing long-lived production secrets on shared machines when short-lived environment variables (`ES9S_API_KEY`, `ES9S_BEARER_TOKEN`, `ES9S_PASSWORD`) can be used instead.
- Terminal control sequences (ANSI CSI / OSC) returned in cluster metadata, index names, shard reasons, and document fields are stripped before terminal rendering.
