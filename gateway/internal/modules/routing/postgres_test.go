package routing_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"token-exchange/gateway/internal/modules/routing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestLookupAliasPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newRoutingTestService(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model, enabled) VALUES
		('enabled-alias', 'tokenhub', 'hy5', TRUE),
		('disabled-alias', 'tokenhub', 'hy6', FALSE)`); err != nil {
		t.Fatal(err)
	}

	enabled, err := svc.LookupAlias(ctx, "enabled-alias")
	if err != nil {
		t.Fatalf("enabled alias lookup: %v", err)
	}
	if enabled != (routing.Alias{Provider: "tokenhub", UpstreamModel: "hy5"}) {
		t.Fatalf("Alias = %+v, want tokenhub/hy5", enabled)
	}

	seeded, err := svc.LookupAlias(ctx, "chat-default")
	if err != nil {
		t.Fatalf("seeded alias lookup: %v", err)
	}
	if seeded != (routing.Alias{Provider: "tokenhub", UpstreamModel: "hy4"}) {
		t.Fatalf("Alias = %+v, want tokenhub/hy4", seeded)
	}

	for _, alias := range []string{"disabled-alias", "does-not-exist"} {
		got, err := svc.LookupAlias(ctx, alias)
		if err == nil {
			t.Fatalf("alias %q unexpectedly resolved to %+v", alias, got)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("alias %q error = %v, want pgx.ErrNoRows", alias, err)
		}
		if got != (routing.Alias{}) {
			t.Fatalf("alias %q returned %+v with an error, want zero value", alias, got)
		}
	}
}

// newRoutingTestService creates a service over a fresh temporary schema with
// migration 001 applied, then drops the schema on test cleanup. It never
// touches the business schema.
func newRoutingTestService(t *testing.T) (routing.Service, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "routing_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	if _, err := pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})

	migration, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "001_init.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 001_init.sql: %v", err)
	}
	return routing.NewService(routing.NewPostgresRepository(pool)), pool
}
