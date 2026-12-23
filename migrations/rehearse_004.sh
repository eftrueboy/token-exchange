#!/bin/sh
set -eu

if [ "${REHEARSAL_CONFIRM:-}" != "1" ]; then
    echo "Set REHEARSAL_CONFIRM=1 to run the disposable 004 rehearsal." >&2
    exit 1
fi
if [ -z "${REHEARSAL_DATABASE_URL:-}" ]; then
    echo "REHEARSAL_DATABASE_URL is required." >&2
    exit 1
fi
if ! command -v psql >/dev/null 2>&1; then
    echo "psql is required." >&2
    exit 1
fi

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
MIGRATIONS_DIR="$ROOT_DIR"
OK_SCHEMA="rehearsal_004_ok_$$_$(date +%s)"
DUP_SCHEMA="rehearsal_004_dup_$$_$(date +%s)"
OK_CREATED=0
DUP_CREATED=0

cleanup() {
    if [ "$OK_CREATED" -eq 1 ]; then
        psql -X -q -v ON_ERROR_STOP=1 "$REHEARSAL_DATABASE_URL" \
            -c "DROP SCHEMA IF EXISTS \"$OK_SCHEMA\" CASCADE" >/dev/null 2>&1 || true
    fi
    if [ "$DUP_CREATED" -eq 1 ]; then
        psql -X -q -v ON_ERROR_STOP=1 "$REHEARSAL_DATABASE_URL" \
            -c "DROP SCHEMA IF EXISTS \"$DUP_SCHEMA\" CASCADE" >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT INT TERM

admin_psql() {
    psql -X -v ON_ERROR_STOP=1 "$REHEARSAL_DATABASE_URL" "$@"
}

schema_psql() {
    schema="$1"
    shift
    PGOPTIONS="-c search_path=${schema},public" \
        psql -X -v ON_ERROR_STOP=1 "$REHEARSAL_DATABASE_URL" "$@"
}

apply_base() {
    schema="$1"
    for migration in 001_init.sql 002_api_keys.sql 003_admin_indexes.sql; do
        schema_psql "$schema" -f "$MIGRATIONS_DIR/$migration" >/dev/null
    done
}

echo "== Scenario 1: empty upgrade and repeat execution =="
admin_psql -c "CREATE SCHEMA \"$OK_SCHEMA\"" >/dev/null
OK_CREATED=1
apply_base "$OK_SCHEMA"
schema_psql "$OK_SCHEMA" -f "$MIGRATIONS_DIR/preflight/004_usage_idempotency_preflight.sql" >/dev/null
schema_psql "$OK_SCHEMA" -f "$MIGRATIONS_DIR/004_usage_idempotency.sql" >/dev/null
schema_psql "$OK_SCHEMA" -f "$MIGRATIONS_DIR/preflight/004_usage_idempotency_preflight.sql" >/dev/null
schema_psql "$OK_SCHEMA" -f "$MIGRATIONS_DIR/004_usage_idempotency.sql" >/dev/null
echo "PASS: 004 applies to an empty schema and is safe to repeat."

echo "== Scenario 2: duplicate data blocks migration and preflight =="
admin_psql -c "CREATE SCHEMA \"$DUP_SCHEMA\"" >/dev/null
DUP_CREATED=1
apply_base "$DUP_SCHEMA"
schema_psql "$DUP_SCHEMA" <<'SQL' >/dev/null
INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
    request_id, attempt_id, resource_id, usage_details, usage_source, status)
VALUES
    (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
     '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
     'model', '{}', 'unknown', 'success'),
    (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
     '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
     'model', '{}', 'unknown', 'success');
SQL
if schema_psql "$DUP_SCHEMA" -f "$MIGRATIONS_DIR/004_usage_idempotency.sql" >/dev/null 2>&1; then
    echo "FAIL: 004 unexpectedly succeeded with duplicate data." >&2
    exit 1
fi
if schema_psql "$DUP_SCHEMA" -f "$MIGRATIONS_DIR/preflight/004_usage_idempotency_preflight.sql" >/dev/null 2>&1; then
    echo "FAIL: preflight unexpectedly succeeded with duplicate data." >&2
    exit 1
fi
echo "PASS: duplicate data blocks both 004 and preflight."

echo "004 rehearsal completed successfully."
