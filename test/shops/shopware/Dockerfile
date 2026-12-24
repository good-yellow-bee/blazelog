# Public Shopware 6 trial image with nginx, PHP-FPM, tzdata, and clock preload.
# Set SHOP_BASE_IMAGE at build time to reuse an existing Shopware image.
ARG SHOPWARE_VERSION=6.7.17.1
ARG SHOP_BASE_IMAGE=shopware-dist

FROM alpine:3 AS clock-builder
RUN apk add --no-cache gcc musl-dev
COPY clock.c /tmp/clock.c
RUN gcc -shared -fPIC -O2 -o /blz-clock.so /tmp/clock.c -ldl

FROM ghcr.io/shopware/docker-base:8.3-caddy AS shopware-dist
ARG SHOPWARE_VERSION
# The base image has PHP and unzip, but no composer.
COPY --from=composer:2 /usr/bin/composer /usr/local/bin/composer
USER www-data
WORKDIR /var/www/html
RUN rm -rf /var/www/html/* /var/www/html/.[!.]* && \
    composer create-project --no-interaction --prefer-dist \
      shopware/production:"${SHOPWARE_VERSION}" /var/www/html

FROM ${SHOP_BASE_IMAGE}
USER root
RUN apk add --no-cache nginx tzdata coreutils && \
    mkdir -p /run/nginx /var/lib/nginx/tmp /logs/nginx /logs/php /state && \
    chown -R www-data:www-data /run/nginx /var/lib/nginx /logs /state
COPY --from=clock-builder /blz-clock.so /usr/local/lib/blz-clock.so
USER www-data
