#!/usr/bin/env bash
# Start a server with throwaway secrets, wait until it reports healthy, then stop it.
# Usage: smoke-server.sh <server binary>
#        smoke-server.sh --image <server image>

set -euo pipefail

export BLAZELOG_MASTER_KEY BLAZELOG_DB_KEY BLAZELOG_JWT_SECRET BLAZELOG_CSRF_SECRET BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD
BLAZELOG_MASTER_KEY=$(openssl rand -base64 32)
BLAZELOG_DB_KEY=$(openssl rand -base64 32)
BLAZELOG_JWT_SECRET=$(openssl rand -base64 32)
BLAZELOG_CSRF_SECRET=$(openssl rand -base64 32)
BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD="Aa1!$(openssl rand -hex 16)"

# No encryption and no ClickHouse: this only checks that the binary runs
work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT
printf 'server: {allow_insecure: true}\nmetrics: {enabled: false}\ndatabase: {path: data/blazelog.db}\n' >"$work_dir/server.yaml"
chmod 755 "$work_dir"

if [ "$1" = "--image" ]; then
    container=$(docker run -d -w /data -v "$work_dir/server.yaml:/etc/blazelog/server.yaml:ro" \
        -e BLAZELOG_MASTER_KEY -e BLAZELOG_DB_KEY -e BLAZELOG_JWT_SECRET \
        -e BLAZELOG_CSRF_SECRET -e BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD \
        --entrypoint sh "$2" -euc '/blazelog-server init-db -c /etc/blazelog/server.yaml && exec /blazelog-server -c /etc/blazelog/server.yaml')
    trap 'docker logs "$container"; docker rm -f -v "$container" >/dev/null; rm -rf "$work_dir"' EXIT
    check() { docker exec "$container" /blazelog-server health; }
    alive() { [ "$(docker inspect -f '{{.State.Running}}' "$container")" = "true" ]; }
else
    binary=$(realpath "$1")
    if "$binary" health >/dev/null 2>&1; then
        echo "another server already answers on port 8080" >&2
        exit 1
    fi
    cd "$work_dir"
    pid=""
    trap '[ ! -f server.log ] || cat server.log; [ -z "$pid" ] || kill "$pid" 2>/dev/null || true; rm -rf "$work_dir"' EXIT
    "$binary" init-db -c server.yaml >server.log 2>&1
    "$binary" -c server.yaml >>server.log 2>&1 &
    pid=$!
    check() { "$binary" health; }
    alive() { kill -0 "$pid" 2>/dev/null; }
fi

for _ in $(seq 60); do
    alive || { echo "server stopped before it became healthy" >&2; exit 1; }
    if check >/dev/null 2>&1 && alive; then
        echo "server is healthy"
        exit 0
    fi
    sleep 1
done
echo "server did not become healthy in 60 seconds" >&2
exit 1
