# Performance Tuning

This guide covers performance optimization for BlazeLog deployments.

---

## Quick Reference

| Component | Key Setting | Default | High Volume |
|-----------|-------------|---------|-------------|
| Agent batch size | `agent.batch_size` | 100 (also the maximum) | 100 |
| Agent disk buffer | `reliability.buffer_max_size` | 100MB | what an outage may need |
| gRPC workers | - | NumCPU | NumCPU * 2 |
| ClickHouse batch | `clickhouse.batch_size` | 1000 rows | 10000 rows (the maximum) |
| SSH connections/host | `ssh.pool.max_per_host` | 5 | 10 |

---

## Agent Tuning

### Batch Settings

```yaml
# agent.yaml
agent:
  # Entries per message to the server: 1 to 100
  batch_size: 100

  # Longest time an entry waits before it is written to the disk buffer and sent
  flush_interval: 1s
```

Leave `batch_size` at 100. The server takes no larger batches, and the agent reduces a
larger value with a warning. Batches are also kept under 3 MB, whatever their number of
entries. The agent does not wait for one batch to be stored before it sends the next: up to
15,000 entries or 16 MB are on their way at a time.

### Disk Buffer

Every entry is written to the agent's disk buffer first, and leaves it when the server has
stored it in ClickHouse. Memory use does not grow while the server is away.

```yaml
reliability:
  buffer_dir: "/var/lib/blazelog/buffer"
  buffer_max_size: "100MB"
```

**Size.** Count 2 to 3.5 times the size of the log lines, the most for short access log
lines. A log growing by 1 MB per minute fills 100 MB in about half an hour. Plan three
times `buffer_max_size` of free disk for each project of the agent, at least 50 MB: sent entries stay in the file until it is rewritten. **When the buffer is full, nothing is dropped:** the agent
stops reading and goes on when there is room. The log files themselves then hold the rest,
so entries are lost only if a file is deleted or compressed by rotation before the agent
gets to it. See [Agent Buffer Full](TROUBLESHOOTING.md#agent-buffer-full).

---

## Server Tuning

### gRPC Server

```yaml
# server.yaml
server:
  grpc_address: ":9443"

  # gRPC keepalive (optional)
  grpc:
    max_connection_idle: "5m"
    max_connection_age: "30m"
    keepalive_time: "30s"
    keepalive_timeout: "10s"
```

### HTTP Server

```yaml
server:
  http_address: ":8080"

  # HTTP timeouts (optional)
  http:
    read_timeout: "30s"
    write_timeout: "30s"
    idle_timeout: "120s"
```

### Concurrent Connections

BlazeLog handles multiple agent connections efficiently. For very high agent counts:

- Ensure sufficient file descriptors (`ulimit -n 65535`)
- Do not put several servers in front of one logs table, see [One Server per Table](DEPLOYMENT.md#one-server-per-table)

---

## Storage Tuning

### ClickHouse Optimization

#### Batch Insert Size

The server batches inserts to ClickHouse:
- Default: 1000 rows or 5 seconds, whichever comes first (`clickhouse.batch_size`, `clickhouse.flush_interval`)
- For high volume: 10000 rows, the maximum; a larger value is reduced with a warning
- Agents get their answer after the insert, so a longer `flush_interval` keeps entries on their disk longer. Keep it under 1 minute: an agent without an answer for 2 minutes reconnects and sends again

#### Partitioning

Default partitioning is monthly (`toYYYYMM(timestamp)`):

```sql
PARTITION BY toYYYYMM(timestamp)
```

For high-volume deployments, consider daily partitioning:

```sql
PARTITION BY toYYYYMMDD(timestamp)
```

#### Memory Settings

ClickHouse server settings:

```xml
<!-- /etc/clickhouse-server/config.d/memory.xml -->
<clickhouse>
    <max_memory_usage>10000000000</max_memory_usage> <!-- 10GB -->
    <max_memory_usage_for_all_queries>20000000000</max_memory_usage_for_all_queries>
</clickhouse>
```

#### Query Performance

For slow queries, add more indexes:

```sql
-- Add index for frequent filters
ALTER TABLE logs ADD INDEX idx_source source TYPE bloom_filter GRANULARITY 4;
ALTER TABLE logs ADD INDEX idx_type type TYPE bloom_filter GRANULARITY 4;
```

### SQLite Optimization

SQLite is used for configuration (users, alerts, projects). Performance is generally not a concern, but:

```yaml
database:
  # Use WAL mode for better concurrent access (default)
  path: "./data/blazelog.db?_journal_mode=WAL"
```

---

## Alert Engine Tuning

### Evaluation Interval

```yaml
# alerts.yaml
engine:
  # How often to evaluate alert rules (default: 30s)
  interval: 30s
```

| Alert Type | Recommended Interval |
|------------|----------------------|
| Real-time critical | 10s |
| Standard monitoring | 30s |
| Trend analysis | 60s+ |

### Query Optimization

Alert queries run against ClickHouse. Optimize by:
- Using specific `log_type` filters
- Keeping threshold windows short (5m better than 1h)
- Limiting pattern complexity (simpler regex = faster)

---

## SSH Collection Tuning

### Connection Pool

```yaml
# server.yaml
ssh:
  pool:
    max_per_host: 5      # Max connections per remote host
    idle_timeout: 5m     # Close idle connections
```

For high-latency connections:

```yaml
ssh:
  pool:
    max_per_host: 10     # More parallel connections
    idle_timeout: 10m    # Keep connections longer
```

### Large Files

For very large log files, SSH collection may be slower than agents. Consider:
- Using agents for high-volume sources
- Splitting large files with logrotate

---

## Resource Requirements

### Minimum Requirements

| Component | CPU | Memory | Disk |
|-----------|-----|--------|------|
| Server | 2 cores | 2GB | 10GB |
| Agent | 0.5 core | 256MB | 100MB |
| ClickHouse | 2 cores | 4GB | 50GB+ |

### Scaling Guidelines

| Daily Log Volume | Server | ClickHouse |
|------------------|--------|------------|
| <1M logs | 2 cores, 2GB | 2 cores, 4GB |
| 1-10M logs | 4 cores, 4GB | 4 cores, 8GB |
| 10-100M logs | 8 cores, 8GB | 8 cores, 16GB |
| >100M logs | 16+ cores, 16GB+ | 16+ cores, 32GB+ |

### Disk Requirements

ClickHouse storage estimate:
- ~100-500 bytes per log entry (compressed)
- 1M logs/day ≈ 100-500 MB/day
- With 30-day retention ≈ 3-15 GB

---

## Monitoring

### Prometheus Metrics

BlazeLog exposes metrics at `/metrics`:

```yaml
# prometheus.yml
scrape_configs:
  - job_name: 'blazelog'
    static_configs:
      - targets: ['blazelog-server:8080']
```

### Key Metrics

| Metric | Description | Alert Threshold |
|--------|-------------|-----------------|
| `blazelog_logs_received_total` | Logs ingested | Rate drop |
| `blazelog_logs_processed_total` | Logs stored | < received |
| `blazelog_grpc_connections` | Active agents | < expected |
| `blazelog_buffer_pending_entries` | Entries waiting for ClickHouse | > 80% of `clickhouse.max_buffer_size` |
| `blazelog_buffer_flush_errors_total` | Failed inserts, the entries go back to the agents | > 0 |
| `blazelog_clickhouse_insert_duration_seconds` | Insert latency | > 5s |

### Grafana Dashboard

Import the provided dashboard for visualization:

```bash
# Dashboard JSON in deployments/grafana/
curl -X POST \
  -H "Content-Type: application/json" \
  -d @deployments/grafana/blazelog-dashboard.json \
  http://grafana:3000/api/dashboards/db
```

---

## Common Bottlenecks

### High CPU Usage

**Agent:**
- Complex regex in parsers
- Too many file watchers
- **Fix:** Reduce sources, simplify patterns

**Server:**
- Too many concurrent connections
- Complex alert rules
- **Fix:** Increase resources, optimize rules

### High Memory Usage

**Agent:**
- Many sources, very long entries
- **Fix:** Reduce sources. Waiting entries are on disk, not in memory

**Server:**
- Many active SSE streams
- Large query results
- **Fix:** Add pagination limits, connection limits

### High Disk I/O

**ClickHouse:**
- Frequent small inserts
- Insufficient merge time
- **Fix:** Increase `clickhouse.batch_size`, schedule merges off-peak

### Network Latency

**Agent → Server:**
- `batch_size` under 100 (too many messages)
- No compression
- **Fix:** Remove `batch_size` from the agent's config, enable compression

```yaml
# Enable gRPC compression
server:
  grpc:
    compression: "gzip"
```

---

## Benchmark Results

Tested on 4-core, 8GB server with ClickHouse:

| Scenario | Logs/Second | Latency (p99) |
|----------|-------------|---------------|
| Single agent, batch=100 | 5,000 | 50ms |
| Single agent, batch=500 | 15,000 | 100ms |
| 10 agents, batch=100 | 30,000 | 100ms |
| 10 agents, batch=500 | 80,000 | 200ms |

---

## See Also

- [Architecture Overview](ARCHITECTURE.md) - System design
- [Configuration Reference](CONFIGURATION.md) - All settings
- [Deployment Guide](DEPLOYMENT.md) - Installation
- [Troubleshooting Guide](TROUBLESHOOTING.md) - Common issues
