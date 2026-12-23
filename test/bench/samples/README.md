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

`magento.sh` made the Magento samples, `web.sh` those of nginx and Apache 2.4.57, and `shop.sh` those of
WordPress 6.4 with WooCommerce 8.9, PrestaShop 1.7.8.11 and 8.0.5, and Shopware 6.6.10.34. The last one
needs a local image, named in `SHOPWARE_IMAGE`. All other samples were copied by hand from throwaway
containers.

```bash
test/bench/samples/capture/magento.sh /tmp/capture/magento
test/bench/samples/capture/web.sh /tmp/capture/web
test/bench/samples/capture/shop.sh prestashop-8.0.5 /tmp/capture/prestashop
```
