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
    if [[ ! "$AGENT" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || [[ "$AGENT" =~ ^(ca|server)$ ]]; then
        echo "usage: ./setup.sh --agent <name>  (letters, digits, dots and dashes; not ca or server)" >&2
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
    in_server_image '
        /blazelog cert agent --ca-dir ca --name "$AGENT" --out "$AGENT" >/dev/null
        mv "$AGENT/$AGENT.crt" "$AGENT/agent.crt"
        mv "$AGENT/$AGENT.key" "$AGENT/agent.key"
        cp ca/ca.crt "$AGENT/"
        chown -R "$OWNER" "$AGENT"'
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
    blazelog project show --name "$PROJECT" >/dev/null 2>&1 || blazelog project create --name "$PROJECT"
    umask 077
    key=$(blazelog agent create --name "$AGENT" --project "$PROJECT")
    printf '%s\n' "$key" > "certs/$AGENT/blazelog-key"
    in_server_image 'chown 1000 "$AGENT/blazelog-key"' # user of the agent image
    echo "certs/$AGENT/blazelog-key is ready"
    exit 0
fi

# 1. Secrets
umask 077
new_env=false
if [ ! -f .env ]; then
    new_env=true
    echo "# Secrets of this BlazeLog install. Keep a safe copy, never commit this file." > .env
elif [ -n "$(tail -c 1 .env)" ]; then
    echo >> .env
fi

add_secret() { # name, bytes
    if ! grep -q "^$1=." .env; then
        echo "$1=$(openssl rand -base64 "$2")" >> .env
        echo ".env: added $1"
    fi
}
add_secret BLAZELOG_MASTER_KEY 32
add_secret BLAZELOG_DB_KEY 32
add_secret BLAZELOG_JWT_SECRET 32
add_secret BLAZELOG_CSRF_SECRET 32
add_secret CLICKHOUSE_PASSWORD 24
if $new_env; then
    add_secret BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD 24
fi

# 2. Certificates
umask 022
mkdir -p certs/server certs/agent logs
touch logs/access.log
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
    chown 1000 agent/*.key   # user of the agent image'

echo
echo "Ready. Next: docker compose up -d --build --wait"
if $new_env; then
    echo "Sign in as admin with BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD from .env"
fi
