# WooCommerce Log Format

BlazeLog parses WooCommerce's own logs with `type: "woocommerce"`: payment and plugin errors
that never reach WordPress's debug.log.

---

## Supported Formats

```
YYYY-MM-DDTHH:MM:SS+00:00 LEVEL message CONTEXT: {json}
```

Example:
```
2026-01-15T10:30:00+00:00 ERROR Payment declined CONTEXT: {"order_id":12}
```

`CONTEXT` may be missing, and the message may span lines.

---

## Log Files

`wp-content/uploads/wc-logs/<source>-<date>-<hash>.log`, one file per source and day.

If "WooCommerce > Status > Logs > Settings" stores logs in the database, there is no file to
read. A crash is written both to `fatal-errors-*.log` here and to the PHP or WordPress log, so
collecting both counts it twice.

---

## Agent Configuration

```yaml
# agent.yaml
sources:
  - name: "woocommerce"
    type: "woocommerce"
    path: "/var/www/html/wp-content/uploads/wc-logs/*.log"  # picks up new files
```

The log names its time zone, so `timezone` is not needed.

---

## Parsed Fields

| Field | Type | Description |
|-------|------|-------------|
| `woocommerce_level` | string | Original level |
| `context` | object | The JSON after `CONTEXT:` |
| `context_text` | string | The same as text, if it is not valid JSON, as in an entry cut for its length |
| `php_file`, `php_line` | string | Place of the error, if the message names one |
| `stack_trace` | string | Further lines of the message, else the backtrace from the context, if it is a list of lines |

| Level in the log | BlazeLog Level |
|------------------|----------------|
| DEBUG | `debug` |
| INFO, NOTICE | `info` |
| WARNING | `warning` |
| ERROR | `error` |
| CRITICAL, ALERT, EMERGENCY | `fatal` |

---

## See Also

- [Log Formats Overview](README.md)
- [Configuration Reference](../../CONFIGURATION.md)
