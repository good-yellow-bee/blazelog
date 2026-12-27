#!/usr/bin/env bash
# Run from a stopped Compose installation or a separate recovery directory.
set -euo pipefail
cd "$(dirname "$0")"
if [[ $# != 5 || ( $1 != backup && $1 != restore ) ]]; then
    echo "Usage: ./installation.sh backup|restore /absolute/archive db-version master-version backup-version" >&2
    exit 1
fi
: "${BLAZELOG_BACKUP_KEY:?Set BLAZELOG_BACKUP_KEY from your password manager}"
action=$1
archive=$2
[[ $archive = /* && -d $archive && ! -L $archive ]] || { echo "Give the absolute path of an existing archive directory" >&2; exit 1; }
setting() { docker compose config --format json | jq -er "$1"; }
project=$(setting '.name')
image=$(setting '.services.server.image')
[[ $project =~ ^[a-z0-9][a-z0-9_-]*$ && $(setting '.volumes.data.name') = "$project-data" &&
    $(setting '.volumes["clickhouse-data"].name') = "$project-clickhouse-data" ]] || {
    echo "Expected the standard Compose volumes $project-data and $project-clickhouse-data" >&2; exit 1
}
docker image inspect "$image" >/dev/null 2>&1 || { echo "Load or build $image first" >&2; exit 1; }
running=$(docker compose --profile agent ps -q)
if [[ -n $running ]]; then echo "Stop the project first" >&2; exit 1; fi
for vol in "$project-data" "$project-clickhouse-data"; do
    if [[ $action = backup ]]; then
        docker volume inspect "$vol" >/dev/null
        users=$(docker ps -q --filter "volume=$vol")
        [[ -z $users ]] || { echo "$vol in use" >&2; exit 1; }
    elif result=$(docker volume inspect "$vol" 2>&1) || ! grep -qi 'no such volume' <<<"$result"; then
        echo "Choose a fresh recovery project" >&2; exit 1
    fi
done
src=:ro
dst=
if [[ $action = restore ]]; then
    src=
    dst=:ro
    [[ ! -e certs ]] || { echo "Move certs/ out of this checkout first" >&2; exit 1; }
    mkdir -m 700 certs
    docker volume create "$project-data" >/dev/null
    docker volume create "$project-clickhouse-data" >/dev/null
fi
owner=$(id -u):$(id -g)
# Compose prints each $ in a value as $$.
BLAZELOG_DB_KEY=$(setting '.services.server.environment.BLAZELOG_DB_KEY | gsub("[$][$]"; "$")')
BLAZELOG_MASTER_KEY=$(setting '.services.server.environment.BLAZELOG_MASTER_KEY | gsub("[$][$]"; "$")')
export BLAZELOG_DB_KEY BLAZELOG_MASTER_KEY
docker run --rm --pull never --name "$project-offline" --user 0 --network none --memory 1g \
    -e BLAZELOG_DB_KEY -e BLAZELOG_MASTER_KEY -e BLAZELOG_BACKUP_KEY -e "OWNER=$owner" \
    -v "$project-data:/sqlite$src" -v "$project-clickhouse-data:/var/lib/clickhouse$src" \
    -v "$PWD/certs:/certs$src" -v "$archive:/archive$dst" \
    -v "$PWD/config/server.yaml:/config.yaml:ro" --entrypoint sh "$image" -euc '
        db=$(/blazelog-server db-path -c /config.yaml)
        test "$db" = "/data/${db##*/}"
        /blazelog-server db "$1" --data-dir /sqlite --db-name "${db##*/}" \
            --clickhouse-dir /var/lib/clickhouse --certs-dir /certs --backup-dir /archive \
            --db-version "$2" --master-version "$3" --backup-version "$4"
        if [ "$1" = backup ]; then chown "$OWNER" /archive /archive/*.enc /archive/manifest.json
        else chown -R "$OWNER" /certs; fi
    ' sh "$action" "$3" "$4" "$5"
