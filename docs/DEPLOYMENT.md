# BlazeLog Deployment Guide

The supported way to install BlazeLog is Docker Compose: [First Run](guides/first-run.md) leads from an empty folder to a visible log line. This page covers what comes after.

- [Secrets](#secrets)
- [Certificates](#certificates)
- [Agents](#agents)
- [Agents on other machines](#agents-on-other-machines)
- [Trial without encryption](#trial-without-encryption)
- [Settings and data](#settings-and-data)
- [One server per table](#one-server-per-table)
- [Backup](#backup)
- [Upgrading](#upgrading)
- [Development](#development)
- [Systemd](#systemd)
- [Monitoring](#monitoring)

All commands run in `deployments/docker` unless noted.

---

## Secrets

`./setup.sh` writes random values to `.env`. The server refuses to start when a secret is missing, too short, a sample value or a shell command that was never run, and names the variable.

| Variable | Rule | Purpose |
|----------|------|---------|
| `BLAZELOG_MASTER_KEY` | 32+ characters | Must be set. Encrypts SSH credentials stored by older versions; SSH collection is [switched off](future-features.md) |
| `BLAZELOG_DB_KEY` | 32+ characters | Encrypts the SQLite database and active WAL with SQLCipher 4, see [Encryption at Rest](SECURITY.md#encryption-at-rest). Keep a safe backup; losing it locks out the database |
| `BLAZELOG_JWT_SECRET` | 32+ characters | Signs API tokens |
| `BLAZELOG_CSRF_SECRET` | 32+ characters | Protects web UI forms. Not needed with `BLAZELOG_WEB_UI_ENABLED=false` |
| `CLICKHOUSE_PASSWORD` | 16+ characters | Password of the log database |
| `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` | 12+ characters | First password of `admin`, used only while there are no users |

Make a value yourself with `openssl rand -base64 32` and put the **result** in `.env`: Docker Compose and systemd do not run commands in these files.

## Certificates

`./setup.sh [name or address ...]` creates a certificate authority (CA) of your own and issues every certificate from it. TLS 1.3 is required everywhere.

| Files in `certs/server/` | Used for |
|--------------------------|----------|
| `web.crt`, `web.key` | API and web UI (HTTPS) |
| `server.crt`, `server.key`, `ca.crt` | Agents (mTLS): only agents with a certificate from your CA and a valid [key](#agents) can connect |

**Clients of the API** must trust the certificate:

- With your own CA: give them `certs/ca/ca.crt`, for example `curl --cacert ca.crt`, or add it to the system certificates of the machine or container.
- With a public CA: replace `web.crt` (full chain) and `web.key`, make the key readable for user 65532 (`sudo chown 65532 certs/server/web.key`), then `docker compose restart server`. Clients need no extra setup. Leave `server.*` as they are.

`check-install.sh` trusts only your own CA, so it does not work with a public certificate.

Certificates from `setup.sh` are valid for one year. To renew one, delete its files, run `./setup.sh` again with the same names and restart. The CA stays the same, so everything else keeps working.

| Certificate | Delete |
|-------------|--------|
| Server | `server.*` in `certs/server/`, and `web.*` unless it is from a public CA |
| Agent on this machine | `agent.*` in `certs/agent/` |
| Agent on another machine | `certs/<name>/` (keep its `blazelog-key` and put it back after), then `./setup.sh --agent <name>` and copy the folder again |

The CA is valid for ten years. Once it has expired, nothing can be renewed: `setup.sh` stops with `CA certificate expired on <date>`. Start a new one:

1. Delete `certs/ca/`, then `server.*`, `ca.crt` and, unless it is from a public CA, `web.*` in `certs/server/`, and `agent.*` in `certs/agent/`. Keep the `blazelog-key` files.
2. Run `./setup.sh` again with the same names and restart.
3. Renew every agent on another machine as in the table: until then the server refuses it.
4. Give the clients of the API the new `certs/ca/ca.crt`.

## Agents

Every agent has a key of its own and one or more projects. The server stores its entries only in these projects and refuses an agent without a valid key. `./setup.sh --agent-key <name> <project>` creates the project if needed, registers the agent and writes the key to `certs/<name>/blazelog-key`. The rest is done with these commands, or by an admin through `/api/v1/agents`:

| Task | Command |
|------|---------|
| List agents and projects | `docker compose exec server /blazelog agent list` |
| Replace the projects | `docker compose exec server /blazelog agent set-projects --name shop1 --project shop-a --project shop-b` |
| New key, the old one stops working | `docker compose exec -T server /blazelog agent renew-key --name shop1` |
| Remove | `docker compose exec server /blazelog agent remove --name shop1` |

`remove` asks first; `--force` skips the question. Changes work at once, also for a connected agent. The agent reads its key from the file in `agent.key_file` for every call, so a corrected file needs no restart. Without `key_file` it takes the variable `BLAZELOG_AGENT_KEY`.

**Several shops with one agent:** give the agent all their projects and set `project_id` for each source in `agent.yaml`. The IDs are in `agent list`. An agent with one project needs no `project_id`.

**When something is wrong**, both logs say why: an unknown key, or a source whose project is not one of the agent's. The entries wait in the agent's disk buffer, each project in its own, and are sent after you correct the key, the projects or `project_id`. Other projects go on meanwhile. After a change of `project_id` and a restart, waiting entries go to the project the source has then, and entries of a source no longer in the file to the one it had. If an agent has no explicit `project_id` in its configuration, wait until its buffer is empty (or set `project_id` explicitly) before switching the agent to another project with `agent set-projects`, so queued entries from a removed source are not sent to the new project. If those are refused, add the source again under its old name, with a `project_id`. Waiting entries that the server had already stored, but whose answer was lost, are stored again if their source now has another project, so both projects have them. `buffer_max_size` counts for each project; when a buffer reaches it, reading that project's files pauses.

**Certificate or key only:** the documented install uses both. To use the key alone, still encrypted, leave `server.tls.client_ca_file` empty on the server, and `cert_file` and `key_file` under `server.tls` on the agent.

## Agents on other machines

On the server, make a certificate and a key for the machine, here `shop1` with the project `my-shop`:

```sh
./setup.sh --agent shop1
./setup.sh --agent-key shop1 my-shop
```

The server's certificate must contain the name or address the agent connects to, see [Certificates](#certificates).

Build the agent image on the other machine, from a clone of this repository:

```sh
docker build -f deployments/docker/Dockerfile.agent -t blazelog/agent .
```

Copy `certs/shop1/` there, next to a copy of `configs/agent.yaml` in which you set `server.address` and the log files. The agent runs as user 1000, which must be able to read the key and the logs:

```sh
sudo chown 1000 shop1/agent.key shop1/blazelog-key
docker run -d --name blazelog-agent --restart unless-stopped \
  -v "$PWD/agent.yaml:/etc/blazelog/agent.yaml:ro" \
  -v "$PWD/shop1:/etc/blazelog/certs:ro" \
  -v /var/log/nginx:/var/log/nginx:ro \
  -v blazelog-agent:/var/lib/blazelog \
  blazelog/agent
```

Without Docker, use the [systemd unit](#systemd).

## Trial without encryption

Only for a trial on one machine. In `config/server.yaml` set all three, otherwise the server refuses to start:

```yaml
server:
  allow_insecure: true
  tls:
    enabled: false
  http_tls:
    enabled: false
```

In `config/agent.yaml` set `server.tls.enabled: false`. In `.env` set `BLAZELOG_HTTP_PORT=127.0.0.1:8080` and `BLAZELOG_GRPC_PORT=127.0.0.1:9443`, so that other machines cannot connect. The API and web UI are then at `http://localhost:8080`, and the server logs a warning at every start.

## Settings and data

Variables in `.env`, besides the [secrets](#secrets):

| Variable | Default | Meaning |
|----------|---------|---------|
| `BLAZELOG_HTTP_PORT` | `8080` | Port of the API and web UI. `127.0.0.1:8080` limits it to this machine |
| `BLAZELOG_GRPC_PORT` | `9443` | Port for agents |
| `BLAZELOG_METRICS_PORT` | `9090` | Port for metrics, always on this machine only: give just a number |
| `BLAZELOG_LOG_DIR` | `./logs` | Folder read by the agent on this machine |
| `BLAZELOG_WEB_UI_ENABLED` | `true` | `false` leaves only the API |
| `COMPOSE_PROJECT_NAME` | `blazelog` | Prefix of containers, volumes and networks |

`config/server.yaml` and `config/agent.yaml` hold the rest, see the [Configuration Reference](CONFIGURATION.md). Keys that BlazeLog does not know or does not use are listed in its log at start.

ClickHouse has no published port and sits in a network of its own. To query it: `docker compose exec clickhouse clickhouse-client`.

With the default project name the volumes are:

| Volume | Content |
|--------|---------|
| `blazelog-data` | SQLite database: users, projects, agents |
| `blazelog-clickhouse-data` | Logs |
| `blazelog-agent-data` | Entries the agent has not sent yet |

---

## Memory

Give the server container at least 1 GB. A page of 1000 entries, each with a message and fields of 64 KB, takes about 300 MB while it is built, so the server builds at most 2 pages of more than 100 entries at once and the others wait. In the API, a wait that exceeds `api.query_timeout` ends with 504. A page gives up its place after 30 seconds, so clients that read very slowly can add to this. An export of several thousand such entries needs more than 1 GB.

---

## One server per table

Run one BlazeLog server for each ClickHouse logs table: do not scale the `server` service
(`--scale server=2`, `replicas`), and do not point a second installation at the same database.
The server checks which entries are already stored before it inserts, and this holds only
while nobody else writes to the table. With two servers, entries sent again after a crash can
be stored twice. When you replace a server, stop the old one before you start the new one. To
split the load, give each server its own database (`clickhouse.database`).

Likewise, point `clickhouse.addresses` at a single ClickHouse server (or multiple aliases/proxies
for the same server), not independent nodes with separate local `MergeTree` tables. Failover across
independent nodes splits confirmed writes and causes reads and erasures to miss entries on the other node.

After a crash the server also waits for the inserts it left running, for which it must be
able to see them. The ClickHouse user of the Docker install is. If the server's log says
"cannot see running inserts" or "cannot see whether a change of the logs table is running", run this as a ClickHouse administrator, with the user from
`clickhouse.username`:

```sql
GRANT SELECT ON system.processes TO blazelog;
GRANT SELECT ON system.mutations TO blazelog;
```

The second is required for any deletion of project logs, also when a project is deleted: the
server refuses it when it cannot check that no search index is being built and no earlier
deletion is still running.

---

## Backup

Keep copies of `.env`, `certs/` and the two data volumes. Their names start with the project name, `blazelog` unless you set `COMPOSE_PROJECT_NAME`:

```sh
project=$(docker compose config | sed -n 's/^name: //p' | tr -d '"')
docker compose stop
for volume in "$project-data" "$project-clickhouse-data"; do
  docker volume inspect "$volume" >/dev/null &&
    docker run --rm -v "$volume:/from:ro" -v "$HOME:/to" alpine \
      sh -c "umask 077 && tar -czf /to/$volume.tar.gz -C /from ."
done
docker compose start
```

Check that both archives were written: a missing volume is reported and skipped.

The queue of the agent on this machine (`<project>-agent-data`, entries not sent yet) is not part of the backup. Only when you move the installation to another machine, stop with `docker compose --profile agent stop`, add `"$project-agent-data"` to the volumes of both loops, leave out `docker compose start` and do not start the old installation again. Never restore this volume on the machine it came from: its old reading positions would replace the newer ones and drop the current queue.

The archives are in your home folder and not encrypted: store them on an encrypted disk, readable only by their owner.

To restore, put `.env` and `certs/` back, run `./setup.sh` (it keeps what is there and sets the owners of the keys), then replace both volumes with the archives. This deletes what the volumes hold now; a volume without its archive is left alone:

```sh
project=$(docker compose config | sed -n 's/^name: //p' | tr -d '"')
docker compose --profile agent down
for volume in "$project-data" "$project-clickhouse-data"; do
  [ -f "$HOME/$volume.tar.gz" ] || { echo "no $HOME/$volume.tar.gz, $volume is left alone" >&2; continue; }
  docker volume rm -f "$volume" &&
    docker run --rm -v "$volume:/to" -v "$HOME:/from:ro" alpine \
      tar -xzf "/from/$volume.tar.gz" -C /to
done
docker compose up -d --wait
```

Add `--profile agent` to the last command if you use the agent on this machine. Compose may warn that it did not create the volumes; they are the right ones.

---

## Upgrading

```sh
git pull
docker compose up -d --build --wait
```

Add `--profile agent` if you use the agent on this machine. Make a [backup](#backup) first. If `git pull` refuses because you changed a file such as `config/server.yaml`, run `git stash`, `git pull` and `git stash pop`.

**Before the first start of the new version**, check `retention_days` in `config/server.yaml`: the server deletes older logs at the start, and older versions kept 90 days instead of 30. See [Log Retention](CONFIGURATION.md#log-retention).

The first start adds a search index to the log table and builds it in the background for the entries already stored. The server is usable meanwhile. ClickHouse reads every stored message once, and the index takes about 1 MB per million entries. An erasure or the deletion of a project's logs is refused until the build ends: try it again later.

### Going back

The log table keeps its data and only gets one more index, so you can install the older version again. An older agent cannot read the disk buffer of this one. Before going back, stop the agent and check that every `buffer.dat` under its `buffer_dir` has 20 bytes, which means empty. If one is larger, start the agent again with the server running and repeat. Only then delete these files: deleting a larger one loses the entries in it.

### From a version without agent keys

Agents authenticate with a key, so every agent needs one after this update, and the new agent version. Until then the server stores nothing from it, so plan both for the same time. The database gets its new tables by itself at the first start. (1) Update the server. (2) Create the project if there is none yet (`docker compose exec server /blazelog project list`, `... project create --name my-shop`), then a key for each agent: `docker compose exec -T server /blazelog agent create --name shop1 --project my-shop > blazelog-key` (after `umask 077`, so nobody else can read it). If `agent.id` is set in its `agent.yaml`, leave it there and add `--id <that ID>`; else, if there is a file `agent_id` in its `buffer_dir`, add the ID from it, so old and new entries show the same agent. (3) Put the file next to the agent's certificates, readable only by the user the agent runs as (1000 in Docker), and set `agent.key_file` to its path as the agent sees it. (4) If `project_id` is set, check that it is the ID of a project from step 2; with several projects set it for each source. (5) Update and restart the agent. Its log says `cannot connect` or names a refused source if something is still wrong; the entries wait on its disk meanwhile. Entries stored without a project before the update stay as they are.

### From a version before encryption by default

This version refuses weak secrets and unencrypted connections. Before you upgrade:

1. **Stop the old containers**, still with the old files: `docker compose --profile dev --profile prod down`. Never add `-v`, it deletes the data.
2. **Back up** `.env` and the volumes, with the commands from [Backup](#backup), but with `project=blazelog` as their first line: the old volumes always have that name. The containers are gone, so `stop` and `start` do nothing here. If you used certificates, copy them out of their old volume:

   ```sh
   mkdir -p certs/server certs/ca
   docker run --rm -v blazelog-certs:/from:ro -v "$PWD/certs:/to" alpine cp -r /from/. /to/server/
   ```

   Put `ca.key` and `ca.crt` of your CA in `certs/ca/`, so that your agents stay connected. `ca.key` is in the folder you gave to `ca init`; it is in the volume only if you copied it there, then move it from `certs/server/`. `setup.sh` refuses to run when `ca.crt` is there without `ca.key`.
3. **Get the new version.** `git status` lists the files you edited, `docker-compose.yml` included. Copy them to another folder, then `git checkout -- . && git pull`. Repeat your changes in the new files; secrets you had written into a compose file go into `.env`. `config/server.yaml` replaces `server-prod.yaml` and `server-dev.yaml`. `docker-compose.prod.yml` and `docker-compose.override.yml` are gone, no extra file is needed.
4. **Check `.env`.** Look for `$(openssl`, `ChangeMe`, `devpassword` and short or empty values. Older instructions could leave the text of a command as the secret. Treat such an install as open to strangers: replace the values and change all user passwords.

   | Variable | What to do, and the effect |
   |----------|----------------------------|
   | `BLAZELOG_JWT_SECRET`, `BLAZELOG_CSRF_SECRET` | Delete a bad line, step 5 makes a new value. Everybody signs in again |
   | `CLICKHOUSE_PASSWORD` | Delete a bad line. No other effect, server and database both read it from `.env` |
   | `BLAZELOG_DB_KEY` | Keep the matching key for an existing encrypted database; never delete or replace it without offline key rotation |
   | `BLAZELOG_MASTER_KEY` | Delete a bad line. Stored SSH credentials can't be read any more; this version does not use them |
   | `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` | Delete the line, it is not used once `admin` exists, even if step 5 writes a new one. The account keeps its password: change it in step 6 |

5. **Run `./setup.sh`** with the names your clients and agents use. It adds the missing secrets and certificates and keeps the existing ones. An old server certificate usually lacks the name `server`, which the agent on this machine connects to: if you use that agent, delete `certs/server/server.crt` and `server.key` first. The new ones come from the same CA.
6. **Start**: `docker compose up -d --build --wait`. Compose may warn that the volumes were created for another project; they are the right ones. If `admin` still had a password from the old instructions, change it: `docker compose exec server /blazelog user passwd --username admin`.
7. **Change every client** of the API from `http://` to `https://` and let it trust the certificate, see [Certificates](#certificates).
8. **Give every agent** a certificate and a key, see [Agents on other machines](#agents-on-other-machines). An agent without `server.tls` settings no longer starts.

Also changed:

- Non-admin accounts must be assigned to at least one project to view logs and project data.
- `BLAZELOG_CSRF_SECRET` is required, unless `BLAZELOG_WEB_UI_ENABLED=false`. Without it the web UI used to be missing silently.
- `server.grpc_address` from the config file is used. It used to be ignored in favour of `:9443`; check that yours is right.
- ClickHouse (9000, 8123) is no longer published, and metrics (9090) answer on the server machine only.
- `reliability.buffer_max_size` of the agent must be a valid size such as `500MB`.
- With your own `COMPOSE_PROJECT_NAME` the volumes now carry that name. Rename or copy the `blazelog-*` volumes.
- If a proxy in front of BlazeLog ends HTTPS, let it connect to `https://` too, or set `allow_insecure: true` with `http_tls` off, `use_secure_cookies: true` and a port that only the proxy can reach.

---

## Development

Needs the Go version in `go.mod` and a C compiler. Everything here runs in the root of the repository and without encryption, on `127.0.0.1` only.

```sh
make build

# Secrets, once. .env.local is ignored by git
for name in BLAZELOG_MASTER_KEY BLAZELOG_DB_KEY BLAZELOG_JWT_SECRET BLAZELOG_CSRF_SECRET \
    CLICKHOUSE_PASSWORD BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD; do
  echo "export $name='$(openssl rand -base64 32)'"
done > .env.local
. ./.env.local

# Log database for development, once
docker run -d --name blazelog-dev-clickhouse -p 127.0.0.1:9000:9000 \
  -e CLICKHOUSE_DB=blazelog -e CLICKHOUSE_USER=blazelog -e CLICKHOUSE_PASSWORD \
  clickhouse/clickhouse-server:24.3

./scripts/blazelog-start.sh
```

Open <http://localhost:8080> and sign in as `admin` with `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` from `.env.local`. The agent reads `logs/dev-access.log`:

```sh
echo "192.0.2.1 - - [$(date '+%d/%b/%Y:%H:%M:%S %z')] \"GET /hello HTTP/1.1\" 500 12" >> logs/dev-access.log
```

| Task | Command |
|------|---------|
| Stop | `./scripts/blazelog-stop.sh` |
| Rebuild and restart the server | `./scripts/blazelog-rebuild-go.sh` |
| Watch templates and CSS | `make dev-web` |
| Tests, linters | `make test`, `make lint` |

The configs are `configs/server-local.yaml` and `configs/agent-local.yaml`; set `BLAZELOG_SERVER_CONFIG` or `BLAZELOG_AGENT_CONFIG` to use your own. The logs of both programs are in `logs/`.

### Images for other platforms

```sh
docker buildx build --platform linux/amd64,linux/arm64 -f deployments/docker/Dockerfile.server .
docker buildx build --platform linux/amd64,linux/arm64 -f deployments/docker/Dockerfile.agent .
```

---

## Systemd

The Docker install above is the tested one. The units in `deployments/systemd` are mainly for agents on machines without Docker.

### Agent

Build `build/blazelog-agent` with `make build-agent`, or with `GOOS=linux GOARCH=amd64` for another machine. Make its certificate and key on the server with `./setup.sh --agent shop1` and `./setup.sh --agent-key shop1 my-shop`. Set `server.address` and the log files in a copy of `configs/agent.yaml`. Then, on the machine, with the binary, the unit file, that `agent.yaml` and the folder `shop1/` in the current folder:

```sh
sudo useradd -r -s /bin/false blazelog
sudo install -m 755 blazelog-agent /usr/local/bin/
sudo install -d /etc/blazelog/certs
sudo install -m 644 agent.yaml /etc/blazelog/
sudo install -o blazelog -m 400 shop1/* /etc/blazelog/certs/
sudo install -m 644 blazelog-agent.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now blazelog-agent
```

Its log: `sudo journalctl -u blazelog-agent`. The user `blazelog` must be able to read the logs, on Debian and Ubuntu for example with `sudo usermod -aG adm blazelog`, then `sudo systemctl restart blazelog-agent`.

### Server

Needs your own ClickHouse 24.3 with a database and user `blazelog`, reachable from this machine only and with a password.

1. `make build`, then `make install-systemd`: copies the programs, the units, `configs/server.yaml` and `configs/agent.yaml`. Configs that are already in `/etc/blazelog/` are kept.
2. Secrets: copy `deployments/docker/config/server.env.example` to `/etc/blazelog/server.env`, mode 600. Fill in results, not commands: systemd does not run them.
3. Certificates: make `ca.crt`, `server.*` and `web.*` as in the [mTLS guide](guides/mtls.md) and put them in `/etc/blazelog/certs/`, the keys readable for the user `blazelog` only.
4. Initialize the encrypted database once (on a fresh install) and start:

   ```sh
   sudo sh -c 'set -a; . /etc/blazelog/server.env; cd /var/lib/blazelog
     runuser -u blazelog -- blazelog-server init-db -c /etc/blazelog/server.yaml'
   sudo systemctl enable --now blazelog-server
   sudo journalctl -u blazelog-server -f
   ```

The database file is `/var/lib/blazelog/data/blazelog.db`. The [commands for agents](#agents) run on the server machine like this:

```sh
sudo sh -c 'set -a; . /etc/blazelog/server.env
  runuser -u blazelog -- blazelog agent list --db /var/lib/blazelog/data/blazelog.db'
```

---

## Monitoring

### Prometheus Metrics

`http://localhost:9090/metrics`, on the server machine only. As a target for Prometheus on that machine: `localhost:9090`.

| Metric | Meaning |
|--------|---------|
| `blazelog_http_requests_total{method,path,status}` | HTTP requests; `path` is the route pattern, not the requested path (an unknown path counts as `/*`, `/api/v1/*` or `unmatched`); a non-standard `method` is `other` |
| `blazelog_http_request_duration_seconds{method,path}` | Their duration |
| `blazelog_http_requests_in_flight` | HTTP requests being answered |
| `blazelog_grpc_streams_active` | Open log streams of agents, one for each project of an agent |
| `blazelog_grpc_batches_total`, `blazelog_grpc_entries_total` | Batches and entries stored |
| `blazelog_grpc_batch_process_errors_total` | Batches not stored |
| `blazelog_grpc_key_refusals_total` | Calls refused because of the agent's key |
| `blazelog_grpc_project_refusals_total` | Batches not stored because of their project |
| `blazelog_grpc_agents_registered` | Agents that registered or sent a heartbeat and are still active |
| `blazelog_buffer_pending_entries` | Entries waiting in memory for the log database |
| `blazelog_buffer_inserted_total`, `blazelog_buffer_flushes_total` | Entries processed by successful flushes (repeated ones included), and flushes |
| `blazelog_buffer_flush_errors_total` | Failed inserts |
| `blazelog_buffer_dropped_total` | Entries dropped from memory, 0 with agents of this version |
| `blazelog_build_info{version,commit,build_time}` | Version |

### Health Endpoints

On the port of the API, without login:

| Endpoint | Answers |
|----------|---------|
| `/health`, `/health/live` | 200 while the server runs |
| `/health/ready` | 200 when SQLite and ClickHouse answer, otherwise 503 |

```json
{"status":"ready","checks":{"clickhouse":"ok","sqlite":"ok"}}
```

`docker compose exec server /blazelog-server health -c /etc/blazelog/server.yaml` asks for the same.

---

## See Also

- [First Run](guides/first-run.md) - Installation
- [Configuration Reference](CONFIGURATION.md) - All configuration options
- [Security Guide](SECURITY.md) - Security hardening
- [Performance Tuning](PERFORMANCE.md) - Optimization guide
- [Troubleshooting](TROUBLESHOOTING.md) - Common issues
