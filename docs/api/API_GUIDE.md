# REST API Guide

Every route, parameter and answer is in [openapi.yaml](openapi.yaml). This guide shows how to sign in and the calls used most.

## Sign in

The API is under `/api/v1` on the address of the web UI. The commands below work in `deployments/docker` after the [Docker install](../guides/first-run.md). With a certificate from a public CA leave out `--cacert`; see [Certificates](../DEPLOYMENT.md#certificates).

```bash
URL=https://localhost:8080
api() { curl -sS --cacert certs/ca/ca.crt -H "Authorization: Bearer $TOKEN" "$@"; }

curl -sS --cacert certs/ca/ca.crt "$URL/api/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "your-password"}'
```

```json
{
  "data": {
    "access_token": "eyJhbGciOi...",
    "refresh_token": "Q_Zp0CPF4m...",
    "expires_in": 900,
    "token_type": "Bearer"
  }
}
```

Put the access token in `TOKEN`; `api` sends it with every call:

```bash
TOKEN=eyJhbGciOi...
api "$URL/api/v1/users/me"
```

The access token is valid for `expires_in` seconds. Get a new pair with the refresh token, which works once:

```bash
curl -sS --cacert certs/ca/ca.crt "$URL/api/v1/auth/refresh" \
  -H "Content-Type: application/json" -d '{"refresh_token": "Q_Zp0CPF4m..."}'
```

`POST /api/v1/auth/logout` with the same body and the access token revokes the refresh token and answers 204. It answers 500 when the token could not be revoked: it still works, so try again. A refresh answers 500, not 401, when the database fails: keep the token.

What an account may see and change depends on its [role and projects](../SECURITY.md#roles).

## Answers

Results are in `data`, errors in `error`:

```json
{"error": {"code": "BAD_REQUEST", "message": "start time is required"}}
```

| Status | Code | Meaning |
|--------|------|---------|
| 200, 201 | | Done, with `data` |
| 204 | | Done, no body |
| 400 | `BAD_REQUEST`, `VALIDATION_FAILED` | The message says what to correct |
| 401 | `UNAUTHORIZED` | Wrong password, or the token is missing or expired |
| 403 | `FORBIDDEN` | The role does not allow it, or the account has no access to the project |
| 403 | `no_project_access` | Non-admin account has no assigned projects (`GET /api/v1/logs`) |
| 404 | `NOT_FOUND` | No such record |
| 409 | `CONFLICT` | The name, email or ID is taken |
| 429 | `RATE_LIMITED` | Too many requests |
| 429 | `ACCOUNT_LOCKED` | Too many failed logins of this account |
| 500 | `INTERNAL_ERROR` | See the server log |
| 501 | `NOT_AVAILABLE` | [Switched off](../future-features.md#switched-off) in this version |
| 503 | `INTERNAL_ERROR`, `LOG_STORAGE_NOT_CONFIGURED`, `LOG_STORAGE_UNAVAILABLE` | The log database is not set up or cannot be reached, or still builds its search index |
| 504 | `TIMEOUT` | The query took longer than `api.query_timeout`: narrow the time range or filter. Or counting a project's entries took longer than 30 s |

The limits behind 429 are settings, see [Login and Request Limits](../CONFIGURATION.md#login-and-request-limits). There are no headers with the remaining number of requests: after a 429 wait before the next call.

## Logs

### Search

```bash
START=$(date -u +%Y-%m-%dT00:00:00Z)   # today, 00:00 UTC

api "$URL/api/v1/logs?start=$START&levels=error,fatal&per_page=100"
api "$URL/api/v1/logs?start=$START&type=nginx&q=checkout&page=2"
```

| Parameter | Meaning |
|-----------|---------|
| `start` | Required, RFC 3339 with a time zone. Write `+` as `%2B` |
| `end` | Default: now. At most `api.max_query_range` (7 days) after `start`; read a longer time in several calls |
| `project_id` | One project |
| `level`, `levels` | One level, or several with commas: `debug`, `info`, `warning`, `error`, `fatal`, `unknown` |
| `type` | `nginx`, `apache`, `magento`, `prestashop`, `wordpress`, `woocommerce`, `shopware`, `php`, `unknown` |
| `source`, `agent_id`, `file_path` | Exact value |
| `q` | Text in the message |
| `search_mode` | `token` (default): every word of `q`, in any order, as whole words. `phrase`: `q` exactly as written, not cutting a word at either end. `substring`: any part of the text. Only `substring` tells capitals apart |
| `filter` | An expression, see below |
| `page`, `per_page` | From 1; 50 entries per page, at most 1000 |
| `order`, `order_dir` | `timestamp` (default) or `level`; `desc` (default) or `asc` |

```json
{
  "data": {
    "items": [
      {
        "id": "5c06c78b-9148-5790-ab80-f19be9eb530a",
        "project_id": "9832a350-e06d-4b15-bc9d-0e1bc8e5b0a7",
        "timestamp": "2026-12-23T02:17:25Z",
        "level": "error",
        "message": "GET /checkout?mail=[email] 502",
        "source": "nginx-access",
        "type": "nginx",
        "agent_id": "998d8d4e-ba2d-4079-abee-8438837ded72",
        "file_path": "/var/log/nginx/access.log",
        "fields": {
          "body_bytes_sent": 157,
          "http_user_agent": "curl/8.0",
          "method": "GET",
          "protocol": "HTTP/1.1",
          "remote_addr": "[ip]",
          "request_uri": "/checkout?mail=[email]",
          "status": 502
        },
        "labels": {"environment": "production", "source": "nginx-access"},
        "http_status": 502,
        "http_method": "GET",
        "uri": "/checkout?mail=[email]"
      }
    ],
    "total": 1,
    "page": 1,
    "per_page": 50,
    "total_pages": 1
  }
}
```

- `id` stays the same between reads.
- Empty values are left out. The [fields](../guides/log-formats/README.md#fields-of-every-entry) depend on the format; `raw` is not returned.
- Marks such as `[email]` replace [masked data](../SECURITY.md#masking).

### Filter expressions

`filter` replaces `agent_id`, `level`, `levels`, `type`, `source`, `file_path` and `q`. It has at most 1000 characters. Let curl encode it:

```bash
api -G "$URL/api/v1/logs" --data-urlencode "start=$START" \
  --data-urlencode 'filter=level in ["error", "fatal"] and message contains "timeout"'
```

| Fields | Operators |
|--------|-----------|
| `level`, `type`, `agent_id`, `project_id`, `http_method` | `==`, `!=`, `in` |
| `source` | `==`, `!=`, `in`, `contains` |
| `message`, `uri` | `==`, `!=`, `contains`, `startsWith`, `endsWith`, `matches` |
| `file_path` | `==`, `!=`, `contains`, `startsWith`, `endsWith` |
| `http_status` | `==`, `!=`, `>`, `>=`, `<`, `<=`, `in` (a list, or a range like `400..499`) |
| `timestamp` | `>`, `>=`, `<`, `<=`, for example `timestamp > now() - duration("1h")` |
| `fields.<name>` | `==`, `!=`, `>`, `>=`, `<`, `<=`, `in`, `contains`; compared with a number as a number, with a text as a text |
| `labels.<name>` | `==`, `!=`, `in`, `contains` |

Join conditions with `and`, `or`, `not` and brackets. Upper and lower case are the same here. An entry without the field, or whose value is no number, matches no number, except with `!=`. `duration` takes `ms`, `s`, `m` and `h`, such as `90m` or `48h`.

### Statistics

```bash
api "$URL/api/v1/logs/stats?start=$START&interval=hour"
```

`interval` is `minute`, `hour` (default) or `day`; `end`, `project_id`, `agent_id` and `type` work as in the search.

```json
{
  "data": {
    "error_rates": {"total_logs": 4, "error_count": 1, "warning_count": 0, "fatal_count": 1, "error_rate": 0.5},
    "top_sources": [{"source": "nginx-access", "count": 3, "error_count": 1}],
    "volume": [{"timestamp": "2026-12-23T02:00:00Z", "total_count": 4, "error_count": 2}],
    "http_stats": {
      "total_2xx": 1, "total_3xx": 0, "total_4xx": 0, "total_5xx": 1,
      "top_uris": [{"uri": "/cart", "count": 1}]
    }
  }
}
```

`error_rate` is the share of `error` and `fatal`, from 0 to 1. In `top_sources` and `volume`, `error_count` includes `fatal`.

### Entries around an entry

```bash
api "$URL/api/v1/logs/<entry id>/context?before=10&after=10"
```

An entry id that is not a UUID is answered with 400.

Returns `target`, `before` and `after`: entries of the same agent and project, at most 50 on each side and one hour away. If `has_more_before` or `has_more_after` is true, send `before_cursor` or `after_cursor` back for the next ones.

### Live stream

```bash
api -N "$URL/api/v1/logs/stream?level=error"
```

Server-sent events. It begins 5 minutes back, or at `start`, and takes the parameters of the search except `end`, `file_path`, `filter`, pages and order.

On one connection each entry comes once, but not always in the order of time: sort by `timestamp` if that matters. The stream looks back as far as `clickhouse.flush_interval` plus 5 seconds, and at most 5,000 entries. An entry that is stored later than that, as from an agent that was offline, may be missing here; the search has it.

| Event | Data |
|-------|------|
| `log` | An entry as in the search |
| `heartbeat` | The time, every 15 seconds |
| `error` | `code` and `message` |
| `close` | The stream ended. `reason` says why: `timeout` after `api.stream_max_duration` (30 minutes), connect again; `storage_unreachable`, try later; `unauthorized`, `forbidden` or `access_error`, check the sign-in and access |

## Projects

```bash
api "$URL/api/v1/projects"

# Admin only
api "$URL/api/v1/projects" -H "Content-Type: application/json" \
  -d '{"name": "shop-a", "description": "Shop A"}'
api "$URL/api/v1/projects/<project id>/users" -H "Content-Type: application/json" \
  -d '{"user_id": "<user id>", "role": "viewer"}'
```

### Counting and erasing logs

Admin only. Without `confirm` the second call only counts the entries that contain the text; with it they are deleted for good.

```bash
api "$URL/api/v1/projects/<project id>/logs/count"
api "$URL/api/v1/projects/<project id>/logs/erase" -H "Content-Type: application/json" \
  -d '{"text": "jan.kowalski", "confirm": false}'
```

```json
{"data": {"project_id": "...", "text": "jan.kowalski", "matching": 3, "deleted": 0, "confirmed": false}}
```

`DELETE /api/v1/projects/<project id>` deletes the project with all its entries. Where the text is looked for and what is not covered: [Erasing logs](../SECURITY.md#erasing-logs).

## Agents

Admin only. What agents and keys are: [Agents](../DEPLOYMENT.md#agents).

```bash
api "$URL/api/v1/agents"

# Create. The answer holds the key, which is shown only once
api "$URL/api/v1/agents" -H "Content-Type: application/json" \
  -d '{"name": "shop1", "project_ids": ["<project id>"]}'

# Replace all its projects
api -X PUT "$URL/api/v1/agents/<agent id>/projects" -H "Content-Type: application/json" \
  -d '{"project_ids": ["<project id>", "<project id>"]}'

# New key; the old one stops working at once
api -X POST "$URL/api/v1/agents/<agent id>/key"

# Remove; its stored entries stay
api -X DELETE "$URL/api/v1/agents/<agent id>"
```

## Users

```bash
api -X PUT "$URL/api/v1/users/me/password" -H "Content-Type: application/json" \
  -d '{"current_password": "old-password", "new_password": "new-password"}'

# Admin only
api "$URL/api/v1/users"
api "$URL/api/v1/users" -H "Content-Type: application/json" \
  -d '{"username": "jdoe", "email": "jdoe@example.com", "password": "new-password", "role": "viewer"}'
```

Rules for passwords: [Accounts](../SECURITY.md#accounts). An admin sets a new password for an operator or viewer with `PUT /api/v1/users/<user id>/password`.

## Example: read the errors of the last day

Python 3, no packages. The password comes from the variable `BLAZELOG_PASSWORD`.

```python
import json
import os
import ssl
import urllib.request
from datetime import datetime, timedelta, timezone
from urllib.parse import urlencode

URL = "https://localhost:8080/api/v1"
TLS = ssl.create_default_context(cafile="certs/ca/ca.crt")  # public CA: leave cafile out


def call(path, token=None, body=None):
    request = urllib.request.Request(URL + path, json.dumps(body).encode() if body else None)
    request.add_header("Content-Type", "application/json")
    if token:
        request.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(request, context=TLS) as response:
        text = response.read()
    return json.loads(text)["data"] if text else None


login = call("/auth/login", body={"username": "admin", "password": os.environ["BLAZELOG_PASSWORD"]})
token = login["access_token"]

end = datetime.now(timezone.utc)
query = {
    "start": (end - timedelta(days=1)).isoformat(timespec="seconds"),
    "end": end.isoformat(timespec="seconds"),
    "levels": "error,fatal",
    "per_page": 1000,
}
page = 1
while True:
    result = call("/logs?" + urlencode({**query, "page": page}), token)
    for entry in result["items"]:
        print(entry["timestamp"], entry["level"], entry["message"])
    if page >= result["total_pages"]:
        break
    page += 1

call("/auth/logout", token, {"refresh_token": login["refresh_token"]})
```
