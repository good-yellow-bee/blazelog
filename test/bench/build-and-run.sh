#!/bin/bash
# Runs inside the runner container: builds the checkout and starts the bench.
set -euo pipefail
go build -o /tmp/bin/server ./cmd/server
go build -o /tmp/bin/agent ./cmd/agent
go build -o /tmp/bin/blazectl ./cmd/blazectl
go build -tags bench -o /tmp/bin/runner ./test/bench/runner
exec /tmp/bin/runner -bin /tmp/bin -work /tmp/work -out /out -known test/bench/known-failures.txt "$@"
