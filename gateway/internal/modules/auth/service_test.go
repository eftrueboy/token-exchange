package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	contractauth "token-exchange/gateway/internal/contracts/auth"
)

type fakeRepository struct {
	get func(ctx context.Context, keyHash string) (contractauth.KeyInfo, error)
}

func (f *fakeRepository) GetAPIKeyInfo(ctx context.Context, keyHash string) (contractauth.KeyInfo, error) {
	return f.get(ctx, keyHash)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type ctxKey struct{}

func TestHashTokenMatchesSHA256Hex(t *testing.T) {
	// Demo key plaintext and hash are pinned by migrations/002_api_keys.sql.
	const demoToken = "sk-demo-123456"
	const demoHash = "021a8aa1ce2f5a0ab7b5d5c8583521f99f3121e4149dc31e71dbb38ef6a2944e"
	if got := hashToken(demoToken); got != demoHash {
		t.Fatalf("hashToken(%q) = %q, want %q", demoToken, got, demoHash)
	}

	for _, token := range []string{"", "sk-demo-123456", "token with spaces", "密钥-unicode-🔑"} {
		got := hashToken(token)
		if got != sha256Hex(token) {
			t.Errorf("hashToken(%q) = %q, want %q", token, got, sha256Hex(token))
		}
		if len(got) != 64 || got != strings.ToLower(got) {
			t.Errorf("hashToken(%q) = %q, want 64 lowercase hex chars", token, got)
		}
	}
}

func TestAuthenticatePassesHashAndContextAndMapsIdentity(t *testing.T) {
	want := contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}
	for _, token := range []string{"sk-demo-123456", "sk-with spaces", "密钥-unicode-🔑", ""} {
		t.Run(token, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
			wantHash := sha256Hex(token)
			calls := 0
			repo := &fakeRepository{get: func(gotCtx context.Context, gotHash string) (contractauth.KeyInfo, error) {
				calls++
				if gotCtx.Value(ctxKey{}) != "marker" {
					t.Error("context was not forwarded to repository")
				}
				if gotHash != wantHash {
					t.Errorf("repository received hash %q, want %q", gotHash, wantHash)
				}
				if gotHash == token && token != "" {
					t.Error("repository received raw token instead of hash")
				}
				return want, nil
			}}

			got, err := NewService(repo).Authenticate(ctx, token)
			if err != nil {
				t.Fatalf("Authenticate returned error: %v", err)
			}
			if calls != 1 {
				t.Fatalf("repository called %d times, want 1", calls)
			}
			if got != want {
				t.Fatalf("KeyInfo = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAuthenticateConvertsLookupFailuresToSentinel(t *testing.T) {
	const token = "sk-secret-token-do-not-leak"
	wantHash := sha256Hex(token)

	cases := []struct {
		name   string
		lookup error
	}{
		{name: "no rows", lookup: pgx.ErrNoRows},
		{name: "inactive key", lookup: errors.New("status is not active")},
		{name: "connection refused", lookup: errors.New("dial tcp 127.0.0.1:5432: connection refused")},
		{name: "authentication failed", lookup: errors.New("password authentication failed for user gateway")},
		{name: "scan failure", lookup: errors.New("cannot scan NULL into string")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeRepository{get: func(_ context.Context, gotHash string) (contractauth.KeyInfo, error) {
				if gotHash != wantHash {
					t.Errorf("repository hash = %q, want %q", gotHash, wantHash)
				}
				return contractauth.KeyInfo{APIKeyID: "partial"}, tc.lookup
			}}

			got, err := NewService(repo).Authenticate(context.Background(), token)
			if err != contractauth.ErrInvalidCredentials || !errors.Is(err, contractauth.ErrInvalidCredentials) {
				t.Fatalf("error = %v, want contractauth.ErrInvalidCredentials", err)
			}
			if got != (contractauth.KeyInfo{}) {
				t.Fatalf("KeyInfo = %+v, want zero value", got)
			}
			text := err.Error()
			for _, forbidden := range []string{token, wantHash, tc.lookup.Error()} {
				if strings.Contains(text, forbidden) {
					t.Errorf("error %q leaked %q", text, forbidden)
				}
			}
		})
	}
}
