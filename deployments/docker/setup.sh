#!/usr/bin/env bash
# Prepare the Docker install: random secrets in .env, certificates in certs/.
# Existing secrets and certificates are kept, so it is safe to run again.
#
# Usage: ./setup.sh [name or IP address of this server ...]
#        ./setup.sh --agent <name>    certificate for one more agent, in certs/<name>/
#        ./setup.sh --agent-key <name> <project>    key for an agent, in certs/<name>/ (server must run)

set -euo pipefail
cd "$(dirname "$0")"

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

for host in "$@"; do
    if [[ ! "$host" =~ ^[A-Za-z0-9:][A-Za-z0-9.:-]*$ ]] || [[ "$host" == *://* ]]; then
        echo "not a host name or IP address: $host" >&2
        exit 1
    fi
done

if [ ! -f certs/ca/ca.key ]; then
    for file in certs/ca/ca.crt certs/server/ca.crt; do
        if [ -f "$file" ]; then
            echo "$file exists, but certs/ca/ca.key is missing: a new CA would lock out every agent." >&2
            echo "Put ca.crt and ca.key of your CA in certs/ca/, or delete certs/ to start with a new CA." >&2
            exit 1
        fi
    done
fi

# 1. Secrets
# No CA yet: most likely a first install, also when .env was written by hand.
first_install=false
[ -f certs/ca/ca.key ] || first_install=true

# Check whether the compose data volume already holds a database file or sidecar
# before generating any missing BLAZELOG_DB_KEY.
project_name="${COMPOSE_PROJECT_NAME:-}"
if [ -z "$project_name" ] && [ -f .env ]; then
    project_name=$(awk -F= '/^(export )?COMPOSE_PROJECT_NAME=/{gsub(/^["'\'']|["'\'']$/, "", $2); print $2; exit}' .env)
fi
project_name="${project_name:-blazelog}"
data_vol="${project_name}-data"
# Resolve database.path from config/server.yaml (supports block and inline YAML, default /data/blazelog.db).
configured_db_path="/data/blazelog.db"
if [ -f config/server.yaml ]; then
    parsed_db_path=$(awk '
        function clean(v) {
            sub(/^[[:space:]]*/, "", v)
            if (v ~ /^"/) {
                sub(/^"/, "", v)
                sub(/".*$/, "", v)
                return v
            }
            if (v ~ /^'\''/) {
                sub(/^'\''/, "", v)
                sub(/'\''.*$/, "", v)
                return v
            }
            sub(/[[:space:]]*(#.*)?$/, "", v)
            return v
        }
        /^[[:space:]]*#/ { next }
        /^database:[[:space:]]*\{/ {
            line = $0
            if (sub(/^.*[{,[:space:]]path:[[:space:]]*/, "", line) > 0) {
                if (line !~ /^["'\'']/) {
                    sub(/[},].*$/, "", line)
                }
                val = clean(line)
                if (val != "") { print val; exit }
            }
            next
        }
        /^database:[[:space:]]*(#.*)?$/ { in_db = 1; next }
        in_db && /^[^[:space:]]/ { in_db = 0 }
        in_db && /^[[:space:]]+path:/ {
            line = $0
            sub(/^[^:]*:[[:space:]]*/, "", line)
            val = clean(line)
            if (val != "") { print val; exit }
        }
    ' config/server.yaml)
    if [ -n "$parsed_db_path" ]; then
        configured_db_path="$parsed_db_path"
    fi
fi

db_exists=false
vol_rc=0
vol_out=$(docker volume inspect "$data_vol" 2>&1) || vol_rc=$?
if [ "$vol_rc" -eq 0 ]; then
    if [ -n "$vol_out" ]; then
        probe=$(docker run --rm -e "DB_PATH=${configured_db_path}" -v "${data_vol}:/data:ro" --entrypoint sh alpine:3.25 -euc '
            for f in "$DB_PATH" "${DB_PATH}-wal" "${DB_PATH}-shm" "${DB_PATH}-journal"; do
                if [ -e "$f" ] || [ -L "$f" ]; then echo exists; exit 0; fi
            done
            echo absent') || {
            echo "Failed to inspect existing volume ${data_vol}; refusing to modify .env." >&2
            exit 1
        }
        case "$probe" in
            exists) db_exists=true ;;
            absent) db_exists=false ;;
            *)
                echo "Unexpected volume probe output for ${data_vol}; refusing to modify .env." >&2
                exit 1
                ;;
        esac
    fi
elif printf '%s\n' "$vol_out" | grep -iq 'no such volume'; then
    db_exists=false
else
    echo "Failed to check Docker volume ${data_vol}; refusing to modify .env:" >&2
    printf '%s\n' "$vol_out" >&2
    exit 1
fi

umask 077
new_env=true
env_file=$(mktemp .env.XXXXXX) # replaces .env only when it is complete
trap 'rm -f "$env_file"' EXIT
echo "# Secrets of this BlazeLog install. Keep a safe copy, never commit this file." > "$env_file"
if [ -f .env ]; then
    new_env=false
    cat .env > "$env_file"
    [ -z "$(tail -c 1 .env)" ] || echo >> "$env_file"
fi

if $db_exists && ! grep -Eq "^(export )?BLAZELOG_DB_KEY=[\"']?[^\"']" "$env_file"; then
    echo "Database already exists in volume ${data_vol}, but BLAZELOG_DB_KEY is missing from .env." >&2
    echo "Restore the matching BLAZELOG_DB_KEY instead of generating a replacement." >&2
    exit 1
fi

add_secret() { # name, bytes
    local value
    if ! grep -Eq "^(export )?$1=[\"']?[^\"']" "$env_file"; then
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
if $new_env || $first_install; then
    add_secret BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD 24
fi
mv "$env_file" .env

# 2. Certificates
umask 022
mkdir -p certs/server certs/agent logs
touch logs/access.log
chmod 644 config/server.yaml config/agent.yaml # read by the users of the images
HOSTS=$(IFS=,; echo "$*")
if [ -f certs/server/server.key ]; then
    echo "certs/server: kept (to issue new certificates, delete server.* and web.* there and run this again)"
fi
docker compose build server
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
if ! $db_exists; then
    docker compose run --rm --no-deps -T --entrypoint sh server -euc '
        db=$(/blazelog-server db-path -c /etc/blazelog/server.yaml)
        if [ ! -e "$db" ] && [ ! -L "$db" ] && \
           [ ! -e "${db}-wal" ] && [ ! -L "${db}-wal" ] && \
           [ ! -e "${db}-shm" ] && [ ! -L "${db}-shm" ] && \
           [ ! -e "${db}-journal" ] && [ ! -L "${db}-journal" ]; then
            /blazelog-server init-db -c /etc/blazelog/server.yaml
        fi'
fi

echo
echo "Ready. Next: docker compose up -d --build --wait"
if $new_env || $first_install; then
    echo "On a new database, sign in as admin with BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD from .env"
fi
