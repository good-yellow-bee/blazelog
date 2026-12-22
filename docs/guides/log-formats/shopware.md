# Shopware Log Format

BlazeLog parses the logs of Shopware 6 with `type: "shopware"`.

---

## Supported Formats

```
[YYYY-MM-DDTHH:MM:SS.ffffff+HH:MM] channel.LEVEL: message {context} [extra]
```

Example:
```
[2026-01-15T10:30:00.123456+00:00] request.CRITICAL: Uncaught PHP Exception ... {"exception":"[object] (App\\Boom(code: 0): text at /var/www/html/src/Boom.php:51)"} []
```

JSON lines, one object per entry as Monolog writes them, are read too.

---

## Log Files

| File | Purpose |
|------|---------|
| `var/log/prod-<date>.log` | Production log, a new file every day |
| `var/log/elasticsearch_prod-<date>.log` | Search |
| `var/log/dev.log` | Development mode |

A container setup can send the log to its output instead of a file.

---

## Agent Configuration

```yaml
# agent.yaml
sources:
  - name: "shopware"
    type: "shopware"
    path: "/var/www/html/var/log/*.log"  # picks up the file of each new day
```

The log names its time zone, so `timezone` is not needed.

---

## Parsed Fields

| Field | Type | Description |
|-------|------|-------------|
| `channel` | string | Log channel (`request`, `console`, `app`, ...) |
| `shopware_level` | string | Original level |
| `context` | object | Structured context |
| `extra` | object or array | Extra data |
| `is_exception` | bool | The context holds an exception |
| `exception_class` | string | Class of the outer exception |
| `exception_file` | string | File in which it was thrown |
| `exception_line` | int | Line in that file |
| `stack_trace` | string | Trace and previous exceptions; `message` holds the whole text of the exception |

| Level in the log | BlazeLog Level |
|------------------|----------------|
| DEBUG | `debug` |
| INFO, NOTICE | `info` |
| WARNING | `warning` |
| ERROR | `error` |
| CRITICAL, ALERT, EMERGENCY | `fatal` |

One failed page can write two entries, because Shopware also fails to render its error page.

---

## See Also

- [Log Formats Overview](README.md)
- [Configuration Reference](../../CONFIGURATION.md)
