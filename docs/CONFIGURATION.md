# Configuration Reference

The server and the agent each read one YAML file, named with `-c`. The Docker install uses `deployments/docker/config/server.yaml` and `agent.yaml`; examples for an install without Docker are `configs/server.yaml` and `configs/agent.yaml`. Changes count after a restart.

At start both programs log every key in the file that they do not know or do not use. Durations are written like `30s`, `15m` or `168h`; there is no unit for days.

- [Environment variables](#environment-variables)
- [Server](#server): [log retention](#log-retention), [login and request limits](#login-and-request-limits)
- [Agent](#agent): [source types](#source-types), [time zones](#time-zones), [how files are read](#how-files-are-read)

## Environment Variables

The secrets of the server, their rules and how to make good values: [Secrets](DEPLOYMENT.md#secrets). Variables of the Docker install: [Settings and data](DEPLOYMENT.md#settings-and-data).

| Variable | Read by | Meaning |
|----------|---------|---------|
| `BLAZELOG_WEB_UI_ENABLED` | server | `false` turns the web UI off: its pages answer 404, the API and `/health` stay. Any other value leaves it on |
| `BLAZELOG_AGENT_KEY` | agent | The agent's key, used without `agent.key_file` |

Variables of the command line tool: [CLI](CLI.md).

## Server

Every key, with its default unless the comment says otherwise. The example files set some of them differently.

```yaml
server:
  grpc_address: ":9443"  # agents
  http_address: ":8080"  # API and web UI

  # Encryption is required. true allows to turn off tls and http_tls, for a trial on one machine only
  allow_insecure: false

  # Connections of the agents. Default: off, so it must be set
  tls:
    enabled: true
    cert_file: "/etc/blazelog/certs/server.crt"  # no default
    key_file: "/etc/blazelog/certs/server.key"   # no default
    # CA of the agents' certificates. Empty (default): agents show no certificate, only their key
    client_ca_file: "/etc/blazelog/certs/ca.crt"

  # HTTPS of the API and web UI. Default: off, so it must be set
  http_tls:
    enabled: true
    cert_file: "/etc/blazelog/certs/web.crt"  # no default
    key_file: "/etc/blazelog/certs/web.key"   # no default

api:
  # Longest time range of a query or its statistics, and how far back a live stream may start
  max_query_range: "168h"
  query_timeout: "10s"          # for each query of the log database
  stream_max_duration: "30m"    # a live stream ends after this time
  stream_poll_interval: "1s"    # how often a live stream looks for new entries

metrics:
  enabled: true
  address: ":9090"  # plain HTTP without login: limit it to this machine with "127.0.0.1:9090"

# Encrypted SQLite database (SQLCipher 4) with users, projects and agents, see SECURITY.md
database:
  path: "./data/blazelog.db"

# Log storage
clickhouse:
  # Default: false. Without ClickHouse the server stores no logs: agents keep them, see below
  enabled: true
  addresses: ["localhost:9000"]
  database: "blazelog"
  username: "blazelog"                 # default: "default"
  password_env: "CLICKHOUSE_PASSWORD"  # variable with the password, no default
  # password: ""                       # the password itself, used without password_env
  max_open_conns: 5
  batch_size: 1000         # waiting entries that start an insert, at most 10000
  flush_interval: "5s"     # longest wait before an insert. Keep it under 1 minute, agents wait 2 for an answer
  # Entries waiting in memory. At the limit agents are asked to send again later.
  # At least 15000; better 15000 for each agent
  max_buffer_size: 100000
  retention_days: 30       # older logs are deleted, see "Log Retention" below

auth:
  jwt_secret_env: "BLAZELOG_JWT_SECRET"    # names of the variables with the secrets
  csrf_secret_env: "BLAZELOG_CSRF_SECRET"
  access_token_ttl: "15m"
  refresh_token_ttl: "168h"
  rate_limit_per_ip: 5       # see "Login and Request Limits" below
  rate_limit_per_user: 100
  lockout_threshold: 5
  lockout_duration: "30m"
  # Addresses or networks of proxies in front of the server. Their X-Forwarded-For, X-Real-IP
  # and X-Forwarded-Proto headers are believed, those of others are not. The server does not start
  # with an entry that is neither an address nor a network
  trusted_proxies: []
  # Cookies only over HTTPS. Always on with http_tls. When a proxy ends HTTPS: set it, name the
  # proxy in trusted_proxies and let it send "X-Forwarded-Proto: https"
  use_secure_cookies: false
```

### Log Retention

**Without log storage** (`enabled: false`) the server confirms no entry, and says so at start and every 10 minutes while agents send. Each agent keeps its entries in its disk buffer (`reliability.buffer_max_size` for each of its projects, 100 MB by default) and tries again every 1 to 10 seconds; when the buffer is full it stops reading its files. Turn ClickHouse on and restart the server: the waiting entries arrive. Entries older than the retention time are deleted, also those that waited. Lines of a log file that is deleted or compressed while the agent waits are lost.

`clickhouse.retention_days` is the age in days at which logs are deleted, 30 by default. The server applies it to all stored logs, not only new ones, at every start, and logs each change. **A lower value deletes the older logs for good.** Retention is counted in full UTC calendar days, so an entry can be deleted up to a day earlier than its exact timestamp.

The server stores only entries dated within the retention and at most one year ahead. It deletes the others when they arrive and logs one line for each batch that had any, with the agent, the project and the number of entries: many entries refused as too far ahead point to a wrong clock. A batch that is sent again is logged again.

**Updating an older install:** its production settings kept logs for 90 days, the ones shipped now keep 30, so the first start of the new version deletes everything older than 30 days. To keep it, set `retention_days: 90` **before** that start.

ClickHouse deletes in the background, so old entries can stay visible for some time.

### Login and Request Limits

| Key | Default | Shipped configs | Counts |
|-----|---------|-----------------|--------|
| `rate_limit_per_ip` | 5 | 100 | Calls of `/api/v1/auth/login` and `/refresh` from one address in 15 minutes |
| `rate_limit_per_user` | 100 | 1000 | All other API calls of one user in a minute, those of the web UI included |
| `lockout_threshold` | 5 | 5 | Failed logins to the API, or to the web UI, before the account is locked there |
| `lockout_duration` | 30m | 15m | How long it stays locked |

The API and the login page of the web UI count and lock separately, with the same two keys. A negative value or a duration of 0 stops the server at start, a threshold of 0 means the default. A restart of the server ends every lock.

Earlier versions locked the login page after 5 failed logins for 15 minutes whatever the settings said. It now follows them, so without settings it locks for 30 minutes.

## Agent

Every key, with its default unless the comment says otherwise.

```yaml
server:
  address: "logs.example.com:9443"  # host:port, no default
  tls:
    enabled: true  # false only for a trial on one machine
    ca_file: "/etc/blazelog/certs/ca.crt"  # CA of the server's certificate, no default
    # The agent's certificate. No default; needed when the server has a client_ca_file
    cert_file: "/etc/blazelog/certs/agent.crt"
    key_file: "/etc/blazelog/certs/agent.key"
    insecure_skip_verify: false  # true: accept any server certificate, for a trial only

agent:
  # Unique ID. If empty, one is made at the first start and kept in buffer_dir.
  # Do not change it: entries read again after a crash are recognized by it.
  id: ""
  name: ""  # empty: host name
  # File with the agent's key, see DEPLOYMENT.md, "Agents". No default: BLAZELOG_AGENT_KEY is used
  key_file: "/etc/blazelog/certs/blazelog-key"
  # ID of the project of all sources that name none. Not needed when the agent has one project
  project_id: ""
  batch_size: 100     # entries sent at once, at most 100
  flush_interval: 1s  # longest wait before entries are written to disk and sent

# Entries stay on disk until the server has stored them
reliability:
  # Holds the entries, the read positions and the generated ID, and belongs to one agent.
  # Give an absolute path, or one starting with ~/ for the home directory of the agent's user.
  # Default: .blazelog/buffer there
  buffer_dir: "/var/lib/blazelog/buffer"
  # Entries waiting for the server. When this is reached, nothing is dropped: reading waits.
  # Counts for each project of the agent. Plan three times this size of free disk for each,
  # at least 50 MB: the file is rewritten now and then
  buffer_max_size: "100MB"  # B, KB, MB or GB
  heartbeat_interval: 15s   # how often the agent sends its status
  reconnect_initial: 1s     # wait before the first new attempt to connect
  reconnect_max: 30s        # longest wait between attempts

# Personal data is masked before entries touch the disk, see SECURITY.md
masking:
  enabled: true
  patterns:  # your own, applied after the built-in rules. Default: none
    - name: "tax-id"
      pattern: '\bNIP-\d{10}\b'
      replacement: "[nip]"  # default: [secret]

# Your own log formats, see guides/log-formats/custom.md. Default: none
parsers: []

# At least one. name, type and path are required
sources:
  - name: "nginx-access"
    type: "nginx"
    path: "/var/log/nginx/access.log"
    # masking: false  # not for this source

  - name: "nginx-error"
    type: "nginx-error"
    path: "/var/log/nginx/error.log"
    timezone: "Europe/Warsaw"  # zone of times that do not name one. Default: UTC

  # A path pattern: new files, such as one per day, are picked up while running
  - name: "prestashop"
    type: "prestashop"
    path: "/var/www/prestashop/var/logs/*.log"
    start_at: "end"   # first start only: "end" (default) or "beginning"
    # project_id: ""  # ID of this source's project, when the agent has several

# Added to every entry. Default: none
labels:
  environment: "production"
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
`.blazelog/buffer` in the home directory) holds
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
text is cut at a character and ends with `[cut by blazelog: N bytes left out]`. In a single line
that long, a value over 1 KiB at the cut that is found only with its end, such as by a pattern
of your own with an end marker, can partly stay.
Bytes that are not valid UTF-8 are replaced with `�`.

**Lines that are not understood** are kept with level `unknown` and their raw text. The
agent logs their number per source.

## See Also

- [Deployment Guide](DEPLOYMENT.md): installation, agents, backup, upgrades
- [mTLS Guide](guides/mtls.md): certificates
- [Security Guide](SECURITY.md): masking, access, erasing logs
- [Log Formats](guides/log-formats/README.md): fields of each format
- [Troubleshooting](TROUBLESHOOTING.md)
