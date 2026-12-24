#!/bin/bash
# Starts nginx, Apache or PHP-FPM with its log folders and with a clock that the driver can move
# through /state/clock.
set -euo pipefail
install -d -m 777 /state
install -m 666 /dev/null /state/caused.jsonl.new
mv -n /state/caused.jsonl.new /state/caused.jsonl
install -d -m 755 /logs/web /logs/fpm
if [ "$1" != nginx ]; then # this image has a compiler and the user www-data of PHP
    install -d -m 755 -o www-data /logs/php
    gcc -shared -fPIC -O2 -o "/state/blz-clock-$1.so" /blz-clock.c -ldl
fi

case "$1" in
nginx)
    for _ in $(seq 60); do [ -f /state/blz-clock-fpm.so ] && break; sleep 1; done
    sed "s/@FORMAT@/${ACCESS_FORMAT:?}/" /blz/nginx.conf > /tmp/nginx.conf
    LD_PRELOAD=/state/blz-clock-fpm.so exec nginx -c /tmp/nginx.conf -g 'daemon off;'
    ;;
apache)
    apache2 -v | grep -q "Apache/${APACHE_VERSION:?} " || { echo "the image is not Apache $APACHE_VERSION" >&2; apache2 -v >&2; exit 1; }
    export LD_PRELOAD=/state/blz-clock-apache.so APACHE_LOG_DIR=/logs/web
    exec apache2-foreground
    ;;
fpm)
    # As logrotate does after a rename: tell PHP-FPM to open its log again.
    (
        seen=
        while sleep 1; do
            now=$(stat -c %i /logs/fpm/php-fpm.log 2>/dev/null) || continue
            [ -z "$seen" ] || [ "$now" = "$seen" ] || kill -USR1 "$(cat /tmp/fpm.pid)" || echo "the PHP-FPM log was not reopened" >&2
            seen=$now
        done
    ) &
    # PHP-FPM makes its log for root alone; the administrator lets the agent read it.
    [ -f /logs/fpm/php-fpm.log ] || install -m 644 /dev/null /logs/fpm/php-fpm.log
    /blz/fpm.sh start
    exec sleep infinity # PHP-FPM can be stopped without the container
    ;;
esac
