# Your Own Log Format

Describe the format under `parsers` and use its name as the `type` of a source.

```yaml
# agent.yaml
parsers:
  # 2026-01-15 10:30:00 ERROR Something failed
  - name: "myapp"
    pattern: '^(?P<timestamp>\S+ \S+) (?P<level>\w+) (?P<message>.*)$'
    timestamp_format: "2006-01-02 15:04:05"
    level_field: "level"
    message_field: "message"

  # {"timestamp":"2026-01-15T10:30:00Z","level":"error","message":"Something failed"}
  - name: "myapp-json"
    json_mode: true
    level_field: "level"
    message_field: "message"

sources:
  - name: "myapp"
    type: "myapp"
    path: "/var/log/myapp/*.log"
    timezone: "Europe/Warsaw"  # for times that name no zone (default: UTC)

  - name: "myapp-json"
    type: "myapp-json"
    path: "/var/log/myapp-json/*.log"
```

Every named group of the pattern, or every key of the JSON object, becomes a field. The entries are
stored with `type` `unknown`; find them by their `source`.

| Setting | Default | Description |
|---------|---------|-------------|
| `name` | required | Must not be a built-in type or `auto` |
| `pattern` | required without `json_mode` | [Go regular expression](https://pkg.go.dev/regexp/syntax) with named groups |
| `json_mode` | `false` | One JSON object per line |
| `start_pattern` | `pattern`, or `{` for JSON | Matches the first line of an entry; other lines become its `stack_trace` |
| `timestamp_field` | `timestamp` | Group or key with the time |
| `timestamp_format` | RFC 3339 | [Go layout](https://pkg.go.dev/time#pkg-constants): the date `2006-01-02 15:04:05` written your way. In JSON, a number is read as Unix seconds |
| `level_field` | none | Group or key with the level; without it every entry has `default_level` |
| `level_mapping` | none | Your level names, in any letter case, to BlazeLog's, such as `SEVERE: "error"`. Targets are `debug`, `info`, `warning`, `error`, `fatal`, `unknown` or an alias such as `warn`; another one stops the agent at start |
| `default_level` | `info` | For levels that are not known: `debug`, `info`, `warning`, `error`, `fatal`, `unknown` or an alias such as `warn`; another one stops the agent at start |
| `message_field` | none | Group or key with the message; without it `message` stays empty |
| `labels` | none | Labels for every parsed entry of this format |

Known level names, in any case: debug, trace, info, notice, warn, warning, error, err, fatal,
critical, crit, alert, emergency, emerg. A line whose time does not fit `timestamp_format` is not
parsed: its text is kept in `raw` and its first line in `message`, with the time of reading and level
`unknown`, but without the format's fields and `labels`.

## Without a Format

Text that nobody described can be collected with [`type: "auto"`](README.md#auto-detection). Lines
that fit no known format, such as syslog, are kept whole in `message` and `raw`, with the time of
reading and level `unknown`.
