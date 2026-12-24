#!/bin/sh
# Starts PHP-FPM and nginx with clock preload; nginx runs as PID 1 so SIGUSR1 reopens its logs.
set -eu
mkdir -p /logs/nginx /logs/php /state /var/www/html/var/log /var/www/html/var/cache
chmod 777 /state || true
export LD_PRELOAD=/usr/local/lib/blz-clock.so
/usr/local/sbin/php-fpm &
exec /usr/sbin/nginx -e /logs/nginx/error.log -c /blz/nginx.conf -g 'daemon off;'
