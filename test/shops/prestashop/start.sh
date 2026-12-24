#!/bin/bash
# Starts PrestaShop with its log folders and a clock that the driver can move through /state/clock.
set -euo pipefail
install -d -m 755 /logs/apache
install -d -m 777 /state

# Point Apache logs to /logs/apache instead of Docker stdout/stderr.
for conf in /etc/apache2/sites-available/*.conf /etc/apache2/apache2.conf; do
  [ -f "$conf" ] || continue
  sed -i \
    -e 's|ErrorLog /proc/self/fd/2|ErrorLog /logs/apache/error.log|g' \
    -e 's|ErrorLog \${APACHE_LOG_DIR}/error.log|ErrorLog /logs/apache/error.log|g' \
    -e 's|CustomLog /proc/self/fd/1|CustomLog /logs/apache/access.log|g' \
    -e 's|CustomLog \${APACHE_LOG_DIR}/access.log|CustomLog /logs/apache/access.log|g' \
    "$conf"
done
# Ensure Apache error/access logs are explicitly configured in the default vhost.
if ! grep -q '/logs/apache/error.log' /etc/apache2/sites-available/000-default.conf; then
  sed -i 's|</VirtualHost>|  ErrorLog /logs/apache/error.log\n  CustomLog /logs/apache/access.log combined\n</VirtualHost>|' /etc/apache2/sites-available/000-default.conf
fi

gcc -shared -fPIC -O2 -o /usr/local/lib/blz-clock.so /blz/clock.c -ldl
export LD_PRELOAD=/usr/local/lib/blz-clock.so

if [ -d /etc/mysql/conf.d ]; then
  printf '[client]\nskip-ssl\n' > /etc/mysql/conf.d/zz-blz.cnf
fi

# PrestaShop 9's CLI installer removes install/ itself; make docker_run.sh's cleanup tolerant.
sed 's|rm -r |rm -rf |g' /tmp/docker_run.sh > /tmp/blz_run.sh
chmod +x /tmp/blz_run.sh
exec /tmp/blz_run.sh
