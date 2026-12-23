package auth_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	appconfig "token-exchange/gateway/internal/config"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	authmodule "token-exchange/gateway/internal/modules/auth"
)

func TestProductionBlocksSeededDemoKeyPostgres(t *testing.T) {
	_, pool := newTestProvider(t)
	svc := authmodule.NewService(authmodule.NewPostgresRepository(pool), appconfig.DemoAPIKeyHash)

	_, err := svc.Authenticate(context.Background(), "sk-demo-123456")
	if !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("demo key error = %v, want ErrInvalidCredentials", err)
	}
}

func TestAuthenticatePostgres(t *testing.T) {
	svc, pool := newTestProvider(t)
	ctx := context.Background()

	// migrations/002_api_keys.sql seeds key_demo_01 for plaintext sk-demo-123456.
	got, err := svc.Authenticate(ctx, "sk-demo-123456")
	if err != nil {
		t.Fatal(err)
	}
	if got != (contractauth.KeyInfo{APIKeyID: "key_demo_01", TenantID: "tenant_demo_01", UserID: "user_demo_01"}) {
		t.Fatalf("demo key identity = %+v, want key_demo_01/tenant_demo_01/user_demo_01", got)
	}

	const customToken = "sk-custom-abcdef"
	insertAPIKey(t, pool, "key_custom", "tenant_custom", "user_custom", contractHash(customToken), "active")
	got, err = svc.Authenticate(ctx, customToken)
	if err != nil {
		t.Fatal(err)
	}
	if got != (contractauth.KeyInfo{APIKeyID: "key_custom", TenantID: "tenant_custom", UserID: "user_custom"}) {
		t.Fatalf("custom key identity = %+v, want key_custom/tenant_custom/user_custom", got)
	}

	// Passing the stored hash as a token must not authenticate (double hashing).
	// Inactive keys must not authenticate even when their hash matches.
	insertAPIKey(t, pool, "key_disabled", "tenant_disabled", "user_disabled", contractHash("sk-disabled"), "disabled")
	insertAPIKey(t, pool, "key_revoked", "tenant_revoked", "user_revoked", contractHash("sk-revoked"), "revoked")
	cases := []struct {
		name  string
		token string
	}{
		{name: "missing key", token: "sk-unknown"},
		{name: "empty token", token: ""},
		{name: "hash as token", token: contractHash(customToken)},
		{name: "disabled key", token: "sk-disabled"},
		{name: "revoked key", token: "sk-revoked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, err := svc.Authenticate(ctx, tc.token)
			if !errors.Is(err, contractauth.ErrInvalidCredentials) {
				t.Fatalf("error = %v, want contractauth.ErrInvalidCredentials", err)
			}
			if info != (contractauth.KeyInfo{}) {
				t.Fatalf("KeyInfo = %+v, want zero value", info)
			}
			text := err.Error()
			if tc.token != "" && strings.Contains(text, tc.token) {
				t.Fatalf("error %q leaked token", text)
			}
			if strings.Contains(text, contractHash(tc.token)) {
				t.Fatalf("error %q leaked token hash", text)
			}
		})
	}
}

func TestAuthenticateDatabaseErrorPostgres(t *testing.T) {
	svc, _ := newTestProvider(t)
	const token = "sk-demo-123456"

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.Authenticate(cancelled, token)
	if !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("cancelled context error = %v, want contractauth.ErrInvalidCredentials", err)
	}
	if strings.Contains(err.Error(), "context canceled") || strings.Contains(err.Error(), token) ||
		strings.Contains(err.Error(), contractHash(token)) {
		t.Fatalf("error %q leaked underlying error or credentials", err.Error())
	}

	// Use a dedicated pool so the test schema's pool stays open for t.Cleanup's
	// DROP SCHEMA.
	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	closedPool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	closedPool.Close()
	closedSvc := authmodule.NewService(authmodule.NewPostgresRepository(closedPool))

	_, err = closedSvc.Authenticate(context.Background(), token)
	if !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("closed pool error = %v, want contractauth.ErrInvalidCredentials", err)
	}
	if strings.Contains(err.Error(), "closed pool") || strings.Contains(err.Error(), token) ||
		strings.Contains(err.Error(), contractHash(token)) {
		t.Fatalf("error %q leaked underlying error or credentials", err.Error())
	}
}

func TestRepositoryGetAPIKeyInfoPostgres(t *testing.T) {
	_, pool := newTestProvider(t)
	repo := authmodule.NewPostgresRepository(pool)
	ctx := context.Background()

	got, err := repo.GetAPIKeyInfo(ctx, contractHash("sk-demo-123456"))
	if err != nil {
		t.Fatal(err)
	}
	if got != (contractauth.KeyInfo{APIKeyID: "key_demo_01", TenantID: "tenant_demo_01", UserID: "user_demo_01"}) {
		t.Fatalf("KeyInfo = %+v, want demo key identity", got)
	}

	for _, hash := range []string{contractHash("sk-unknown"), contractHash("sk-disabled")} {
		if _, err := repo.GetAPIKeyInfo(ctx, hash); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("repository error = %v, want pgx.ErrNoRows (service owns conversion)", err)
		}
	}
}

func newTestProvider(t *testing.T) (contractauth.Service, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "auth_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	for _, name := range []string{"001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql", "004_usage_idempotency.sql"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return authmodule.NewService(authmodule.NewPostgresRepository(pool)), pool
}

func insertAPIKey(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, hash, status string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO api_keys(id, tenant_id, user_id, key_hash, status)
		VALUES ($1, $2, $3, $4, $5)`, id, tenantID, userID, hash, status)
	if err != nil {
		t.Fatal(err)
	}
}
