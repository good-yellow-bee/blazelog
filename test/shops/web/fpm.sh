#!/bin/sh
# Starts or stops the two PHP-FPM of the container: one with a log file, one that writes to stderr.
set -eu
# wait_until <test> <what>: PHP-FPM that does not start or stop must not hang the trial.
wait_until() {
    n=0
    until eval "$1"; do
        n=$((n + 1))
        [ "$n" -le 300 ] || { echo "$2" >&2; exit 1; }
        sleep 0.1
    done
}
case "$1" in
start)
    export LD_PRELOAD=/state/blz-clock-fpm.so
    php-fpm -y /blz/php-fpm.conf -g /tmp/fpm.pid &
    # As Docker would keep it: stderr in a file.
    php-fpm -y /blz/php-fpm-docker.conf -g /tmp/fpm-docker.pid 2>>/logs/fpm/stderr.log &
    wait_until '[ -e /tmp/fpm.pid ] && [ -e /tmp/fpm-docker.pid ]' 'PHP-FPM did not start'
    ;;
stop)
    kill -QUIT "$(cat /tmp/fpm.pid)" "$(cat /tmp/fpm-docker.pid)"
    wait_until '[ ! -e /tmp/fpm.pid ] && [ ! -e /tmp/fpm-docker.pid ]' 'PHP-FPM did not stop'
    ;;
esac
