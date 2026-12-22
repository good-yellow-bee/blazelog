#!/bin/bash
# run.sh fast|full [runner flags, for example -only 'server-.*']
set -euo pipefail
cd "$(dirname "$0")"

part=${1:-}
shift || true
case $part in
  fast) args=() ;;
  full) args=(-full) ;;
  *) echo "usage: $0 fast|full [-only pattern] [-parallel n]" >&2; exit 2 ;;
esac

project=blz-bench-$$
BENCH_OUT=$(cd ../.. && pwd)/build/bench/$(date +%Y%m%d-%H%M%S)-$part
export BENCH_OUT
mkdir -p "$BENCH_OUT"

docker volume create blz-bench-go-cache >/dev/null # kept between runs
docker volume create blz-bench-build-cache >/dev/null

compose() { docker compose -p "$project" "$@"; }
trap 'compose down -v --remove-orphans >/dev/null 2>&1 || echo "clean up by hand: docker compose -p $project down -v" >&2' EXIT

echo "report and logs: $BENCH_OUT"
compose run --rm --quiet-pull runner ${args[@]+"${args[@]}"} "$@"
