#!/bin/sh
# es9s Linux / macOS installer
# Usage: curl -fsSL https://raw.githubusercontent.com/GBerghoff/es9s/main/install.sh | sh
# Optional env vars: VERSION=v0.1.0 INSTALL_DIR="$HOME/.local/bin"
set -eu

REPO="GBerghoff/es9s"
BINARY="es9s"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"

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

VERSION="${VERSION:-}"
if [ -z "$VERSION" ] || [ "$VERSION" = "latest" ]; then
    EFFECTIVE_URL="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")"
    VERSION="${EFFECTIVE_URL##*/}"
fi
VER_NO_V="${VERSION#v}"
VERSION="v${VER_NO_V}"
if [ -z "$VER_NO_V" ] || [ "$VER_NO_V" = "latest" ]; then
    echo "Failed to resolve latest es9s release version." >&2
    exit 1
fi

ARCHIVE_NAME="${BINARY}_${VER_NO_V}_${GOOS}_${GOARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"

WORK_DIR="$(mktemp -d 2>/dev/null || mktemp -d -t es9s.XXXXXX)"
trap 'rm -rf "$WORK_DIR"' EXIT INT TERM

echo "Downloading ${BINARY} ${VERSION} (${GOOS}/${GOARCH})..."
curl -fsSL "${BASE_URL}/${ARCHIVE_NAME}" -o "${WORK_DIR}/${ARCHIVE_NAME}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${WORK_DIR}/checksums.txt"

EXPECTED="$(awk -v f="${ARCHIVE_NAME}" '$2 == f { print $1; exit }' "${WORK_DIR}/checksums.txt")"
if [ -z "$EXPECTED" ]; then
    echo "Checksum for ${ARCHIVE_NAME} not found in checksums.txt." >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL="$(sha256sum "${WORK_DIR}/${ARCHIVE_NAME}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    ACTUAL="$(shasum -a 256 "${WORK_DIR}/${ARCHIVE_NAME}" | awk '{print $1}')"
else
    echo "Neither sha256sum nor shasum found for SHA-256 verification." >&2
    exit 1
fi

if [ "$EXPECTED" != "$ACTUAL" ]; then
    echo "Checksum mismatch for ${ARCHIVE_NAME} (expected ${EXPECTED}, got ${ACTUAL})." >&2
    exit 1
fi

tar -xzf "${WORK_DIR}/${ARCHIVE_NAME}" -C "${WORK_DIR}" "${BINARY}"

mkdir -p "$INSTALL_DIR" 2>/dev/null || true
if [ -w "$INSTALL_DIR" ]; then
    cp "${WORK_DIR}/${BINARY}" "${INSTALL_DIR}/.${BINARY}.tmp.$$"
    chmod 0755 "${INSTALL_DIR}/.${BINARY}.tmp.$$"
    mv -f "${INSTALL_DIR}/.${BINARY}.tmp.$$" "${INSTALL_DIR}/${BINARY}"
elif command -v sudo >/dev/null 2>&1; then
    echo "Installing to ${INSTALL_DIR} (requires sudo)..."
    sudo mkdir -p "$INSTALL_DIR"
    sudo cp "${WORK_DIR}/${BINARY}" "${INSTALL_DIR}/.${BINARY}.tmp.$$"
    sudo chmod 0755 "${INSTALL_DIR}/.${BINARY}.tmp.$$"
    sudo mv -f "${INSTALL_DIR}/.${BINARY}.tmp.$$" "${INSTALL_DIR}/${BINARY}"
else
    echo "Cannot write to ${INSTALL_DIR} and sudo is not installed." >&2
    echo "Re-run with: INSTALL_DIR=\"\$HOME/.local/bin\" sh" >&2
    exit 1
fi

echo "Installed ${BINARY} ${VERSION} to ${INSTALL_DIR}/${BINARY}"
case ":${PATH:-}:" in
    *":${INSTALL_DIR}:"*) ;;
    *) echo "Note: add ${INSTALL_DIR} to your PATH if it is not already included." ;;
esac
echo "Run '${BINARY} --help' to get started."
