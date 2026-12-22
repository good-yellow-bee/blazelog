# Log Formats Guide

BlazeLog supports multiple log formats with automatic detection and intelligent parsing.

---

## Supported Formats

| Type | Description | Auto-Detect |
|------|-------------|-------------|
| [`nginx`, `nginx-access`, `nginx-error`](nginx.md) | Nginx access and error logs | Yes |
| [`apache`, `apache-access`, `apache-error`](apache.md) | Apache access and error logs | Error logs only |
| [`magento`](magento.md) | Magento 2 system/exception logs | Yes |
| [`prestashop`](prestashop.md) | PrestaShop application logs | As Magento |
| [`wordpress`](wordpress.md) | WordPress debug.log | Yes |
| [`woocommerce`](woocommerce.md) | WooCommerce logs | Yes |
| [`shopware`](shopware.md) | Shopware 6 logs | As Magento |
| [`php`](php.md) | PHP error log and PHP-FPM output | Yes, PHP errors as WordPress |
| [`auto`](custom.md) | Automatic detection | - |

---

## Auto-Detection

BlazeLog can automatically detect log formats using the `type: "auto"` setting:

```yaml
# agent.yaml
sources:
  - name: "auto-detect"
    path: "/var/log/app/*.log"
    type: "auto"  # Detect format from content
```

### How It Works

1. The first line of each entry is tested by the built-in parsers, then by your own
2. The first parser that knows the line reads the entry
3. If no parser does, the line belongs to the open entry as a line of its trace; with no open entry,
   or after an access log line, it is kept as an entry with level `unknown`

### Detection Order

1. Magento, 2. PrestaShop, 3. Shopware, 4. WordPress, 5. PHP, 6. WooCommerce, 7. nginx, 8. Apache,
9. your own `parsers`

PrestaShop and Shopware logs look like Magento ones and Apache access logs like nginx ones, so name the type
for these.

---

## Agent Configuration

### Basic Configuration

```yaml
# agent.yaml
sources:
  - name: "nginx-access"
    path: "/var/log/nginx/access.log"
    type: "nginx"
    follow: true  # Tail mode

  - name: "magento-logs"
    path: "/var/www/magento/var/log/*.log"
    type: "magento"
    follow: true
```

### Multiple Sources

```yaml
sources:
  # Web server logs
  - name: "nginx-access"
    path: "/var/log/nginx/access.log"
    type: "nginx"

  - name: "nginx-error"
    path: "/var/log/nginx/error.log"
    type: "nginx-error"
    timezone: "Europe/Warsaw"  # the log names no zone; default: UTC

  # Application logs
  - name: "magento-system"
    path: "/var/www/magento/var/log/system.log"
    type: "magento"

  - name: "magento-exception"
    path: "/var/www/magento/var/log/exception.log"
    type: "magento"
```

### Glob Patterns

```yaml
sources:
  # All log files in directory
  - name: "all-logs"
    path: "/var/log/app/*.log"
    type: "auto"

  # Recursive
  - name: "nested-logs"
    path: "/var/www/**/var/log/*.log"
    type: "auto"
```

---

## Parsed Fields

All log entries include common fields:

| Field | Type | Description |
|-------|------|-------------|
| `timestamp` | time | When the event occurred |
| `level` | string | Log level (debug, info, warning, error, fatal) |
| `message` | string | Main message content |
| `source` | string | Source identifier |
| `type` | string | Log type (nginx, magento, etc.) |
| `raw` | string | Original unparsed line (optional) |
| `file_path` | string | Source file path |
| `line_number` | int | Line number in source file |
| `labels` | map | Custom key-value labels |
| `fields` | map | Format-specific parsed fields |

### Log Levels

| Level | Description |
|-------|-------------|
| `debug` | Debugging information |
| `info` | Informational messages |
| `warning` | Warning conditions |
| `error` | Error conditions |
| `fatal` | Critical/fatal errors |
| `unknown` | Level could not be determined |

---

## CLI Commands

### Parse Single File

```bash
# Auto-detect format
blazectl parse auto /var/log/nginx/access.log

# Explicit format
blazectl parse nginx /var/log/nginx/access.log
blazectl parse magento /var/www/magento/var/log/system.log
```

### Output Formats

```bash
# JSON output
blazectl parse nginx access.log -o json

# Table format
blazectl parse nginx access.log -o table

# Plain text
blazectl parse nginx access.log -o plain
```

### Tail Mode

```bash
# Follow log file
blazectl tail /var/log/nginx/access.log

# With alerts
blazectl tail /var/log/nginx/access.log --alert-rules alerts.yaml
```

---

## Labels

Labels are key-value pairs attached to log entries for filtering:

```yaml
# agent.yaml
labels:
  environment: "production"
  project: "ecommerce"
  server: "web01"

sources:
  - name: "nginx"
    path: "/var/log/nginx/access.log"
    type: "nginx"
```

Use labels in alert rules:

```yaml
# alerts.yaml
rules:
  - name: "Production Errors"
    type: "pattern"
    condition:
      pattern: "error"
    labels:
      environment: "production"  # Only match production logs
```

---

## Format-Specific Guides

- [Nginx Logs](nginx.md) - Access and error log formats
- [Apache Logs](apache.md) - Common and combined formats
- [Magento Logs](magento.md) - Monolog format with multiline support
- [PrestaShop Logs](prestashop.md) - PrestaShop application logs
- [WordPress Logs](wordpress.md) - debug.log and PHP errors
- [WooCommerce Logs](woocommerce.md) - Payment and plugin logs
- [Shopware Logs](shopware.md) - Shopware 6 logs
- [PHP Logs](php.md) - PHP error log and PHP-FPM output
- [Custom Patterns](custom.md) - Auto-detection and custom formats

---

## See Also

- [Alert Rules Reference](../alerts.md) - Create alerts based on parsed fields
- [Configuration Reference](../../CONFIGURATION.md) - Full agent configuration
