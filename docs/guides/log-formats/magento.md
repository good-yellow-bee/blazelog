# Magento Logs

```yaml
# agent.yaml
sources:
  - name: "magento"
    type: "magento"
    path: "/var/www/html/var/log/*.log"
```

`timezone` is not needed: Magento writes UTC.

| File | Content |
|------|---------|
| `var/log/system.log` | General messages |
| `var/log/exception.log` | Exceptions |
| `var/log/cron.log` | Errors of cron jobs, which stand in no other file |
| `var/log/debug.log` | Debug messages, if switched on |
| other files in `var/log` | What modules write; text in another format gets level `unknown` |

The reports in `var/report/` have a format of their own and are not read.

Example:

```
[2026-01-15T10:30:00.123456+00:00] main.INFO: Order placed {"order_id":12345} []
```

Fields, limits and JSON lines: [Monolog](README.md#monolog). Levels:
[Levels of the Shops](README.md#levels-of-the-shops).

An exception that Magento writes only as text, as in `system.log`, has its trace in `stack_trace`,
but no `is_exception`, class, file or line.
