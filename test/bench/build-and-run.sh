#!/bin/bash
# Runs inside the runner container: builds the checkout and starts the bench.
set -euo pipefail

OSSL_DIR="/root/.cache/go-build/openssl-$(go env GOOS)-$(go env GOARCH)"
/repo/scripts/build-openssl.sh "$OSSL_DIR"
export CGO_CFLAGS="-O2 -g -I${OSSL_DIR}/include"
export CGO_LDFLAGS="-L${OSSL_DIR}/lib"

CGO_ENABLED=1 go build -o /tmp/bin/server ./cmd/server
CGO_ENABLED=0 go build -o /tmp/bin/agent ./cmd/agent
CGO_ENABLED=1 go build -o /tmp/bin/blazectl ./cmd/blazectl
go build -tags bench -o /tmp/bin/runner ./test/bench/runner
exec /tmp/bin/runner -bin /tmp/bin -work /tmp/work -out /out -known test/bench/known-failures.txt "$@"
