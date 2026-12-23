#!/bin/bash
# magento.sh <out folder>: Magento log lines per version, written by Magento's own logger classes.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$1"
out=$(cd "$1" && pwd)

# name, magento/framework version, PHP image
while read -r name framework image; do
  mkdir -p "$out/$name/work"
  docker run --rm -v "$out/$name/work:/work" -w /work php:8.3-cli sh -ec '
    apt-get -qq update >/dev/null && apt-get -qq install -y unzip >/dev/null
    curl -sSL https://getcomposer.org/download/latest-stable/composer.phar -o /tmp/composer.phar
    echo "{\"repositories\":[{\"type\":\"composer\",\"url\":\"https://mirror.mage-os.org/\"}],\"config\":{\"allow-plugins\":false,\"platform-check\":false,\"audit\":{\"block-insecure\":false}}}" > composer.json
    COMPOSER_ALLOW_SUPERUSER=1 php /tmp/composer.phar require -n --no-interaction --no-audit --ignore-platform-reqs "magento/framework:$1"' \
    sh "$framework" </dev/null
  docker run --rm -v "$here:/capture:ro" -v "$out/$name/work:/work:ro" -v "$out/$name:/out" "$image" \
    php -d error_reporting=0 /capture/magento.php </dev/null
done <<'EOF'
2.3.7 102.0.7-p3 php:8.1-cli
2.4.6 103.0.6 php:8.1-cli
2.4.8 103.0.8 php:8.3-cli
EOF
