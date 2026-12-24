#!/bin/sh
# Installs the throwaway Magento shop. The first run of a version keeps its database and settings in
# /cache, and they are made again after a change of this script or of the seed command.
set -eu
cd /var/www/html

magento() { php -d memory_limit=756M bin/magento "$@"; }

stamp=$(cat /blz/install.sh /blz/module/Blz_Trigger/Console/SeedCommand.php | sha256sum)
[ "$stamp" = "$(cat /cache/stamp 2>/dev/null)" ] || rm -f /cache/db.sql.gz

if [ -f /cache/db.sql.gz ]; then
  cp /cache/env.php /cache/config.php app/etc/
  gzip -dc /cache/db.sql.gz > /tmp/db.sql
  mysql -h db -u magento -pmagento magento < /tmp/db.sql
  magento setup:store-config:set --base-url="$SHOP_URL/" # the port may differ from the first run
else
  magento setup:install --no-interaction --base-url="$SHOP_URL/" --use-rewrites=1 \
    --db-host=db --db-name=magento --db-user=magento --db-password=magento \
    --search-engine=opensearch --opensearch-host=search \
    --backend-frontname=admin --admin-user=admin --admin-password=throwaway-0123456789 \
    --admin-firstname=Test --admin-lastname=Shop --admin-email=admin@example.com \
    --timezone=Europe/Warsaw --language=en_US --currency=EUR
  magento deploy:mode:set production --skip-compilation
fi

rm -rf generated/code generated/metadata
cp -a /var/www/generated/. generated/
date +%s > pub/static/deployed_version.txt
magento cache:flush

if [ ! -f /cache/db.sql.gz ]; then
  magento blz:seed
  mysqldump -h db -u magento -pmagento --no-tablespaces magento > /tmp/db.sql
  gzip -c /tmp/db.sql > /cache/db.part
  cp app/etc/env.php app/etc/config.php /cache/
  echo "$stamp" > /cache/stamp
  mv /cache/db.part /cache/db.sql.gz
fi
magento indexer:reindex

# Clear logs written during installation so T10 starts clean.
rm -f var/log/*.log* /logs/php/error.log* /state/caused.jsonl /state/cron.queue /state/clock
