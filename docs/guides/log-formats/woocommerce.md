# WooCommerce Logs

WooCommerce's own logs hold payment and plugin errors that never reach WordPress's debug.log.

```yaml
# agent.yaml
sources:
  - name: "woocommerce"
    type: "woocommerce"
    path: "/var/www/html/wp-content/uploads/wc-logs/*.log"  # picks up new files
```

`timezone` is not needed: the log names its zone.

WooCommerce writes one file per source and day. If "WooCommerce > Status > Logs > Settings" stores
logs in the database, there is no file to read. A crash is written both to `fatal-errors-*.log`
here and to the PHP or WordPress log, so collecting both counts it twice.

Example:

```
2026-01-15T10:30:00+00:00 ERROR Payment declined CONTEXT: {"order_id":12}
```

`CONTEXT` may be missing, and the message may span lines.

| Field | Type | Description |
|-------|------|-------------|
| `woocommerce_level` | string | Level as written |
| `context` | object | The JSON after `CONTEXT:` |
| `context_text` | string | The same as text, if it is not valid JSON, as in an entry cut for its length |
| `php_file`, `php_line` | string | Place of the error, if the message names one |
| `stack_trace` | string | Further lines of the message, else the backtrace from the context |

Levels: [Levels of the Shops](README.md#levels-of-the-shops).

Limit: a backtrace that is not a list of lines of text stays only in `context`.
