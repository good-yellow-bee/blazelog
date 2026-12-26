#!/usr/bin/env bash
# Start a fresh blazelog-server with throwaway secrets and test accounts,
# wait until it is ready, run the Playwright E2E suite, then clean up.
#
# Usage: scripts/run-e2e.sh [server-binary] [-- playwright args...]
# Example: scripts/run-e2e.sh build/blazelog-server
#          scripts/run-e2e.sh -- --grep "Login"
#
# With E2E_CLICKHOUSE (native address, host:port) and E2E_CLICKHOUSE_HTTP (URL)
# the server stores logs there and the tests with real entries run too. They
# use the database blazelog_e2e.

set -euo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
SERVER_BIN="${ROOT_DIR}/build/blazelog-server"

if [ $# -gt 0 ] && [ "$1" != "--" ]; then
    SERVER_BIN="$1"
    shift
fi
if [ $# -gt 0 ] && [ "$1" = "--" ]; then
    shift
fi

if [ ! -x "$SERVER_BIN" ]; then
    echo "server binary not found or not executable: $SERVER_BIN" >&2
    echo "build it first with: make build-server" >&2
    exit 1
fi
SERVER_BIN=$(cd "$(dirname "$SERVER_BIN")" && pwd)/$(basename "$SERVER_BIN")

TMP_BASE="${TMPDIR:-/tmp}"
WORK_DIR=$(mktemp -d "${TMP_BASE%/}/blz-e2e.XXXXXX")
SERVER_PID=""
TEST_EXIT=0

cleanup() {
    local exit_code=$?
    trap - EXIT INT TERM
    if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" 2>/dev/null; then
        kill "$SERVER_PID" 2>/dev/null || true
        wait "$SERVER_PID" 2>/dev/null || true
    fi
    if [ "$exit_code" -ne 0 ] && [ -f "$WORK_DIR/server.log" ]; then
        echo "--- blazelog-server log ---" >&2
        cat "$WORK_DIR/server.log" >&2
        echo "--- end server log ---" >&2
    fi
    rm -rf "$WORK_DIR"
    exit "$exit_code"
}
trap cleanup EXIT INT TERM

find_free_port() {
    node -e '
      const net = require("net");
      const s = net.createServer();
      s.listen(0, "127.0.0.1", () => {
        console.log(s.address().port);
        s.close();
      });
    '
}

HTTP_PORT=$(find_free_port)
GRPC_PORT=$(find_free_port)
while [ "$GRPC_PORT" = "$HTTP_PORT" ]; do
    GRPC_PORT=$(find_free_port)
done

BASE_URL="http://127.0.0.1:${HTTP_PORT}"

master_key=$(openssl rand -base64 32)
db_key=$(openssl rand -base64 32)
jwt_secret=$(openssl rand -base64 32)
csrf_secret=$(openssl rand -base64 32)

# Generate compliant passwords (>=12 chars, upper, lower, digit, symbol)
export E2E_ADMIN_PASSWORD="${E2E_ADMIN_PASSWORD:-Aa1!$(openssl rand -hex 12)}"
export E2E_OPERATOR_PASSWORD="${E2E_OPERATOR_PASSWORD:-Bb2@$(openssl rand -hex 12)}"
export E2E_VIEWER_PASSWORD="${E2E_VIEWER_PASSWORD:-Cc3#$(openssl rand -hex 12)}"
export BASE_URL

CLICKHOUSE_CONFIG=""
if [ -n "${E2E_CLICKHOUSE:-}" ]; then
    curl -fsS "${E2E_CLICKHOUSE_HTTP:?set it together with E2E_CLICKHOUSE}/" \
        --data-binary "CREATE DATABASE IF NOT EXISTS blazelog_e2e"
    CLICKHOUSE_CONFIG="clickhouse: {enabled: true, addresses: [\"${E2E_CLICKHOUSE}\"], database: blazelog_e2e}"
fi

cat > "$WORK_DIR/server.yaml" <<EOF
server:
  grpc_address: "127.0.0.1:${GRPC_PORT}"
  http_address: "127.0.0.1:${HTTP_PORT}"
  allow_insecure: true
  tls:
    enabled: false

metrics:
  enabled: false

database:
  path: "${WORK_DIR}/blazelog.db"

${CLICKHOUSE_CONFIG}

auth:
  jwt_secret_env: "BLAZELOG_JWT_SECRET"
  csrf_secret_env: "BLAZELOG_CSRF_SECRET"
  access_token_ttl: "24h"
  rate_limit_per_user: 1000
EOF

BLAZELOG_DB_KEY="$db_key" \
    "$SERVER_BIN" init-db -c "$WORK_DIR/server.yaml" >"$WORK_DIR/server.log" 2>&1

BLAZELOG_MASTER_KEY="$master_key" \
BLAZELOG_DB_KEY="$db_key" \
BLAZELOG_JWT_SECRET="$jwt_secret" \
BLAZELOG_CSRF_SECRET="$csrf_secret" \
BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD="$E2E_ADMIN_PASSWORD" \
    "$SERVER_BIN" -c "$WORK_DIR/server.yaml" -a "127.0.0.1:${GRPC_PORT}" >>"$WORK_DIR/server.log" 2>&1 &
SERVER_PID=$!

# Wait until the server reports ready
ready=0
for _ in $(seq 60); do
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
        echo "blazelog-server exited before becoming ready" >&2
        exit 1
    fi
    if "$SERVER_BIN" health --url "${BASE_URL}/health/ready" >/dev/null 2>&1; then
        ready=1
        break
    fi
    sleep 0.5
done

if [ "$ready" -ne 1 ]; then
    echo "blazelog-server did not become ready within 30s" >&2
    exit 1
fi

# Seed one account per non-admin role via the REST API
login_resp=$(
    node -e 'process.stdout.write(JSON.stringify({username: "admin", password: process.env.E2E_ADMIN_PASSWORD}))' \
    | curl -fsS -X POST "${BASE_URL}/api/v1/auth/login" \
        -H "Content-Type: application/json" \
        --data-binary @-
)
access_token=$(printf '%s' "$login_resp" | node -e '
  const data = JSON.parse(require("fs").readFileSync(0, "utf8"));
  const tok = data && data.data && data.data.access_token;
  if (!tok) { process.exit(1); }
  process.stdout.write(tok);
')
export E2E_ADMIN_TOKEN="$access_token"

auth_cfg="$WORK_DIR/curl-auth.cfg"
(umask 077 && printf 'header = "Authorization: Bearer %s"\n' "$access_token" > "$auth_cfg")

create_user() {
    local username="$1"
    local email="$2"
    local role="$3"
    local password_var="$4"
    U="$username" E="$email" R="$role" P="${!password_var}" node -e '
      process.stdout.write(JSON.stringify({username: process.env.U, email: process.env.E, role: process.env.R, password: process.env.P}));
    ' | curl -fsS -X POST "${BASE_URL}/api/v1/users" \
        -K "$auth_cfg" \
        -H "Content-Type: application/json" \
        --data-binary @- >/dev/null
}

create_user "operator" "operator@example.test" "operator" "E2E_OPERATOR_PASSWORD"
create_user "viewer" "viewer@example.test" "viewer" "E2E_VIEWER_PASSWORD"
rm -f "$auth_cfg"

cd "${ROOT_DIR}/e2e"
npx playwright test "$@" || TEST_EXIT=$?
exit "$TEST_EXIT"
