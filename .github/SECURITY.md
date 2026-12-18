# Security Policy

## Supported Versions

Security fixes are released on the latest `0.x` minor/patch release of `es9s`.

## Reporting a Vulnerability

Do not open a public GitHub issue for security vulnerabilities.

Use GitHub's private vulnerability reporting on the [Security tab](https://github.com/GBerghoff/es9s/security/advisories/new) ("Report a vulnerability") with reproduction steps and affected versions.

## Read-Only Mode, Credentials, and Untrusted Clusters

- `es9s` defaults to read-only mode (`[RO]`) in both the TUI and CLI. Mutating HTTP methods, mutating `GET` endpoints (`_flush`, `_refresh`), scroll-allocating queries, non-allowlisted `POST` endpoints, `#` fragments, `;` matrix parameters, and path traversal or encoding tricks fail with exit code `5` unless `--allow-write` is explicitly passed.
- HTTP redirects are disabled on cluster clients, and overriding `--url`, `--cloud-id`, `ES*_URL`, or `*_CLOUD_ID` to a different origin without `-P` does not inherit credentials from `active_profile`.
- URL userinfo, token-like query parameters, auth headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-API-Key`), snapshot repository credentials, and error payloads are redacted as `[REDACTED]` before rendering.
- Saved connection profiles are written atomically with `0600` file permissions while preserving symlinks. Prefer env-backed profile references (`--api-key-env`, `--password-env`, `--bearer-env`) or short-lived environment variables (`ES9S_API_KEY`, `ES9S_BEARER_TOKEN`, `ES9S_PASSWORD`) over storing long-lived production secrets on shared machines.
- Terminal control sequences (ANSI CSI / OSC / DCS, C1 controls, and Unicode BiDi overrides) returned in cluster metadata, index names, shard reasons, and document fields are stripped or `\uXXXX`-escaped before output.

## Verifying Release Artifacts

Release `checksums.txt` manifests are signed keylessly in GitHub Actions with [Sigstore Cosign](https://docs.sigstore.dev/cosign/verifying/verify/) using the `.sigstore.json` bundle format, and each archive includes a Syft SBOM (`.sbom.json`):

```bash
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github\.com/GBerghoff/es9s/\.github/workflows/release\.yml@refs/tags/v.*$' \
  --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
  checksums.txt

sha256sum -c --ignore-missing checksums.txt
```
