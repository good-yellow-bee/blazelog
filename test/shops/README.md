# Trials on real shops

A real shop writes errors, an install of BlazeLog made with the steps of
[First Run](../../docs/guides/first-run.md) reads them, and per case and log file the driver compares:

- **caused**: what its trigger in the shop was asked for and noted, outside the logs
- **written**: the entries with these IDs in the shop's own files, rotated ones included
- **read**: the entries `GET /api/v1/logs` returns for them, from all pages

Lost, doubled and damaged count as in the [test bench](../bench/README.md), which has the many small
cases with a log writer. Here an entry is damaged when any of this differs from the log: message,
trace, context, level, type, time, and file and line where the source has `place` in `platform.yaml`.
Of an access log only message, level, type and time are compared. Masking is on: a placeholder is right
where personal data stood, and damage where a class name, a path or a number did.

At the end an audit waits longer than the agent needs to send something again, judges all cases once
more and compares the number of all entries in each log with the number of stored ones ("all entries"),
so that late copies and torn pieces without an ID are found too (one of each in the same log would cancel out). T4-line and T11 run after it: they
tear entries or start a new agent.

## Run

Needs Docker, Go and about 4 GB of memory (Magento: 8 GB). Not part of CI: a run takes up to 30
minutes, T16 as long as it is told to.

```bash
go run ./test/shops woocommerce 7.2                       # all cases
go run ./test/shops magento 3.6.0                         # Mage-OS, also: 2.4.6-p15 (builds its image)
go run ./test/shops -only 'T1|T5' woocommerce 6.4         # some cases
go run ./test/shops -keep -only T2 woocommerce 7.2        # leaves everything running
go run ./test/shops web/nginx main                        # nginx with PHP-FPM, also: combined
go run ./test/shops web/apache 2.4.72                     # Apache with mod_php, also: 2.4.57
```

The `web` servers never pull an image: `docker pull` the ones named under `versions` in
`web/*/platform.yaml` first.

The report, the copied log files and the logs of agent, server and shop are in
`build/shops/<time>-<platform>-<version>/`. Every port is on 127.0.0.1 (`-port`), the networks have
fixed addresses (`-subnet`), and all names begin with `-prefix`. The exit code is 1 when anything was
lost, doubled or damaged, when a caused error never reached the log, or when a case did not do what
it is there for.

Read more often than written, together with "not logged", means that the shop itself removed a file
after the agent had read it.

## Cases

| Case | Situation |
|---|---|
| T10 | log files missing when the agent starts |
| T1 | all kinds of errors, with previous exceptions, blank lines, personal data |
| T2 | one error, then silence |
| T3 | 20 errors at the same time |
| T4, T4-line | an entry written in two parts, by the driver |
| T12 | Polish letters in text, path and product name; ISO 8859-2 |
| T14-spring, T14-autumn | a shop in Europe/Warsaw while the clock changes |
| T15 | debug, info and access lines and lines of no known format in between |
| T17 | errors from a PHP-FPM that writes to stderr, as in Docker ([nginx](web/nginx/platform.yaml) only) |
| T5 | rotation by rename |
| T6, T6-grow | rotation by copy and truncate |
| T7 | midnight, and the 5 MB limit of a log |
| T8-stop, T8-kill | agent stopped or killed |
| T9, T9-server, T9-agent | 5 minutes without network, with a restart of the server or the agent |
| T11 | a log of 2 GB before the first start of the agent, a message of 1 MB, a trace of 5,000 lines |

T13, the versions, is a run for each version.

## Long run (T16)

For `-duration` (24 h) the shop writes errors at random moments and of random kinds, one every `-gap`
(30 s) on average, and once each, in random order: the logs are rotated, the agent is stopped for a
while, the agent loses its network. `-seed` repeats the errors and moments. T16 runs only with
`-only T16`, on a fresh shop, for at most 144 h. Up to 1% of the errors (at least 3) may not reach the shop or get no
answer without failing the run. It fails when the agent, the server or ClickHouse restarts by itself or
runs out of memory.

The run exports the checked out commit into its work folder and builds agent and server from that copy,
so what changes in the worktree afterwards does not reach it. The report names the commit; uncommitted
changes are not in the run (the driver itself is the binary you built).

Start it detached, so that it outlives the terminal; on a Mac the driver keeps the machine from idle
sleep while it runs:

```bash
go build -o build/shops-driver ./test/shops && mkdir -p build/shops
screen -dmS t16-woo sh -c 'exec ./build/shops-driver -only T16 woocommerce 7.2 > build/shops/t16-woo.log 2>&1'
./build/shops-driver -status     # state, seed, errors so far, last comparison, memory, PID
kill -TERM <pid from -status>    # stops it, reports it as interrupted and removes the shop
```

Two runs side by side need their own `-prefix`, `-subnet` and `-port`. Do not rebuild the driver or
change the checkout while one runs.

The work folder has `state.json`, `progress.log`, `memory.csv` (agent and server, every 10 s to 1 minute)
and at the end `report.md`. Every `duration/24` (5 minutes to 1 hour) the errors so far are compared,
except the last 3 minutes and what an unsettled event touched; what is lost there is final only in the
report.

A run is **interrupted**, neither passed nor lost, when the driver did not run for over a minute (sleep,
`kill -STOP`), Docker stopped answering, the shop's container stopped or restarted, or the driver was
signalled. After a restart of the Mac or `kill -9` there is no report; `-status` says interrupted and
shows the last comparison. Exit code: 0 passed, 1 failed, 3 interrupted.

## Add a platform

Make a folder with:

- `platform.yaml`: versions, sources, kinds of errors with the level each log must show, `trigger`
  paths/CLI command, `cases` mapping (extra kinds, secondary output, daily log and optional size
  limit), and optional `skip` reasons for cases that do not apply (shown as `n/a` in the report). The
  [one of WooCommerce](woocommerce/platform.yaml) explains the keys, the
  [one of nginx](web/nginx/platform.yaml) `levels`, `wrapped` and `trigger.outage`.
  `masked` has patterns for long random values that the platform writes and masking takes for
  tokens; the one group is the text before the value ([Magento](magento/platform.yaml)).
  A source whose entries have no time sets `untimed`; `cases.stderr_output` names the output of T17.
- `compose.yml`: a service `shop` on `127.0.0.1:${SHOP_PORT}` in the network `${SHOP_SUBNET}`, with
  memory limits, its logs in volumes, and a service `cli` with the profile `cli`. All variables come
  from the driver and from `versions`.
- `install.sh`: runs once in `cli` and installs the shop and the trigger.
- a trigger that fails in the ways the platform's own code does for `/index.php/<id>?blz=<kind>&to=<output>`,
  and appends `{"id","time","class","file","line"}` to `/state/caused.jsonl` first. The ID is in the
  path since masking hides the values of a query.

`/state/clock` holds the seconds by which the shop's clock is moved (T7, T14); `clock.c` does that for
the web server and PHP in it, not for commands started with `docker compose exec`.

Only invented data and throwaway shops: this repository is public.
