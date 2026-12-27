#!/usr/bin/env bash
# Prepare the Docker install: random secrets in .env, certificates in certs/.
# Existing secrets and certificates are kept, so it is safe to run again.
#
# Usage: ./setup.sh [--install|--update|--restore] [name or IP address of this server ...]
#        ./setup.sh --agent <name>    certificate for one more agent, in certs/<name>/
#        ./setup.sh --agent-key <name> <project>    key for an agent, in certs/<name>/ (server must run)

set -euo pipefail
cd -P "$(dirname "$0")"

# Run the blazelog command line tool from the server image, with certs/ mounted.
in_server_image() {
    docker compose run --rm --no-deps -T --user 0 --entrypoint sh \
        -e OWNER="$(id -u):$(id -g)" -e HOSTS="${HOSTS:-}" -e AGENT="${AGENT:-}" \
        -v "$PWD/certs:/certs" -w /certs server -euc "$1"
}

if [ "${1:-}" = "--agent" ]; then
    AGENT=${2:-}
    if [[ ! "$AGENT" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || [[ "$AGENT" =~ ^(ca|server|agent)$ ]]; then
        echo "usage: ./setup.sh --agent <name>  (letters, digits, dots and dashes; not ca, server or agent)" >&2
        exit 1
    fi
    if [ ! -f certs/ca/ca.crt ]; then
        echo "run ./setup.sh first" >&2
        exit 1
    fi
    if [ -e "certs/$AGENT" ]; then
        echo "certs/$AGENT exists already" >&2
        exit 1
    fi
    # Built aside and renamed, so a run that stops half way can be repeated. No agent name has a "_".
    in_server_image '
        new="_$AGENT"
        rm -rf "$new"
        trap "rm -rf \"$new\"" EXIT
        trap "exit 1" INT TERM
        /blazelog cert agent --ca-dir ca --name "$AGENT" --out "$new" >/dev/null
        mv "$new/$AGENT.crt" "$new/agent.crt"
        mv "$new/$AGENT.key" "$new/agent.key"
        cp ca/ca.crt "$new/"
        chown -R "$OWNER" "$new"
        mv "$new" "$AGENT"'
    echo "certs/$AGENT is ready: copy this folder to the machine of the agent"
    exit 0
fi

if [ "${1:-}" = "--agent-key" ]; then
    AGENT=${2:-} PROJECT=${3:-}
    if [ -z "$AGENT" ] || [ -z "$PROJECT" ]; then
        echo "usage: ./setup.sh --agent-key <name> <project>" >&2
        exit 1
    fi
    if [ ! -d "certs/$AGENT" ]; then
        echo "certs/$AGENT is missing: run ./setup.sh --agent $AGENT first" >&2
        exit 1
    fi
    if [ -e "certs/$AGENT/blazelog-key" ]; then
        echo "certs/$AGENT/blazelog-key exists already" >&2
        exit 1
    fi
    blazelog() { docker compose exec -T server /blazelog "$@"; }
    blazelog project show --name "$PROJECT" >/dev/null 2>&1 || blazelog project show --id "$PROJECT" >/dev/null 2>&1 || blazelog project create --name "$PROJECT"
    umask 077
    key=$(blazelog agent create --name "$AGENT" --project "$PROJECT")
    printf '%s\n' "$key" > "certs/$AGENT/blazelog-key"
    if [ "$AGENT" = agent ]; then # runs here: the user of the agent image has to read it
        in_server_image 'chown 1000 "$AGENT/blazelog-key"'
    fi
    echo "certs/$AGENT/blazelog-key is ready"
    exit 0
fi

mode=auto
case "${1:-}" in
    --install|--update|--restore) mode=${1#--}; shift ;;
esac
for host in "$@"; do
    [[ "$host" =~ ^[A-Za-z0-9:][A-Za-z0-9.:-]*$ ]] || { echo "Invalid host" >&2; exit 1; }
done

env_file=
# Let Compose read .env, so quotes, "export" and repeated lines count as they do for the server.
compose_value() { # name, operator and word of the substitution
    printf 'services: {x: {image: x, command: ["${%s%s}"]}}' "$1" "${2--}" | docker compose ${env_file:+--env-file "$env_file"} -f - --project-directory . config
}
has_secret() { # name; does .env give it a value that is not empty?
    local answer
    answer=$(unset "$1"; compose_value "$1" ':+set') || exit 1
    [[ "$answer" = *"- set"* ]]
}
check_shell_secrets() {
    local secret in_shell in_file
    for secret in BLAZELOG_DB_KEY BLAZELOG_MASTER_KEY BLAZELOG_JWT_SECRET BLAZELOG_CSRF_SECRET CLICKHOUSE_PASSWORD BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD; do
        [ -n "${!secret+x}" ] || continue
        in_shell=$(compose_value "$secret")
        in_file=$(unset "$secret"; compose_value "$secret")
        if [ "$in_shell" != "$in_file" ]; then
            echo "This shell has another $secret than .env, and Compose would use it. Run: unset $secret" >&2; exit 1
        fi
    done
}
check_shell_secrets
find config/server.yaml config/agent.yaml ! -perm -004 -exec chmod 644 {} + # read by the users of the images

# Resolve the same project and YAML as the server before writing secrets.
prepare() (
    if [ "$mode" != restore ]; then
        export BLAZELOG_MASTER_KEY=unused BLAZELOG_DB_KEY=unused BLAZELOG_JWT_SECRET=unused CLICKHOUSE_PASSWORD=unused
    fi
    docker compose "$@"
)
if [ "$mode" = restore ]; then
    separator=${COMPOSE_PATH_SEPARATOR:-:}
    if [ -z "${COMPOSE_FILE:-}" ]; then
        COMPOSE_FILE=docker-compose.yml
        if [ -f docker-compose.override.yml ]; then COMPOSE_FILE="$COMPOSE_FILE${separator}docker-compose.override.yml"; fi
    fi
    export COMPOSE_FILE="$COMPOSE_FILE${separator}restore-check.yml"
fi
project=$(prepare config --format json | jq -er --arg mode "$mode" --arg root "$(pwd -P)" '
    def isolated:
        .network_mode == null and (.ports | length) == 0 and
        (.volumes_from | length) == 0 and (.privileged != true);
    def mounted($source; $target):
        any(.volumes[]; .type == "volume" and .source == $source and .target == $target and .volume.subpath == null);
    def recovery:
        .networks.blazelog.name == .name and .networks.database.name == (.name + "-database") and
        all(.networks.blazelog,.networks.database; .internal == true and .external != true) and
        .volumes["clickhouse-logs"].name == (.name + "-clickhouse-logs") and
        all(.volumes.data,.volumes["clickhouse-data"],.volumes["clickhouse-logs"];
            .external != true and (.driver // "local") == "local" and (.driver_opts | length) == 0) and
        (.services.server | isolated and ((.depends_on // {} | keys) - ["clickhouse"] | length) == 0 and (.networks | keys) == ["blazelog","database"] and
            (.volumes | length) == 3 and mounted("data";"/data") and
            any(.volumes[]; .type == "bind" and .read_only == true and
                .target == "/etc/blazelog/certs" and .source == ($root + "/certs/server")) and
            any(.volumes[]; .type == "bind" and .read_only == true and
                .target == "/etc/blazelog/server.yaml" and .source == ($root + "/config/server.yaml"))) and
        (.services.clickhouse | isolated and (.depends_on | length) == 0 and (.networks | keys) == ["database"] and
            (.volumes | length) == 2 and mounted("clickhouse-data";"/var/lib/clickhouse") and
            mounted("clickhouse-logs";"/var/log/clickhouse-server"));
    select($mode != "restore" or recovery) |
    select(.volumes.data.name == (.name + "-data") and
           .volumes["clickhouse-data"].name == (.name + "-clickhouse-data")) | .name') || {
    echo "Check the standard Compose volumes and recovery network isolation" >&2; exit 1
}
[[ "$project" =~ ^[a-z0-9][a-z0-9_-]*$ ]] || { echo "Cannot resolve Compose project" >&2; exit 1; }
if [ "$mode" != restore ]; then prepare build server; fi
db=$(prepare run --rm --no-deps -T -v /data -v /etc/blazelog/certs server db-path -c /etc/blazelog/server.yaml)
[[ "$db" =~ ^/data/[^/[:cntrl:]]+$ && "$db" != /data/. && "$db" != /data/.. ]] || {
    echo "Expected database.path directly under /data" >&2; exit 1
}

existing=false
db_exists=false
logs_exist=false
for vol in "$project-data" "$project-clickhouse-data"; do
    if result=$(docker volume inspect "$vol" 2>&1); then
        mount=/data
        if [ "$vol" = "$project-clickhouse-data" ]; then mount=/var/lib/clickhouse; fi
        probe=$(docker run --rm --name "$project-probe-$$" --network none --memory 128m -e "DB_PATH=$db" -v "$vol:$mount:ro" -e "MOUNT=$mount" alpine:3.25 sh -euc '
            if [ "$MOUNT" = /var/lib/clickhouse ] && [ -d "$MOUNT/store" ]; then
                for file in "$MOUNT/metadata/blazelog.sql" "$MOUNT/metadata/blazelog/logs.sql"; do
                    if [ ! -f "$file" ] || [ ! -s "$file" ]; then echo occupied; exit 0; fi
                done
                echo clickhouse; exit 0
            fi
            if [ -f "$DB_PATH" ] && [ ! -L "$DB_PATH" ]; then echo exists
            elif entries=$(find "$MOUNT" -mindepth 1 ! -path "$DB_PATH.dblock" -print -quit); then # a failed init-db leaves only its lock
                if [ -n "$entries" ]; then echo occupied; else echo empty; fi
            else exit 1; fi')
        case "$probe" in
            exists) existing=true; if [ "$vol" = "$project-data" ]; then db_exists=true; fi ;;
            clickhouse) existing=true; logs_exist=true ;;
            occupied) existing=true ;;
            empty) ;;
            *) echo "Cannot inspect $vol" >&2; exit 1 ;;
        esac
    elif ! grep -qi 'no such volume' <<<"$result"; then
        echo "Cannot inspect $vol" >&2; exit 1
    fi
done
if [ -d certs ]; then
    cert_files=$(find certs ! -type d -print -quit)
    if [ -n "$cert_files" ]; then existing=true; fi
fi
if [ "$mode" = auto ]; then
    if $existing; then mode=update; else mode=install; fi
fi
if [ "$mode" != install ]; then
    [ $# = 0 ] || echo "Existing certificates are kept, names and addresses are ignored: $*" >&2
    for secret in BLAZELOG_DB_KEY BLAZELOG_MASTER_KEY BLAZELOG_JWT_SECRET BLAZELOG_CSRF_SECRET CLICKHOUSE_PASSWORD; do
        if [ $secret = BLAZELOG_CSRF_SECRET ] && grep -Eq "^(export )?BLAZELOG_WEB_UI_ENABLED=[\"']?false" .env; then continue; fi
        if ! has_secret "$secret"; then
            echo "$secret is missing. Restore the matching secret from your password manager." >&2; exit 1
        fi
    done
    if ! $logs_exist || ! $db_exists; then
        $logs_exist || echo "Expected existing ClickHouse tables in $project-clickhouse-data" >&2
        $db_exists || echo "Expected an existing database at $db in $project-data" >&2
        echo "If this server has never run, see docs/TROUBLESHOOTING.md. Otherwise check the project name and the volumes." >&2
        exit 1
    fi
    in_server_image '
        for file in ca/ca server/server server/web agent/agent; do
            test -s "$file.key" && test -s "$file.crt" || { echo "certs/$file.key or .crt is missing" >&2; exit 1; }
            chmod 600 "$file.key"
        done
        test -s server/ca.crt && test -s agent/ca.crt || { echo "certs/server/ca.crt or certs/agent/ca.crt is missing" >&2; exit 1; }
        chown 65532 server/*.key
        chown 1000 agent/*.key
        if [ -f agent/blazelog-key ]; then
            chmod 600 agent/blazelog-key
            chown 1000 agent/blazelog-key
        fi'
    docker compose run --rm --no-deps -T server db verify --allow-existing-fk-orphans -c /etc/blazelog/server.yaml
    echo "Existing installation verified."
    exit 0
fi
if $existing; then echo "Use --update or --restore with existing data" >&2; exit 1; fi

umask 077
env_file=$(mktemp .env.XXXXXX) # replaces .env only when it is complete
trap 'rm -f "$env_file"' EXIT
echo "# Secrets of this BlazeLog install. Keep a safe copy, never commit this file." > "$env_file"
if [ -f .env ]; then
    cat .env > "$env_file"
    [ -z "$(tail -c 1 .env)" ] || echo >> "$env_file"
fi

add_secret() { # name, bytes
    local value
    if ! has_secret "$1"; then
        value=$(openssl rand -base64 "$2")
        echo "$1=$value" >> "$env_file"
        echo ".env: added $1"
    fi
}
add_secret BLAZELOG_MASTER_KEY 32
add_secret BLAZELOG_DB_KEY 32
add_secret BLAZELOG_JWT_SECRET 32
add_secret BLAZELOG_CSRF_SECRET 32
add_secret CLICKHOUSE_PASSWORD 24
add_secret BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD 24
check_shell_secrets # the new database must get the key that .env holds
mv "$env_file" .env
env_file=

# 2. Certificates
umask 022
mkdir -p certs/server certs/agent logs
touch logs/access.log
HOSTS=$(IFS=,; echo "$*")
in_server_image '
    issue() { # kind, folder, name, further options
        kind=$1 folder=$2 name=$3
        shift 3
        [ -f "$folder/$name.key" ] || /blazelog cert "$kind" --ca-dir ca --name "$name" --out "$folder" "$@"
        cp ca/ca.crt "$folder/"
    }
    [ -f ca/ca.key ] || /blazelog ca init --output-dir ca
    issue server server server --hosts "server,blazelog-server,host.docker.internal,$HOSTS"
    issue server server web --hosts "server,blazelog-server,host.docker.internal,$HOSTS"
    issue agent agent agent
    chown -R "$OWNER" ca server agent
    chown 65532 server/*.key # user of the server image
    chown 1000 agent/*.key   # user of the agent image
    [ ! -f agent/blazelog-key ] || chown 1000 agent/blazelog-key'

# 3. Database initialization (runs as default nonroot user 65532 so DB file has right owner)
docker compose run --rm --no-deps -T server init-db -c /etc/blazelog/server.yaml

echo "Ready. Next: docker compose up -d --build --wait"
echo "On a new database, sign in as admin with BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD from .env"
