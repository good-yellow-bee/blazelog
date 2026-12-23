# PHP Logs

```yaml
# agent.yaml
sources:
  - name: "php-errors"
    type: "php"
    path: "/var/log/php_errors.log"  # error_log in php.ini

  - name: "php-fpm"
    type: "php"
    path: "/var/log/php8.4-fpm.log"
    timezone: "Europe/Warsaw"  # the PHP-FPM log names no zone
```

PHP-FPM creates its own log for root alone (mode `0600`). Give the agent's user read access, also
in logrotate (`create 0640 root <group>`), or the agent reports `permission denied` in its log and
reads nothing from it.

Without `error_log`, PHP writes to the log of the web server: use [`nginx-error`](nginx.md) or
[`apache-error`](apache.md).

## Formats

**PHP error log**, which names its zone:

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

PHP-FPM wraps each line of a message by itself. Lines of the same worker within a second of a PHP
message become its `stack_trace`, unless they look like a new record.

**PHP-FPM in a container** (`decorate_workers_output = no`), whose output is saved to a file:

```
NOTICE: PHP message: PHP Warning:  text in /var/www/a.php on line 5
192.0.2.10 -  15/Jan/2026:10:30:00 +0000 "GET /index.php" 200
```

The first of these lines has no time: such entries get the time of reading.

## Fields

| Field | Type | Description |
|-------|------|-------------|
| `php_file`, `php_line` | string | Place of the error, if the message names one |
| `timezone` | string | Zone named in the log |
| `pool` | string | PHP-FPM pool |
| `remote_addr`, `remote_user`, `method`, `request_uri` | string | PHP-FPM access log |
| `status` | int | PHP-FPM access log |

| In the log | Level |
|------------|-------|
| PHP Fatal error, Parse error, Recoverable fatal error | `fatal` |
| PHP Error | `error` |
| PHP Warning, Deprecated | `warning` |
| PHP Notice, Strict Standards | `info` |
| PHP-FPM ALERT, ERROR, WARNING, NOTICE, DEBUG | `fatal`, `error`, `warning`, `info`, `debug` |
| WordPress database error | `error` |
| own text from `error_log()` | `unknown` in the error log, `info` in PHP-FPM output |
| PHP-FPM access log | [by HTTP status](README.md#levels-by-http-status) |

Limits:

- Plain text that a program writes to stderr right after a PHP message of the same PHP-FPM worker
  joins that message.
- If one exception caused another, `php_file` and `php_line` are those of the first one named in the
  message.
