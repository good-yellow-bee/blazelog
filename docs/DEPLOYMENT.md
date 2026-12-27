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
- [Restore](#restore)
- [Offline SQLite maintenance](#offline-sqlite-maintenance)
- [Upgrading](#upgrading)
- [Development](#development)
- [Systemd](#systemd)
- [Monitoring](#monitoring)

All commands run in `deployments/docker` unless noted.

---

## Secrets

For a new installation, `./setup.sh --install` writes random values to `.env`. Use `--update` for existing data and `--restore` after restoring volumes. Both require the matching secrets and certificates. The server refuses to start when a secret is missing, too short, a sample value or a shell command that was never run, and names the variable.

| Variable | Rule | Purpose |
|----------|------|---------|
| `BLAZELOG_MASTER_KEY` | 32+ characters | Must be set. Encrypts SSH credentials stored by older versions; SSH collection is [switched off](future-features.md) |
| `BLAZELOG_DB_KEY` | 32+ characters | Encrypts the SQLite database and active WAL with SQLCipher 4, see [Encryption at Rest](SECURITY.md#encryption-at-rest). Keep a safe backup; losing it locks out the database |
| `BLAZELOG_BACKUP_KEY` | 32+ characters | Independent archive secret, supplied to offline commands only |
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

Certificates from `setup.sh` are valid for one year and the CA for ten. Plan renewal before expiry. Issue replacements in a separate directory, verify the names, trust chain and private key pairs, then switch the complete set and restart. For a CA change distribute the new trust chain to clients and renew every agent certificate. Preserve agent keys independently. Update and restore require the matching files.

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

Run these blocks in Bash from `deployments/docker` using the supplied Compose layout, Docker Compose with `!reset` support and jq. Use the same image builds for recovery. The default ClickHouse database is `blazelog`, and the SQLite file must sit directly under `/data`. Check the [space and downtime limits](#offline-sqlite-maintenance) first.

Save the exact configuration, image versions and a separate, protected copy of the environment in your password manager. Include the CA, server, web and agent private keys, any agent tokens and the independent archive secret. Keep secrets outside the data volumes. The backup includes public certificates only. Set `ARCHIVE` to an absolute path on separate encrypted storage, an existing empty directory owned by you. Export `BLAZELOG_BACKUP_KEY` from the password manager. The three numbers below identify the database, master and archive keys, in that order. Use the version numbers in your vault.

The archive holds an encrypted database only. For a plain database follow [Upgrading a plain database](#upgrading-a-plain-database), which converts it first.

1. Pause incoming logs and other jobs. Let the agent send its queue before stopping it, and check the queue with the second block: every `buffer.dat` must have the empty size of 20 bytes. If one is larger, start the agent again with the server running and repeat. Preserve the agent's reading positions separately. Never replace a live queue with older positions. Stop server writes and save the row count and content sum of each day with your recovery records.

```sh
set -euo pipefail
docker compose --profile agent stop agent server
check='SELECT _date, count(), sum(cityHash64(*)) FROM blazelog.logs GROUP BY _date ORDER BY _date'
docker compose exec -T clickhouse clickhouse-client --query "$check"
docker compose stop clickhouse
```

```sh
docker compose --profile agent run --rm --no-deps -T --entrypoint sh agent -c \
  'find /var/lib/blazelog -name buffer.dat -exec stat -c "%s %n" {} +'
```

Expect one line per day, followed by a stopped ClickHouse container. If any step fails, stop the procedure. Do not copy a running volume.

2. Create the archive with read-only mounts. The offline container uses UID 0 to read both owners' files and has no network.

```sh
./installation.sh backup "$ARCHIVE" 1 1 1
```

Expect `backup complete`, a schema version, logical digest and SSH count. Record them. Keep `manifest.json`, `data.tar.enc`, `clickhouse.tar.enc` and `certs.tar.enc` together. The authenticated manifest binds the declared version and commit, SQLCipher format, versions, sizes, checksums and SQLite contents. Default build labels `dev` and `unknown` do not identify a unique build. Pin the exact image digest separately and use it for the rehearsal. An incomplete directory is unusable. Retry in a fresh directory.

The image is not part of the archive, and a restore accepts only the same build. Save the images next to it, once per version. They hold no secrets.

```sh
docker pull -q alpine:3.25
docker pull -q curlimages/curl:8.10.1
docker save -o "$ARCHIVE-images.tar" alpine:3.25 curlimages/curl:8.10.1 $(docker compose --profile agent config --images | sort -u)
```

3. Restart the original installation after a backup or failed attempt. Expect `healthy`. Resume any agents you stopped, then resume traffic.

```sh
docker compose up -d --wait server
docker compose exec -T server /blazelog-server health -c /etc/blazelog/server.yaml
```

## Restore

Use a **separate checkout** with the matching build and configuration, no `certs/` directory and a fresh, unique `COMPOSE_PROJECT_NAME` exported in the shell. Check that the selected project is different from the active one. Restore its private `.env` from the vault with the new project name, the original keys and the matching ClickHouse password. Set `ARCHIVE` and export the archive key as above. Keep the active installation out of this project. Allow space on the Docker host for all decrypted tar files during verification.

On another machine install Docker, jq and curl, copy the archive there and load the images first. Export the same `VERSION` if you set one.

```sh
docker load -i "$ARCHIVE-images.tar"
```

1. Restore only into new volumes. Expect `restore complete` and the same schema, digest and SSH count as the backup. An existing target, missing file, bad authentication, version mismatch or failed check stops recovery.

```sh
set -euo pipefail
./installation.sh restore "$ARCHIVE" 1 1 1
```

2. Restore the matching private files from the vault into their original paths under `certs/`. Keep the CA key private. Verify certificate names, dates, chain and matching keys. The following command checks required files, adjusts service permissions and verifies the database. Expect `Existing installation verified.`

```sh
./setup.sh --restore
```

3. Use only internal networks and no published ports. Keep agents and external jobs stopped. Review retention and pending jobs before starting. Check ClickHouse **before** the server starts. Expect `1` and the recorded lines. ClickHouse deletes entries older than `retention_days` by itself soon after it starts, so days past that limit may be smaller or missing. Stop if any other day differs.

```sh
separator=${COMPOSE_PATH_SEPARATOR:-:}
files=${COMPOSE_FILE:-docker-compose.yml}
if [ -z "${COMPOSE_FILE:-}" ] && [ -f docker-compose.override.yml ]; then
  files="$files${separator}docker-compose.override.yml"
fi
trial() { COMPOSE_FILE="$files${separator}restore-check.yml" docker compose "$@"; }
check='SELECT _date, count(), sum(cityHash64(*)) FROM blazelog.logs GROUP BY _date ORDER BY _date'
trial up -d --wait clickhouse
trial exec -T clickhouse clickhouse-client --query "CHECK TABLE blazelog.logs"
trial exec -T clickhouse clickhouse-client --query "$check"
```

4. Expect `healthy`. For the supplied CA, load `LOGIN_USER` and `LOGIN_PASSWORD` privately into the shell. Use a locally available curl image. The last line should print `true`. Neither token nor password is printed.

```sh
trial up -d --wait server
trial exec -T server /blazelog-server health -c /etc/blazelog/server.yaml
printf '%s\n' "$LOGIN_USER" "$LOGIN_PASSWORD" | jq -Rn '{username:input,password:input}' |
  docker run --rm -i --memory 128m --name "$COMPOSE_PROJECT_NAME-login" --network "$COMPOSE_PROJECT_NAME" \
    -v "$PWD/certs/ca/ca.crt:/ca.crt:ro" curlimages/curl:8.10.1 --fail --silent --show-error \
    --cacert /ca.crt -H 'Content-Type: application/json' --data-binary @- https://server:8080/api/v1/auth/login |
  jq -e '(.data.access_token | length)>0'
```

5. Stop the isolated project. Expect both services to stop. On failure keep the trial volumes separate for inspection. Leave the active set in place. Start a new attempt with another unused project name.

```sh
trial stop
```

For a rehearsal, finish here. For a live switch, stop the original project in its own checkout with its original project name. If writes occurred since backup, require explicit approval for any loss before proceeding. In the recovery checkout remove the isolated containers and networks without removing volumes. If an agent runs on this machine, copy its reading positions with the block below, or it skips the lines written meanwhile. Then start the entire verified project. Expect `healthy` before reconnecting agents and clients. If startup fails before writes, stop the new project and restart the original with its own secrets.

```sh
OLD=blazelog   # name of the original project, its agent is stopped
docker volume inspect "$OLD-agent-data" >/dev/null &&
docker volume create "$COMPOSE_PROJECT_NAME-agent-data" &&
docker run --rm --network none -v "$OLD-agent-data:/from:ro" -v "$COMPOSE_PROJECT_NAME-agent-data:/to" alpine:3.25 cp -a /from/. /to/
```

```sh
trial down
docker compose up -d --wait server
docker compose exec -T server /blazelog-server health -c /etc/blazelog/server.yaml
```

For trusted older plain copies use the [converter](#convert-an-existing-plain-database) on a fresh extracted volume before starting this server. Never pass an unauthenticated tar file to `db restore`.


## Offline SQLite maintenance

Use Bash on Linux or macOS with the matching `blazelog` binary in the current directory. Stop the server, agents and scheduled writers. Keep the entire file set together, including any WAL, SHM and journal. Work on a private encrypted disk. Use separate directories for the database, working files and cold copies. The examples use `convert/blazelog.db`, an existing empty `work/` and unused backup and target names. Substitute your paths consistently. Stop on any error.

Allow at least **four times** the SQLite file set size in free space. On separate disks check each disk, including the temporary directory used for verification. Budget separately for ClickHouse, the encrypted archives, decrypted staging files and new volumes. Rehearse on a copy of comparable size on the same kind of storage. Time the entire stop through verification, login and restart. Include time to return to the old set. If the total exceeds **30 minutes**, postpone the operation. Set a cutoff that leaves time to restart the old set before that limit.

```sh
set -eu
umask 077
DB=$PWD/convert/blazelog.db
df -k "$PWD" "$PWD/work"
du -sk "$PWD/convert"
```

Compare available KiB with the size in the first column of the last line. Load secrets into the environment from a password manager. Keep shell tracing off. Use independent random keys, each at least 32 bytes. Keep the same `BLAZELOG_MASTER_KEY` throughout. Use `BLAZELOG_BACKUP_KEY` for the cold copy and a new `BLAZELOG_DB_KEY` for the destination. Keep the previous key in the vault as long as any copy depends on it.

### Commands for the Docker installation

There the database sits in the volume `<project>-data`. Set `MAINTENANCE` to an absolute path outside the checkout, on a private encrypted disk with the free space from above. Define this in the shell you work in:

```sh
umask 077
mkdir -p "$MAINTENANCE/work"
offline_db() {
  docker compose run --rm --no-deps -T --user 0 -v "$MAINTENANCE:/maintenance" \
    -e BLAZELOG_DB_KEY -e BLAZELOG_OLD_DB_KEY -e BLAZELOG_BACKUP_KEY server db "$@"
}
```

Load the keys the command needs into these variables and `export` them. Passed by name like this, they do not show up in the process list.

In the commands below write `offline_db` for `./blazelog db`, `/data/blazelog.db` for `$DB` and `/maintenance` for `$PWD`. The master key comes from `.env`. The free space inside Docker counts too: `docker compose run --rm --no-deps -T --entrypoint df server -k /data`.

### Convert an existing plain database

Keep the original offline. For a trusted old backup, first extract both complete volumes on protected storage into a new installation. Restore the matching certificate tree and secrets separately. Use the extracted SQLite directory for `DB`. Never initialize an empty database in its place.

```sh
./blazelog db convert --db "$DB" --backup-dir "$PWD/cold-v1" --work-dir "$PWD/work" --key-id v1
./blazelog db verify --db "$DB"
```

Expect successful conversion followed by verification, identical `logical_digest` and the expected `ssh_creds_ok` count. Set the server's database key to v1 in its private environment. Run the isolated checks under [Restore](#restore) before directing traffic to the new set.

### Change the database key

Make a full backup first. Stop writers. With v1 still in the environment, keep it available for reading the source.

```sh
export BLAZELOG_OLD_DB_KEY="$BLAZELOG_DB_KEY"
```

Load a fresh v2 from the password manager into `BLAZELOG_DB_KEY`. Leave the old key, master key and cold copy secret available.

```sh
./blazelog db rotate-key --db "$DB" --backup-dir "$PWD/cold-v2" --work-dir "$PWD/work" --old-key-id v1 --key-id v2
./blazelog db verify --db "$DB"
```

Expect a successful rotation and verification with matching digest and SSH count. Lines with `ERROR CORE` before the success message come from the check that the new key does not open the old file yet. Update the server environment to v2 before restarting. With Docker put v2 into `.env`, then run `unset BLAZELOG_DB_KEY BLAZELOG_OLD_DB_KEY`: a value in the shell wins over `.env` and would hide a mistake there until the next restart. A missing key cannot be replaced by generating a new value.

### Interrupted operation

Keep the server stopped. Load the same keys and mount the same directories. Use the original database path for the interrupted operation. Choose one action.

* To continue from the recorded state, run the following. Expect a successful resume and verification. Resume needs the keys the operation started with and, until the original is replaced, its unchanged backup folder. Without them it refuses and leaves the original as it is: then use abort and start again with a new backup folder.

```sh
./blazelog db resume --db "$DB"
./blazelog db verify --db "$DB"
```

* Before replacement, to keep a readable original including newer commits, run the following. Expect the maintenance marker to be cleared and the check to exit successfully. For rotation supply the original database key as `BLAZELOG_OLD_DB_KEY`. A refusal leaves the marker in place. Never remove it by hand.

```sh
./blazelog db abort --db "$DB"
test ! -e "$DB.dbop.json"
```

A killed command can leave folders named `blazelog-*` in the work directory and, outside Docker, in the temporary directory. They can hold plain data. Remove them once the database is verified.

### Roll back before accepting writes

Keep the current database stopped. Choose only the command for your operation. The result must report a verified previous generation in a fresh directory. After conversion the result is plain and needs the matching previous software on protected storage.

```sh
./blazelog db rollback --db "$DB" --backup-dir "$PWD/cold-v1" --target-dir "$PWD/previous-plain"
test -s "$PWD/previous-plain/blazelog.db"
```

After rotation use both key versions. The last check must pass with v1.

```sh
./blazelog db rollback --db "$DB" --backup-dir "$PWD/cold-v2" --target-dir "$PWD/previous-v1"
BLAZELOG_DB_KEY="$BLAZELOG_OLD_DB_KEY" ./blazelog db verify --db "$PWD/previous-v1/blazelog.db"
```

Switch the directory, software, configuration and secrets together only after a successful isolated check. If newer writes exist, repair the current generation or arrange a verified export of all later changes. Restoring an older state loses later writes. Use `--accept-data-loss` only with separate explicit authorization for that loss.

### Retire old copies

Inventory plain archives, snapshots, replicas, extracted folders, temporary files, WAL, SHM and journals. Restrict access and keep them encrypted at the storage layer. After **30 days** the operator manually removes the old plain copies. Verify the replacement first, match the exact archived generation and date against the inventory, then delete just those entries in the storage console and verify they no longer appear. Check replica and snapshot retention separately. Unlinking files cannot guarantee physical erasure on SSDs or removal from snapshots. No maintenance command expires old backups. Keep the keys for all retained encrypted copies.


## Upgrading

For a plain SQLite database start with [Upgrading a plain database](#upgrading-a-plain-database). Otherwise make a [backup](#backup) first. Prepare the new checkout with the same project name, configuration, secrets and certificates. Check retention before startup.

```sh
docker compose --profile agent stop
./setup.sh --update
docker compose up -d --wait server
docker compose exec -T server /blazelog-server health -c /etc/blazelog/server.yaml
```

Expect successful verification and `healthy`. Resume the agent if used.

**Before the first start of the new version**, check `retention_days` in `config/server.yaml`: the server deletes older logs at the start, and older versions kept 90 days instead of 30. See [Log Retention](CONFIGURATION.md#log-retention).

The first start adds a search index to the log table and builds it in the background for the entries already stored. The server is usable meanwhile. ClickHouse reads every stored message once, and the index takes about 1 MB per million entries. An erasure or the deletion of a project's logs is refused until the build ends: try it again later.

### Going back

Check [SQLite rollback](#roll-back-before-accepting-writes) and schema compatibility before starting any older binary. An older agent cannot read the disk buffer of this one. Before going back, stop the agent and check that every `buffer.dat` under its `buffer_dir` has 20 bytes, which means empty. If one is larger, start the agent again with the server running and repeat. Only then delete these files: deleting a larger one loses the entries in it.

### From a version without agent keys

Agents authenticate with a key, so every agent needs one after this update, and the new agent version. Until then the server stores nothing from it, so plan both for the same time. The database gets its new tables by itself at the first start. (1) Update the server. (2) Create the project if there is none yet (`docker compose exec server /blazelog project list`, `... project create --name my-shop`), then a key for each agent: `docker compose exec -T server /blazelog agent create --name shop1 --project my-shop > blazelog-key` (after `umask 077`, so nobody else can read it). If `agent.id` is set in its `agent.yaml`, leave it there and add `--id <that ID>`; else, if there is a file `agent_id` in its `buffer_dir`, add the ID from it, so old and new entries show the same agent. (3) Put the file next to the agent's certificates, readable only by the user the agent runs as (1000 in Docker), and set `agent.key_file` to its path as the agent sees it. (4) If `project_id` is set, check that it is the ID of a project from step 2; with several projects set it for each source. (5) Update and restart the agent. Its log says `cannot connect` or names a refused source if something is still wrong; the entries wait on its disk meanwhile. Entries stored without a project before the update stay as they are.

### Upgrading a plain database

The server opens encrypted databases only. It refuses to start with a plain file and leaves it unchanged, so convert the file once. The conversion first makes and checks its own encrypted copy of the plain file, and it does not touch ClickHouse. Rehearse on a copy, see the [space and time limits](#offline-sqlite-maintenance).

1. Before the stop: prepare the new checkout with the same project name, `.env`, `config/` and `certs/`, and keep the old checkout and its images. Use `BLAZELOG_DB_KEY` from `.env`; if it is missing, add a random one, for example from `openssl rand -base64 32`. Create another random value as `BLAZELOG_BACKUP_KEY`, but do not add it to `.env`. Save both in the password manager as version 1. Then keep the old images under a name of their own, tell the **old** checkout to use them, and build the new one. If you use your own `VERSION`, set a new value in the new checkout instead.

```sh
for image in server agent; do
  if docker image inspect "blazelog/$image:latest" >/dev/null 2>&1; then docker tag "blazelog/$image:latest" "blazelog/$image:before-upgrade"; fi
done
printf '\nVERSION=before-upgrade\n' >> /path/to/old/checkout/deployments/docker/.env
docker compose build server
```

2. Stop the installation as in step 1 of [Backup](#backup). In the new checkout load both keys into `BLAZELOG_DB_KEY` and `BLAZELOG_BACKUP_KEY`, `export` them, define `offline_db` from [Commands for the Docker installation](#commands-for-the-docker-installation), and convert:

```sh
offline_db convert --db /data/blazelog.db --backup-dir /maintenance/cold-v1 --work-dir /maintenance/work --key-id v1
offline_db verify --db /data/blazelog.db
```

Expect the same `logical_digest` twice and the number of your stored SSH connections as `ssh_creds_ok`. If the command was interrupted, see [Interrupted operation](#interrupted-operation).

3. Make the full backup, step 2 of [Backup](#backup), then check and start the new version:

```sh
./setup.sh --update
docker compose up -d --wait server
docker compose exec -T server /blazelog-server health -c /etc/blazelog/server.yaml
```

Expect `Existing installation verified.` and `healthy`. Log in, then resume the agents.

To go back before new data was accepted, stop everything and restore the old file into a clean directory. Then put it back into the volume, keep the encrypted one aside, and start the old checkout with `docker compose up -d --wait server`:

```sh
docker compose --profile agent down
offline_db rollback --db /data/blazelog.db --backup-dir /maintenance/cold-v1 --target-dir /maintenance/previous-plain
project=$(docker compose config --format json | jq -r .name)
docker run --rm --network none -v "$project-data:/data" -v "$MAINTENANCE:/maintenance" alpine:3.25 sh -euc '
  mkdir /maintenance/encrypted
  mv /data/blazelog.db* /maintenance/encrypted/
  cp /maintenance/previous-plain/blazelog.db /data/
  chown 65532:65532 /data/blazelog.db'
```

A refusal that names newer writes means that the new version already stored something: keep it running, or accept the loss as described under [Roll back](#roll-back-before-accepting-writes).

### Upgrading an existing installation

Preserve the matching environment, certificates, private keys, configuration and both volumes. Check both volumes in isolation before switching. Keep the same master key. Replace any exposed signing secrets separately and require new logins. Update clients to use HTTPS and install the matching CA on each agent.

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

Needs the Go version in `go.mod`, a C compiler and the OpenSSL 3 development files (`libssl-dev` on Debian and Ubuntu, `brew install openssl@3` on macOS). Everything here runs in the root of the repository with encrypted SQLite and local HTTP on `127.0.0.1` only.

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

./scripts/blazelog-start.sh --install
```

On later starts use `./scripts/blazelog-start.sh --update` with the existing database and secrets.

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
