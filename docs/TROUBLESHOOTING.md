# Troubleshooting Guide

Commands run in `deployments/docker`, unless noted. Problems of the first installation are in [First Run](guides/first-run.md#if-something-goes-wrong).

- [Where to look first](#where-to-look-first)
- [`setup.sh` stops](#setupsh-stops)
- [The server does not start](#the-server-does-not-start)
- [Agents](#agents)
- [Entries are missing or wrong](#entries-are-missing-or-wrong)
- [Web UI and API](#web-ui-and-api)
- [Getting help](#getting-help)

---

## Where to look first

```sh
docker compose --profile agent ps
docker compose --profile agent logs --tail 100 server agent
curl --cacert certs/ca/ca.crt https://localhost:8080/health/ready
```

The last command names the part that does not work, such as `clickhouse`. With a certificate of a public CA, leave out `--cacert` and use the server's name.

Without Docker: `journalctl -u blazelog-server` and `journalctl -u blazelog-agent`.

---

## `setup.sh` stops

| Message | What to do |
|---------|------------|
| `Expected existing ClickHouse tables` or `Expected an existing database`, and the server **has run** before | The project name or the volumes are not the ones of your installation. Check `COMPOSE_PROJECT_NAME` and `docker volume ls`; do not start the server |
| The same, on a new machine where the server **has never run** | Setup finished but nothing was started: run `docker compose up -d --wait`. If setup itself stopped half way and there is no database yet, remove `certs/` and run `./setup.sh --install` again |
| `This shell has another BLAZELOG_DB_KEY than .env` | Run the `unset` command from the message, or open a new shell |

---

## The server does not start

The last line of its log says why.

| Message | What to do |
|---------|------------|
| `check secrets:` and a list | Correct each named variable, see [Secrets](DEPLOYMENT.md#secrets) |
| `server.tls.enabled must be true unless ...`, `server.http_tls.enabled must be true unless ...` | Set up [certificates](DEPLOYMENT.md#certificates), or see [Trial without encryption](DEPLOYMENT.md#trial-without-encryption) |
| `parse config` | The YAML is not valid; the message has the line |
| `validate config` | A setting is missing or wrong; the message names it |
| `unencrypted SQLite database detected` | The server opens encrypted databases only and left the file unchanged. [Convert it once](DEPLOYMENT.md#upgrading-a-plain-database) |
| `database maintenance operation is in progress` | A conversion or key change was interrupted, see [Interrupted operation](DEPLOYMENT.md#interrupted-operation) |
| `ping clickhouse` | ClickHouse does not run, or address, user or password are wrong |
| `address already in use`, or `port is already allocated` from Docker | Another program uses the port. Change it in [`.env`](DEPLOYMENT.md#settings-and-data) or, without Docker, in `server.yaml` |
| `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD environment variable is required` | Set it for the first start |

`CONFIG WARNING` at start names keys in the file that have no effect, for example a misspelled one.

---

## Agents

While an agent can't deliver, its entries wait in its disk buffer and are sent later.

### Agent Can't Connect to Server

**Message:** `cannot connect to ..., trying again:` and the reason.

| Reason | What to do |
|--------|------------|
| `connection refused`, `i/o timeout` | Check `server.address` in agent.yaml (host and port 9443), the firewall, and that the server runs. From the agent's machine: `nc -vz logs.example.com 9443` |
| `no such host` | The name in `server.address` is not known on this machine |
| `certificate signed by unknown authority` | `ca_file` is not the CA that signed the server's certificate. Copy `ca.crt` from the server again |
| `certificate is valid for ..., not ...` | The server's certificate lacks the name the agent uses. [Make a new one](DEPLOYMENT.md#certificates) with that name |
| `certificate has expired` | [Renew it](DEPLOYMENT.md#certificates) |
| `certificate required`, `bad certificate` | The server wants a certificate from your CA: set `cert_file` and `key_file` under `server.tls` |
| Anything about a key | See the next section |

### Agent Key Refused

**Messages:** `unknown agent key` in both logs; `the agent has no key` or `read agent key` in the agent's; `the agent sent no key` in the server's, from an agent of an older version.

1. Check that `agent.key_file` in agent.yaml names the file with the key and that the agent's user can read it (user 1000 in Docker). Without `key_file` the agent takes the variable `BLAZELOG_AGENT_KEY`.
2. Check that the agent is still registered:

   ```sh
   docker compose exec server /blazelog agent list
   ```

3. If it is, make a new key. A key is shown only once and can't be looked up:

   ```sh
   docker compose exec -T server /blazelog agent renew-key --name shop1
   ```

4. If it was removed, register it again with its old ID, so that entries sent again are recognized. The web UI shows the ID in the details of an entry the agent sent, as **Agent ID**:

   ```sh
   docker compose exec -T server /blazelog agent create --id <old ID> --name shop1 --project my-shop
   ```

Put the key into the key file. The agent reads it at the next attempt, without a restart. With `BLAZELOG_AGENT_KEY`, restart the agent.

### Entries of a Project Are Not Stored

**Messages:** `is not one of the projects of agent`, `has no project` or `project_id is required for each source` in both logs.

The agent's other projects go on.

- `project_id` in agent.yaml must be the project's ID, not its name. `agent list` shows both. Restart the agent after correcting it.
- If the project is right but not one of the agent's, give the agent **all** its projects. No restart needed:

  ```sh
  docker compose exec server /blazelog agent set-projects --name shop1 --project shop-a --project shop-b
  ```

**Message:** `one agent can serve 90` when the agent starts. Split the sources between two agents, each with its own key and `buffer_dir`.

### The Server Can't Store Now

**Message:** `the server does not store entries of ... now` in the agent's log, with the server's reason.

ClickHouse is away or does not keep up. The server's log says more (`log buffer flush error`). With the reason `log storage is off`, set `clickhouse.enabled: true` in the server's config and restart it. The agent tries again by itself.

### Agent Buffer Full

**Message:** `disk buffer of ... is full (... entries), reading waits for room` in the agent's log, `disk buffer was full ... times, reading waited` in the server's.

Nothing is dropped: the agent stops reading its files and goes on from the same place when there is room. Entries are lost only if a log file is deleted or compressed meanwhile, so keep at least one rotated file uncompressed.

Find out why the server did not take the entries, see above. If the buffer is too small for the outages you expect, raise [`reliability.buffer_max_size`](PERFORMANCE.md#disk-buffer).

### Entries Refused for Good

**Message:** `the server refused ... entries for good`

The batch was larger than the server takes, which points to a server and an agent of different versions. Update both. These entries are not sent again.

### Buffer Directory in Use

**Message:** `lock buffer directory ..., is another agent using it?` when the agent starts. The end of the message says why:

- `resource temporarily unavailable`: another agent uses it. Each agent needs its own `reliability.buffer_dir`. If only one should run, the other is still stopping or was started by hand.
- `permission denied`: the folder or `buffer.lock` in it belongs to another user.

### Damaged Records in the Buffer

**Message:** `skipped ... damaged records` or `skipped a damaged record`

The machine lost power or the disk failed while the agent wrote. The damaged entries are left out. If the crash came before their read position was saved, the agent reads them from the log file again.

---

## Entries are missing or wrong

### Missing Entries

1. Is the **time range** in the web UI long enough? Is the project the right one?
2. Look at the agent's log. It names each file it waits for or can't read:

   | Message | What to do |
   |---------|------------|
   | `no such file yet, waiting for it` | Correct `path`, or wait until the program writes the file. In Docker the path is the one inside the container |
   | `permission denied` | Let the agent's user read the file. With systemd on Debian and Ubuntu for example `sudo usermod -aG adm blazelog`, then restart the agent |
   | `the file read before is gone` | The file was rotated away while the agent was off |

3. Lines from **before the agent's first start** are not read, unless the source has `start_at: "beginning"`.
4. Error logs of nginx, Apache and some shops hold local time without a zone. With a wrong `timezone` their entries appear hours off, see [Time Zones](CONFIGURATION.md#time-zones).
5. Entries older than the [retention](CONFIGURATION.md#log-retention) are deleted.

How rotated, compressed and copied files are read: [How Files Are Read](CONFIGURATION.md#how-files-are-read).

### Level Is Unknown

**Message:** `entries not understood (kept with level unknown)` in the agent's log.

The text does not fit the `type` of the source. Nothing is lost: message and raw text are kept. Check the [type](CONFIGURATION.md#source-types), and describe a format of your own as a [custom parser](guides/log-formats/custom.md).

### Text Is Replaced or Cut

- `[email]`, `[ip]`, `[name]` and the like: [masking](SECURITY.md#masking). It can't be undone.
- `[cut by blazelog: ... bytes left out]`: the text was longer than 64 KiB.
- `�`: the log is not in UTF-8.

### Entries Stored Twice

- Two servers write to the same table, see [One server per table](DEPLOYMENT.md#one-server-per-table).
- `cannot see running inserts` in the server's log: give its ClickHouse user the right named there.
- The agent was registered again without its old ID, see [Agent Key Refused](#agent-key-refused).
- Two agents read the same file.

---

## Web UI and API

### Can't Sign In

| What you see | What to do |
|--------------|------------|
| `Invalid credentials` | Set a new password: `docker compose exec server /blazelog user passwd --username admin` |
| `Account temporarily locked` | Wait for `auth.lockout_duration` (30 minutes by default, 15 in the shipped configs) or restart the server, see [Accounts](SECURITY.md#accounts) |
| `The form has expired` | Reload the page. If it stays, open the page over `https://` and allow cookies |
| 404 on every page | The web UI is off: `BLAZELOG_WEB_UI_ENABLED=false` |

### Signed Out

A web session ends after 24 hours (30 days with "Remember me"), when the server restarts and when the user's password changes. An API client gets 401 when its access token has expired and needs a [new one](api/API_GUIDE.md).

### No Entries for a User

An account sees the logs of its projects. An admin adds it to them under Settings, Projects, see [Roles](SECURITY.md#roles).

### Searches Fail or Are Slow

- **`query needs too much memory, choose a shorter time range`:** shorten the range, or filter by project, level or source.
- **`Log storage cannot be reached`:** ClickHouse is away, see [Where to look first](#where-to-look-first).

### Live Stream Through a Proxy

If a client gets nothing from `/api/v1/logs/stream`, the proxy probably collects the answer before passing it on. Turn that off for this path. nginx does so by itself.

---

## Getting help

Search the [issues](https://github.com/good-yellow-bee/blazelog/issues) or open one with:

- the versions: `docker compose exec server /blazelog-server version`, `docker compose exec agent blazelog-agent version`
- the messages from both logs
- your configuration, without secrets, names and addresses
- the steps that lead to the problem
