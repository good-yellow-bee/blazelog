#!/bin/bash
# Test ClickHouse integration
# Usage: ./scripts/test-clickhouse.sh

set -e

CONTAINER_NAME="blazelog-clickhouse-test"
CH_PORT="${CH_PORT:-9000}"

echo "Starting ClickHouse container..."
docker create --name $CONTAINER_NAME \
    -p "127.0.0.1:$CH_PORT:9000" \
    -e CLICKHOUSE_DB=blazelog_test \
    -e CLICKHOUSE_SKIP_USER_SETUP=1 \
    clickhouse/clickhouse-server:24.3
trap 'echo "Cleaning up..."; docker rm -f -v $CONTAINER_NAME' EXIT
docker start $CONTAINER_NAME

echo "Waiting for ClickHouse to be ready..."
for i in {1..30}; do
    # The temporary server of the image's first start listens on loopback only, so ask by host name.
    if docker exec $CONTAINER_NAME sh -c 'clickhouse-client --host "$(hostname)" --database blazelog_test --query "SELECT 1"' > /dev/null 2>&1; then
        echo "ClickHouse is ready"
        break
    fi
    if [ $i -eq 30 ]; then
        echo "Timeout waiting for ClickHouse"
        exit 1
    fi
    sleep 1
done

echo "Running integration tests..."
BLAZELOG_TEST_CLICKHOUSE="127.0.0.1:$CH_PORT" make test-integration

echo "Done!"
