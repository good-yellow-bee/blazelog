# PrestaShop Logs

```yaml
# agent.yaml
sources:
  - name: "prestashop"
    type: "prestashop"
    path: "/var/www/html/var/logs/*.log"  # picks up the files of each new day
    timezone: "Europe/Warsaw"  # zone of the shop
```

`timezone` is needed in all versions: PrestaShop 9 names the zone in `prod-<date>.log`, but not in
its exception file.

| File | Content |
|------|---------|
| `var/logs/prod.log` | Production log, 1.7 and 8.0 |
| `var/logs/prod-<date>.log` | Production log since 8.1, a new file every day |
| `var/logs/dev.log` | Log in debug mode |
| `var/logs/<YYYYMMDD>_exception.log` | Exceptions of the classic part of the shop |

"Advanced Parameters > Logs" shows the database table `ps_log`, which is not read.

## Production Log

```
[2026-01-15 10:30:00] app.ERROR: Cart rule validation failed {"cart_rule_id":42} []
[2026-01-15T10:30:00.405560+01:00] app.ERROR: Error message [] []
```

The second line is from PrestaShop 9. Fields, limits and JSON lines: [Monolog](README.md#monolog).
Levels: [Levels of the Shops](README.md#levels-of-the-shops). `uri` and `method` from the context
become fields of their own.

## Exception File

```
*ERROR* 	v8.2.9	2026/01/15 - 10:30:00: Error message at line 2 in file src/File.php
```

| Field | Type | Description |
|-------|------|-------------|
| `prestashop_level` | string | Level as written |
| `prestashop_version` | string | Version of the shop |
| `exception_file`, `exception_line` | string, int | Place of the error |

Letters written for HTML (`&oacute;`) are put back in `message` and `stack_trace`.
