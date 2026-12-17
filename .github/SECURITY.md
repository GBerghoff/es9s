# Security Policy

## Supported Versions

Security fixes are released on the latest `0.x` minor/patch release of `es9s`.

## Reporting a Vulnerability

Do not open a public GitHub issue for security vulnerabilities.

Use GitHub's private vulnerability reporting on the [Security tab](https://github.com/GBerghoff/es9s/security/advisories/new) ("Report a vulnerability") with reproduction steps and affected versions.

## Read-Only Mode, Credentials, and Untrusted Clusters

- `es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI. Mutating HTTP methods, mutating `GET` endpoints (`_flush`, `_refresh`), scroll-allocating queries, non-allowlisted `POST` endpoints, `#` fragments, `;` matrix parameters, and path traversal or encoding tricks fail with exit code `5` unless `--allow-write` is explicitly passed.
- HTTP redirects are disabled on cluster clients, and overriding `--url` / `ES*_URL` to a different host without `-P` does not inherit credentials from `active_profile`.
- URL userinfo, token-like query parameters, auth headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-API-Key`), and error payloads are redacted as `[REDACTED]` before rendering.
- Saved connection profiles are written atomically with `0600` file permissions while preserving symlinks. Avoid storing long-lived production secrets on shared machines when short-lived environment variables (`ES9S_API_KEY`, `ES9S_BEARER_TOKEN`, `ES9S_PASSWORD`) can be used instead.
- Terminal control sequences (ANSI CSI / OSC / DCS, C1 controls, and Unicode BiDi overrides) returned in cluster metadata, index names, shard reasons, and document fields are stripped or `\uXXXX`-escaped before output.
