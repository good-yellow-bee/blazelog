#!/usr/bin/env bash
# Build pinned static OpenSSL libcrypto.a for the target GOOS/GOARCH.
# Output layout: <OUT_DIR>/lib/libcrypto.a and <OUT_DIR>/include/openssl/

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PIN_FILE="${REPO_ROOT}/third_party/go-sqlite3/SQLCIPHER_PIN.txt"

if [ ! -f "$PIN_FILE" ]; then
    echo "missing pin file: $PIN_FILE" >&2
    exit 1
fi

pin_value() {
    awk -F': ' -v key="$1" '$1 == key { print $2; exit }' "$PIN_FILE" | tr -d '\r'
}

OPENSSL_VERSION="${OPENSSL_VERSION:-$(pin_value openssl_version)}"
OPENSSL_URL="${OPENSSL_URL:-$(pin_value openssl_url)}"
OPENSSL_SHA256="${OPENSSL_SHA256:-$(pin_value openssl_tar_sha256)}"

GOOS="${GOOS:-$(go env GOOS)}"
GOARCH="${GOARCH:-$(go env GOARCH)}"
OUT_DIR="${1:-${REPO_ROOT}/.cache/openssl/${GOOS}-${GOARCH}}"

if [ -f "${OUT_DIR}/lib/libcrypto.a" ] && \
   [ -f "${OUT_DIR}/include/openssl/evp.h" ] && \
   [ -f "${OUT_DIR}/.version" ] && \
   [ "$(cat "${OUT_DIR}/.version")" = "${OPENSSL_VERSION}" ]; then
    echo "OpenSSL ${OPENSSL_VERSION} for ${GOOS}/${GOARCH} already cached at ${OUT_DIR}"
    exit 0
fi

sha256_check() {
    local expected="$1"
    local file="$2"
    local actual=""
    if command -v sha256sum >/dev/null 2>&1; then
        actual="$(sha256sum "$file" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
        actual="$(shasum -a 256 "$file" | awk '{print $1}')"
    else
        echo "neither sha256sum nor shasum found" >&2
        exit 1
    fi
    if [ "$actual" != "$expected" ]; then
        echo "SHA-256 mismatch for $file: got $actual, want $expected" >&2
        exit 1
    fi
}

jobs() {
    if command -v nproc >/dev/null 2>&1; then
        nproc
    elif command -v sysctl >/dev/null 2>&1; then
        sysctl -n hw.ncpu
    else
        echo 2
    fi
}

TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"
WORK_DIR="$(mktemp -d "${TMP_BASE}/blz-openssl.XXXXXX")"
cleanup() {
    rm -rf "$WORK_DIR"
}
trap cleanup EXIT

TARBALL="${WORK_DIR}/openssl-${OPENSSL_VERSION}.tar.gz"
echo "Downloading OpenSSL ${OPENSSL_VERSION} for ${GOOS}/${GOARCH}..."
curl --proto '=https' --tlsv1.2 -fsSL --retry 3 --retry-delay 5 -o "$TARBALL" "$OPENSSL_URL"
sha256_check "$OPENSSL_SHA256" "$TARBALL"

tar -xzf "$TARBALL" -C "$WORK_DIR"
SRC_DIR="${WORK_DIR}/openssl-${OPENSSL_VERSION}"

COMMON_FLAGS=(
    --prefix=/opt/openssl
    --libdir=lib
    no-shared
    no-apps
    no-docs
    no-tests
    no-dso
    no-module
    no-engine
    no-zlib
    no-ssl3
    no-tls1
    no-tls1_1
    no-tls1_2
    no-tls1_3
    no-dtls
)

HOST_OS="$(uname -s)"
JOBS="$(jobs)"
PERL_BIN="perl"
MAKE_BIN="make"

cd "$SRC_DIR"

case "${GOOS}/${GOARCH}" in
    linux/amd64)
        "$PERL_BIN" ./Configure linux-x86_64 "${COMMON_FLAGS[@]}"
        "$MAKE_BIN" -j"$JOBS" build_libs
        ;;
    linux/arm64)
        "$PERL_BIN" ./Configure linux-aarch64 "${COMMON_FLAGS[@]}"
        "$MAKE_BIN" -j"$JOBS" build_libs
        ;;
    darwin/arm64)
        "$PERL_BIN" ./Configure darwin64-arm64-cc "${COMMON_FLAGS[@]}" CFLAGS="-arch arm64"
        "$MAKE_BIN" -j"$JOBS" build_libs
        ;;
    darwin/amd64)
        "$PERL_BIN" ./Configure darwin64-x86_64-cc "${COMMON_FLAGS[@]}" CFLAGS="-arch x86_64"
        "$MAKE_BIN" -j"$JOBS" build_libs
        ;;
    windows/amd64)
        case "$HOST_OS" in
            MINGW*|MSYS*|CYGWIN*)
                echo "Windows host toolchain diagnostics:"
                echo "  gcc:  $(command -v gcc || echo none)"
                gcc --version | head -n 1 || true
                echo "  perl: $(command -v perl || echo none) ($(perl -e 'print $^O' || true))"
                echo "  make: $(command -v make || echo none), gmake: $(command -v gmake || echo none), mingw32-make: $(command -v mingw32-make || echo none)"

                # OpenSSL's mingw64 target requires a Unix-path Perl with IPC::Cmd (full MSYS2 Perl).
                # Git Bash's /usr/bin/perl is stripped of Locale::Maketext::Simple, so prefer MSYS2 Perl first.
                PERL_BIN=""
                for candidate in /c/msys64/usr/bin/perl.exe /usr/bin/perl "$(command -v perl || true)"; do
                    if [ -n "$candidate" ] && [ -x "$candidate" ] && \
                       "$candidate" -MIPC::Cmd -e 'exit(($^O eq "msys" || $^O eq "cygwin") ? 0 : 1)' 2>/dev/null; then
                        PERL_BIN="$candidate"
                        break
                    fi
                done
                if [ -z "$PERL_BIN" ] && [ -x /c/msys64/usr/bin/pacman.exe ]; then
                    echo "Installing MSYS2 perl/make for OpenSSL Configure..."
                    /c/msys64/usr/bin/pacman.exe -S --noconfirm --needed perl make
                    if [ -x /c/msys64/usr/bin/perl.exe ]; then
                        PERL_BIN="/c/msys64/usr/bin/perl.exe"
                    fi
                fi
                if [ -z "$PERL_BIN" ]; then
                    echo "ERROR: no Unix-path Perl with IPC::Cmd found on Windows host" >&2
                    exit 1
                fi
                if [ -x /c/msys64/usr/bin/make.exe ]; then
                    MAKE_BIN="/c/msys64/usr/bin/make.exe"
                elif command -v make >/dev/null 2>&1; then
                    MAKE_BIN="$(command -v make)"
                elif command -v mingw32-make >/dev/null 2>&1; then
                    MAKE_BIN="$(command -v mingw32-make)"
                fi
                echo "Using PERL_BIN=${PERL_BIN} MAKE_BIN=${MAKE_BIN}"
                "$PERL_BIN" ./Configure mingw64 "${COMMON_FLAGS[@]}"
                "$MAKE_BIN" -j"$JOBS" build_libs
                ;;
            Linux*)
                "$PERL_BIN" ./Configure mingw64 --cross-compile-prefix=x86_64-w64-mingw32- "${COMMON_FLAGS[@]}"
                "$MAKE_BIN" -j"$JOBS" build_libs
                ;;
            *)
                echo "unsupported host OS ${HOST_OS} for building windows/amd64 OpenSSL" >&2
                exit 1
                ;;
        esac
        ;;
    *)
        echo "unsupported target ${GOOS}/${GOARCH}" >&2
        exit 1
        ;;
esac

mkdir -p "${OUT_DIR}/lib" "${OUT_DIR}/include"
rm -rf "${OUT_DIR}/include/openssl"
cp "${SRC_DIR}/libcrypto.a" "${OUT_DIR}/lib/libcrypto.a"
cp -R "${SRC_DIR}/include/openssl" "${OUT_DIR}/include/openssl"
printf '%s\n' "${OPENSSL_VERSION}" > "${OUT_DIR}/.version"

echo "Built OpenSSL ${OPENSSL_VERSION} static libcrypto.a at ${OUT_DIR}/lib/libcrypto.a"
ls -lh "${OUT_DIR}/lib/libcrypto.a"
