# Captured log samples

Real log lines per format and version, read by `go test ./test/bench/samples` through the agent's
own collector. All of them come from throwaway shops and test containers with invented errors.

- `<sample>.txt`: the log as the program wrote it. Changed only so: container addresses became
  `192.0.2.10`, start-up lines without a date, most debug lines and what a CGI script wrote by itself were left out.
- `<sample>.json`: what the agent should make of it. `lines` are the first and last line of an entry,
  `time` is in UTC, `class`, `file` and `line` belong to the outer exception. `zone` is the zone of a
  shop whose log names none, given to the agent as `timezone`.
- `known-failures.list`: checks that fail today, as `<sample>/<check>`. A check that starts to pass
  must be taken off.

| Check | Question |
|---|---|
| entries | one entry per error, with all its lines and no other ones? |
| time | the right moment in UTC? |
| level | the right level? |
| origin | `exception_class`, `exception_file` and `exception_line` filled? |

`type` is the closest type the agent has today. A new type (for example for WooCommerce or PHP)
changes it in the sample files.

The Magento samples were written by Magento's own logger classes, without a shop.

## Capture

These scripts made the Magento, nginx and Apache 2.4.57 samples. The other samples were copied by
hand from throwaway containers; `shop.sh` captures the older shop versions the same way.

```bash
test/bench/samples/capture/magento.sh /tmp/capture/magento
test/bench/samples/capture/web.sh /tmp/capture/web
test/bench/samples/capture/shop.sh prestashop-8.0.5 /tmp/capture/prestashop
```
