package routing_test

import (
	"context"
	"errors"
	"os"
	"testing"

	contractrouting "token-exchange/gateway/internal/contracts/routing"
	"token-exchange/gateway/internal/modules/routing"

	"github.com/jackc/pgx/v5"
)

// Compile-time checks that the real provider and its exported aliases are
// identical to the shared contract.
var (
	_ contractrouting.Service                  = routing.NewService(nil)
	_ routing.Service                          = routing.NewService(nil)
	_ func(routing.Repository) routing.Service = routing.NewService
	_ routing.Repository                       = routing.NewPostgresRepository(nil)
	_ routing.Service                          = (*contractrouting.MockService)(nil)
	_ contractrouting.Alias                    = routing.Alias{}
)

func TestRealProviderImplementsContractService(t *testing.T) {
	want := contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}
	repo := &contractRepository{lookup: func(_ context.Context, alias string) (contractrouting.Alias, error) {
		if alias != "gpt-4o" {
			t.Errorf("provider received alias %q, want %q", alias, "gpt-4o")
		}
		return want, nil
	}}
	var svc contractrouting.Service = routing.NewService(repo)

	got, err := svc.LookupAlias(context.Background(), "gpt-4o")
	if err != nil {
		t.Fatalf("LookupAlias error = %v, want nil", err)
	}
	if got != want {
		t.Fatalf("Alias = %+v, want %+v", got, want)
	}
}

func TestRealProviderContractErrorIsNotWrapped(t *testing.T) {
	wantErr := errors.New("no rows in result set")
	repo := &contractRepository{lookup: func(context.Context, string) (contractrouting.Alias, error) {
		return contractrouting.Alias{}, wantErr
	}}
	var svc contractrouting.Service = routing.NewService(repo)

	got, err := svc.LookupAlias(context.Background(), "missing")
	if err != wantErr {
		t.Fatalf("error = %v, want the identical provider error %v", err, wantErr)
	}
	if got != (contractrouting.Alias{}) {
		t.Fatalf("Alias = %+v, want zero value", got)
	}
}

// contractRepository is an external-package test double: it proves callers can
// supply a Repository without depending on the concrete implementation.
type contractRepository struct {
	lookup func(context.Context, string) (contractrouting.Alias, error)
}

func (c *contractRepository) LookupAlias(ctx context.Context, alias string) (contractrouting.Alias, error) {
	return c.lookup(ctx, alias)
}

// TestRealProviderContractPostgres runs the real provider (Postgres-backed
// repository) through the public contract. It is skipped unless the main
// controller provides TEST_DATABASE_URL.
func TestRealProviderContractPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	impl, pool := newRoutingTestService(t)
	var svc contractrouting.Service = impl
	ctx := context.Background()

	got, err := svc.LookupAlias(ctx, "chat-default")
	if err != nil {
		t.Fatal(err)
	}
	if got != (contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "hy4"}) {
		t.Fatalf("Alias = %+v, want tokenhub/hy4", got)
	}

	if _, err := svc.LookupAlias(ctx, "does-not-exist"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing alias error = %v, want pgx.ErrNoRows unchanged", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE model_aliases SET enabled = FALSE WHERE alias = 'chat-default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LookupAlias(ctx, "chat-default"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("disabled alias error = %v, want pgx.ErrNoRows unchanged", err)
	}
}
