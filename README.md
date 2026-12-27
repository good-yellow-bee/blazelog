# BlazeLog

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

BlazeLog collects the logs of web servers and shops in one place. Agents read the log files on your machines and send them to a central server, where you search them in the browser or over the API.

## Features

- **Log formats**: Nginx, Apache, Magento, PrestaShop, Shopware, WordPress, WooCommerce, PHP, and [your own](docs/guides/log-formats/custom.md)
- **Agents**: follow log files through rotation, mask personal data by default before it is stored or sent, and keep entries on disk until the server has stored them
- **Server**: encrypted connections, a key per agent, projects and user roles
- **Web UI and REST API**: dashboard, log search, live view, export
- **Command line tool**: read log files without a server, manage users, projects and agents

Alert rules on the server, notifications from it and collection over SSH are [switched off](docs/future-features.md) in this version.

```
 log files -> agent --+
 log files -> agent --+-- gRPC over TLS --> server --> ClickHouse (logs)
 log files -> agent --+                       |  \---> SQLite (users, projects, agents)
                                              |
                                              +--> web UI, REST API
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

Then open <https://localhost:8080>. [First Run](docs/guides/first-run.md) explains each step and how to sign in.

## Command Line Tool

`make build` needs the Go version in `go.mod`, a C compiler and the OpenSSL 3 development files (`libssl-dev`, or `openssl@3` from Homebrew). It creates `build/blazelog` (the command line tool), `build/blazelog-server` and `build/blazelog-agent`.

These commands need no server:

```bash
# Read a log file; auto finds the format
./build/blazelog parse auto /var/log/nginx/access.log
./build/blazelog parse magento /var/www/magento/var/log/system.log -o json

# Follow log files
./build/blazelog tail /var/log/nginx/*.log --parser nginx
```

The [CLI Reference](docs/CLI.md) has all commands, also those for users, projects and agents.

## Documentation

| Topic | Document |
|-------|----------|
| Install, step by step | [First Run](docs/guides/first-run.md) |
| Agents on other machines, certificates, backup, upgrades | [Deployment Guide](docs/DEPLOYMENT.md) |
| All settings | [Configuration Reference](docs/CONFIGURATION.md) |
| Log formats and their limits | [Log Formats](docs/guides/log-formats/README.md) |
| Web UI | [Web UI Guide](docs/guides/web-ui.md) |
| REST API | [API Guide](docs/api/API_GUIDE.md) |
| Encryption, roles, masking of personal data | [Security Guide](docs/SECURITY.md) |
| Something does not work | [Troubleshooting](docs/TROUBLESHOOTING.md) |
| How it is built | [Architecture](docs/ARCHITECTURE.md), [Protocol](docs/protocol.md) |
| Switched off or planned | [Future Features](docs/future-features.md) |

## Contributing

See the [Contributing Guide](docs/CONTRIBUTING.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
