#!/bin/sh
# Installs the shop. Runs once in the container of the WordPress command line tool.
set -eu
cd /var/www/html
wp core install --url="$SHOP_URL" --title=Shop --admin_user=admin --admin_password=throwaway123 \
  --admin_email=admin@example.com --skip-email
# From a file: compose.yml keeps WordPress offline.
wp plugin install "/downloads/woocommerce.zip" --activate
mkdir -p wp-content/mu-plugins
cp /blz/trigger.php wp-content/mu-plugins/blz.php
cp /blz/plain.php blz-plain.php
wp eval '
$product = new WC_Product_Simple();
$product->set_name("Kubek „Zażółć gęślą jaźń”");
$product->set_regular_price("19.99");
file_put_contents("/state/product", $product->save());'
rm -f wp-content/debug.log # errors of the installation
