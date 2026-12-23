# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build Commands

```bash
make build              # Build all binaries (CLI, agent, server)
make build-server       # Build server (runs templ-generate + web-build first)
make build-agent        # Build agent binary
make build-cli          # Build the CLI (cmd/blazectl) as build/blazelog

make test               # Run all tests with race detection + coverage
make test-coverage      # Generate HTML coverage report
make lint               # Run go vet + golangci-lint
make fmt                # Format code

make templ-generate     # Generate Go from .templ files
make templ-watch        # Watch mode for template development
make web-build          # Build Tailwind CSS
make web-watch          # Watch mode for CSS
make dev-web            # Run both watchers in parallel

make proto              # Lint + generate gRPC code from proto/
make docker-compose-up  # Start server + ClickHouse (after deployments/docker/setup.sh)
```

### Running Locally

```bash
# Secrets and ClickHouse for development: docs/DEPLOYMENT.md#development
./build/blazelog-server -c configs/server-local.yaml

# Agent
./build/blazelog-agent -c configs/agent-local.yaml
```

### Running Single Test

```bash
go test -v -run TestName ./internal/package/...
go test -v -run TestName ./internal/api/...
```

## Architecture

BlazeLog is a distributed log analysis platform with agent-server architecture.

### Binaries (cmd/)
- `server/` → Central server: gRPC receiver, HTTP API, Web UI
- `agent/` → Log collector: file tailing, parsing, streaming to server
- `blazectl/` → CLI management tool, built as `blazelog`

### Core Packages (internal/)
- `api/` → HTTP REST API + routing (chi framework)
- `web/` → Web UI handlers + session management
- `server/` → gRPC server for agent communication
- `agent/` → Agent implementation
- `storage/` → SQLite (config) + ClickHouse (logs)
- `parser/` → Log format parsers (nginx, apache, magento, prestashop, shopware, wordpress, woocommerce, php, custom)
- `privacy/` → Masking of personal data in the agent
- `features/` → Switches for functions that are not available yet (server alerts, SSH connections)
- `alerting/` → Alert rules engine, used by `blazelog tail` only
- `notifier/` → Email, Slack, Teams notifications, used by `blazelog tail` only
- `ssh/` → SSH client; the server does not collect over SSH

### Web Stack (internal/web/)
- **Templ** (.templ files) → Go template generation
- **Alpine.js** (CSP build) → Client-side reactivity, `x-model` only on top-level names
- **Tailwind CSS** → Styling (input.css → output.css)
- **ECharts** → Dashboard charts

Templates in `internal/web/templates/`: layouts, components, pages

### Storage Pattern
- **SQLite** (`storage/sqlite*.go`) → Users, projects, agents, alerts, SSH credentials
- **ClickHouse** (`storage/clickhouse.go`) → High-volume log data, analytics
- **LogBuffer** (`storage/log_buffer.go`) → In-memory batching before flush

### Auth Flow
- JWT tokens for API clients
- Session cookies for Web UI
- Hybrid middleware supports both
- Rate limiting + account lockout (default: 5 attempts → 30 min)

### gRPC (proto/)
- Agent-server communication over TLS with a key per agent, optionally mTLS
- Protocol defined in `proto/blazelog/`
- Generated code in `internal/proto/`

## E2E Tests

```bash
cd e2e && npm ci && cd ..
make build-server
./scripts/run-e2e.sh                 # Run Playwright tests against a fresh server
./scripts/run-e2e.sh -- --ui         # Interactive mode
```
