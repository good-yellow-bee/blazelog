# Performance Tuning

The defaults are meant to be kept. There are no measured figures for speed or hardware needs yet, so this page names none.

## Batches

- **Agent:** leave `agent.batch_size` at 100, the default and maximum. Smaller batches only mean more messages.
- **Server:** `clickhouse.batch_size` is the number of waiting entries that starts an insert, `clickhouse.flush_interval` the longest wait. ClickHouse prefers few large inserts, so the shipped configs use 10000, the maximum. Agents wait 2 minutes for an answer: keep `flush_interval` under 1 minute.
- **Server memory:** up to `clickhouse.max_buffer_size` entries wait in memory. Allow at least 15000 for each agent.

All settings and defaults: [Configuration Reference](CONFIGURATION.md).

## Disk Buffer

Every entry goes to the agent's disk buffer first and leaves it when the server has stored it, so the agent's memory use does not grow while the server is away.

Choose `reliability.buffer_max_size` (default 100MB) for the longest outage you want to bridge. An entry takes more room than its log line, because message, raw text and fields are kept. The size counts for each project of the agent. Plan three times as much free disk for each, at least 50 MB, because the file is rewritten now and then. How the buffer behaves on a full btrfs or ZFS volume is untested.

A full buffer drops nothing, see [Agent Buffer Full](TROUBLESHOOTING.md#agent-buffer-full).

## Searches

- A shorter time range helps most. Then filter by project, level, type or source.
- One search may use 400 MB of memory in ClickHouse. Above that it stops and asks for a shorter time range.
- Do not put a second server in front of the same table, see [One server per table](DEPLOYMENT.md#one-server-per-table).

## What to Watch

From the [metrics](DEPLOYMENT.md#monitoring):

| Metric | Meaning |
|--------|---------|
| `blazelog_buffer_pending_entries` | Entries waiting for ClickHouse. Near `clickhouse.max_buffer_size` agents are asked to wait |
| `blazelog_buffer_flush_errors_total` | Failed inserts; the entries go back to the agents |
| `blazelog_http_request_duration_seconds` | How long the web UI and API take to answer |

## Measuring

`scripts/load-test.sh --go-only` runs the Go benchmarks of the API and the agent connection on your machine. They need no server and no ClickHouse, so they say nothing about a whole installation.
