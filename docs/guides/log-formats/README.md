# Log Formats

What each format becomes in BlazeLog. Settings of a source, such as `timezone`, and how files are
read: [Configuration](../../CONFIGURATION.md#agent).

| `type` | Reads |
|--------|-------|
| [`nginx`](nginx.md) | nginx access and error logs |
| [`apache`](apache.md) | Apache access and error logs |
| [`magento`](magento.md) | Magento 2 `var/log` |
| [`prestashop`](prestashop.md) | PrestaShop `var/logs` |
| [`shopware`](shopware.md) | Shopware 6 `var/log` |
| [`wordpress`](wordpress.md) | WordPress `debug.log` |
| [`woocommerce`](woocommerce.md) | WooCommerce `wc-logs` |
| [`php`](php.md) | PHP error log, PHP-FPM log and output |
| `auto` | any of these, see [below](#auto-detection) |
| [your own name](custom.md) | a format you describe |

`nginx-access`, `nginx-error`, `apache-access` and `apache-error` read only that log.

## Agent Configuration

```yaml
# agent.yaml
sources:
  - name: "magento"
    type: "magento"
    path: "/var/www/html/var/log/*.log"  # new files are picked up

  - name: "nginx-error"
    type: "nginx-error"
    path: "/var/log/nginx/error.log"
    timezone: "Europe/Warsaw"  # this log names no zone; default: UTC
```

`*` stands for one part of a path. `**` does not search deeper folders: it works like `*`.

[Time Zones](../../CONFIGURATION.md#time-zones) lists the logs that need `timezone`.

## Try It on a File

```bash
blazelog parse nginx /var/log/nginx/access.log
blazelog parse magento /var/www/html/var/log/system.log -o json --limit 5
```

`-o json` shows every field. Unlike the agent, `parse` masks nothing, reads times without a zone
as UTC, does not know your own formats, leaves out text it does not understand (`-v` names those
lines) and stops with an error at a line of 64 KB or more.

## Fields of Every Entry

| Field | Description |
|-------|-------------|
| `timestamp` | Time in the log; the time of reading if the text has none or was not understood |
| `level` | `debug`, `info`, `warning`, `error`, `fatal`, or `unknown` if the log names none |
| `message` | The message, without time and level |
| `source` | `name` of the source |
| `type` | The format; `unknown` for your own formats and for text that `auto` does not know |
| `raw` | The entry as written |
| `file_path` | The file it came from |
| `labels` | `labels` of the agent, and `source` |
| `fields` | What the format adds, see its page |

An entry with several lines, such as an error with its trace, stays one entry. These `fields` hold
the rest of it:

| Field | Type | Description |
|-------|------|-------------|
| `stack_trace` | string | Lines after the message |
| `stack_frame_count` | int | Number of frames, if there are any |
| `multiline` | bool | `true` if there is a `stack_trace` |

- **Masking**: the agent replaces personal data in all of these, so an address in `remote_addr`
  arrives as `[ip]`. See [Security](../../SECURITY.md#masking).
- **Not understood**: text that does not fit the type is kept with level `unknown`.
- **Long entries** are cut to 64 KB and end with `[cut by blazelog: N bytes left out]`.

### Levels by HTTP Status

Access logs have no level, so it comes from the status:

| Status | Level |
|--------|-------|
| below 400 | `info` |
| 400-499 | `warning` |
| 500 and above | `error` |

### Levels of the Shops

For Magento, PrestaShop, Shopware and WooCommerce:

| In the log | Level |
|------------|-------|
| DEBUG | `debug` |
| INFO, NOTICE | `info` |
| WARNING | `warning` |
| ERROR | `error` |
| CRITICAL, ALERT, EMERGENCY | `fatal` |

## Monolog

Magento, PrestaShop and Shopware write their logs with the Monolog library:

```
[2026-01-15 10:30:00] main.ERROR: message {context} [extra]
[2026-01-15T10:30:00.123456+00:00] main.ERROR: message {context} [extra]
```

JSON lines, one object per entry as Monolog writes them, are read too.

| Field | Type | Description |
|-------|------|-------------|
| `channel` | string | Log channel (`main`, `request`, `app`, ...) |
| `magento_level`, `prestashop_level`, `shopware_level` | string | Level as written |
| `context` | object | Structured context |
| `extra` | object or array | Extra data |
| `is_exception` | bool | The context holds an exception |
| `exception_class` | string | Class of the outer exception |
| `exception_file`, `exception_line` | string, int | Where it was thrown |

For an exception, `message` holds its whole text, which can have several lines. The trace and
previous exceptions are in `stack_trace`.

Limits:

- Class, file and line are read only from an exception in the context, not from one written as text.
- They stay empty if the path of the file contains a space.
- If the message has a trace of its own, the trace in the context stays only in `context`.
- A lone array at the end of a line stays in `message`.
- A JSON line over 64 KB is cut and therefore kept with level `unknown`.

## Auto-Detection

With `type: "auto"` the agent looks at the first line of each entry and takes the first format that
fits: Magento, PrestaShop, Shopware, WordPress, PHP, WooCommerce, nginx, Apache, then your own.
Other lines join the `stack_trace` of the entry before them; if there is none, or it is an access
log line, they become entries with level `unknown`.

Name the type where you know it, because some formats look the same:

| Log | `auto` takes it for |
|-----|---------------------|
| PrestaShop (except its exception file), Shopware | `magento` |
| Apache access log, except with the host in front | `nginx` |
| PHP errors in the PHP error log | `wordpress` |

`blazelog parse auto` looks only at the first line of the file and reads all of it as that format.
