package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	contractauth "token-exchange/gateway/internal/contracts/auth"
	"token-exchange/gateway/internal/infra/database"
	authmodule "token-exchange/gateway/internal/modules/auth"
)

// Compile-time checks that the real provider and its repository satisfy the
// public contract and expected constructor shapes.
var (
	_ contractauth.Service                                        = authmodule.NewService(nil)
	_ authmodule.Repository                                       = (*authmodule.PostgresRepository)(nil)
	_ contractauth.Service                                        = (*contractauth.MockService)(nil)
	_ func(authmodule.Repository, ...string) contractauth.Service = authmodule.NewService
	_ func(database.Querier) *authmodule.PostgresRepository       = authmodule.NewPostgresRepository
)

type stubRepository struct {
	get func(ctx context.Context, keyHash string) (contractauth.KeyInfo, error)
}

func (s stubRepository) GetAPIKeyInfo(ctx context.Context, keyHash string) (contractauth.KeyInfo, error) {
	return s.get(ctx, keyHash)
}

func contractHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func TestProviderImplementsContractService(t *testing.T) {
	const token = "sk-raw-token"
	want := contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}
	var receivedHash string
	provider := authmodule.NewService(stubRepository{get: func(_ context.Context, keyHash string) (contractauth.KeyInfo, error) {
		receivedHash = keyHash
		return want, nil
	}})

	var svc contractauth.Service = provider
	got, err := svc.Authenticate(context.Background(), token)
	if err != nil {
		t.Fatalf("Authenticate returned error: %v", err)
	}
	if got != want {
		t.Fatalf("KeyInfo = %+v, want %+v", got, want)
	}
	if receivedHash != contractHash(token) {
		t.Fatalf("repository hash = %q, want SHA-256 hex of raw token %q", receivedHash, contractHash(token))
	}
}

func TestProviderContractSentinelAndNoLeak(t *testing.T) {
	const token = "sk-secret-token"
	cases := []struct {
		name   string
		lookup error
	}{
		{name: "missing key", lookup: pgx.ErrNoRows},
		{name: "inactive key", lookup: errors.New("status = disabled")},
		{name: "database error", lookup: errors.New("connection refused")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := authmodule.NewService(stubRepository{get: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{}, tc.lookup
			}})
			var svc contractauth.Service = provider

			got, err := svc.Authenticate(context.Background(), token)
			if !errors.Is(err, contractauth.ErrInvalidCredentials) {
				t.Fatalf("error = %v, want contractauth.ErrInvalidCredentials", err)
			}
			if got != (contractauth.KeyInfo{}) {
				t.Fatalf("KeyInfo = %+v, want zero value", got)
			}
			text := err.Error()
			if strings.Contains(text, token) || strings.Contains(text, contractHash(token)) ||
				strings.Contains(text, tc.lookup.Error()) {
				t.Fatalf("error %q leaked credentials or underlying error", text)
			}
			wrapped := fmt.Errorf("middleware: %w", err)
			if !errors.Is(wrapped, contractauth.ErrInvalidCredentials) {
				t.Fatal("wrapped error must match the contract sentinel")
			}
		})
	}
}

func TestProviderContractSentinelIdentity(t *testing.T) {
	provider := authmodule.NewService(stubRepository{get: func(context.Context, string) (contractauth.KeyInfo, error) {
		return contractauth.KeyInfo{}, pgx.ErrNoRows
	}})
	_, err := provider.Authenticate(context.Background(), "bad-token")
	if err != contractauth.ErrInvalidCredentials {
		t.Fatalf("provider returned %v, want the exact contract sentinel", err)
	}
	if contractauth.ErrInvalidCredentials.Error() != "invalid credentials" {
		t.Fatalf("sentinel text = %q, want %q", contractauth.ErrInvalidCredentials.Error(), "invalid credentials")
	}
}

func TestProviderContractPostgres(t *testing.T) {
	svc, _ := newTestProvider(t)
	var contractSvc contractauth.Service = svc

	got, err := contractSvc.Authenticate(context.Background(), "sk-demo-123456")
	if err != nil {
		t.Fatal(err)
	}
	if got != (contractauth.KeyInfo{APIKeyID: "key_demo_01", TenantID: "tenant_demo_01", UserID: "user_demo_01"}) {
		t.Fatalf("KeyInfo = %+v, want demo key identity", got)
	}
	if _, err := contractSvc.Authenticate(context.Background(), "sk-does-not-exist"); !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("missing key error = %v, want contractauth.ErrInvalidCredentials", err)
	}
}
