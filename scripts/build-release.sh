#!/usr/bin/env bash
# Build the release binaries into dist/ for the platform in GOOS and GOARCH (default: this machine).
# The server and the CLI need cgo for SQLite, so this needs a C compiler for that platform.
# The server is built for Linux only.

set -euo pipefail

cd "$(dirname "$0")/.."

GOOS="${GOOS:-$(go env GOOS)}"
GOARCH="${GOARCH:-$(go env GOARCH)}"
VERSION="${VERSION:-dev}"
COMMIT="${COMMIT:-$(git rev-parse HEAD)}"
export GOOS GOARCH

ext=""
tags="sqlite_omit_load_extension"
config=github.com/good-yellow-bee/blazelog/pkg/config
ldflags="-s -w -X ${config}.Version=${VERSION} -X ${config}.Commit=${COMMIT} -X ${config}.BuildTime=$(date -u '+%Y-%m-%d_%H:%M:%S')"
cgo_ldflags="$ldflags"

OPENSSL_DIR="${OPENSSL_DIR:-$(pwd)/.cache/openssl/${GOOS}-${GOARCH}}"
if [ ! -f "${OPENSSL_DIR}/lib/libcrypto.a" ] || [ ! -f "${OPENSSL_DIR}/include/openssl/evp.h" ]; then
    echo "missing pinned static OpenSSL at ${OPENSSL_DIR}; run GOOS=${GOOS} GOARCH=${GOARCH} ./scripts/build-openssl.sh first" >&2
    exit 1
fi
OSSL_PATH="$OPENSSL_DIR"
if [ "$GOOS" = "windows" ] && command -v cygpath >/dev/null 2>&1; then
    OSSL_PATH="$(cygpath -m "$OPENSSL_DIR")"
fi
export CGO_CFLAGS="-O2 -g -I${OSSL_PATH}/include"
export CGO_LDFLAGS="-L${OSSL_PATH}/lib"

case "$GOOS" in
linux)
    # Static, so the binary doesn't depend on the C library version of the target machine.
    tags="$tags netgo osusergo"
    cgo_ldflags="$ldflags -linkmode external -extldflags '-static'"
    ;;
windows)
    ext=".exe"
    cgo_ldflags="$ldflags -extldflags '-static'"
    ;;
esac

suffix="${GOOS}-${GOARCH}${ext}"
tag_args=()
if [ -n "$tags" ]; then
    tag_args=(-tags "$tags")
fi

CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "dist/blazelog-agent-${suffix}" ./cmd/agent
CGO_ENABLED=1 go build -trimpath ${tag_args[@]+"${tag_args[@]}"} -ldflags "$cgo_ldflags" -o "dist/blazelog-${suffix}" ./cmd/blazectl

if [ "$GOOS" = "linux" ]; then
    CGO_ENABLED=1 go build -trimpath ${tag_args[@]+"${tag_args[@]}"} -ldflags "$cgo_ldflags" -o "dist/blazelog-server-${suffix}" ./cmd/server

    for binary in dist/*-"$suffix"; do
        headers=$(readelf -lW "$binary")
        if [[ "$headers" == *INTERP* ]]; then
            echo "$binary is not static" >&2
            exit 1
        fi
    done
fi

if [ "$GOOS" = "darwin" ] && command -v otool >/dev/null 2>&1; then
    libs=$(otool -L "dist/blazelog-${suffix}")
    if [[ "$libs" == *libcrypto* ]] || [[ "$libs" == */opt/homebrew* ]]; then
        echo "dist/blazelog-${suffix} links external libcrypto dynamically:" >&2
        echo "$libs" >&2
        exit 1
    fi
fi
