package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestMigration004PreflightValidatesIndexDefinition(t *testing.T) {
	pool, _ := newMigrationTestSchema(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	ctx := context.Background()
	preflight := readMigrationFile(t, "preflight/004_usage_idempotency_preflight.sql")

	// Before 004 the index is absent, which is the expected pre-migration state.
	assertPreflightDuplicateGroups(t, pool, preflight, 0)
	if _, err := pool.Exec(ctx, preflight); err != nil {
		t.Fatalf("preflight before 004: %v", err)
	}
	applyMigrationFile(t, pool, "004_usage_idempotency.sql")
	if _, err := pool.Exec(ctx, preflight); err != nil {
		t.Fatalf("preflight after 004: %v", err)
	}

	const wantInvalid = "004 preflight failed: unique index definition is invalid"
	cases := []struct {
		name string
		ddl  string
	}{
		{
			name: "non_unique_index",
			ddl: `DROP INDEX uq_usage_events_request_attempt_type;
				CREATE INDEX uq_usage_events_request_attempt_type
				ON usage_events (request_id, attempt_id, event_type);`,
		},
		{
			name: "partial_unique_index",
			ddl: `DROP INDEX uq_usage_events_request_attempt_type;
				CREATE UNIQUE INDEX uq_usage_events_request_attempt_type
				ON usage_events (request_id, attempt_id, event_type)
				WHERE event_type = 'llm_call';`,
		},
		{
			name: "wrong_column_order",
			ddl: `DROP INDEX uq_usage_events_request_attempt_type;
				CREATE UNIQUE INDEX uq_usage_events_request_attempt_type
				ON usage_events (attempt_id, request_id, event_type);`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, tc.ddl); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, preflight); err == nil || !strings.Contains(err.Error(), wantInvalid) {
				t.Fatalf("preflight error = %v, want %q", err, wantInvalid)
			}
		})
	}

	// Restore the valid 004 index and confirm preflight accepts it again.
	restore := `DROP INDEX uq_usage_events_request_attempt_type; ` + strings.TrimSpace(readMigrationFile(t, "004_usage_idempotency.sql"))
	if _, err := pool.Exec(ctx, restore); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, preflight); err != nil {
		t.Fatalf("preflight with valid restored index: %v", err)
	}
}

func TestMigration004PreflightReportsDuplicateGroups(t *testing.T) {
	pool, _ := newMigrationTestSchema(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	ctx := context.Background()
	preflight := readMigrationFile(t, "preflight/004_usage_idempotency_preflight.sql")
	assertPreflightDuplicateGroups(t, pool, preflight, 0)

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
	assertPreflightDuplicateGroups(t, pool, preflight, 1)
	if _, err := pool.Exec(ctx, preflight); err == nil || !strings.Contains(err.Error(), "004 preflight failed") {
		t.Fatalf("preflight error = %v, want explicit preflight failure", err)
	}
}

// 004 uses a plain CREATE UNIQUE INDEX, which takes a SHARE lock and therefore
// waits for active usage_events write transactions. Quantifying that behavior
// justifies the §5.2 stop-writes step and provides a window sizing sample.
func TestMigration004CreateIndexBlocksOnActiveWrites(t *testing.T) {
	pool, _ := newMigrationTestSchema(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	ctx := context.Background()
	const rows = 10000
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, resource_id, usage_details, usage_source, status)
		SELECT gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		       gen_random_uuid(), gen_random_uuid(), 'model', '{}', 'unknown', 'success'
		FROM generate_series(1, $1)`, rows); err != nil {
		t.Fatal(err)
	}

	writer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, resource_id, usage_details, usage_source, status)
		VALUES (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		        gen_random_uuid(), gen_random_uuid(), 'model', '{}', 'unknown', 'success')`); err != nil {
		t.Fatal(err)
	}

	ddl := readMigrationFile(t, "004_usage_idempotency.sql")
	ddlCtx, cancelDDL := context.WithCancel(context.Background())
	defer cancelDDL()
	done := make(chan error, 1)
	go func() {
		_, err := pool.Exec(ddlCtx, ddl)
		done <- err
	}()

	// Wait until PostgreSQL actually reports the DDL blocked on a lock, rather
	// than relying on a fixed sleep that could pass before the DDL reaches PG.
	waitStart := time.Now()
	locked := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("004 completed while an active usage_events write transaction was open: %v", err)
		default:
		}
		var count int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database()
			  AND wait_event_type = 'Lock'
			  AND query LIKE '%CREATE UNIQUE INDEX%'`).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			locked = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !locked {
		t.Fatal("004 did not reach a PostgreSQL lock wait while the write transaction was open")
	}
	blockedFor := time.Since(waitStart)

	commitCtx, cancelCommit := context.WithTimeout(ctx, 10*time.Second)
	defer cancelCommit()
	if err := tx.Commit(commitCtx); err != nil {
		t.Fatal(err)
	}
	buildStart := time.Now()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("004 after writer commit: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("004 did not finish after writer commit")
	}
	t.Logf("004 waited %v for active write lock; created unique index on %d usage_events rows in %v after commits stopped",
		blockedFor, rows, time.Since(buildStart))
}

func assertPreflightDuplicateGroups(t *testing.T, pool *pgxpool.Pool, preflight string, want int) {
	t.Helper()
	firstStatement := strings.Split(preflight, "DO $$")[0]
	var got int
	if err := pool.QueryRow(context.Background(), firstStatement).Scan(&got); err != nil {
		t.Fatalf("read preflight duplicate_groups: %v", err)
	}
	if got != want {
		t.Fatalf("preflight duplicate_groups = %d, want %d", got, want)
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
	if config.MaxConns < 4 {
		config.MaxConns = 4
	}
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
