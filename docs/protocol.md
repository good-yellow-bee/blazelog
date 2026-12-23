# BlazeLog gRPC Protocol Specification

Agents talk to the server over gRPC: they register, send log entries over streams with acknowledgements, and report their state in heartbeats. The definitions are in [`proto/blazelog/v1/`](../proto/blazelog/v1/).

## Connection Flow

```
Agent                                    Server
  |                                        |
  |-------- Register(AgentInfo) --------->|
  |<------- RegisterResponse -------------|
  |                                        |
  |======== StreamLogs (bidir) ===========>|
  |  LogBatch (seq=1) ------------------>  |
  |  LogBatch (seq=2) ------------------>  |
  |  <----------- StreamResponse (ack=1)   |  stored
  |  LogBatch (seq=3) ------------------>  |
  |  <----------- StreamResponse (ack=2)   |  stored
  |  ...                                   |
  |                                        |
  |-------- Heartbeat ------------------>  |
  |<------- HeartbeatResponse ------------|
  |                                        |
```

## Service Definition

```protobuf
service LogService {
  rpc Register(RegisterRequest) returns (RegisterResponse);
  rpc StreamLogs(stream LogBatch) returns (stream StreamResponse);
  rpc Heartbeat(HeartbeatRequest) returns (HeartbeatResponse);
}
```

## Message Types

### LogEntry

Core log data structure:

| Field | Type | Description |
|-------|------|-------------|
| timestamp | Timestamp | When event occurred |
| level | LogLevel | See [LogLevel](#loglevel) |
| message | string | Log message content |
| source | string | Log source identifier |
| type | LogType | See [LogType](#logtype) |
| raw | string | Original unparsed line |
| fields | Struct | Structured data (status code, request path, etc.) |
| labels | map | Key-value metadata |
| file_path | string | Source file path |
| line_number | int64 | Line number in source |
| id | string | UUID made by the agent, the same each time the entry is sent |

The server cuts `message` at 64 KiB, `raw` at 128 KiB, `source` at 512 bytes and `file_path` at 1024 bytes.

### LogBatch

Entries sent together:

| Field | Type | Description |
|-------|------|-------------|
| entries | repeated LogEntry | Array of log entries |
| agent_id | string | ID of the sender; the server uses the one that belongs to the key |
| sequence | uint64 | Number of the batch in this stream, for the acknowledgement |
| project_id | string | Project of all entries, see [Projects](#projects) |

A batch has at most 100 entries, and a message at most 4 MiB.

### StreamResponse

The server sends one response per batch, in the order the batches came:

| Field | Type | Description |
|-------|------|-------------|
| acked_sequence | uint64 | The batch this is about |
| error | string | Empty: the entries are stored. Else why they are not. Without ClickHouse (`clickhouse.enabled: false`) the server stores nothing and acknowledges every batch at once |
| retry | bool | With an error: true if the agent should send the batch again later, false if it was refused for good |
| command | ServerCommand | Not used, see [Server Commands](#server-commands) |

### AgentInfo

Agent metadata for registration:

| Field | Type | Description |
|-------|------|-------------|
| agent_id | string | The `id` in the agent's settings, or a generated one |
| name | string | Human-readable name |
| hostname | string | Agent hostname |
| version | string | Agent version |
| os | string | Operating system |
| arch | string | CPU architecture |
| labels | map | Grouping/filtering metadata |
| sources | repeated LogSource | Configured log sources: `name`, `path`, `type`, `follow`, `project_id` |
| project_id | string | Project of the sources that name none |

The server refuses a `hostname` over 255 bytes, a `name` over 128 and a `version` over 64.

### RegisterResponse

| Field | Type | Description |
|-------|------|-------------|
| success | bool | False: the agent tries again later |
| error_message | string | Why the registration failed |
| agent_id | string | ID of the agent the key belongs to |
| config | StreamConfig | See below |
| refused_sources | repeated string | Sources whose entries the server will not store, each with the reason |

### StreamConfig

Sent by the server at registration:

| Field | Type | Value | Description |
|-------|------|-------|-------------|
| max_batch_size | int32 | 100 | Most entries per batch; the server refuses larger ones for good |
| flush_interval_ms | int32 | 1000 | Not used by the agent, which has its own `flush_interval` |
| compression_enabled | bool | false | Not used by the agent |

### AgentStatus

Runtime status in heartbeats:

| Field | Type | Description |
|-------|------|-------------|
| entries_processed | uint64 | Entries read since the agent's start |
| buffer_size | uint64 | Entries in the disk buffer |
| active_sources | int32 | Configured sources |
| errors | repeated string | Problems since the agent's start, such as a full buffer, refused entries or lines not understood; the server logs them |
| memory_bytes | uint64 | Memory in use |
| cpu_percent | float | Not filled in |

## Streaming Protocol

- An agent opens one stream for each project, at most 90 at a time.
- The server answers each batch once its entries are in ClickHouse, or cannot be stored.
- The agent goes on sending while it waits for answers. The server stops reading a stream with 1000 unanswered batches.
- The server ends a stream without batches after 5 minutes. The agent opens a new one when it has entries.

### Sequence Numbers

- Count up within a stream
- Used for acknowledgement only

### Entry IDs

- The agent makes the ID from its own ID, the source, the file's identity and the position in the file, so an entry read or sent again has the same ID
- The server stores the entry under an ID made from the registered agent, the project and this one, and only if the project has no entry with that ID yet. So the IDs of different agents and projects never meet
- Entries without an ID, from older agents, get one from the server. Such agents do not resend, so the server acknowledges their batches at once and keeps them in memory until they are stored
- Changing an agent's `id` changes the IDs of entries it reads from then on; entries in its disk buffer keep theirs
- Entries waiting in the disk buffer go to the project their source has at the agent's next start

## Heartbeat Protocol

The agent sends its [AgentStatus](#agentstatus) every 15 seconds (`heartbeat_interval`) and waits up to 5 seconds for the answer. After 3 failed heartbeats in a row it connects again.

## Server Commands

`HeartbeatResponse` and `StreamResponse` have a field for a command. It is reserved: the server sends none, and an agent that gets one only logs it.

## Error Handling

### Connection Loss

1. Agent detects disconnection
2. Goes on reading into its disk buffer; when that is full, reading waits
3. Connects again, after 1 second at first and up to 30 seconds later (`reconnect_initial`, `reconnect_max`)
4. Sends again everything that was not acknowledged

An agent whose batches get no response for 2 minutes reconnects too.

### ClickHouse Unavailable

The server answers with `retry`, and the agent keeps the entries on its disk. It tries again
with one batch after 1 to 10 seconds until the server stores entries again.

## Enums

### LogLevel

| Value | Number | Description |
|-------|--------|-------------|
| LOG_LEVEL_UNSPECIFIED | 0 | Not known, stored as `unknown` |
| LOG_LEVEL_DEBUG | 1 | Debug messages |
| LOG_LEVEL_INFO | 2 | Informational |
| LOG_LEVEL_WARNING | 3 | Warnings |
| LOG_LEVEL_ERROR | 4 | Errors |
| LOG_LEVEL_FATAL | 5 | Fatal/critical |

### LogType

| Value | Number | Description |
|-------|--------|-------------|
| LOG_TYPE_UNSPECIFIED | 0 | Other formats, also your own; stored as `unknown` |
| LOG_TYPE_NGINX | 1 | Nginx logs |
| LOG_TYPE_APACHE | 2 | Apache logs |
| LOG_TYPE_MAGENTO | 3 | Magento logs |
| LOG_TYPE_PRESTASHOP | 4 | PrestaShop logs |
| LOG_TYPE_WORDPRESS | 5 | WordPress logs |
| LOG_TYPE_SHOPWARE | 6 | Shopware logs |
| LOG_TYPE_PHP | 7 | PHP error log, PHP-FPM output |
| LOG_TYPE_WOOCOMMERCE | 8 | WooCommerce logs |

## Security

- Every call carries the agent's key as metadata: `authorization: Bearer <key>`. Without a valid key it ends with `UNAUTHENTICATED`.
- The key travels over TLS, unless TLS is turned off for a local trial. Client certificates (mTLS) can be required in addition.
- The key decides which agent is speaking; `agent_id` in a message does not.
- Key and projects are checked for every batch, so a change works on an open stream too.

### Projects

`LogSource.project_id` and `LogBatch.project_id` name the project. Empty means the agent's only project. The server never stores a batch in a project the agent does not have:

| When | Answer |
|------|--------|
| `Register` | Success; `refused_sources` names each source whose project is refused, and why |
| `StreamLogs` | `StreamResponse` with `error` and `retry = true`: the agent keeps the batch and sends it again later |
| Key unknown or agent removed, any call | `UNAUTHENTICATED`; the agent keeps its entries and connects again |

## Proto Files

Source proto files are located in `proto/blazelog/v1/`:

- `common.proto` - Levels, log types, severities
- `log.proto` - LogEntry, LogBatch
- `agent.proto` - Agent registration, heartbeat
- `alert.proto` - Alert message, not used by any call
- `service.proto` - LogService definition

Generated Go code is in `internal/proto/blazelog/v1/`.

## Code Generation

```bash
make proto         # check the proto files and generate Go code
make proto-clean   # delete the generated code
```
