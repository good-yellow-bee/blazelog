#!/bin/sh
# Installs the throwaway Shopware 6 shop and activates the BlzTrigger plugin.
set -eu
cd /var/www/html

mkdir -p /var/www/html/var/log /var/www/html/var/cache /var/www/html/custom/plugins /logs/php /logs/nginx /state
rm -rf /var/www/html/custom/plugins/BlzTrigger
cp -r /blz/plugin /var/www/html/custom/plugins/BlzTrigger

# Install Shopware database if not yet initialized.
php bin/console system:install --basic-setup --force --no-interaction \
  --shop-name="BlzShop" --shop-email="admin@example.com" --shop-locale="en-GB" --shop-currency="EUR"

# Ensure the Storefront sales channel domain matches SHOP_URL.
php -r '
$pdo = new PDO("mysql:host=db;dbname=shopware", "shopware", "shopware");
$pdo->setAttribute(PDO::ATTR_ERRMODE, PDO::ERRMODE_EXCEPTION);
$pdo->prepare("UPDATE sales_channel_domain SET url = ? WHERE url LIKE ?")->execute([getenv("SHOP_URL"), "http://%"]);
'

# Register and activate the trigger plugin, seed a Polish product, and warm prod cache.
php bin/console plugin:refresh --no-interaction
php bin/console plugin:install --activate --clearCache BlzTrigger --no-interaction
php bin/console blz:seed-product --no-interaction
php bin/console cache:warmup --env=prod --no-interaction

# Clear logs written during installation so T10 starts clean.
rm -f /var/www/html/var/log/*.log /logs/php/*.log /state/caused.jsonl
