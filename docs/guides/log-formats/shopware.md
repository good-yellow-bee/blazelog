# Shopware Logs

For Shopware 6.

```yaml
# agent.yaml
sources:
  - name: "shopware"
    type: "shopware"
    path: "/var/www/html/var/log/*.log"  # picks up the file of each new day
```

`timezone` is not needed: the log names its zone.

| File | Content |
|------|---------|
| `var/log/prod-<date>.log` | Production log, a new file every day |
| `var/log/elasticsearch_prod-<date>.log` | Search |
| `var/log/dev.log` | Development mode |

A container setup can send the log to its output instead of a file.

Example:

```
[2026-01-15T10:30:00.123456+00:00] request.CRITICAL: Uncaught PHP Exception ... {"exception":"[object] (App\\Boom(code: 0): text at /var/www/html/src/Boom.php:51)"} []
```

Fields, limits and JSON lines: [Monolog](README.md#monolog). Levels:
[Levels of the Shops](README.md#levels-of-the-shops).

One failed page can write two entries, because Shopware also fails to render its error page.
