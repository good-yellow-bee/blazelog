# First Run

From an empty folder to a log line in BlazeLog, encrypted all the way. Most of the time goes into the first build.

You need Linux or macOS with Docker (Compose 2.20 or newer), `git`, `curl`, `jq` and `openssl`, and the free ports 8080 (API and web UI), 9443 (agents) and 9090 (metrics).

CI runs the commands of steps 1 to 5 exactly as written here.

## 1. Get the code

```bash
git clone https://github.com/good-yellow-bee/blazelog.git
cd blazelog/deployments/docker
```

## 2. Make secrets and certificates

```bash
./setup.sh
```

To open BlazeLog from other machines, add the names or addresses they will use: `./setup.sh logs.example.com 203.0.113.5`.

The script builds the server image, initializes the encrypted database in the data volume on a first install, and writes:

| Path | Content |
|------|---------|
| `.env` | Random secrets, including `BLAZELOG_DB_KEY` for the database and the first password of the user `admin` |
| `certs/ca/` | Your own certificate authority (CA). Keep `ca.key` private |
| `certs/server/` | Certificates of the server |
| `certs/agent/` | Certificate of the agent on this machine |
| `logs/` | The folder the agent on this machine reads |

Keep a safe copy of `.env` and `certs/`: with another `certs/ca/ca.key` you would have to give every agent a new certificate.

## 3. Start

```bash
docker compose up -d --build --wait
```

This starts the server and its ClickHouse database, which can't be reached from outside.

## 4. Add the agent on this machine

```bash
./setup.sh --agent-key agent my-shop
docker compose --profile agent up -d --build --wait
```

The first command creates the project `my-shop` and an agent named `agent`, and writes the agent's key to `certs/agent/blazelog-key`. An agent authenticates with its key and can store logs only in its projects. The second command starts it.

## 5. See the first log line

```bash
./check-install.sh
```

The script adds a line to `logs/access.log`, signs in to the API over HTTPS and waits until the line comes back:

```text
OK: the log line "GET /install-check-3f1c9a7be204" came back from https://localhost:8080
```

## 6. Open the web UI

Open <https://localhost:8080>. The browser warns about the certificate, because it does not know your CA. Import `certs/ca/ca.crt` into the browser or the system to stop the warning, or [use a certificate of a public CA](../DEPLOYMENT.md#certificates).

Sign in as `admin` with the password that this prints:

```sh
grep BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD .env
```

The line is on the **Logs** page. Change the password now:

```sh
docker compose exec server /blazelog user passwd --username admin
```

`check-install.sh` signs in with the password from `.env`, so it stops working after that. Remove the `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` line from `.env`, it is no longer needed.

## 7. Collect real logs

- Logs on this machine: set `BLAZELOG_LOG_DIR=/var/log/nginx` in `.env`, list the files in `config/agent.yaml` and run the last command of step 4 again.
- Logs on other machines: [add an agent](../DEPLOYMENT.md#agents-on-other-machines).
- Magento: name `var/log/cron.log` too, or `var/log/*.log`; errors of cron jobs stand only there ([Magento](log-formats/magento.md)).

An agent reads what is written after its first start, not the older lines, unless the source has [`start_at: "beginning"`](../CONFIGURATION.md#how-files-are-read). Personal data is [masked](../SECURITY.md#masking) before it is stored. Each file must be readable by the agent, which runs as user 1000 in Docker; a missing file is waited for.

## If something goes wrong

```sh
docker compose --profile agent ps
docker compose --profile agent logs server agent
```

| Message | What to do |
|---------|------------|
| `run ./setup.sh first` | For an existing installation recover the matching secrets from your vault. Only use step 2 for a new installation |
| `check secrets: BLAZELOG_... is too short` or `is a sample value` | Replace the value in `.env`, see [Secrets](../DEPLOYMENT.md#secrets) |
| `the agent has no key` or `read agent key` from the agent | Run the first command of step 4 |
| `unknown agent key` from the agent | Its key was renewed or the agent removed, see [Agents](../DEPLOYMENT.md#agents) |
| `port is already allocated` | Set another port in `.env`: `BLAZELOG_HTTP_PORT`, `BLAZELOG_GRPC_PORT` or `BLAZELOG_METRICS_PORT`, see [Settings](../DEPLOYMENT.md#settings-and-data) |
| `file does not exist` from the agent | Create the log file or fix its path in `config/agent.yaml` |
| `x509: certificate is valid for ..., not ...` | [Renew the certificates](../DEPLOYMENT.md#certificates) with the right name before restarting |

To start over and delete all data: `docker compose --profile agent down -v`, then delete `.env` and `certs/`.
