# PrestaShop Log Format

BlazeLog parses PrestaShop application logs.

---

## Supported Formats

### PrestaShop Log Format

PrestaShop uses a similar Monolog-style format:

```
[YYYY-MM-DD HH:MM:SS] channel.LEVEL: message {context} [extra]
```

Example:
```
[2024-01-15 10:30:00] prestashop.ERROR: Cart rule validation failed {"cart_rule_id":42} []
```

PrestaShop 9 writes the time with its zone:

```
[2026-01-15T10:30:00.405560+01:00] app.ERROR: Error message [] []
```

Older versions write the local time of the shop without a zone: set `timezone` of the source,
else it is read as UTC.

### Exception File

`<YYYYMMDD>_exception.log`, in all versions with local time and no zone:

```
*ERROR* 	v8.2.9	2026/01/15 - 10:30:00: Error message at line 2 in file src/File.php
```

Letters written for HTML (`&oacute;`) are put back in `message` and `stack_trace`.

---

## Log Files

| File | Purpose |
|------|---------|
| `var/logs/prod.log` | Production logs, 1.7 and 8.0 |
| `var/logs/prod-<date>.log` | Production logs since 8.1, a new file every day |
| `var/logs/<YYYYMMDD>_exception.log` | Exceptions of the classic part of the shop |
| `var/logs/dev.log` | Development logs |
| `var/logs/*.log` | Various module logs |

"Advanced Parameters > Logs" shows the database table `ps_log`, which is not read.

### Default Locations

| Version | Path |
|---------|------|
| PrestaShop 1.7+ | `/var/www/prestashop/var/logs/` |
| PrestaShop 1.6 | `/var/www/prestashop/log/` |
| Docker | `/var/www/html/var/logs/` |

---

## Agent Configuration

```yaml
# agent.yaml
sources:
  # Production log
  - name: "prestashop-prod"
    path: "/var/www/prestashop/var/logs/prod.log"
    type: "prestashop"
    timezone: "Europe/Warsaw"  # for versions before 9
    follow: true

  # All logs
  - name: "prestashop-all"
    path: "/var/www/prestashop/var/logs/*.log"
    type: "prestashop"
    timezone: "Europe/Warsaw"
    follow: true

labels:
  project: "prestashop-store"
  environment: "production"
```

---

## Parsed Fields

| Field | Type | Description |
|-------|------|-------------|
| `channel` | string | Log channel |
| `prestashop_level` | string | Original level |
| `context` | object | Structured context |
| `extra` | array | Extra data |
| `is_exception` | bool | The context holds an exception |
| `prestashop_version` | string | Version (exception file) |
| `exception_class` | string | Class of the outer exception (from `context.exception`) |
| `exception_file`, `exception_line` | string, int | Place of the error |
| `stack_trace` | string | Trace and previous exceptions; `message` holds the whole text of the exception |

### Log Level Mapping

| PrestaShop Level | BlazeLog Level |
|------------------|----------------|
| DEBUG | `debug` |
| INFO, NOTICE | `info` |
| WARNING | `warning` |
| ERROR | `error` |
| CRITICAL, ALERT, EMERGENCY | `fatal` |

---

## Alert Rules

### Critical Errors

```yaml
- name: "PrestaShop Critical"
  description: "Critical error in PrestaShop"
  type: "pattern"
  condition:
    pattern: "CRITICAL|EMERGENCY"
    log_type: "prestashop"
  severity: "critical"
  notify:
    - "slack"
    - "email"
  cooldown: "5m"
```

### Database Errors

```yaml
- name: "PrestaShop Database Error"
  description: "Database connection or query error"
  type: "pattern"
  condition:
    pattern: "SQLSTATE|PDOException|database"
    case_sensitive: false
    log_type: "prestashop"
  severity: "critical"
  notify:
    - "slack"
    - "email"
  cooldown: "5m"
```

### Payment Issues

```yaml
- name: "Payment Error"
  description: "Payment processing failure"
  type: "pattern"
  condition:
    pattern: "payment|PayPal|Stripe|transaction failed"
    case_sensitive: false
    log_type: "prestashop"
  severity: "critical"
  notify:
    - "slack"
    - "email"
  cooldown: "5m"
```

### Order Errors

```yaml
- name: "Order Error"
  description: "Order processing failure"
  type: "pattern"
  condition:
    pattern: "order.*error|cart.*error|checkout.*fail"
    case_sensitive: false
    log_type: "prestashop"
  severity: "high"
  notify:
    - "slack"
  cooldown: "5m"
```

### Module Errors

```yaml
- name: "Module Error"
  description: "Module execution error"
  type: "pattern"
  condition:
    pattern: "module.*error|hook.*error"
    case_sensitive: false
    log_type: "prestashop"
  severity: "medium"
  notify:
    - "slack"
  cooldown: "15m"
```

### High Error Rate

```yaml
- name: "PrestaShop Error Spike"
  description: "High rate of errors"
  type: "threshold"
  condition:
    field: "level"
    value: "error"
    threshold: 30
    window: "5m"
    log_type: "prestashop"
  severity: "high"
  notify:
    - "slack"
```

---

## PrestaShop Configuration

### Enable Debug Mode

```php
// config/defines.inc.php
define('_PS_MODE_DEV_', true);
```

Or in Back Office: **Advanced Parameters → Performance → Debug mode**.

### Increase Log Detail

```php
// In custom module
PrestaShopLogger::addLog('Message', 1, null, 'Object', $id);
```

Log severities:
- 1 = Informative only
- 2 = Warning
- 3 = Error
- 4 = Major issue (crash)

---

## See Also

- [Log Formats Overview](README.md)
- [Alert Rules Reference](../alerts.md)
- [Troubleshooting Guide](../../TROUBLESHOOTING.md)
