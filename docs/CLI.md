# Command line

| Program | What it does |
|---------|--------------|
| `blazelog` | Reads log files on this machine; manages users, projects and agents of a server |
| `blazelog-server` | The server, see [Server](#server) |
| `blazelog-agent` | Sends log files to the server, see [Agent](#agent) |

`make build` puts all three in `build/`. The source of `blazelog` is in `cmd/blazectl`, so older texts call it `blazectl`. The server image contains `blazelog` too.

`--help` after any command lists all its flags.

## Commands that need the database

`db`, `user`, `project` and `agent` work directly on the server's encrypted database file, so run them on the server's machine. A normal server start never creates a database file; initialize a new database explicitly first with `blazelog db init` or `blazelog-server init-db`.

- `BLAZELOG_DB_KEY` must be set, to the exact same value as for the server.
- `--db <path>` or `BLAZELOG_DB_PATH` names the file. Default: `/data/blazelog.db`, the path in the server image. A server started without Docker uses `./data/blazelog.db` unless its configuration says otherwise.

```bash
export BLAZELOG_DB_PATH=./data/blazelog.db
blazelog db init
blazelog user list
```

`db init` creates and initializes a new encrypted SQLite database into an empty location and refuses to overwrite an existing file or orphaned sidecar (`-wal`, `-shm`, `-journal`).

Offline maintenance commands (also available as `blazelog-server db ...` using `database.path` from `-c <config>`):

- `blazelog db convert --db <path> --backup-dir <dir>` — converts a stopped unencrypted SQLite database to encrypted SQLCipher 4 format offline using `BLAZELOG_DB_KEY` and an independent `BLAZELOG_BACKUP_KEY` for the verified cold backup (or `--unencrypted-backup` only when `--backup-dir` is on an independently encrypted volume). Never runs automatically on server startup; leaves an already-encrypted valid database or unknown file untouched.
- `blazelog db rotate-key --db <path> --backup-dir <dir>` — rotates the database encryption key offline from `BLAZELOG_OLD_DB_KEY` to `BLAZELOG_DB_KEY` using the same durable procedure.
- `blazelog db resume --db <path>` — explicitly resumes an interrupted `convert` or `rotate-key` operation after checking the files on disk independently of the operation record. Normal server and CLI opens refuse while an operation marker exists.
- `blazelog db abort --db <path>` — safely clears an operation interrupted before the atomic swap, after verifying the original database is intact. Never deletes `--backup-dir`.
- `blazelog db rollback --backup-dir <dir> --target-dir <clean-dir> (--db <path> | --accept-data-loss)` — restores the verified previous generation into a new, empty directory and verifies readability before switching. Requires `--db` with `BLAZELOG_DB_KEY` to confirm no new writes occurred, or explicit `--accept-data-loss`.
- `blazelog db verify --db <path>` — performs a read-only SQLCipher 4, integrity, schema, foreign key, and SSH credential verification without modifying the database.

Offline in-place conversion, key rotation, resume, abort, and rollback require POSIX atomic `rename` and directory `fsync` (Linux/macOS) and are refused on Windows; all CLI read/write commands (`db init`, `db verify`, `user`, `project`, `agent`, `ssh`) work on every supported platform.

## Users

```bash
blazelog user list
blazelog user create --username alice --email alice@example.com --role operator
blazelog user passwd --username alice
```

- `--username`: 3 to 32 characters, starts with a letter, then letters, digits, `_` or `-`
- `--role`: `admin`, `operator` or `viewer` (default)

Both commands ask for the password twice. It needs at least 12 characters, with an uppercase letter, a lowercase letter, a digit and a special character.

Changing a password ends existing web sessions, API access tokens and refresh tokens on the next request; no server restart is needed.

## Projects

```bash
blazelog project list
blazelog project create --name shop-a --description "Shop A"
blazelog project show --name shop-a
blazelog project update --name shop-a --new-name shop-b --description "Shop B"
```

`show`, `update`, `delete` and the member commands take `--id <project ID>` instead of `--name`.

### Members

```bash
blazelog project members --name shop-a
blazelog project add-member --name shop-a --username alice --role operator
blazelog project remove-member --name shop-a --username alice
```

`--user-id` can replace `--username`. `add-member` for an existing member changes the role. What a user may do depends on the role of the account; the role in the project is only stored and listed, and the web panel does not show it.

## Agents

An agent authenticates with its key and stores entries only in its projects. Projects are given by name or ID. Changes work at once, also for connected agents.

```bash
umask 077   # nobody else can read the key file
blazelog agent create --name shop1 --project shop-a --project shop-b > blazelog-key
blazelog agent list
blazelog agent set-projects --name shop1 --project shop-b
blazelog agent renew-key --name shop1 > blazelog-key
blazelog agent remove --name shop1
```

- The key is printed once, to standard output. Put it in the file that `agent.key_file` names. If it cannot be written, the command exits with 1: the agent is saved, get a new key with `renew-key`.
- `create --id <agent ID>` keeps the ID of an agent that already sends logs. In the other commands `--id` can replace `--name`.
- `set-projects` replaces the whole list.
- `remove` asks for confirmation unless `--force` is given. Entries that the agent stored stay.

## Deleting logs

The running server deletes the logs, so these commands use its API and an admin account.

```bash
blazelog logs erase --project shop-a --text "user@example.com" --server https://logs.example.com --admin-user admin
blazelog project delete --name shop-a --server https://logs.example.com --admin-user admin
```

`logs erase` deletes the entries of a project that contain the text in `message`, `raw`, `uri`, `fields` or `labels`; upper and lower case are the same. `project delete` deletes the project and all its entries. Both first show the number of entries and ask for confirmation.

| Flag | Meaning |
|------|---------|
| `--server` or `BLAZELOG_SERVER` | URL of the server; `http://` only for this machine |
| `--admin-user` or `BLAZELOG_USERNAME` | Admin account; the password is asked for, or read from `BLAZELOG_PASSWORD` |
| `--ca-file` | CA certificate, when the server's certificate is not from a public CA |
| `--force` | No confirmation |
| `--project-id` (`logs erase`), `--id` (`project delete`) | Project ID instead of the name |
| `--skip-logs` (`project delete`) | Deletes only the project's record, directly in the database file. Until their retention ends, its logs can then be erased only by text, with `logs erase --project-id` |

After `project delete` succeeds without `--skip-logs`, the server also skips entries for the deleted project in batches already accepted or waiting to be written. It stores entries for other projects in the same batch and acknowledges the batch. If removing the project record fails, the project continues to receive entries. Repeat the command to finish deletion.

`logs erase` only covers stored entries. For entries still held by an agent or the server, run `logs erase` again after a minute, or once an agent that was offline is connected again.

## Reading log files

These commands need no server.

### parse

```bash
blazelog parse auto /var/log/nginx/access.log
blazelog parse magento /var/www/magento/var/log/system.log --limit 10 -o json
```

`parse <format> <file>` reads one file and refuses more. Lines up to 16 MB are read, by `analyze` too, and as much of one multi-line entry: `parse` leaves out the rest, warns and sets the field `truncated`. An empty file is not a failure. `parse` refuses to write into the file it reads. Formats: `nginx`, `nginx-access`, `nginx-error`, `apache`, `apache-access`, `apache-error`, `magento`, `prestashop`, `shopware`, `wordpress`, `woocommerce`, `php`, or `auto` to detect it from the first line.

| Flag | Meaning |
|------|---------|
| `--limit`, `-n` | Stop after this many entries (default 0: no limit) |
| `--line-numbers=false` | No line numbers in the table |
| `--raw` | The lines as they are in the file instead of the table |

### tail

```bash
blazelog tail /var/log/nginx/access.log
blazelog tail '/var/log/nginx/*.log' --parser auto
```

Prints new lines until Ctrl+C.

| Flag | Meaning |
|------|---------|
| `--follow=false` | Print what the files contain and exit |
| `--parser`, `-p` | Parse the lines, with a format from the list above; without it they are printed as they are |
| `--show-file=false` | With several files: no file name before each line |
| `--alert-rules` | Check the lines against the rules of a file ([example](../configs/alerts.yaml)); needs `--parser` and a `--notify-*` flag |
| `--notify-email`, `--notify-slack`, `--notify-teams` | Where matches are sent; need `--alert-rules`, see `blazelog tail --help` |

Problems with a file are written to standard error. With `--follow=false` the command then exits with 1. One problem does not count when every argument names a file, without a wildcard: a directory that cannot be listed. The file in it is still read, and the command exits with 0.

### analyze

```bash
blazelog analyze '/var/log/nginx/*.log' --from 2026-01-01 --to 2026-01-31
blazelog analyze '/var/log/nginx/*.log' --export csv --export-to report.csv
```

Counts entries by level and type. An export that cannot be written exits with 1.

| Flag | Meaning |
|------|---------|
| `--from`, `--to` | Date (`YYYY-MM-DD`, the last day included) or RFC 3339 time |
| `--parser`, `-p` | Format (default `auto`) |
| `--export` | `json` or `csv`, to standard output or to the file in `--export-to` |
| `--limit`, `-n` | Entries per file (default 0: no limit) |
| `--workers` | Files read at the same time (default 0: chosen automatically) |

`analyze` writes its warnings to standard error. It exits with 1, after printing or exporting the report of the files it could read, when a path or pattern matches no file, a file cannot be read, its format or the `--parser` is unknown, or the run is interrupted. A file that is empty or holds only blank lines is not a failure.

`-o table|json|plain` sets the output of `parse`, `tail` and `analyze`; `version` takes `-o json`. Another value is refused. The other commands have no such flag.

## Certificates

```bash
blazelog ca init --output-dir ca
blazelog cert server --ca-dir ca --name server --out server --hosts logs.example.com,10.0.0.1
blazelog cert agent --ca-dir ca --name agent1 --out agent
```

`ca init` refuses a directory that already has a CA. `--force` overwrites it; certificates signed by the old one do not work with the new one. `--valid-days` sets the validity: 3650 days for the CA and 365 for certificates by default. `localhost` is always included in a server certificate. A certificate never lasts longer than its CA: the command warns when it shortens one and fails when the CA has expired. See [the mTLS guide](guides/mtls.md).

## Server

```bash
blazelog-server init-db -c server.yaml
blazelog-server -c server.yaml
blazelog-server health -c server.yaml
```

`init-db` explicitly initializes a new encrypted database at `database.path` using `BLAZELOG_DB_KEY` and refuses to overwrite an existing file. Normal startup opens only an existing encrypted database.

| Flag | Meaning |
|------|---------|
| `--config`, `-c` | Configuration file; without it the defaults apply |
| `--profile`, `-p` | Loads `configs/server-<profile>.yaml` instead; not together with `--config` |
| `--address`, `-a` | gRPC address for agents, overrides the configuration (default `:9443`) |
| `--verbose`, `-v` | More output |

`health` prints `healthy` and exits with 0 when the server on this machine is ready, otherwise with 1. `--url` checks another address. Settings and environment variables: [CONFIGURATION.md](CONFIGURATION.md).

## Agent

```bash
blazelog-agent -c agent.yaml
```

| Flag | Meaning |
|------|---------|
| `--config`, `-c` | Configuration file (default `agent.yaml`) |
| `--server`, `-s` | Server address, overrides the configuration |
| `--verbose`, `-v` | More output |

All three programs have the command `version`.
