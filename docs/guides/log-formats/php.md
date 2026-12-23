# PHP Log Format

BlazeLog parses the PHP error log and PHP-FPM output with `type: "php"`.

---

## Supported Formats

**PHP error log** (`error_log` in php.ini):
```
[15-Jan-2026 10:30:00 Europe/Warsaw] PHP Fatal error:  Uncaught Exception: text in /var/www/a.php:3
Stack trace:
#0 {main}
  thrown in /var/www/a.php on line 3
```

**PHP-FPM log**, also with the output of its workers (`catch_workers_output = yes`):
```
[15-Jan-2026 10:30:00] NOTICE: fpm is running, pid 1
[15-Jan-2026 10:30:00] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  Uncaught Exception: text in /var/www/a.php:3"
[15-Jan-2026 10:30:00] WARNING: [pool www] child 7 said into stderr: "Stack trace:"
[15-Jan-2026 10:30:00] WARNING: [pool www] child 7 said into stderr: "#0 {main}"
```

PHP-FPM wraps each line of a message by itself (`decorate_workers_output = yes`, the default). The
lines after a PHP message become its `stack_trace`, as long as they come from the same worker within
a second and don't look like a new record. Plain text that a program writes to stderr right after a
PHP message can't be told apart and joins it too.

**PHP-FPM in a container** (`decorate_workers_output = no`), whose output is saved to a file:
```
NOTICE: PHP message: PHP Warning:  text in /var/www/a.php on line 5
192.0.2.10 -  15/Jan/2026:10:30:00 +0000 "GET /index.php" 200
```

### Time

- The error log names its zone, and that zone counts.
- The PHP-FPM log names none: set `timezone` of the source, else it is read as UTC.
- Messages of PHP-FPM workers without the wrapping have no time at all: they get the time of reading.

---

## Agent Configuration

```yaml
# agent.yaml
sources:
  - name: "php-errors"
    type: "php"
    path: "/var/log/php_errors.log"

  - name: "php-fpm"
    type: "php"
    path: "/var/log/php8.4-fpm.log"
    timezone: "Europe/Warsaw"
```

Without `error_log`, PHP writes to the log of the web server: use
[`nginx-error`](nginx.md) or [`apache-error`](apache.md).

---

## Parsed Fields

| Field | Type | Description |
|-------|------|-------------|
| `php_file`, `php_line` | string | Place of the error, if the message names one |
| `timezone` | string | Zone named in the log |
| `pool` | string | PHP-FPM pool |
| `stack_trace` | string | Lines after the first one |
| `remote_addr`, `remote_user`, `method`, `request_uri`, `status` | | PHP-FPM access log |

| Level in the log | BlazeLog Level |
|------------------|----------------|
| PHP Fatal error, Parse error, Recoverable fatal error | `fatal` |
| PHP Warning, Deprecated | `warning` |
| PHP Notice, Strict Standards | `info` |
| PHP-FPM ALERT, ERROR, WARNING, NOTICE, DEBUG | `fatal`, `error`, `warning`, `info`, `debug` |
| WordPress database error | `error` |
| own text from `error_log()` without a level | `unknown` in the error log, `info` in PHP-FPM output |
| PHP-FPM access log | by HTTP status, as for nginx |

---

## See Also

- [Log Formats Overview](README.md)
- [Configuration Reference](../../CONFIGURATION.md)
