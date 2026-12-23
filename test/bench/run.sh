#!/bin/bash
# run.sh fast|full [runner flags, for example -only 'server-.*']
set -euo pipefail

compose() { docker compose -p "$project" "$@"; }

cleanup() {
  compose --profile web down -v --remove-orphans >/dev/null 2>&1 ||
    echo "clean up by hand: docker compose -p $project --profile web down -v" >&2
}

# A function, so that bash has read the whole script before a long run starts.
main() {
  local part=${1:-} args=()
  shift || true
  case $part in
    fast) ;;
    full) args=(-full) ;;
    *) echo "usage: $0 fast|full [-only pattern] [-parallel n]" >&2; exit 2 ;;
  esac

  cd "$(dirname "$0")"
  project=blz-bench-$$
  BENCH_OUT=$(cd ../.. && pwd)/build/bench/$(date +%Y%m%d-%H%M%S)-$part
  export BENCH_OUT
  mkdir -p "$BENCH_OUT"
  : "${BENCH_GO_IMAGE:=golang:$(awk '$1 == "go" {print $2}' ../../go.mod)}"
  export BENCH_GO_IMAGE
  local name value
  for name in BLAZELOG_MASTER_KEY BLAZELOG_DB_KEY BLAZELOG_JWT_SECRET BLAZELOG_CSRF_SECRET CLICKHOUSE_PASSWORD; do
    value=$(openssl rand -base64 32) # apart from export, which would hide a failure
    export "$name=$value"
  done
  BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD="$(openssl rand -base64 24)Aa1!" # every kind of character the server asks for
  export BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD
  echo "report and logs: $BENCH_OUT"

  docker volume create blz-bench-go-cache >/dev/null # kept between runs
  docker volume create blz-bench-build-cache >/dev/null
  trap cleanup EXIT

  if [ "$part" = full ] || [[ " $*" == *"-only"* ]]; then # -only may pick web cases
    compose --profile web up -d --quiet-pull fpm fpm-file nginx apache
  fi
  compose run --rm --quiet-pull runner ${args[@]+"${args[@]}"} "$@"
}

main "$@"
