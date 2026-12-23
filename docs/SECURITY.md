# BlazeLog Security Guide

## Architecture Overview

```
                         ┌──────────────────────┐
                         │  Web UI (HTTPS)      │
                         │  CSRF + JWT Auth     │
                         └──────────┬───────────┘
                                    │
┌─────────────┐   mTLS    ┌────────▼────────────┐   TLS 1.3    ┌─────────────┐
│   Agents    │──────────►│   BlazeLog Server   │◄────────────►│ ClickHouse  │
└─────────────┘           └────────┬────────────┘              └─────────────┘
                                   │
                         ┌────────▼────────────┐
                         │  SQLite (settings)  │
                         │  SSH creds AES-256  │
                         └─────────────────────┘
```

---

## Authentication

### JWT Authentication

- Algorithm: HMAC-SHA256
- Token lifetime: 15 minutes (default)
- Refresh: Refresh token required (default 7 days)
- Secret: `BLAZELOG_JWT_SECRET` environment variable

### Password Requirements

- Minimum length: 12 characters
- Hashing: bcrypt (cost factor 12)
- No password reuse enforcement (yet)

### Account Lockout

| Condition | Action |
|-----------|--------|
| 5 failed logins | Account locked 30min |
| Locked account login | Shows "locked" message |
| After lockout expires | Counter resets |

---

## Authorization (RBAC)

### Roles

| Role | Capabilities |
|------|-------------|
| `admin` | Full access, user management, system config |
| `operator` | Read-only log access, as viewer: alerts and connections are not available in this version |
| `viewer` | Read-only log access |

### Resource Access

- Users can always access their own profile
- Users can change their own password
- Admin bypass applies to all protected routes
- Role checks via middleware on all `/api/*` routes

---

## Transport Security

### gRPC (Agent Connections)

- Protocol: gRPC over HTTP/2
- TLS: TLS 1.3 minimum
- Authentication: a key per agent, and mTLS (mutual TLS) unless `client_ca_file` is empty
- Authorization: an agent stores entries only in its own projects
- The server keeps only a hash of each key
- Client certificates: required when `client_ca_file` is set

### HTTP API

- Protocol: HTTP/1.1 or HTTP/2
- TLS: TLS 1.3 minimum when HTTPS enabled
- HSTS: Enabled with 1-year max-age on HTTPS requests

### Certificate Requirements

```bash
# Generate CA (once)
blazectl ca init

# Server certificate (SAN required)
blazectl cert server \
  --cn server.example.com \
  --san DNS:server.example.com,IP:10.0.0.1

# Agent certificates (per agent)
blazectl cert agent --name agent-hostname
```

---

## Data Protection

### Encryption at Rest

| Data | Protection |
|------|------------|
| User passwords | bcrypt hash |
| Refresh tokens | SHA-256 hash |
| SSH credentials saved with `blazectl ssh create` (password, or key file path and passphrase) | AES-256-GCM (master key) |
| SSH private key files | Not stored in the database; protect the files with permissions and a passphrase |
| Rest of the SQLite database (user names, emails, projects, alert rules, connection hosts) | Not encrypted by BlazeLog |

The SQLite database file itself is not encrypted. Protect it, and every backup of it, on the server:

- Keep the data folder on an encrypted disk or volume.
- Let only the BlazeLog user read it: `chmod 700` on the data folder, `chmod 600` on the database file and its `-wal` and `-shm` files.
- Encrypt backups before they leave the server.

### Keys

```bash
# Generate a value for each key
openssl rand -base64 32

# Set as environment variables (not in config files!)
export BLAZELOG_MASTER_KEY="<generated-key>"
export BLAZELOG_DB_KEY="<generated-key>"
```

- `BLAZELOG_MASTER_KEY` encrypts the SSH credentials listed above. **Warning:** without it they can't be read again.
- `BLAZELOG_DB_KEY` is required: the server and the `blazectl` commands that use the database refuse to run without it. It is reserved for database encryption and doesn't encrypt the file today.

### Secrets Management

| Secret | Storage | Access |
|--------|---------|--------|
| `BLAZELOG_MASTER_KEY` | Environment only | Never logged |
| `BLAZELOG_DB_KEY` | Environment only | Never logged |
| `BLAZELOG_JWT_SECRET` | Environment only | Never logged |
| `BLAZELOG_CSRF_SECRET` | Environment only | Never logged |
| `BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD` | Environment only (first startup) | Never logged |
| SSH private keys | Files on the server | Readable only by the BlazeLog user |

---

## Personal Data Masking, Retention, and Erasure

### Agent Masking (Default On)

Personal data and secrets are masked in `blazelog-agent` before an entry is written to the agent's disk buffer or sent over the network. Masking is **irreversible**: values replaced by placeholders cannot be brought back.

**What is masked** (in `message`, `raw`, `uri`, `fields` including `stack_trace` and JSON `context`, and `labels` parsed from logs):

| Placeholder | What it replaces |
|-------------|------------------|
| `[email]` | Email addresses (including URL-encoded `%40`) |
| `[phone]` | International, national (PL/UK/US), labelled phone numbers and extensions, and phone-named fields |
| `[order]` | Order/increment IDs in named fields (`order_id`, `increment_id`, `numer_zamowienia`), next to an order word, or in order URLs |
| `[ip]` | IPv4 and IPv6 addresses |
| `[token]` | JWTs, Bearer/Basic/Token auth values, known API key prefixes (`sk-`, `ghp_`, `xoxb-`, `AKIA...`), and 32+ char mixed alphanumeric random strings |
| `[secret]` | Values of secret-named fields (`password`, `secret`, `token`, `api_key`, `session`, `cookie`, `phpsessid`, `frontend`, `form_key`), `Cookie`/`Set-Cookie` headers, and `user:pass@` URL credentials |
| `[card]` | 13–19 digit card numbers (in text or Luhn-valid JSON integers) |
| `[name]` | Full names in named fields (`firstname`, `lastname`, `customer_name`, `imie`, `nazwisko`), before `<email>`, after honorifics (`Mr`, `Pan`, `Pani`, ...), after role words (`customer`, `klient`, ...), or listed Polish/English first names followed by 1–2 capitalised words |
| `[address]` | Street addresses (Polish `ul.`/`al.`/`os.`/`pl.` and English `Number Street`), Polish postcodes with town, UK postcodes, and address-named fields |
| `[query]` | URL query parameter values (parameter names stay) |

`[token]` and `[secret]` are kept separate. A source can explicitly disable masking (`masking: false`), and owners can add custom regex patterns under `masking.patterns`. Rules apply to every field, whatever its name; text over 64 KiB is cut so that no part of a masked value stays at the cut.

**What is NOT masked:**
- Leading `[request_id:<20 hex>]` tags
- PHP/app class names (`Magento\Catalog\Model\Product::getIdentities()`), file paths, line numbers, software versions (`Apache/2.4.57`, `Shopware/6.7.17.1`), SQL error codes (`SQLSTATE[23000]`), timestamps, and stack trace structure
- Existing placeholders (`[email]`, `[secret]`, etc.)
- Free-text surnames alone, unlisted first names, or short numbers after `order` (e.g. `sort order 2`)

### Where Data Lies and For How Long

| Store | Contents | Retention & Access |
|-------|----------|--------------------|
| Agent disk buffer | Masked entries waiting for server acknowledgement | File mode `0600`; removed once acknowledged by the server |
| ClickHouse (`logs` and summary views `logs_hourly_errors_mv`, `logs_daily_volume_mv`, `logs_http_stats_mv`) | Masked log entries and hourly/daily summary counts | `clickhouse.retention_days` (default **30 days**). Applied on every server start; lowering `retention_days` deletes older logs and the server logs the TTL change |
| SQLite settings database | Users (bcrypt password hashes), projects, connections (credentials AES-256-GCM encrypted with `BLAZELOG_MASTER_KEY`), alert rules, refresh tokens | Persisted until deleted by an admin |
| Server console | Operational messages only | Never prints log entry contents at any log level |

### Admin Erasure

- **Project deletion** (`DELETE /api/v1/projects/{id}` or `blazectl project delete --name <name> --server <url> --admin-user <admin>`): removes the project's rows from `logs` and updates the summary tables. `blazectl` shows the log count and asks for confirmation before deleting.
- **Per-person / text erasure** (`POST /api/v1/projects/{id}/logs/erase` or `blazectl logs erase --project <name> --text <query> --server <url> --admin-user <admin>`): admin-only; previews the matching entry count within the project first, then deletes matching rows from `logs` and updates the summary tables on confirmation.
- `blazectl` works through the API of the running server, which lets no entry in while it deletes. Entries that an agent or the server still holds and stores afterwards are not covered: repeat the erasure once they have arrived.

---

## Security Headers

All HTTP responses include:

```http
X-Content-Type-Options: nosniff
X-Frame-Options: DENY
X-XSS-Protection: 1; mode=block
Content-Security-Policy: default-src 'self'; script-src 'self' 'nonce-<random>' https://cdn.jsdelivr.net; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'
Referrer-Policy: strict-origin-when-cross-origin
Strict-Transport-Security: max-age=31536000; includeSubDomains (HTTPS only)
```

`script-src` uses a per-request nonce for inline scripts and does not allow `unsafe-eval`.

---

## Input Validation

### SQL Injection Protection

- All queries use parameterized statements
- No string concatenation in SQL
- ORM/query builder pattern

### Path Traversal Protection

- Log paths validated against allowed characters
- No `..` in path components

### XSS Protection

- HTML templating with auto-escaping (templ)
- CSP headers restrict inline scripts
- User input sanitized on display

---

## Rate Limiting

### Login Endpoint

```
Endpoint: POST /api/auth/login
Limit: 5 attempts per 15 minutes per IP
Lockout: 30 minutes after 5 failures
```

### API Endpoints

```
Default: 100 requests per minute per user (fallback to IP)
Configurable via auth rate limit settings
```

### Implementation

- Token bucket rate limiting with periodic cleanup
- Per-IP for auth endpoints, per-user for authenticated endpoints
- Memory-efficient (no external dependencies)

---

## SSH Security

### Host Key Verification

| Policy | Behavior | Use Case |
|--------|----------|----------|
| `strict` | Reject unknown hosts | Production (pre-configured) |
| `tofu` | Trust first, reject changes | Balanced (default) |
| `warn` | Accept all, log warnings | Development only |

### SSH Audit Logging

All SSH operations logged to audit file:

```json
{"timestamp":"2024-01-01T00:00:00Z","event":"connect","host":"server.example.com","user":"blazelog"}
{"timestamp":"2024-01-01T00:00:01Z","event":"file_read","host":"server.example.com","path":"/var/log/nginx/access.log"}
```

### Jump Host Support

For accessing internal networks:

```yaml
ssh_connections:
  - name: "internal"
    host: "internal.example.com:22"
    jump_host:
      host: "bastion.example.com:22"
```

---

## Systemd Hardening

Service files include these protections:

| Setting | Effect |
|---------|--------|
| `NoNewPrivileges=yes` | Prevent privilege escalation |
| `ProtectSystem=strict` | Read-only filesystem (except allowed paths) |
| `ProtectHome=yes` | No access to home directories |
| `PrivateTmp=yes` | Isolated /tmp |
| `PrivateDevices=yes` | No access to devices |
| `RestrictAddressFamilies` | Only IPv4, IPv6, Unix sockets |
| `MemoryDenyWriteExecute=yes` | No W+X memory |
| `LockPersonality=yes` | Lock execution domain |
| `SystemCallArchitectures=native` | Native syscalls only |

---

## Production Hardening Checklist

### Pre-Deployment

- [ ] Generate unique `BLAZELOG_MASTER_KEY`
- [ ] Generate unique `BLAZELOG_DB_KEY`
- [ ] Generate unique `BLAZELOG_JWT_SECRET`
- [ ] Generate unique `BLAZELOG_CSRF_SECRET`
- [ ] Generate TLS certificates (CA + server + agents)
- [ ] Enable mTLS in server config
- [ ] Set `host_key_policy: strict` for SSH
- [ ] Pre-populate known_hosts file

### Network

- [ ] Firewall: Allow 8080, 9443 from trusted sources only
- [ ] Firewall: Block 9090 (metrics) from public
- [ ] Use reverse proxy (nginx/traefik) with HTTPS
- [ ] Enable HSTS preload if using public domain

### Monitoring

- [ ] Enable Prometheus metrics
- [ ] Set up alerting for auth failures
- [ ] Monitor `/health/ready` endpoint
- [ ] Review SSH audit logs periodically

### Access Control

- [ ] Create individual user accounts (no shared admin)
- [ ] Use `viewer` role for read-only access
- [ ] Rotate JWT secret periodically
- [ ] Review user list quarterly

### Updates

- [ ] Subscribe to security advisories
- [ ] Test updates in staging first
- [ ] Keep dependencies updated
- [ ] Monitor CVE databases for Go dependencies

---

## Incident Response

### Suspected Compromise

1. **Isolate**: Disconnect server from network
2. **Preserve**: Snapshot logs before changes
3. **Rotate**: All secrets (master key, DB key, JWT, CSRF)
4. **Regenerate**: All TLS certificates
5. **Audit**: Review SSH audit logs
6. **Reset**: All user passwords

### Log Locations

| Log | Location |
|-----|----------|
| Application | `journalctl -u blazelog-server` |
| SSH audit | `/var/log/blazelog/ssh-audit.log` |
| Auth events | Application logs (JSON format) |

### Contact

Report security issues: security@good-yellow-bee.com (PGP available)

---

## See Also

- [mTLS Guide](guides/mtls.md) - Certificate management details
- [SSH Collection](guides/ssh-collection.md) - SSH security configuration
- [Configuration Reference](CONFIGURATION.md) - All security settings
- [Architecture Overview](ARCHITECTURE.md) - Security model
- [API Guide](api/API_GUIDE.md) - API authentication
