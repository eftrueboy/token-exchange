#!/bin/sh
set -eu

MIGRATIONS_DIR="${MIGRATIONS_DIR:-/migrations}"
PGUSER="${POSTGRES_USER:-tokenx}"
PGDATABASE="${POSTGRES_DB:-token_exchange}"
PGHOST="${PGHOST:-/var/run/postgresql}"
export PGUSER PGDATABASE PGHOST

psql -X -v ON_ERROR_STOP=1 <<'SQL'
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    checksum   TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
SQL

found=0
for file in "$MIGRATIONS_DIR"/[0-9][0-9][0-9]_*.sql; do
    if [ ! -f "$file" ]; then
        continue
    fi
    found=1
    filename="${file##*/}"
    version="${filename%.sql}"
    checksum="$(sha256sum "$file")"
    checksum="${checksum%% *}"

    existing="$(
        psql -X -q -tA -v version="$version" <<'SQL'
SELECT checksum FROM schema_migrations WHERE version = :'version';
SQL
    )"

    if [ -n "$existing" ]; then
        if [ "$existing" != "$checksum" ]; then
            echo "Migration checksum mismatch: $version" >&2
            exit 1
        fi
        echo "Skip $version (already applied)"
        continue
    fi

    echo "Apply $version"
    {
        printf 'BEGIN;\n'
        cat "$file"
        printf "\nINSERT INTO schema_migrations (version, checksum) VALUES (:'version', :'checksum');\n"
        printf 'COMMIT;\n'
    } | psql -X -v ON_ERROR_STOP=1 -v version="$version" -v checksum="$checksum"
done

if [ "$found" -eq 0 ]; then
    echo "No migration files found in $MIGRATIONS_DIR" >&2
    exit 1
fi

echo "Migrations completed"
