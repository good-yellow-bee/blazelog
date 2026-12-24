#!/bin/sh
# Installs the trigger module and test product into the already-installed PrestaShop shop.
set -eu
cd /var/www/html

rm -rf modules/blztrigger
cp -r /blz/module/blztrigger modules/blztrigger

# Install and enable the module via PrestaShop's CLI (boots Symfony container on 1.7, 8 and 9).
php bin/console prestashop:module install blztrigger --env=prod --no-debug

# Create a product with Polish letters for T12.
php -r '
require "/var/www/html/config/config.inc.php";
$langId = (int) Configuration::get("PS_LANG_DEFAULT");
$p = new Product();
$p->name = [$langId => "Kubek „Zażółć gęślą jaźń”"];
$p->link_rewrite = [$langId => "kubek-zazolc"];
$p->price = 19.99;
$p->id_category_default = 2;
$p->active = 1;
if (!$p->add()) { fwrite(STDERR, "product create failed\n"); exit(1); }
file_put_contents("/state/product", (string) $p->id);
'

# Warm Symfony prod cache so module services/commands are registered, then remove install logs.
rm -rf var/cache/prod
php bin/console cache:warmup --env=prod --no-debug >/dev/null 2>&1 || true
php bin/console blz:fail --help --env=prod --no-debug >/dev/null
rm -f var/logs/*.log
