# Magento installed from the free Mage-OS repositories, with nginx, PHP-FPM, the trigger module and
# the clock preload. PHP_BASE is an image with Magento's PHP extensions, or the stage php82.
ARG PHP_BASE=php82

FROM composer:2 AS composer

FROM php:8.2-fpm-bookworm AS php82
RUN apt-get update && apt-get install -y --no-install-recommends default-mysql-client unzip \
      libfreetype6-dev libjpeg62-turbo-dev libpng-dev libicu-dev libxslt1-dev libzip-dev libxml2-dev && \
    docker-php-ext-configure gd --with-freetype --with-jpeg && \
    docker-php-ext-install -j4 bcmath ftp gd intl mysqli opcache pdo_mysql soap sockets xsl zip
COPY --from=composer /usr/bin/composer /usr/local/bin/composer
RUN useradd -u 1000 -m app && mkdir -p /var/www/html && chown app:app /var/www /var/www/html

FROM ${PHP_BASE}
ARG PACKAGE
ARG MAGENTO_VERSION
ARG REPOSITORY
USER root
RUN apt-get update && apt-get install -y --no-install-recommends nginx tzdata && \
    mkdir -p /logs/nginx /logs/php /state && chown -R app:app /logs /state /var/lib/nginx
COPY --from=shopware clock.c /tmp/clock.c
RUN gcc -shared -fPIC -O2 -o /usr/local/lib/blz-clock.so /tmp/clock.c -ldl
USER app
WORKDIR /var/www/html
# Old releases have packages with advisories; this shop is thrown away.
RUN rm -rf /var/www/html/* /var/www/html/.[!.]* && \
    composer config --global audit.block-insecure false && \
    COMPOSER_MEMORY_LIMIT=-1 composer create-project --no-interaction --prefer-dist --no-dev \
      --repository-url="${REPOSITORY}" "${PACKAGE}=${MAGENTO_VERSION}" . && \
    echo 'User-agent: *' > pub/robots.txt
COPY --chown=app:app module/Blz_Trigger app/code/Blz/Trigger
# Compiled here, so that a trial does not spend its time on it. install.sh copies it back.
RUN php -d memory_limit=-1 bin/magento module:enable --all && \
    php -d memory_limit=-1 bin/magento setup:di:compile && \
    cp -a generated /var/www/generated
