# Architecture Overview

How BlazeLog works inside. Alert rules on the server and collection over SSH are [switched off](future-features.md) and not described here.

## Overview

```
log files -> agent -- gRPC over TLS --> server --> ClickHouse (log entries)
                                          |   \---> SQLite (users, projects, agents)
                                          |
                                          +--> REST API, web UI (HTTP)
                                          +--> metrics for Prometheus
```

| Program | Source | Task |
|---------|--------|------|
| `blazelog-agent` | `cmd/agent` | Reads log files, sends entries to the server |
| `blazelog-server` | `cmd/server` | Stores entries, serves the REST API and the web UI |
| `blazelog` | `cmd/blazectl` | Command line tool: reads log files, manages users, projects, agents and certificates |

The server listens on three ports by default: 9443 (gRPC, agents), 8080 (API and web UI) and 9090 (metrics).

## The Way of a Log Entry

1. **Tailer** (`internal/tailer`): notices new lines through file events (fsnotify), and checks the files every 250 ms in case no event arrives.
2. **Joiner** (`internal/agent/joiner.go`): puts the lines of one entry together, for example a stack trace.
3. **Parser** (`internal/parser`): turns the text into an entry with time, level, message and fields.
4. **Masking** (`internal/privacy`): replaces personal data, before anything is written to disk or sent. See [Security](SECURITY.md#masking).
5. **Disk buffer** (`internal/agent/buffer`): takes entries after 1 second at the latest, sooner at 5000 entries or 4 MB. Then the read position is saved.
6. **Sender** (`internal/agent/sender.go`): sends batches of at most 100 entries, with a stream and a disk buffer for each project. See the [protocol](protocol.md).
7. **gRPC server** (`internal/server`): checks the agent's key and project for every batch.
8. **Log buffer** (`internal/storage/log_buffer.go`): joins the batches of all agents into one insert, by default at 1000 entries or after 5 seconds.
9. **ClickHouse** (`internal/storage/clickhouse.go`): stores the entries that are not in the table yet.
10. The server acknowledges the batch, and the agent removes it from its disk. If the insert failed, the agent keeps the batch and sends it again.

Each entry has an ID that stays the same when it is sent again, so it is stored once. The lookup before each insert relies on [one server per table](DEPLOYMENT.md#one-server-per-table).

## Parsers

Every parser implements the `Parser` interface in `internal/parser/parser.go`; formats with entries over several lines implement `MultiLineParser` too. `internal/parser/init.go` lists the built-in ones, `custom.go` reads formats defined in the settings.

With the type `auto` each entry is checked against the parsers in the order of that list, and the first that can read it is used. Formats that look the same can be told apart only by naming the type, see [Log Formats](guides/log-formats/README.md#auto-detection).

## Storage

| Database | Data |
|----------|------|
| SQLite | Users, projects and their members, agents, sign-in tokens |
| ClickHouse | Log entries |

The table `logs` is created at the first start (`Migrate` in `internal/storage/clickhouse.go`). It is partitioned by month, sorted by project, agent, type, level and time, and deletes entries after the [retention time](CONFIGURATION.md).

## API and Web UI

| Part | Built with |
|------|------------|
| HTTP routes | chi (`internal/api/router.go`, `internal/web/router.go`) |
| Pages | Templ templates in `internal/web/templates` |
| Behaviour in the browser | Alpine.js, `fetch` |
| Styles | Tailwind CSS |
| Charts | ECharts |

API clients sign in with a JWT, the web UI with a session cookie; the API accepts both. The dashboard and the live log view ask the server at intervals. API clients can follow new entries as Server-Sent Events. Roles and limits are in the [Security Guide](SECURITY.md).

## Packages

```
internal/
├── agent/        # Agent: collecting, disk buffer, sending
├── alerting/     # Alert rules, used by `blazelog tail`
├── api/          # REST API
├── batch/        # File analysis of `blazelog analyze`
├── features/     # Switches for functions that are not available yet
├── metrics/      # Prometheus metrics
├── models/       # Data models
├── notifier/     # Email, Slack, Teams, used by `blazelog tail`
├── parser/       # Log formats
├── position/     # How far each log file was read
├── privacy/      # Masking of personal data
├── proto/        # Generated from proto/
├── query/        # Filter expressions of the log search
├── security/     # Certificates, TLS, encryption of stored credentials
├── server/       # gRPC server for agents
├── ssh/          # SSH client
├── storage/      # SQLite, ClickHouse, log buffer
├── tailer/       # Following files
└── web/          # Web UI and sessions
```
