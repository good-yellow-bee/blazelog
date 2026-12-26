#!/usr/bin/env bash
# Smoke-test the CLI binary with an encrypted database:
#   - Mode 1 (default): create a new DB with key, close, reopen, project create & list,
#     refuse wrong and missing key, confirm no plaintext SQLite header, save DB copy if OUT_DB set.
#   - Mode 2 (--verify-existing <db> <expected-project> <new-project>):
#     open an encrypted DB created on another OS/arch, list projects and confirm expected project,
#     create a new project, reopen and confirm both, refuse wrong and missing key.

set -euo pipefail

if [ "$#" -lt 2 ]; then
    echo "Usage:" >&2
    echo "  $0 <cli-binary> <platform-label> [out-db-path]" >&2
    echo "  $0 --verify-existing <cli-binary> <db-path> <expected-project> <new-project>" >&2
    exit 2
fi

RIGHT_KEY="${BLAZELOG_SMOKE_DB_KEY:-synthetic-ci-cross-platform-db-key-32bytes!}"
WRONG_KEY="synthetic-ci-wrong-db-key-32bytes-00000000!"
MASTER_KEY="synthetic-ci-master-key-32bytes-0000000000!"

assert_no_plain_header() {
    local file="$1"
    if [ ! -s "$file" ]; then
        echo "FAIL: database file is missing or empty: $file" >&2
        exit 1
    fi
    # Check first 16 bytes against "SQLite format 3\0" (53514c69746520666f726d6174203300)
    local hex
    hex="$(od -An -tx1 -N16 "$file" | tr -d ' \n\r')"
    if [ "$hex" = "53514c69746520666f726d6174203300" ]; then
        echo "FAIL: plaintext SQLite header found in $file" >&2
        exit 1
    fi
}

assert_refuses_bad_keys() {
    local bin="$1"
    local db="$2"

    if BLAZELOG_DB_KEY="$WRONG_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$bin" project list --db "$db" >/dev/null 2>&1; then
        echo "FAIL: CLI accepted wrong key on $db" >&2
        exit 1
    fi
    echo "OK: wrong key rejected"

    if env -u BLAZELOG_DB_KEY BLAZELOG_MASTER_KEY="$MASTER_KEY" "$bin" project list --db "$db" >/dev/null 2>&1; then
        echo "FAIL: CLI accepted missing key on $db" >&2
        exit 1
    fi
    echo "OK: missing key rejected"
}

TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"

if [ "$1" = "--verify-existing" ]; then
    if [ "$#" -ne 5 ]; then
        echo "Usage: $0 --verify-existing <cli-binary> <db-path> <expected-project> <new-project>" >&2
        exit 2
    fi
    BIN="$2"
    SRC_DB="$3"
    EXPECTED_PROJECT="$4"
    NEW_PROJECT="$5"

    WORK_DIR="$(mktemp -d "${TMP_BASE}/blz-xplat.XXXXXX")"
    trap 'rm -rf "$WORK_DIR"' EXIT
    DB="${WORK_DIR}/xplat.db"
    cp "$SRC_DB" "$DB"

    assert_no_plain_header "$DB"
    assert_refuses_bad_keys "$BIN" "$DB"

    out="$(BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$DB")"
    echo "$out"
    if ! printf '%s\n' "$out" | grep -Fq "$EXPECTED_PROJECT"; then
        echo "FAIL: expected project ${EXPECTED_PROJECT} not found in cross-platform DB" >&2
        exit 1
    fi
    echo "OK: read existing project ${EXPECTED_PROJECT}"

    BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" \
        "$BIN" project create --db "$DB" --name "$NEW_PROJECT" --description "added during cross-platform verify"

    out2="$(BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$DB")"
    echo "$out2"
    if ! printf '%s\n' "$out2" | grep -Fq "$EXPECTED_PROJECT" || ! printf '%s\n' "$out2" | grep -Fq "$NEW_PROJECT"; then
        echo "FAIL: expected both ${EXPECTED_PROJECT} and ${NEW_PROJECT} after reopen" >&2
        exit 1
    fi
    BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" \
        "$BIN" project show --db "$DB" --name "$NEW_PROJECT" >/dev/null
    assert_no_plain_header "$DB"
    echo "OK: cross-platform read/write verified (${EXPECTED_PROJECT} + ${NEW_PROJECT})"
    exit 0
fi

BIN="$1"
LABEL="$2"
OUT_DB="${3:-}"

WORK_DIR="$(mktemp -d "${TMP_BASE}/blz-smoke.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT
DB="${WORK_DIR}/test.db"

# Refuse missing database without creating a file
if BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$DB" >/dev/null 2>&1; then
    echo "FAIL: CLI opened missing database" >&2
    exit 1
fi
if [ -e "$DB" ]; then
    echo "FAIL: CLI created file on missing database check" >&2
    exit 1
fi
echo "OK: missing database refused without creating file"

# Refuse 0-byte empty file without modifying it
EMPTY_DB="${WORK_DIR}/empty.db"
: > "$EMPTY_DB"
if BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$EMPTY_DB" >/dev/null 2>&1; then
    echo "FAIL: CLI opened 0-byte empty file" >&2
    exit 1
fi
if [ -s "$EMPTY_DB" ]; then
    echo "FAIL: CLI modified 0-byte empty file" >&2
    exit 1
fi
echo "OK: 0-byte empty database refused unchanged"

# Explicitly initialize a new encrypted database
BLAZELOG_DB_KEY="$RIGHT_KEY" "$BIN" db init --db "$DB"

# Refuse second init on existing database
if BLAZELOG_DB_KEY="$RIGHT_KEY" "$BIN" db init --db "$DB" >/dev/null 2>&1; then
    echo "FAIL: db init overwrote existing database" >&2
    exit 1
fi
echo "OK: db init refuses existing database"

P1="proj-${LABEL}-1"
P2="proj-${LABEL}-2"

BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" \
    "$BIN" project create --db "$DB" --name "$P1" --description "created on ${LABEL}"

# Reopen and list
out1="$(BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$DB")"
echo "$out1"
if ! printf '%s\n' "$out1" | grep -Fq "$P1"; then
    echo "FAIL: ${P1} not found after reopen" >&2
    exit 1
fi

# Create a second project and reopen again
BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" \
    "$BIN" project create --db "$DB" --name "$P2" --description "second project on ${LABEL}"

out2="$(BLAZELOG_DB_KEY="$RIGHT_KEY" BLAZELOG_MASTER_KEY="$MASTER_KEY" "$BIN" project list --db "$DB")"
echo "$out2"
if ! printf '%s\n' "$out2" | grep -Fq "$P1" || ! printf '%s\n' "$out2" | grep -Fq "$P2"; then
    echo "FAIL: expected ${P1} and ${P2} after second reopen" >&2
    exit 1
fi

assert_no_plain_header "$DB"
assert_refuses_bad_keys "$BIN" "$DB"

if [ -n "$OUT_DB" ]; then
    if [ -s "${DB}-wal" ]; then
        echo "FAIL: non-empty WAL left behind after CLI close: ${DB}-wal" >&2
        exit 1
    fi
    mkdir -p "$(dirname "$OUT_DB")"
    cp "$DB" "$OUT_DB"
    echo "Saved cross-platform DB artifact to ${OUT_DB}"
fi

echo "OK: CLI encrypted DB smoke test passed on ${LABEL}"
