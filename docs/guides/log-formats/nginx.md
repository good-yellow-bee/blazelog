# Nginx Logs

```yaml
# agent.yaml
sources:
  - name: "nginx-access"
    type: "nginx"
    path: "/var/log/nginx/access.log"

  - name: "nginx-error"
    type: "nginx-error"
    path: "/var/log/nginx/error.log"
    timezone: "Europe/Warsaw"  # the error log names no zone
```

`nginx` reads both logs, so one source with `/var/log/nginx/*.log` works too; keep `timezone`.

## Access Log

These formats are read:

```
192.0.2.10 - - [15/Jan/2026:10:30:00 +0000] "GET /api/products HTTP/1.1" 200 1234
192.0.2.10 - - [15/Jan/2026:10:30:00 +0000] "GET /api/products HTTP/1.1" 200 1234 "https://example.com" "Mozilla/5.0"
192.0.2.10 - - [15/Jan/2026:10:30:00 +0000] "GET /api/products HTTP/1.1" 200 1234 "-" "Mozilla/5.0" "198.51.100.7"
```

The second is `combined`, the default of nginx. The third is `main` from the `nginx.conf` of the
official packages. Other values after the browser name are accepted and stay in `raw`. Describe any
other format [under `parsers`](custom.md).

| Field | Type | Description |
|-------|------|-------------|
| `remote_addr` | string | Client address |
| `remote_user` | string | Signed-in user, if any |
| `method`, `request_uri`, `protocol` | string | Parts of the request |
| `request` | string | A broken request, such as TLS sent to the HTTP port, instead of these three |
| `status` | int | HTTP status, which also gives the [level](README.md#levels-by-http-status) |
| `body_bytes_sent` | int | Size of the response in bytes |
| `http_referer`, `http_user_agent` | string | Referer and browser, if any |
| `http_x_forwarded_for` | string | Client behind a proxy (`main`) |
| `request_time` | float | Seconds, see below |

To record how long requests take, put `$request_time` after the browser name (or after
`$http_x_forwarded_for`):

```nginx
log_format timed '$remote_addr - $remote_user [$time_local] '
                 '"$request" $status $body_bytes_sent '
                 '"$http_referer" "$http_user_agent" '
                 '$request_time';
access_log /var/log/nginx/access.log timed;
```

## Error Log

```
2026/01/15 10:30:00 [error] 12345#0: *100 upstream timed out, client: 192.0.2.10, server: example.com
```

| Field | Type | Description |
|-------|------|-------------|
| `nginx_level` | string | Level as written |
| `pid`, `tid` | int | Process and thread |
| `cid` | int | Connection number, if any |
| `client`, `server` | string | Client address and server name, if any |

A PHP error with its trace is one entry, see [`stack_trace`](README.md#fields-of-every-entry).

| In the log | Level |
|------------|-------|
| debug | `debug` |
| info, notice | `info` |
| warn | `warning` |
| error | `error` |
| crit, alert, emerg | `fatal` |

Limit: `client` and `server` are the first text of that form in the line, so a message that itself
contains `client: ` or `server: ` can fill them wrongly.
