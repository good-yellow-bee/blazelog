#!/bin/sh
# Starts PHP-FPM and nginx with clock preload; nginx runs as PID 1 so SIGUSR1 reopens its logs.
set -eu
mkdir -p /logs/nginx /logs/php
export LD_PRELOAD=/usr/local/lib/blz-clock.so
php-fpm -y /blz/php-fpm.conf &
exec /usr/sbin/nginx -e /logs/nginx/error.log -c /blz/nginx.conf -g 'daemon off;'
