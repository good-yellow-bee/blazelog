#!/bin/bash
# Start BlazeLog server and agent for local development

set -e
mode=${1:---update}
case "$mode" in
    --install|--update|--restore) ;;
    *) echo "Expected --install, --update or --restore" >&2; exit 1 ;;
esac

cd "$(dirname "$0")/.."

# Source .env.local if it exists
if [ -f .env.local ]; then
    source .env.local
fi

# Require all secrets to be set - no defaults for security
missing_vars=""
[ -z "$BLAZELOG_MASTER_KEY" ] && missing_vars="$missing_vars BLAZELOG_MASTER_KEY"
[ -z "$BLAZELOG_DB_KEY" ] && missing_vars="$missing_vars BLAZELOG_DB_KEY"
[ -z "$BLAZELOG_JWT_SECRET" ] && missing_vars="$missing_vars BLAZELOG_JWT_SECRET"
[ -z "$BLAZELOG_CSRF_SECRET" ] && missing_vars="$missing_vars BLAZELOG_CSRF_SECRET"
[ -z "$CLICKHOUSE_PASSWORD" ] && missing_vars="$missing_vars CLICKHOUSE_PASSWORD"
[ "$mode" = --install ] && [ -z "$BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD" ] && missing_vars="$missing_vars BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD"

if [ -n "$missing_vars" ]; then
    echo "ERROR: Required environment variables not set:$missing_vars"
    echo ""
    echo "See docs/DEPLOYMENT.md, section Development."
    exit 1
fi

SERVER_CONFIG="${BLAZELOG_SERVER_CONFIG:-configs/server-local.yaml}"
AGENT_CONFIG="${BLAZELOG_AGENT_CONFIG:-configs/agent-local.yaml}"
START_AGENT="${BLAZELOG_START_AGENT:-true}"

if [ ! -f "$SERVER_CONFIG" ]; then
    echo "ERROR: Server config not found: $SERVER_CONFIG"
    exit 1
fi

if [ "$START_AGENT" = "true" ] && [ ! -f "$AGENT_CONFIG" ]; then
    echo "ERROR: Agent config not found: $AGENT_CONFIG"
    exit 1
fi

mkdir -p logs data
touch logs/dev-access.log

# Create nginx log files if they don't exist (mounted from Docker)
if [ -n "$BLAZELOG_NGINX_LOGS_DIR" ]; then
    mkdir -p "$BLAZELOG_NGINX_LOGS_DIR"
    touch "$BLAZELOG_NGINX_LOGS_DIR/access.log" "$BLAZELOG_NGINX_LOGS_DIR/error.log" 2>/dev/null
fi

if [ -f .blazelog-server.pid ] && kill -0 "$(cat .blazelog-server.pid)" 2>/dev/null; then
    echo "ERROR: Server already running (PID: $(cat .blazelog-server.pid))."
    echo "Stop it with: ./scripts/blazelog-stop.sh"
    exit 1
fi

# Resolve database.path using the server's YAML parser and initialize only if empty
DB_PATH=$(./build/blazelog-server db-path -c "$SERVER_CONFIG")
if [ "$mode" = --install ]; then
    ./build/blazelog-server init-db -c "$SERVER_CONFIG"
else
    ./build/blazelog-server db verify --allow-existing-fk-orphans -c "$SERVER_CONFIG"
    if [ "$START_AGENT" = true ] && [ "$AGENT_CONFIG" = configs/agent-local.yaml ] && [ ! -s data/agent-key ]; then
        agents=$(./build/blazelog agent list --db "$DB_PATH")
        if awk '$2 == "dev" && $3 == "(created" { found = 1 } END { exit !found }' <<< "$agents"; then
            echo "Restore data/agent-key before starting the agent." >&2
            exit 1
        fi
    fi
fi

# Start server
echo "Starting server..."
nohup ./build/blazelog-server -c "$SERVER_CONFIG" > logs/server.log 2>&1 &
echo $! > .blazelog-server.pid
echo "Server started (PID: $!)"

sleep 2

# Check server is running
if ! kill -0 $(cat .blazelog-server.pid) 2>/dev/null; then
    echo "ERROR: Server failed to start"
    tail -20 logs/server.log
    exit 1
fi

if [ "$START_AGENT" = "true" ]; then
    # Register the agent once, in a project named dev
    if [ "$AGENT_CONFIG" = "configs/agent-local.yaml" ] && [ ! -s data/agent-key ]; then
        blazectl() { ./build/blazelog "$@" --db "$DB_PATH"; }
        blazectl project show --name dev > /dev/null 2>&1 || blazectl project create --name dev > /dev/null
        key=$(blazectl agent create --name dev --project dev)
        (umask 077 && echo "$key" > data/agent-key)
    fi

    # Start agent
    echo "Starting agent..."
    nohup ./build/blazelog-agent -c "$AGENT_CONFIG" > logs/agent.log 2>&1 &
    echo $! > .blazelog-agent.pid
    echo "Agent started (PID: $!)"
fi

echo ""
echo "BlazeLog running:"
echo "  Web UI: http://localhost:8080"
echo "  Server log: logs/server.log"
if [ "$START_AGENT" = "true" ]; then
    echo "  Agent log: logs/agent.log"
fi
echo ""
echo "Stop with: ./scripts/blazelog-stop.sh"
