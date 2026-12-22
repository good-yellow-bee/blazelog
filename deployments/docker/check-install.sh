#!/usr/bin/env bash
# Write a log line to the folder the agent reads and wait until the API returns it over HTTPS.

set -euo pipefail
cd "$(dirname "$0")"

# Value of a variable: from the environment, else from .env, else the default.
setting() { # name, default
    local value=${!1:-}
    [ -n "$value" ] || value=$(sed -n "s/^$1=//p" .env | tail -n 1)
    echo "${value:-$2}"
}

port=$(setting BLAZELOG_HTTP_PORT 8080)
url="https://localhost:${port##*:}"
log_dir=$(setting BLAZELOG_LOG_DIR ./logs)
if [ "$log_dir" != ./logs ]; then
    echo "this check writes test lines, so it runs only while the agent reads ./logs, not $log_dir" >&2
    exit 1
fi
log_file=logs/access.log
password=$(setting BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD "")
marker="install-check-$(openssl rand -hex 6)"
start=$(date -u +%Y-%m-%dT%H:%M:%SZ)

api() { curl --silent --show-error --fail --cacert certs/ca/ca.crt "$@"; }

token=$(printf '{"username":"admin","password":"%s"}' "$password" |
    api -H "Content-Type: application/json" --data @- "$url/api/v1/auth/login" |
    sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')
[ -n "$token" ] || { echo "login failed" >&2; exit 1; }

for _ in $(seq 20); do
    # A new agent starts at the end of the file, so an early line may be missed: write it again.
    echo "192.0.2.1 - - [$(LC_ALL=C date '+%d/%b/%Y:%H:%M:%S %z')] \"GET /$marker HTTP/1.1\" 500 12 \"-\" \"check\"" >> "$log_file"
    sleep 3
    found=$(printf 'header = "Authorization: Bearer %s"\n' "$token" |
        api --config - --get --data-urlencode "start=$start" --data "search_mode=substring&q=$marker" "$url/api/v1/logs")
    if [[ "$found" == *"GET /$marker"* ]]; then
        echo "OK: the log line \"GET /$marker\" came back from $url"
        exit 0
    fi
done
echo "the log line did not arrive within a minute; see: docker compose --profile agent logs" >&2
exit 1
