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

func TestAuthenticateBlockedHashRejectsBeforeRepository(t *testing.T) {
	// Pinned hash of the demo key seeded by migrations/002_api_keys.sql
	// (config.DemoAPIKeyHash).
	const demoHash = "021a8aa1ce2f5a0ab7b5d5c8583521f99f3121e4149dc31e71dbb38ef6a2944e"
	const demoToken = "sk-demo-123456"

	calls := 0
	repo := &fakeRepository{get: func(context.Context, string) (contractauth.KeyInfo, error) {
		calls++
		return contractauth.KeyInfo{APIKeyID: "key_demo_01"}, nil
	}}

	got, err := NewService(repo, demoHash).Authenticate(context.Background(), demoToken)
	if err != contractauth.ErrInvalidCredentials || !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("error = %v, want contractauth.ErrInvalidCredentials", err)
	}
	if got != (contractauth.KeyInfo{}) {
		t.Fatalf("KeyInfo = %+v, want zero value", got)
	}
	if calls != 0 {
		t.Fatalf("repository called %d times, want 0 for blocked hash", calls)
	}
	for _, forbidden := range []string{demoToken, demoHash} {
		if strings.Contains(err.Error(), forbidden) {
			t.Errorf("error %q leaked %q", err.Error(), forbidden)
		}
	}
}

func TestAuthenticateAllowsNonBlockedKey(t *testing.T) {
	const demoHash = "021a8aa1ce2f5a0ab7b5d5c8583521f99f3121e4149dc31e71dbb38ef6a2944e"
	const token = "sk-production-valid-key"
	want := contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}

	calls := 0
	repo := &fakeRepository{get: func(_ context.Context, gotHash string) (contractauth.KeyInfo, error) {
		calls++
		if gotHash != sha256Hex(token) {
			t.Errorf("repository hash = %q, want %q", gotHash, sha256Hex(token))
		}
		return want, nil
	}}

	got, err := NewService(repo, demoHash).Authenticate(context.Background(), token)
	if err != nil {
		t.Fatalf("Authenticate returned error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("repository called %d times, want 1", calls)
	}
	if got != want {
		t.Fatalf("KeyInfo = %+v, want %+v", got, want)
	}
}

func TestAuthenticateMultipleBlockedHashes(t *testing.T) {
	const (
		blockedA = "sk-blocked-key-a"
		blockedB = "sk-blocked-key-b"
		blockedC = "sk-blocked-key-c"
		allowed  = "sk-allowed-key"
	)
	blockedHashes := []string{
		sha256Hex(blockedA),
		strings.ToUpper(sha256Hex(blockedB)), // constructor normalizes case
		"",                                   // empty entries are ignored
		sha256Hex(blockedC),                  // match at last position
	}

	calls := 0
	repo := &fakeRepository{get: func(_ context.Context, gotHash string) (contractauth.KeyInfo, error) {
		calls++
		if gotHash != sha256Hex(allowed) {
			t.Errorf("repository hash = %q, want hash of allowed key", gotHash)
		}
		return contractauth.KeyInfo{APIKeyID: "key-allowed"}, nil
	}}
	svc := NewService(repo, blockedHashes...)

	for _, token := range []string{blockedA, blockedB, blockedC} {
		got, err := svc.Authenticate(context.Background(), token)
		if !errors.Is(err, contractauth.ErrInvalidCredentials) {
			t.Errorf("Authenticate(%q) error = %v, want contractauth.ErrInvalidCredentials", token, err)
		}
		if got != (contractauth.KeyInfo{}) {
			t.Errorf("Authenticate(%q) KeyInfo = %+v, want zero value", token, got)
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), sha256Hex(token)) {
			t.Errorf("Authenticate(%q) error %q leaked credentials", token, err.Error())
		}
	}
	if calls != 0 {
		t.Fatalf("repository called %d times for blocked keys, want 0", calls)
	}

	got, err := svc.Authenticate(context.Background(), allowed)
	if err != nil {
		t.Fatalf("Authenticate(allowed) error = %v", err)
	}
	if calls != 1 || got.APIKeyID != "key-allowed" {
		t.Fatalf("allowed key: calls = %d, KeyInfo = %+v; want 1 and key-allowed", calls, got)
	}
}

func TestIsBlockedHashConstantTimeComparison(t *testing.T) {
	const target = "sk-comparison-target"
	targetHash := sha256Hex(target)
	nearMiss := targetHash[:len(targetHash)-1] + "f"
	if nearMiss == targetHash {
		nearMiss = targetHash[:len(targetHash)-1] + "0"
	}

	cases := []struct {
		name    string
		blocked []string
		want    bool
	}{
		{name: "empty blocked set", blocked: nil, want: false},
		{name: "exact match only entry", blocked: []string{targetHash}, want: true},
		{name: "exact match last entry", blocked: []string{sha256Hex("other-1"), nearMiss, targetHash}, want: true},
		{name: "uppercase entry normalized", blocked: []string{strings.ToUpper(targetHash)}, want: true},
		{name: "padded entry normalized", blocked: []string{"  " + targetHash + "  "}, want: true},
		{name: "same length near miss", blocked: []string{nearMiss}, want: false},
		{name: "shorter hash", blocked: []string{targetHash[:32]}, want: false},
		{name: "longer hash", blocked: []string{targetHash + "aa"}, want: false},
		{name: "empty entry ignored", blocked: []string{"", "   "}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewService(&fakeRepository{}, tc.blocked...).(*service)
			if got := svc.isBlockedHash(targetHash); got != tc.want {
				t.Fatalf("isBlockedHash() = %v, want %v", got, tc.want)
			}
		})
	}
}
