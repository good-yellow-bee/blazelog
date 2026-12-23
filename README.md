# BlazeLog

**Fast, secure, universal log analyzer with multi-platform support**

[![Go Version](https://img.shields.io/badge/Go-1.22+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

## Overview

BlazeLog is a universal log analyzer built in Go that provides real-time streaming and batch processing capabilities. It features an agent-server architecture with secure mTLS/gRPC communication, SSH-based log collection, and a web-based UI for management and visualization.

## Features

- **Multi-format parsing** — Nginx, Apache, Magento, PrestaShop, Shopware, WordPress, WooCommerce, PHP, custom regex
- **Real-time streaming** — Tail logs with fsnotify, handle log rotation
- **Alert rules engine** — Pattern matching (regex) + threshold detection with sliding windows
- **Notifications** — Email (SMTP/TLS), Slack, Microsoft Teams
- **Distributed collection** — Lightweight agents with mTLS/gRPC, offline buffering
- **SSH collection** — Pull logs from remote servers via SSH
- **Web dashboard** — Templ + HTMX + Alpine.js, real-time metrics, log search
- **CLI management** — Full project/user management via `blazectl`

## Architecture

```
┌─────────────────────────────────────────────────────────────────────────────┐
│                              BLAZELOG SYSTEM                                │
├─────────────────────────────────────────────────────────────────────────────┤
│                                                                             │
│  ┌──────────────┐     ┌──────────────┐     ┌──────────────┐                │
│  │   Server A   │     │   Server B   │     │   Server C   │                │
│  │  (Magento)   │     │ (PrestaShop) │     │  (WordPress) │                │
│  │ ┌──────────┐ │     │ ┌──────────┐ │     │ ┌──────────┐ │                │
│  │ │ BlazeLog │ │     │ │ BlazeLog │ │     │ │ BlazeLog │ │                │
│  │ │  Agent   │ │     │ │  Agent   │ │     │ │  Agent   │ │                │
│  │ └────┬─────┘ │     │ └────┬─────┘ │     │ └────┬─────┘ │                │
│  └──────┼───────┘     └──────┼───────┘     └──────┼───────┘                │
│         │  mTLS/gRPC         │                    │                         │
│         └────────────────────┼────────────────────┘                         │
│                              ▼                                              │
│  ┌───────────────────────────────────────────────────────────────────┐     │
│  │                     BLAZELOG CENTRAL SERVER                        │     │
│  │ Log Processor │ Alert Engine │ Notifier │ SSH Connector │ REST API│     │
│  └───────────────────────────────────────────────────────────────────┘     │
│                              │                                              │
│                              ▼                                              │
│  ┌───────────────────────────────────────────────────────────────────┐     │
│  │                         WEB UI                                     │     │
│  │   Dashboard │ Log Search │ Alerts │ Projects │ Settings │ Users   │     │
│  └───────────────────────────────────────────────────────────────────┘     │
└─────────────────────────────────────────────────────────────────────────────┘
```

## Quick Start

You need Docker with Compose, `git`, `curl` and `openssl`.

```bash
git clone https://github.com/good-yellow-bee/blazelog.git
cd blazelog/deployments/docker
./setup.sh                                            # random secrets, certificates
docker compose up -d --build --wait                   # server, database
./setup.sh --agent-key agent my-shop                  # project and key for the agent
docker compose --profile agent up -d --build --wait   # agent
./check-install.sh                                    # a log line through the API over HTTPS
```

Then open <https://localhost:8080>. [First Run](docs/guides/first-run.md) explains each step, the [Deployment Guide](docs/DEPLOYMENT.md) covers agents on other machines, certificates and upgrades.

## Command Line Tool

`make build` needs the Go version in `go.mod` and a C compiler. It creates `build/blazelog`, `build/blazelog-server` and `build/blazelog-agent`.

Note: `blazelog-server` and `blazectl` need cgo for SQLite. The database file is not encrypted; see [docs/SECURITY.md](docs/SECURITY.md#encryption-at-rest).

### Parse logs

```bash
# Auto-detect format
blazelog parse auto /var/log/nginx/access.log

# Specific parser
blazelog parse nginx /var/log/nginx/access.log
blazelog parse magento /var/www/magento/var/log/system.log

# Output as JSON
blazelog parse auto /var/log/app.log -o json
```

### Tail logs with alerts

```bash
# Real-time tailing
blazelog tail /var/log/nginx/*.log --follow

# With notifications
blazelog tail /var/log/*.log --notify-email admin@example.com
blazelog tail /var/log/*.log --notify-slack https://hooks.slack.com/...
```

## Configuration

The server needs `BLAZELOG_MASTER_KEY`, `BLAZELOG_DB_KEY`, `BLAZELOG_JWT_SECRET`, `BLAZELOG_CSRF_SECRET` and `CLICKHOUSE_PASSWORD`, and refuses weak or sample values. `setup.sh` creates them. Connections are encrypted by default.

- Docker Compose: [deployments/docker/config/](deployments/docker/config/)
- Without Docker, and for development: [configs/](configs/)

### Alert Rules (alerts.yaml)

```yaml
rules:
  - name: "High Error Rate"
    type: "threshold"
    condition:
      field: "level"
      value: "error"
      threshold: 100
      window: "5m"
    severity: "critical"
    notify: ["slack", "email"]

  - name: "Fatal Error Detected"
    type: "pattern"
    condition:
      pattern: "FATAL|CRITICAL"
    severity: "critical"
    notify: ["slack", "teams", "email"]
    cooldown: "15m"
```

See [configs/](configs/) for full examples.

## Documentation

- [Deployment Guide](docs/DEPLOYMENT.md)
- [Configuration Reference](docs/CONFIGURATION.md)
- [First Run](docs/guides/first-run.md)

## CLI Management

BlazeLog includes `blazectl` for full administrative control:

```bash
# User management
blazectl user list
blazectl user create --username admin --email admin@example.com --role admin
blazectl user passwd --username admin

# Project management
blazectl project list
blazectl project create --name myapp --description "My Application"
blazectl project add-member --name myapp --username alice --role operator
blazectl project members --name myapp
```

API-only mode (disable Web UI):

```bash
export BLAZELOG_WEB_UI_ENABLED=false
./blazelog-server
```

See [docs/CLI.md](docs/CLI.md) for full reference.

## Technology Stack

| Component | Technology |
|-----------|------------|
| Language | Go 1.27 |
| Agent-Server | gRPC with mTLS |
| Log Storage | ClickHouse |
| Config Storage | SQLite |
| HTTP Router | chi |
| Templating | Templ |
| Interactivity | HTMX + Alpine.js |
| Styling | Tailwind CSS |
| Charts | Apache ECharts |

## Project Status

| Stage | Description | Status |
|-------|-------------|--------|
| A | CLI Foundation (parsers) | ✅ Complete |
| B | Real-time & Alerting | ✅ Complete |
| C | Distributed Collection | ✅ Complete |
| D | Storage (ClickHouse) | ✅ Complete |
| E | REST API | ✅ Complete |
| F | Web UI | ✅ Complete |
| G | CLI Management | ✅ Complete |
| H | Production Hardening | 🔄 In Progress |

See [PLAN.md](PLAN.md) for detailed milestones.

## Contributing

Contributions welcome! Please read the contributing guidelines before submitting PRs.

## License

MIT License - see [LICENSE](LICENSE) for details.
