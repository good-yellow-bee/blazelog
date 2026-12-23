# BlazeLog Configuration Reference

## Environment Variables

### Required (Server)

| Variable | Description | Generation |
|----------|-------------|------------|
| `BLAZELOG_MASTER_KEY` | Encrypts stored SSH credentials | `openssl rand -base64 32` |
| `BLAZELOG_DB_KEY` | Required at start; reserved for database encryption, doesn't encrypt the file today | `openssl rand -base64 32` |
| `BLAZELOG_JWT_SECRET` | JWT signing secret | `openssl rand -base64 32` |
| `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` | Initial admin password (first startup only) | strong password (min 12 chars) |

### Optional

| Variable | Description | Default |
|----------|-------------|---------|
| `BLAZELOG_CSRF_SECRET` | CSRF protection secret (enables Web UI) | - |
| `BLAZELOG_WEB_UI_ENABLED` | Enable Web UI (`true`/`false`) | `true` |
| `CLICKHOUSE_PASSWORD` | ClickHouse password (prod profile) | - |

### Disabling Web UI

To run BlazeLog in API-only mode (for security or CLI-only deployments):

```bash
export BLAZELOG_WEB_UI_ENABLED=false
./blazelog-server
```

When disabled:
- All `/api/v1/*` endpoints remain available
- Web UI routes return 404
- CLI management still works via `blazectl`

---

## Server Configuration

Location: `/etc/blazelog/server.yaml`

### Full Reference

```yaml
# Server network settings
server:
  # gRPC listen address for agent connections
  grpc_address: ":9443"  # default

  # HTTP listen address for REST API and Web UI
  http_address: ":8080"  # default

  # Explicitly allow non-TLS operation (development only)
  allow_insecure: true

  # HTTPS configuration for HTTP API
  http_tls:
    enabled: false
    cert_file: "/etc/blazelog/certs/http.crt"
    key_file: "/etc/blazelog/certs/http.key"

  # TLS/mTLS configuration
  tls:
    # Enable mTLS (false for development)
    enabled: false

    # Server certificate
    cert_file: "/etc/blazelog/certs/server.crt"

    # Server private key
    key_file: "/etc/blazelog/certs/server.key"

    # CA certificate for client verification
    client_ca_file: "/etc/blazelog/certs/ca.crt"

api:
  # Maximum query range for /api/v1/logs and /api/v1/logs/stats,
  # and how far back start may lie for /api/v1/logs/stream
  max_query_range: "168h"

  # Timeout for storage-backed queries
  query_timeout: "10s"

  # Maximum SSE stream duration for /api/v1/logs/stream
  stream_max_duration: "30m"

  # SSE poll interval
  stream_poll_interval: "1s"

# Metrics endpoint configuration
metrics:
  # Enable Prometheus metrics (default: true)
  enabled: true

  # Metrics server address (separate from main API)
  address: ":9090"  # default

# SQLite database (metadata, users, connections)
database:
  # Database file path
  path: "./data/blazelog.db"  # default

# ClickHouse log storage
clickhouse:
  enabled: true
  addresses:
    - "localhost:9000"
  database: "blazelog"
  username: "blazelog"
  password_env: "CLICKHOUSE_PASSWORD"
  batch_size: 1000
  flush_interval: "5s"
  max_buffer_size: 100000
  # Log retention in days (default: 30). Applied on every server start to `logs`
  # and its summary views. Lowering retention_days deletes older logs; the server
  # logs every TTL change at startup. The shipped production settings had 90 days before:
  # set that explicitly to keep logs longer.
  retention_days: 30

# Authentication settings
auth:
  # JWT secret environment variable name
  jwt_secret_env: "BLAZELOG_JWT_SECRET"

  # CSRF secret environment variable name (Web UI)
  csrf_secret_env: "BLAZELOG_CSRF_SECRET"

  # Access token TTL (default: 15m)
  access_token_ttl: "15m"

  # Refresh token TTL (default: 168h / 7 days)
  refresh_token_ttl: "168h"

  # Login rate limit per IP (default: 5/15m)
  rate_limit_per_ip: 5

  # API rate limit per user (default: 100/min)
  rate_limit_per_user: 100

  # Failed attempts before lockout (default: 5)
  lockout_threshold: 5

  # Lockout duration (default: 30m)
  lockout_duration: "30m"

```

---

## Agent Configuration

Location: `/etc/blazelog/agent.yaml`

### Full Reference

```yaml
# Server connection
server:
  # BlazeLog server address (host:port)
  address: "localhost:9443"

  # TLS configuration
  tls:
    # Enable mTLS
    enabled: false

    # Agent certificate
    cert_file: "/etc/blazelog/certs/agent.crt"

    # Agent private key
    key_file: "/etc/blazelog/certs/agent.key"

    # CA certificate for server verification
    ca_file: "/etc/blazelog/certs/ca.crt"

    # Skip server certificate verification (dev only!)
    insecure_skip_verify: false

# Agent settings
agent:
  # Unique ID of the agent. If empty, one is made at the first start and kept in
  # buffer_dir. Do not change it: entries read again after a crash are recognized by it.
  id: ""

  # Agent name (defaults to hostname)
  name: "my-server"

  # Entries per batch, 1 to 100
  batch_size: 100  # default

  # Longest wait before entries are written to disk and sent
  flush_interval: 1s  # default

# Entries stay here until the server has stored them
reliability:
  # Holds the entries, the read positions and the generated agent ID
  # and belongs to one agent. Give an absolute path. Default: .blazelog/buffer in the home directory
  buffer_dir: "/var/lib/blazelog/buffer"

  # Entries waiting for the server. When this is reached, nothing is dropped: reading waits.
  # Plan three times this size of free disk, at least 50 MB: the file is rewritten now and then
  buffer_max_size: "100MB"  # default

# Personal data masking (enabled by default before entries touch disk).
# What was masked cannot be brought back.
masking:
  enabled: true  # default
  patterns:
    # Optional custom patterns applied after built-in rules
    - name: "tax-id"
      pattern: '\bNIP-\d{10}\b'
      replacement: "[nip]"  # defaults to [secret]

# Log sources to collect
sources:
  # Nginx logs
  - name: "nginx-access"
    type: "nginx"
    path: "/var/log/nginx/access.log"
    follow: true
    # masking: false  # explicitly disable masking for this source only

  - name: "nginx-error"
    type: "nginx-error"
    path: "/var/log/nginx/error.log"
    follow: true
    timezone: "Europe/Warsaw"  # zone of times that do not name one (default: UTC)

  # A path pattern: new files, such as one per day, are picked up while running
  - name: "prestashop"
    type: "prestashop"
    path: "/var/www/prestashop/var/logs/*.log"
    start_at: "end"  # first start only: "end" (default) or "beginning"

# Labels for categorization
labels:
  environment: "production"
  project: "my-project"
  team: "ops"
```

### Source Types

| `type` | Reads | Stored `type` |
|--------|-------|---------------|
| `nginx` | access or error log, told apart line by line | `nginx` |
| `nginx-access`, `nginx-error` | only that log | `nginx` |
| `apache` | access or error log, told apart line by line | `apache` |
| `apache-access`, `apache-error` | only that log | `apache` |
| `magento` | `var/log/*.log` | `magento` |
| `prestashop` | `var/logs/*.log`, the exception file included | `prestashop` |
| `shopware` | Shopware 6 `var/log/*.log` | `shopware` |
| `wordpress` | `wp-content/debug.log` | `wordpress` |
| `woocommerce` | `wp-content/uploads/wc-logs/*.log` | `woocommerce` |
| `php` | PHP error log, PHP-FPM log and container output | `php` |
| `auto` | any of these, told apart entry by entry | that of the format |
| a name from `parsers` | your own format | `unknown` |

The agent does not start with another name. Text that does not fit the type is kept with level
`unknown`. Name the type where you know it: some formats look the same, so `auto` takes a
PrestaShop or Shopware log for a Magento one and an Apache access log for an nginx one. Fields per format:
[Log Formats Guide](guides/log-formats/README.md).

### Time Zones

Some logs hold local time without its zone. `timezone` says which one it is; the default is
`UTC`, whatever the zone of the machine. Use a name such as `Europe/Warsaw`, which follows
summer time, or `Local` for the zone the agent itself runs in (in a container usually UTC).
A zone written in the log always wins over the setting.

| Log | Zone in the log |
|-----|-----------------|
| nginx and Apache access log | yes |
| nginx and Apache error log | no: set the zone of the server |
| Magento 2.4, PrestaShop 9, Shopware 6, WooCommerce | yes |
| WordPress debug.log, PHP error log | yes |
| Magento 2.3 | no, but it always writes UTC: `timezone` counts only with type `auto` |
| PrestaShop 1.7 and 8, exception file in all versions | no: set the zone of the shop |
| PHP-FPM log | no: set the zone of the server |

In the hour that repeats when summer time ends, a time without a zone is ambiguous and may be
one hour off. A wrong `timezone` name stops the agent at start.

### How Files Are Read

**First start.** `start_at` decides what happens to content that is already there. The
default, `end`, skips it, because old logs can be huge; `beginning` reads it all. It counts
only once per source: from then on the agent goes on where it stopped, also after a crash.
A changed `name` or `path` makes it a new source. Files that appear later, or whose
directory could not be read at first, are always read from their beginning.

**Saved positions.** `positions.json` in `reliability.buffer_dir` (default
`.blazelog/buffer` in the home directory; give an absolute path, `~` is not expanded) holds
the place reached in each file. Keep this directory on a disk that survives restarts, in a
container on a volume. Without it a source starts anew, and the agent's log says so. The agent does not start with a damaged
file, since going on without it would skip or repeat logs; delete the file to start anew.

**Missing files.** The agent waits for a file or directory that does not exist yet, or that
it may not read, and says so in its log. Other sources are not affected.
When the files of a path are gone at a start, as on a disk that is mounted late, their
positions are kept for 30 days, and reading goes on there once they are back.

**Rotation.** Renamed files are read to their end, including lines written late, before and
after an agent restart. After a restart the agent looks for them in the directory of the
log, so keep at least one rotated file there uncompressed (`delaycompress` in logrotate).
Compressed files are never read. A path through a link is followed when the link changes
while the agent runs. When it changes while the agent is off, lines added to the old target
in the meantime may not be read. For daily files behind a link, give a pattern for the files
themselves, like `app-*.log`.

**copytruncate.** Lines written between the copy and the truncation are only
in the old content, and lost if the agent did not read them in that moment. What was not read before the truncation is read from the
copy, as long as that is uncompressed, in the same directory and named like `app.log.1`,
`app.log-20260102` or `app-20260102.log`. Contents are told apart by their first line and
the last 256 bytes read, so logs without times in their lines can be mistaken for each
other. Prefer rotation by rename where the program supports it.
When the pattern also matches the copies (`app.log*`), a file that looks like an unfinished
copy is read only after it has not grown for 10 seconds.

**Entries of several lines.** Lines that do not start a new entry, such as a stack trace,
belong to the entry before them: `fields.stack_trace` holds the trace and `message` the text
before it; without a trace `message` is the first line, or the whole text of an exception.
An access log line is always an entry of its own. The last entry of a file is sent after one
second without new lines, a last line without a line end after five; what is added to them
later becomes an entry of its own.

**Limits.** `message`, `raw` and `fields.stack_trace` hold at most 65,536 bytes each. Longer
text is cut at a character and ends with `[cut by blazelog: N bytes left out]`. Bytes that
are not valid UTF-8 are replaced with `�`.

**Lines that are not understood** are kept with level `unknown` and their raw text. The
agent logs their number per source, and sends it with its status. The server does not show
it yet.

---

## Log Source Types

| Type | Description | Examples |
|------|-------------|----------|
| `nginx` | Nginx access/error logs | combined, common, error |
| `apache` | Apache httpd logs | access, error |
| `magento` | Magento 2 logs | system.log, exception.log |
| `prestashop` | PrestaShop logs | var/logs/*.log |
| `wordpress` | WordPress debug logs | debug.log |
| `auto` | Auto-detect format | Any log type |

---

## TLS/mTLS Setup

### Certificate Generation

```bash
# Initialize Certificate Authority
blazectl ca init

# Generate server certificate
blazectl cert server \
  --output /etc/blazelog/certs/ \
  --cn server.example.com \
  --san DNS:server.example.com,IP:10.0.0.1

# Generate agent certificate
blazectl cert agent \
  --name agent-1 \
  --output /etc/blazelog/certs/
```

### Certificate Files

| File | Purpose | Location |
|------|---------|----------|
| `ca.crt` | CA certificate | All nodes |
| `server.crt` | Server certificate | Server only |
| `server.key` | Server private key | Server only |
| `agent.crt` | Agent certificate | Agent only |
| `agent.key` | Agent private key | Agent only |

### TLS Versions

BlazeLog enforces TLS 1.3 minimum for all connections.

---

## Rate Limiting

Built-in rate limiting is enabled by default:

| Endpoint | Limit | Window |
|----------|-------|--------|
| `/api/auth/login` | 5 attempts | 15 minutes |
| `/api/auth/login` (failed) | Lockout after 5 failures | 30 minutes |
| API endpoints | 100 requests | per minute |

---

## Storage Backends

### SQLite (Default)

```yaml
database:
  path: "./data/blazelog.db"
```

- Used for: metadata, users, connections, tokens
- Good for: development, small deployments
- The file is not encrypted; see [Encryption at Rest](SECURITY.md#encryption-at-rest)

### ClickHouse (Production)

Configure via Docker Compose prod profile or external ClickHouse:

```yaml
clickhouse:
  enabled: true
  addresses: ["localhost:9000"]
  database: "blazelog"
  username: "blazelog"
  password_env: "CLICKHOUSE_PASSWORD"

  # Waiting entries that start an insert (default: 1000, at most 10000)
  batch_size: 1000

  # Longest wait before an insert. Keep it under 1 minute, agents wait 2 for an answer
  flush_interval: "5s"  # default

  # Entries waiting in memory; at the limit agents are asked to send again
  # later. Older agents cannot do that: their oldest entries are dropped. At least 15000;
  # better 15000 for each agent
  max_buffer_size: 100000  # default
```

- Used for: log storage, high-volume queries
- Good for: production, large-scale deployments

---

## Configuration Validation

```bash
# Validate server config
blazelog-server -c /etc/blazelog/server.yaml validate

# Validate agent config
blazelog-agent -c /etc/blazelog/agent.yaml validate
```

---

## Common Configurations

### Development

```yaml
server:
  grpc_address: ":9443"
  http_address: ":8080"
  allow_insecure: true
  tls:
    enabled: false

database:
  path: "./data/blazelog.db"
```

### Production (Single Node)

```yaml
server:
  grpc_address: ":9443"
  http_address: ":8080"
  allow_insecure: false
  http_tls:
    enabled: true
    cert_file: "/etc/blazelog/certs/http.crt"
    key_file: "/etc/blazelog/certs/http.key"
  tls:
    enabled: true
    cert_file: "/etc/blazelog/certs/server.crt"
    key_file: "/etc/blazelog/certs/server.key"
    client_ca_file: "/etc/blazelog/certs/ca.crt"

metrics:
  enabled: true
  address: ":9090"

database:
  path: "/var/lib/blazelog/blazelog.db"

```

### Production (ClickHouse)

Use Docker Compose with `--profile prod` or configure external ClickHouse.

---

## See Also

- [CLI Reference](CLI.md) - Full CLI command documentation
- [Alert Rules Reference](guides/alerts.md) - Alert configuration details
- [Notification Setup](guides/notifications.md) - Email/Slack/Teams configuration
- [Log Formats](guides/log-formats/README.md) - Supported log formats
- [mTLS Guide](guides/mtls.md) - Certificate configuration
- [Deployment Guide](DEPLOYMENT.md) - Installation and deployment
- [Troubleshooting](TROUBLESHOOTING.md) - Common issues
