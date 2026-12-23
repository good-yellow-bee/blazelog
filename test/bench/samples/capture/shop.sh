#!/bin/bash
# shop.sh <woocommerce|prestashop-1.7.8.11|prestashop-8.0.5|shopware-6.6.10.34> <out folder>
# Starts one throwaway shop, causes errors in it, copies its logs and removes it.
set -euo pipefail
shop=$1
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$2"
out=$(cd "$2" && pwd)
name=blz-bench-shop-$$

cleanup() {
  docker rm -fv "$name" "$name-db" >/dev/null 2>&1 || true
  docker volume rm "$name" >/dev/null 2>&1 || true
  docker network rm "$name" >/dev/null 2>&1 || true
}

run() { docker run -d --name "$name" --network "$name" "$@" >/dev/null; }

inside() { docker exec "$name" "$@"; }

get() { inside curl -sL -o /dev/null -w '%{http_code} %{url_effective}\n' "$1"; }

wait_for() { # seconds, command
  local limit=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    if ((SECONDS > limit)); then echo "gave up waiting: $*" >&2; docker logs --tail 20 "$name" >&2; exit 1; fi
    sleep 2
  done
}

woocommerce() {
  local wp_env=(-e WORDPRESS_DB_HOST=db -e WORDPRESS_DB_USER=root -e WORDPRESS_DB_PASSWORD=throwaway -e WORDPRESS_DB_NAME=shop
    -e WORDPRESS_DEBUG=1 -e "WORDPRESS_CONFIG_EXTRA=define('WP_DEBUG_LOG', true); define('WP_DEBUG_DISPLAY', false);")
  local wp=(docker run --rm --network "$name" --user 33:33 -v "$name:/var/www/html" "${wp_env[@]}" wordpress:cli-php8.3 wp)
  docker volume create "$name" >/dev/null
  run -v "$name:/var/www/html" "${wp_env[@]}" wordpress:6.4-php8.3-apache
  wait_for 60 inside test -f /var/www/html/wp-config.php
  "${wp[@]}" core install --url=http://localhost --title=Shop --admin_user=admin --admin_password=throwaway123 \
    --admin_email=admin@example.com --skip-email
  "${wp[@]}" plugin install woocommerce --version=8.9.3 --activate
  inside mkdir -p /var/www/html/wp-content/mu-plugins
  inside rm -f /var/www/html/wp-content/debug.log
  docker cp "$here/woocommerce.php" "$name:/var/www/html/wp-content/mu-plugins/bench.php"
  for kind in fatal lines warning database logger; do get "http://localhost/?bench=$kind"; done
  docker cp "$name:/var/www/html/wp-content/debug.log" "$out/debug.log"
  inside sh -c 'cat /var/www/html/wp-content/uploads/wc-logs/fatal-errors-*.log' > "$out/fatal.log"
  inside sh -c 'cat /var/www/html/wp-content/uploads/wc-logs/bench-gateway-*.log' > "$out/gateway.log"
}

prestashop() { # image tag
  run -e DB_SERVER=db -e DB_NAME=shop -e DB_PASSWD=throwaway -e PS_INSTALL_AUTO=1 -e PS_DOMAIN=localhost -e PS_COUNTRY=PL \
    -e PS_FOLDER_ADMIN=admin1 -e PS_FOLDER_INSTALL=install1 -e ADMIN_MAIL=admin@example.com -e ADMIN_PASSWD=throwaway123 \
    "prestashop/prestashop:$1"
  wait_for 300 inside curl -sf -o /dev/null http://localhost/index.php
  inside mkdir -p override/controllers/front
  docker cp "$here/prestashop.php" "$name:/var/www/html/override/controllers/front/IndexController.php"
  inside sh -c 'rm -f var/cache/*/class_index.php'
  get "http://localhost/?bench=shop"
  get "http://localhost/?bench=php"
  inside sh -c 'su -s /bin/sh www-data -c "php bin/console bench:missing --env=prod"' || true # it logs this error
  inside sh -c 'cat var/logs/prod*.log' > "$out/prod.log"
  inside sh -c 'cat var/logs/*_exception.log' > "$out/exception.log"
}

shopware() {
  # SHOPWARE_IMAGE: a local image with the code of Shopware 6.6.10.34, serving port 8000; it is not pulled or built here.
  run --pull never -e APP_ENV=prod -e APP_URL=http://localhost:8000 -e APP_SECRET=throwaway-0123456789abcdef0123456789abcdef \
    -e INSTANCE_ID=throwaway -e DATABASE_URL=mysql://root:throwaway@db:3306/shop -e MAILER_DSN=null://null \
    -e SHOPWARE_HTTP_CACHE_ENABLED=0 -e SHOPWARE_DISABLE_UPDATE_CHECK=1 "${SHOPWARE_IMAGE:?}"
  inside php -d memory_limit=1G bin/console system:install --force --basic-setup --shop-name=Shop --shop-email=shop@example.com \
    --shop-locale=en-GB --shop-currency=EUR
  wait_for 60 inside curl -sf -o /dev/null http://localhost:8000/
  sql() { docker exec "$name-db" mariadb -uroot -pthrowaway shop -e "$1"; }
  sql 'RENAME TABLE category_translation TO category_translation_away'
  get http://localhost:8000/
  sql 'RENAME TABLE category_translation_away TO category_translation'
  inside php bin/console bench:missing || true # it logs this error
  inside sh -c 'cat var/log/prod-*.log' > "$out/prod.log"
}

trap cleanup EXIT
docker network create "$name" >/dev/null
docker run -d --name "$name-db" --network "$name" --network-alias db -e MARIADB_ROOT_PASSWORD=throwaway \
  -e MARIADB_DATABASE=shop mariadb:11.4 --innodb-buffer-pool-size=128M >/dev/null
wait_for 90 docker exec "$name-db" healthcheck.sh --connect --innodb_initialized

case $shop in
  woocommerce) woocommerce ;;
  prestashop-1.7.8.11) prestashop 1.7.8.11-7.4-apache ;;
  prestashop-8.0.5) prestashop 8.0.5-8.1-apache ;;
  shopware-6.6.10.34) shopware ;;
  *) echo "unknown shop: $shop" >&2; exit 2 ;;
esac
