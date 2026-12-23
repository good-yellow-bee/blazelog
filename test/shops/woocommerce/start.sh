#!/bin/bash
# Starts the shop with its log folders and with a clock that the driver can move through /state/clock.
set -euo pipefail
install -d -m 755 /logs/apache
install -d -m 755 -o www-data /logs/php
install -d -m 777 /state
gcc -shared -fPIC -O2 -o /usr/local/lib/blz-clock.so /blz/clock.c -ldl
export LD_PRELOAD=/usr/local/lib/blz-clock.so
exec docker-entrypoint.sh apache2-foreground
