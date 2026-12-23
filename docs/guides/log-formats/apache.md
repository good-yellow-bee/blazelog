# Apache Logs

```yaml
# agent.yaml
sources:
  - name: "apache-access"
    type: "apache-access"
    path: "/var/log/apache2/access.log"  # RHEL and its relatives: /var/log/httpd/access_log

  - name: "apache-error"
    type: "apache-error"
    path: "/var/log/apache2/error.log"  # RHEL and its relatives: /var/log/httpd/error_log
    timezone: "Europe/Warsaw"  # the error log names no zone
```

`apache` reads both logs, so one source with `/var/log/apache2/*.log` works too; keep `timezone`.

## Access Log

The formats `common`, `combined` and `vhost_combined` are read:

```
192.0.2.10 - john [15/Jan/2026:10:30:00 +0000] "GET /index.html HTTP/1.1" 200 1234
192.0.2.10 - john [15/Jan/2026:10:30:00 +0000] "GET /index.html HTTP/1.1" 200 1234 "https://example.com/" "Mozilla/5.0"
example.com:443 192.0.2.10 - - [15/Jan/2026:10:30:00 +0000] "GET / HTTP/1.1" 200 1234 "-" "Mozilla/5.0"
```

Other values after the browser name, such as `%D`, are accepted and stay in `raw`. Describe any
other format [under `parsers`](custom.md).

| Field | Type | Description |
|-------|------|-------------|
| `remote_host` | string | Client address |
| `vhost` | string | `host:port` in front of the line (Debian's `other_vhosts_access.log`) |
| `ident`, `remote_user` | string | Identity and signed-in user, if any |
| `method`, `request_uri`, `protocol` | string | Parts of the request |
| `request` | string | A broken request, instead of these three |
| `status` | int | HTTP status, which also gives the [level](README.md#levels-by-http-status) |
| `bytes_sent` | int | Size of the response in bytes |
| `http_referer`, `http_user_agent` | string | Referer and browser, if any |

## Error Log

The default formats of Apache 2.4 and 2.2 are read. Keep `ErrorLogFormat` at its default: another
time format, for example, is not understood.

```
[Thu Jan 15 10:30:00.123456 2026] [php:error] [pid 12345:tid 678] [client 192.0.2.10:54321] PHP Fatal error:  ...
[Thu Jan 15 10:30:00 2026] [error] [client 192.0.2.10] File does not exist: /var/www/html/missing.html
```

Apache writes an entry on one line, with codes for line breaks (`\n`) and letters outside ASCII
(`\xc5\xbc`). `message` and [`stack_trace`](README.md#fields-of-every-entry) hold the real text,
`raw` the line as written.

| Field | Type | Description |
|-------|------|-------------|
| `apache_level` | string | Level as written |
| `client` | string | Client as written, if any |
| `client_ip` | string | Its address |
| `client_port` | int | Its port (2.4) |
| `module` | string | Apache module (2.4) |
| `pid`, `tid` | int | Process and thread (2.4; the thread may be missing) |

| In the log | Level |
|------------|-------|
| trace1 to trace8, debug | `debug` |
| info, notice | `info` |
| warn | `warning` |
| error | `error` |
| crit, alert, emerg | `fatal` |
