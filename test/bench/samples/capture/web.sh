#!/bin/bash
# web.sh <out folder>: error and access logs of an older Apache (2.4.57) and of nginx 1.20 with PHP-FPM.
set -euo pipefail
bench=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$1"
out=$(cd "$1" && pwd)
name=blz-bench-capture-$$
trap 'docker rm -f "$name-apache" "$name-fpm" "$name-nginx" >/dev/null 2>&1; docker network rm "$name" >/dev/null' EXIT
docker network create "$name" >/dev/null

docker run -d --name "$name-apache" --network "$name" --entrypoint apache2-foreground \
  -e APACHE_LOG_DIR=/tmp -v "$bench/web/www:/var/www/html:ro" \
  -v "$bench/web/stderr.ini:/usr/local/etc/php/conf.d/zz-bench.ini:ro" wordpress:6.4-php8.3-apache >/dev/null
docker run -d --name "$name-fpm" --network "$name" --network-alias fpm --network-alias fpm-file -v "$bench/web/www:/www:ro" \
  -v "$bench/web/stderr.ini:/usr/local/etc/php/conf.d/zz-bench.ini:ro" php:8.4.19-fpm-bookworm >/dev/null
docker run -d --name "$name-nginx" --network "$name" --tmpfs /weblogs \
  -v "$bench/web/nginx.conf:/etc/nginx/conf.d/default.conf:ro" nginx:1.20.2 >/dev/null
sleep 3

for base in "http://$name-apache/err.php" http://localhost/err.php http://localhost/down/err.php; do
  for kind in fatal lines warning log ok; do
    docker exec "$name-nginx" curl -s -o /dev/null "$base?c=$kind&id=sample"
  done
done
docker exec "$name-nginx" curl -s -o /dev/null http://localhost/missing

docker exec "$name-apache" cat /tmp/error.log > "$out/apache-error.log"
docker exec "$name-apache" cat /tmp/access.log > "$out/apache-access.log"
for log in nginx-error nginx-access nginx-access-main; do
  docker exec "$name-nginx" cat "/weblogs/$log.log" > "$out/$log.log"
done
