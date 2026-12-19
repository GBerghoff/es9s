#!/bin/sh
# es9s Linux / macOS installer
# Usage: curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | sh
# Rootless: curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | INSTALL_DIR="$HOME/.local/bin" sh
# Optional env vars: VERSION=v0.1.0 (or ES9S_VERSION) INSTALL_DIR="$HOME/.local/bin" (or ES9S_INSTALL_DIR)
set -eu

REPO="GBerghoff/es9s"
BINARY="es9s"
EXPLICIT_INSTALL_DIR="${ES9S_INSTALL_DIR:-${INSTALL_DIR:-}}"
INSTALL_DIR="${EXPLICIT_INSTALL_DIR:-/usr/local/bin}"
case "$INSTALL_DIR" in
    "~/"*) INSTALL_DIR="${HOME}/${INSTALL_DIR#\~/}" ;;
    "~")   INSTALL_DIR="${HOME}" ;;
esac
while [ "$INSTALL_DIR" != "/" ] && [ "${INSTALL_DIR%/}" != "$INSTALL_DIR" ]; do
    INSTALL_DIR="${INSTALL_DIR%/}"
done

OS="$(uname -s)"
case "$OS" in
    Linux)  GOOS="linux" ;;
    Darwin) GOOS="darwin" ;;
    *)
        echo "Unsupported OS: $OS (use install.ps1 on Windows)" >&2
        exit 1
        ;;
esac

ARCH="$(uname -m)"
case "$ARCH" in
    x86_64|amd64)   GOARCH="amd64" ;;
    arm64|aarch64)  GOARCH="arm64" ;;
    *)
        echo "Unsupported architecture: $ARCH" >&2
        exit 1
        ;;
esac

# Prefer native arm64 binary when running inside a Rosetta 2 terminal on Apple Silicon.
if [ "$GOOS" = "darwin" ] && [ "$GOARCH" = "amd64" ]; then
    if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = "1" ]; then
        GOARCH="arm64"
    fi
fi

VERSION="${ES9S_VERSION:-${VERSION:-}}"
if [ -z "$VERSION" ] || [ "$VERSION" = "latest" ]; then
    EFFECTIVE_URL="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
    case "$EFFECTIVE_URL" in
        */releases/tag/*)
            VERSION="${EFFECTIVE_URL##*/releases/tag/}"
            VERSION="${VERSION%%[?#]*}"
            ;;
        *)
            VERSION=""
            ;;
    esac
fi
VER_NO_V="${VERSION#v}"
if [ -z "$VER_NO_V" ] || [ "$VER_NO_V" = "latest" ]; then
    echo "Failed to resolve latest ${BINARY} release tag (set VERSION=vX.Y.Z to install a specific tag)." >&2
    exit 1
fi
VERSION="v${VER_NO_V}"

ARCHIVE_NAME="${BINARY}_${VER_NO_V}_${GOOS}_${GOARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"

WORK_DIR="$(mktemp -d 2>/dev/null || mktemp -d -t es9s.XXXXXX)"
TMP_BIN="${INSTALL_DIR}/.${BINARY}.tmp.$$"
USED_SUDO=0

cleanup() {
    rm -rf "$WORK_DIR"
    if [ -n "${TMP_BIN:-}" ] && [ -e "$TMP_BIN" ]; then
        if [ "$USED_SUDO" = "1" ] && command -v sudo >/dev/null 2>&1; then
            sudo rm -f "$TMP_BIN" 2>/dev/null || rm -f "$TMP_BIN" 2>/dev/null || true
        else
            rm -f "$TMP_BIN" 2>/dev/null || true
        fi
    fi
}
trap 'cleanup' EXIT
trap 'trap - EXIT; cleanup; exit 1' INT TERM HUP

echo "Downloading ${BINARY} ${VERSION} (${GOOS}/${GOARCH})..."
curl -fsSL "${BASE_URL}/${ARCHIVE_NAME}" -o "${WORK_DIR}/${ARCHIVE_NAME}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${WORK_DIR}/checksums.txt"

EXPECTED="$(awk -v f="${ARCHIVE_NAME}" '{
    sub(/\r$/, "")
    name = $2
    sub(/^\*/, "", name)
    if (name == f) {
        print tolower($1)
        exit
    }
}' "${WORK_DIR}/checksums.txt")"
if [ -z "$EXPECTED" ]; then
    echo "Checksum for ${ARCHIVE_NAME} not found in checksums.txt." >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL="$(sha256sum "${WORK_DIR}/${ARCHIVE_NAME}" | awk '{print $1}' | tr '[:upper:]' '[:lower:]')"
elif command -v shasum >/dev/null 2>&1; then
    ACTUAL="$(shasum -a 256 "${WORK_DIR}/${ARCHIVE_NAME}" | awk '{print $1}' | tr '[:upper:]' '[:lower:]')"
else
    echo "Neither sha256sum nor shasum found for SHA-256 verification." >&2
    exit 1
fi

if [ "$EXPECTED" != "$ACTUAL" ]; then
    echo "Checksum mismatch for ${ARCHIVE_NAME} (expected ${EXPECTED}, got ${ACTUAL})." >&2
    exit 1
fi

tar -xzf "${WORK_DIR}/${ARCHIVE_NAME}" -C "${WORK_DIR}" "${BINARY}"
if [ "$GOOS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
    xattr -d com.apple.quarantine "${WORK_DIR}/${BINARY}" 2>/dev/null || true
fi

mkdir -p "$INSTALL_DIR" 2>/dev/null || true
if [ ! -w "$INSTALL_DIR" ] && [ -z "$EXPLICIT_INSTALL_DIR" ] && [ ! -t 0 ] && [ ! -r /dev/tty ]; then
    if ! (command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null); then
        INSTALL_DIR="${HOME}/.local/bin"
        TMP_BIN="${INSTALL_DIR}/.${BINARY}.tmp.$$"
        mkdir -p "$INSTALL_DIR"
    fi
fi
if [ -w "$INSTALL_DIR" ]; then
    cp "${WORK_DIR}/${BINARY}" "$TMP_BIN"
    chmod 0755 "$TMP_BIN"
    mv -f "$TMP_BIN" "${INSTALL_DIR}/${BINARY}"
    if [ "$GOOS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
        xattr -d com.apple.quarantine "${INSTALL_DIR}/${BINARY}" 2>/dev/null || true
    fi
elif command -v sudo >/dev/null 2>&1; then
    echo "Installing to ${INSTALL_DIR} (requires sudo)..."
    USED_SUDO=1
    sudo mkdir -p "$INSTALL_DIR"
    sudo cp "${WORK_DIR}/${BINARY}" "$TMP_BIN"
    sudo chmod 0755 "$TMP_BIN"
    sudo mv -f "$TMP_BIN" "${INSTALL_DIR}/${BINARY}"
    if [ "$GOOS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
        sudo xattr -d com.apple.quarantine "${INSTALL_DIR}/${BINARY}" 2>/dev/null || true
    fi
else
    echo "Cannot write to ${INSTALL_DIR} and sudo is not installed." >&2
    echo "Re-run with: curl -fsSL https://raw.githubusercontent.com/${REPO}/main/install.sh | INSTALL_DIR=\"\$HOME/.local/bin\" sh" >&2
    exit 1
fi

echo "Installed ${BINARY} ${VERSION} to ${INSTALL_DIR}/${BINARY}"
case ":${PATH:-}:" in
    *":${INSTALL_DIR}:"*) ;;
    *) echo "Note: add ${INSTALL_DIR} to your PATH if it is not already included." ;;
esac
echo "Run '${BINARY} --help' to get started."
