#!/usr/bin/env bash
# Deterministically rebuild (or verify with --check) third_party/go-sqlite3/sqlite3-binding.{c,h}
# from the pinned SQLCipher 4 source archive recorded in third_party/go-sqlite3/SQLCIPHER_PIN.txt.
#
# Usage:
#   ./scripts/rebuild-sqlcipher-driver.sh           # rebuild and overwrite bindings
#   ./scripts/rebuild-sqlcipher-driver.sh --check   # rebuild into temp dir and verify against committed bindings

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DRIVER_DIR="${REPO_ROOT}/third_party/go-sqlite3"
PIN_FILE="${DRIVER_DIR}/SQLCIPHER_PIN.txt"

CHECK_ONLY=false
if [ "${1:-}" = "--check" ]; then
    CHECK_ONLY=true
elif [ "$#" -gt 0 ]; then
    echo "Usage: $0 [--check]" >&2
    exit 2
fi

pin_value() {
    awk -F': ' -v key="$1" '$1 == key { print $2; exit }' "$PIN_FILE" | tr -d '\r'
}

SQLCIPHER_VERSION="$(pin_value sqlcipher_version)"
SQLCIPHER_URL="$(pin_value sqlcipher_url)"
SQLCIPHER_TAR_SHA256="$(pin_value sqlcipher_tar_sha256)"
SQLITE3_C_SHA256="$(pin_value sqlcipher_sqlite3_c_sha256)"
SQLITE3_H_SHA256="$(pin_value sqlcipher_sqlite3_h_sha256)"
BINDING_C_SHA256="$(pin_value binding_sqlite3_c_sha256)"
BINDING_H_SHA256="$(pin_value binding_sqlite3_h_sha256)"

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        echo "neither sha256sum nor shasum found" >&2
        exit 1
    fi
}

sha256_verify() {
    local expected="$1"
    local file="$2"
    local actual
    actual="$(sha256_file "$file")"
    if [ "$actual" != "$expected" ]; then
        echo "SHA-256 mismatch for ${file}: got ${actual}, want ${expected}" >&2
        exit 1
    fi
}

TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"
WORK_DIR="$(mktemp -d "${TMP_BASE}/blz-sqlcipher-rebuild.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

TARBALL="${WORK_DIR}/sqlcipher-${SQLCIPHER_VERSION}.tar.gz"
echo "Downloading SQLCipher ${SQLCIPHER_VERSION}..."
curl --proto '=https' --tlsv1.2 -fsSL --retry 3 --retry-delay 5 -o "$TARBALL" "$SQLCIPHER_URL"
sha256_verify "$SQLCIPHER_TAR_SHA256" "$TARBALL"

tar -xzf "$TARBALL" -C "$WORK_DIR"
SRC_DIR="${WORK_DIR}/sqlcipher-${SQLCIPHER_VERSION#v}"
if [ ! -d "$SRC_DIR" ]; then
    SRC_DIR="$(find "$WORK_DIR" -maxdepth 1 -mindepth 1 -type d | head -n 1)"
fi

echo "Building SQLCipher amalgamation (sqlite3.c, sqlite3.h)..."
(
    cd "$SRC_DIR"
    ./configure --with-tempstore=yes --disable-tcl >/dev/null
    make sqlite3.c >/dev/null
)

sha256_verify "$SQLITE3_C_SHA256" "${SRC_DIR}/sqlite3.c"
sha256_verify "$SQLITE3_H_SHA256" "${SRC_DIR}/sqlite3.h"

GEN_C="${WORK_DIR}/sqlite3-binding.c"
GEN_H="${WORK_DIR}/sqlite3-binding.h"

{
    printf '%s\n' \
        '#ifndef USE_LIBSQLITE3' \
        '#if defined(_WIN32) && (!defined(_WIN32_WINNT) || _WIN32_WINNT < 0x0600)' \
        '#undef _WIN32_WINNT' \
        '#define _WIN32_WINNT 0x0600' \
        '#endif'
    cat "${SRC_DIR}/sqlite3.c"
    printf '\n#endif\n'
} > "$GEN_C"

{
    printf '%s\n' '#ifndef USE_LIBSQLITE3'
    cat "${SRC_DIR}/sqlite3.h"
    printf '\n#endif\n'
} > "$GEN_H"

sha256_verify "$BINDING_C_SHA256" "$GEN_C"
sha256_verify "$BINDING_H_SHA256" "$GEN_H"

if $CHECK_ONLY; then
    cmp -s "$GEN_C" "${DRIVER_DIR}/sqlite3-binding.c" || { echo "sqlite3-binding.c differs from rebuilt output" >&2; exit 1; }
    cmp -s "$GEN_H" "${DRIVER_DIR}/sqlite3-binding.h" || { echo "sqlite3-binding.h differs from rebuilt output" >&2; exit 1; }
    echo "OK: committed SQLCipher ${SQLCIPHER_VERSION} bindings match rebuilt amalgamation byte-for-byte."
    exit 0
fi

cp "$GEN_C" "${DRIVER_DIR}/sqlite3-binding.c"
cp "$GEN_H" "${DRIVER_DIR}/sqlite3-binding.h"
echo "Rebuilt third_party/go-sqlite3/sqlite3-binding.{c,h} from SQLCipher ${SQLCIPHER_VERSION} and verified all SHA-256 checksums."
