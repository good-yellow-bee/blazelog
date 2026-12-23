#!/bin/sh
# Starts or stops the two PHP-FPM of the container: one with a log file, one that writes to stderr.
set -eu
case "$1" in
start)
    export LD_PRELOAD=/state/blz-clock-fpm.so
    php-fpm -y /blz/php-fpm.conf -g /tmp/fpm.pid &
    # As Docker would keep it: stderr in a file.
    php-fpm -y /blz/php-fpm-docker.conf -g /tmp/fpm-docker.pid 2>>/logs/fpm/stderr.log &
    while [ ! -e /tmp/fpm.pid ] || [ ! -e /tmp/fpm-docker.pid ]; do sleep 0.1; done
    ;;
stop)
    kill -QUIT "$(cat /tmp/fpm.pid)" "$(cat /tmp/fpm-docker.pid)"
    while [ -e /tmp/fpm.pid ] || [ -e /tmp/fpm-docker.pid ]; do sleep 0.1; done
    ;;
esac
