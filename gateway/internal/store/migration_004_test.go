package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMigration004RehearsalEmptyAndRepeat(t *testing.T) {
	pool, _ := newMigrationTestSchema(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	ctx := context.Background()
	applyMigrationFile(t, pool, "preflight/004_usage_idempotency_preflight.sql")
	applyMigrationFile(t, pool, "004_usage_idempotency.sql")
	applyMigrationFile(t, pool, "preflight/004_usage_idempotency_preflight.sql")
	applyMigrationFile(t, pool, "004_usage_idempotency.sql")

	var valid bool
	if err := pool.QueryRow(ctx, `SELECT i.indisunique AND i.indisvalid AND i.indpred IS NULL AND (
		SELECT array_agg(a.attname ORDER BY u.ord)::text[]
		FROM unnest(i.indkey) WITH ORDINALITY AS u(attnum, ord)
		JOIN pg_attribute AS a ON a.attrelid=i.indrelid AND a.attnum=u.attnum
	) = ARRAY['request_id','attempt_id','event_type']::text[]
	FROM pg_index i WHERE i.indexrelid=to_regclass(quote_ident(current_schema()) || '.uq_usage_events_request_attempt_type')`).Scan(&valid); err != nil {
		t.Fatal(err)
	}
	if !valid {
		t.Fatal("004 unique index is missing or has an invalid definition")
	}
}

func TestMigration004RehearsalDuplicateFails(t *testing.T) {
	pool, _ := newMigrationTestSchema(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, resource_id, usage_details, usage_source, status)
		VALUES
		(gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		 '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
		 'model', '{}', 'unknown', 'success'),
		(gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		 '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
		 'model', '{}', 'unknown', 'success')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readMigrationFile(t, "004_usage_idempotency.sql")); err == nil {
		t.Fatal("004 unexpectedly succeeded with duplicate data")
	} else if !strings.Contains(err.Error(), "could not create unique index") {
		t.Fatalf("004 error = %v, want unique index creation failure", err)
	}
	if _, err := pool.Exec(ctx, readMigrationFile(t, "preflight/004_usage_idempotency_preflight.sql")); err == nil {
		t.Fatal("preflight unexpectedly succeeded with duplicate data")
	} else if !strings.Contains(err.Error(), "004 preflight failed") {
		t.Fatalf("preflight error = %v, want explicit preflight failure", err)
	}
}

func newMigrationTestSchema(t *testing.T, migrations ...string) (*pgxpool.Pool, string) {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "migration_004_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	config = config.Copy()
	config.ConnConfig.RuntimeParams["search_path"] = fmt.Sprintf(`"%s", public`, schema)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		applyMigrationFile(t, pool, migration)
	}
	return pool, schema
}

func applyMigrationFile(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), readMigrationFile(t, name)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

func readMigrationFile(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
