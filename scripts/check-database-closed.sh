#!/usr/bin/env bash
# Check that the ClickHouse of a running Docker install has no published port
# and does not answer containers in other networks.
# Usage: check-database-closed.sh [compose project name]

set -euo pipefail

project=${1:-blazelog}
container=$(docker ps -q --filter "label=com.docker.compose.project=$project" --filter label=com.docker.compose.service=clickhouse)
[ -n "$container" ] || { echo "no running ClickHouse in project $project" >&2; exit 1; }

published=$(docker port "$container")
[ -z "$published" ] || { echo "published ports: $published" >&2; exit 1; }

address=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$container")
image=$(docker inspect -f '{{.Config.Image}}' "$container")

# Succeeds if the port accepts a connection from a container in the given network, stops if Docker fails
reach() { # network, port
    local result
    result=$(docker run --rm --network "$1" --entrypoint bash "$image" -c \
        "timeout 3 bash -c '</dev/tcp/$address/$2' 2>/dev/null && echo open || echo closed") || exit 1
    [ "$result" = open ]
}

for port in 9000 8123; do
    reach "$project-database" "$port" || { echo "port $port does not answer in its own network: the check is broken" >&2; exit 1; }
    for network in bridge "$project"; do
        if reach "$network" "$port"; then
            echo "port $port answers from network $network" >&2
            exit 1
        fi
    done
done
echo "ClickHouse has no published port and answers only in the network $project-database"
