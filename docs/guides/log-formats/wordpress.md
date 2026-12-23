# WordPress Logs

```yaml
# agent.yaml
sources:
  - name: "wordpress"
    type: "wordpress"
    path: "/var/www/html/wp-content/debug.log"
```

If PHP errors go to a file of their own, add a source with type [`php`](php.md). WooCommerce writes
[its own logs](woocommerce.md).

## Switch the Log On

WordPress writes no `debug.log` by default:

```php
// wp-config.php
define('WP_DEBUG', true);
define('WP_DEBUG_LOG', '/var/log/wordpress/debug.log'); // or true for wp-content/debug.log
define('WP_DEBUG_DISPLAY', false); // hide errors from visitors
```

A path outside the web root keeps the file from being downloaded. PHP must be able to write there;
set the same `path` in `agent.yaml`.

## Format

```
[15-Jan-2026 10:30:00 UTC] PHP Fatal error:  Uncaught Error: Call to undefined function foo() in /var/www/html/a.php:3
Stack trace:
#0 {main}
  thrown in /var/www/html/a.php on line 3
[15-Jan-2026 10:30:00 UTC] PHP Notice:  Undefined variable $foo in /var/www/html/a.php on line 42
```

The zone in the log counts. If it is missing or does not exist, `timezone` of the source does.

| Field | Type | Description |
|-------|------|-------------|
| `source_type` | string | `php`, `wordpress_database`, `wordpress` or `unknown` |
| `timezone` | string | Zone named in the log |
| `php_file`, `php_line` | string | Place of the error, if the message names one |

| In the log | Level |
|------------|-------|
| PHP Fatal error, Parse error, Recoverable fatal error | `fatal` |
| PHP Error, WordPress database error | `error` |
| PHP Warning, Deprecated | `warning` |
| PHP Notice, Strict Standards, other text that starts with "WordPress" | `info` |
| own text from `error_log()` | `unknown` |

Limit: if one exception caused another, `php_file` and `php_line` are those of the first one named
in the message.
