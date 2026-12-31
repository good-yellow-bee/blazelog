# BlazeLog Security Guide

- [Personal data](#personal-data): what is masked, how long logs stay, how to erase them
- [Accounts](#accounts): passwords, sessions, roles
- [Connections](#connections)
- [Encryption at rest](#encryption-at-rest)
- [Checklist](#checklist)
- [If a secret or the server was exposed](#if-a-secret-or-the-server-was-exposed)

---

## Personal data

### Masking

The agent replaces personal data and secrets with placeholders before it writes an entry to its disk buffer or sends it. **What was masked can't be brought back**: the original value is only in the log file on the shop's machine.

Masking is on by default and covers the message, the raw text, the URI, all fields (stack trace included) and labels read from the log.

| Placeholder | What it replaces |
|-------------|------------------|
| `[email]` | Email addresses, also with `%40` |
| `[phone]` | International, Polish, UK and US phone numbers, numbers after a word like `tel.`, and phone fields |
| `[order]` | Order numbers in fields like `order_id` or `increment_id`, after a word like `order`, or in order URLs |
| `[ip]` | IPv4 and IPv6 addresses |
| `[token]` | JWTs, values after `Bearer`, `Basic` or `Token`, API keys with a known prefix (`sk-`, `ghp_`, `xoxb-`, `AKIA`), and long random strings of letters and digits. Table and index names stay: at least three words joined by `_`, each two or more small letters with at most four digits at the end, such as `catalog_category_product_index_store1` |
| `[secret]` | Values of fields like `password`, `secret`, `token`, `api_key`, `session`, `form_key`; `Cookie` and `Set-Cookie` headers; `user:pass@` in URLs; the whole argument list of PHP calls that take a password (`PDO->__construct`, `mysqli_connect`, `password_verify` and the like) |
| `[card]` | Card numbers |
| `[name]` | The sign-in name (`remote_user`) in nginx, Apache and PHP-FPM access logs, and in a format of your own the `remote_user` group or JSON key; names in fields like `firstname` or `nazwisko`, before `<email>`, after `Mr`, `Pan` or a word like `customer`, and common Polish and English first names followed by a surname |
| `[address]` | Polish and English street addresses, Polish and UK postcodes, and address fields |
| `[query]` | Values in the query part of a URL; the parameter names stay |

In a format of your own, the value of a group with such a name is masked in the raw text and the message too, not only in its field. If a masking pattern of your own moves or removes parts of the same text, so that the value can no longer be found in it, the whole text is masked.

The agent reads at most 66,560 bytes of a line. If the pattern of a format of your own needs text past that point to match, it does not match, so a value known only by the name of its group, such as `remote_user`, stays readable; values that the general rules recognize, such as emails and tokens, are still masked. Write the pattern so that it matches near the start of the line, without needing its end.

**What stays readable:** class names, file paths, line numbers, software versions, SQL error codes, times, the structure of stack traces, and request IDs written as `[request_id:<20 hex digits>]` at the start of a message. A surname alone, a rare first name or a short number such as `sort order 2` is not recognized as personal data.

**Keep personal data out of file names and paths.** The path of a log file is stored, shown and exported as written.

**The rest of a line cut by an agent restart is hidden.** An agent that restarts, or starts reading at the end of a file, in the middle of a line shows the whole entry that holds the rest of that line as `[secret]`.

In the agent's config you can add patterns of your own under `masking.patterns`, or turn masking off for one source with `masking: false`, see [Configuration](CONFIGURATION.md#agent). Both count for new entries only. Entries stored before stay as they are.

### Where data is kept

| Place | Content | How long |
|-------|---------|----------|
| Agent's disk buffer | Masked entries, readable only by the agent's user | Until the server has stored them; sent entries leave the file when it is next emptied or rewritten |
| ClickHouse | Masked entries and hourly and daily counts | `clickhouse.retention_days`, see [Log Retention](CONFIGURATION.md#log-retention) |
| SQLite database | Users, projects, agents, hashes of passwords and keys | Until an admin deletes them |
| Output of the server and the agent | Messages about their work, never the content of log entries | As long as Docker or journald keeps it |

### Erasing logs

An admin can delete, for good:

- **A project with all its logs**, in the web UI under Settings, Projects, or with `blazelog project delete`.
- **The entries of a project that contain a text**, with `blazelog logs erase`. Search for something the entry still shows: a masked email address can't be found. This also works for the logs of a project deleted with `--skip-logs`, by its ID.

Both show the number of entries and ask before they delete. Commands: [CLI Reference](CLI.md#deleting-logs).

If a deletion fails, run it again: it finishes what was left. The text you search for is sent to ClickHouse as data, not as part of a query, so ClickHouse does not keep it in its logs or system tables.

A large deletion can take long, and new entries are not stored until it ends. `blazelog` stops waiting after 10 minutes and says that the deletion is not confirmed: run the command again later. Stopping the server interrupts a running deletion; run the command again after the next start. If an earlier change of the logs table or of a summary table is failing, deletions are refused; the server's log names the change, why it fails and the statement that stops it.

Entries that an agent still holds on its disk are stored later and are not covered. Repeat the erasure once they have arrived.

---

## Accounts

**Passwords** have 12 to 72 characters with an upper case letter, a lower case letter, a digit and a special character. They are stored as bcrypt hashes. A new password ends existing web sessions, API access tokens and refresh tokens on the next request, whether changed in the UI, API or CLI.

**Lockout.** Wrong passwords in a row lock the account for a while. Numbers and limits: [Login and Request Limits](CONFIGURATION.md#login-and-request-limits).

**Sessions.** A web session lasts 24 hours from sign-in, or 30 days with "Remember me", and ends when the server restarts. An API access token is valid for `auth.access_token_ttl` (15 minutes), a refresh token for `auth.refresh_token_ttl` (7 days).

### Roles

| Role | Sees logs of | Can change |
|------|--------------|------------|
| `admin` | All projects and entries without a project | Projects, users, agents, erasing logs |
| `operator` | Own projects only | Own password and email |
| `viewer` | Own projects only | Own password and email |

Add every operator and viewer to the projects they should see, under Settings, Projects. Non-admin accounts without a project see no logs or project data (`GET /api/v1/logs` returns `403` with error code `no_project_access`).

---

## Connections

- TLS 1.3 is required for agents, the API and the web UI. The server refuses to start without it, except with `server.allow_insecure: true` for a [trial on one machine](DEPLOYMENT.md#trial-without-encryption).
- Every agent has a key of its own and can store entries only in its own projects. The server keeps only a hash of the key. In the documented install the agent also needs a certificate from your CA, see [Agents](DEPLOYMENT.md#agents) and the [mTLS Guide](guides/mtls.md).
- The server connects to ClickHouse without TLS. Keep ClickHouse on the same machine or in a private network, as the Docker install does.
- Behind a proxy, list its address in `auth.trusted_proxies`. Only then does the server use the client address from `X-Forwarded-For`.
- The proxy must append the address it received the request from to `X-Forwarded-For`, or replace the header with it. The server takes the rightmost address that is not in `trusted_proxies`, so list every proxy of a chain, and no network that also holds clients. It reads `X-Real-IP` only when there is no `X-Forwarded-For`: a proxy that sends `X-Real-IP` alone must replace the one the client sent and remove `X-Forwarded-For`.

---

## Encryption at Rest

| Data | Protection |
|------|------------|
| SQLite database and active WAL (accounts, emails, roles, projects, memberships, alerts, tokens, agents) | Encrypted with SQLCipher 4 (AES-256-CBC with HMAC-SHA512 via OpenSSL 3) using `BLAZELOG_DB_KEY`; temporary tables stay in memory |
| Passwords | bcrypt hash inside the encrypted SQLite database |
| Refresh tokens, agent keys | Hash inside the encrypted SQLite database |
| SSH credentials | AES-256-GCM with `BLAZELOG_MASTER_KEY` inside the encrypted SQLite database; without `BLAZELOG_MASTER_KEY` they can't be read |
| Logs in ClickHouse, the agent's disk buffer | Not encrypted by BlazeLog |

Keep separate, versioned copies of `BLAZELOG_DB_KEY`, `BLAZELOG_MASTER_KEY` and `BLAZELOG_BACKUP_KEY` in a password manager. Store encrypted archives elsewhere. Keep the matching versions for every retained generation, including TLS private keys and agent keys. The installation archive contains public certificates only.

- Losing the database key makes that generation unreadable. Recover a matching key or a verified older generation with all of its keys. An older copy omits later changes.
- Losing the archive key prevents authentication and decryption of that backup. A database key alone cannot open the archive.
- Losing the master key makes stored SSH credentials unreadable. Database key rotation leaves the master key unchanged. Changing it needs a separate migration and verification of every encrypted record.

For a [database key change](DEPLOYMENT.md#change-the-database-key), stop all writers, keep the old key, rotate offline, verify the result and change the service environment before restart. To change the archive key, create and test a new full backup under the new version. Keep older keys until the last dependent copy expires.

Protect the host files as well:

- Keep the data on an encrypted disk.
- Let only the BlazeLog user read the SQLite database, its `-wal` and `-shm` files and the folder they are in.
- Encrypt [backups](DEPLOYMENT.md#backup) before they leave the server.

---

## Checklist

- [ ] Secrets come from `./setup.sh` or `openssl rand`, and are in no config file, see [Secrets](DEPLOYMENT.md#secrets)
- [ ] `ca.key` is not on the machines of the agents
- [ ] The first admin password is changed and its line removed from `.env`
- [ ] Everybody has an account of their own, with the smallest role that is enough
- [ ] Port 9443 is open only for the agents, 8080 only for those who use the web UI or the API, 9090 (metrics) for nobody outside
- [ ] The server's log shows no `SECURITY WARNING` at start
- [ ] Something watches [`/health/ready`](DEPLOYMENT.md#health-endpoints)

---

## If a secret or the server was exposed

| Exposed | What to do |
|---------|------------|
| Agent key | [Renew it](DEPLOYMENT.md#agents); the old one stops working at once |
| A user's password | Set a new one |
| `BLAZELOG_JWT_SECRET`, `BLAZELOG_CSRF_SECRET` | Replace the value and restart the server |
| The server or `.env` | Take the server off the network and keep a copy of its logs. Then rotate keys as described above, replace signing secrets, the CA and certificates, renew agent keys and set new passwords for all users |

### Reporting a vulnerability

Report it privately at https://github.com/good-yellow-bee/blazelog/security/advisories/new ("Report a vulnerability" in the Security tab), not in a public issue.
