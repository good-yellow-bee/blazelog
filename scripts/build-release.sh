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
tags="sqlcipher"
config=github.com/good-yellow-bee/blazelog/pkg/config
ldflags="-s -w -X ${config}.Version=${VERSION} -X ${config}.Commit=${COMMIT} -X ${config}.BuildTime=$(date -u '+%Y-%m-%d_%H:%M:%S')"
cgo_ldflags="$ldflags"

case "$GOOS" in
linux)
    # Static, so the binary doesn't depend on the C library version of the target machine.
    tags="$tags sqlite_omit_load_extension netgo osusergo"
    cgo_ldflags="$ldflags -linkmode external -extldflags '-static'"
    ;;
windows)
    ext=".exe"
    cgo_ldflags="$ldflags -extldflags '-static'"
    ;;
esac

suffix="${GOOS}-${GOARCH}${ext}"

CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "dist/blazelog-agent-${suffix}" ./cmd/agent
CGO_ENABLED=1 go build -trimpath -tags "$tags" -ldflags "$cgo_ldflags" -o "dist/blazelog-${suffix}" ./cmd/blazectl

if [ "$GOOS" = "linux" ]; then
    CGO_ENABLED=1 go build -trimpath -tags "$tags" -ldflags "$cgo_ldflags" -o "dist/blazelog-server-${suffix}" ./cmd/server

    for binary in dist/*-"$suffix"; do
        headers=$(readelf -lW "$binary")
        if [[ "$headers" == *INTERP* ]]; then
            echo "$binary is not static" >&2
            exit 1
        fi
    done
fi
