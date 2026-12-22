package auth_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	contractauth "token-exchange/gateway/internal/contracts/auth"
)

var (
	_ contractauth.Service = (*contractauth.MockService)(nil)
	_ contractauth.Service = (*providerStub)(nil)
)

// providerStub stands in for a provider implementation; no auth module is
// present in the contracts worktree.
type providerStub struct {
	authenticate func(context.Context, string) (contractauth.KeyInfo, error)
}

func (p *providerStub) Authenticate(ctx context.Context, token string) (contractauth.KeyInfo, error) {
	return p.authenticate(ctx, token)
}

// caller models middleware that only knows the public contract.
type caller struct{ svc contractauth.Service }

func (c caller) authenticate(ctx context.Context, token string) (contractauth.KeyInfo, error) {
	return c.svc.Authenticate(ctx, token)
}

func fixtureKeyInfo() contractauth.KeyInfo {
	return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}
}

func TestMockAuthenticateForwardsRawTokenAndIdentity(t *testing.T) {
	const token = "sk-raw-token"
	want := fixtureKeyInfo()
	var gotToken string
	called := 0
	mock := &contractauth.MockService{
		AuthenticateFunc: func(_ context.Context, raw string) (contractauth.KeyInfo, error) {
			called++
			gotToken = raw
			return want, nil
		},
	}

	got, err := (caller{svc: mock}).authenticate(context.Background(), token)
	if err != nil {
		t.Fatalf("authenticate returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("Authenticate called %d times, want 1", called)
	}
	if gotToken != token {
		t.Errorf("provider received token %q, want raw token %q", gotToken, token)
	}
	if got != want {
		t.Errorf("KeyInfo mismatch: got %+v, want %+v", got, want)
	}
}

func TestMockAuthenticatePropagatesInvalidCredentials(t *testing.T) {
	mock := &contractauth.MockService{
		AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
			return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
		},
	}
	_, err := (caller{svc: mock}).authenticate(context.Background(), "bad-token")
	if !errors.Is(err, contractauth.ErrInvalidCredentials) {
		t.Fatalf("invalid-credentials error was not propagated: %v", err)
	}
}

func TestMockAuthenticateUnconfiguredFailsExplicitly(t *testing.T) {
	_, err := (&contractauth.MockService{}).Authenticate(context.Background(), "token")
	if err == nil || !strings.Contains(err.Error(), "Authenticate is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestProviderConvertsLookupErrorsToSentinel(t *testing.T) {
	cases := []struct {
		name   string
		lookup error
	}{
		{name: "valid key"},
		{name: "missing key", lookup: errors.New("no rows in result set")},
		{name: "database error", lookup: errors.New("connection refused")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := &providerStub{authenticate: func(context.Context, string) (contractauth.KeyInfo, error) {
				if tc.lookup != nil {
					// The provider owns the conversion; callers only see the sentinel.
					return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
				}
				return fixtureKeyInfo(), nil
			}}
			got, err := (caller{svc: provider}).authenticate(context.Background(), "token")
			if tc.lookup != nil {
				if !errors.Is(err, contractauth.ErrInvalidCredentials) {
					t.Fatalf("error = %v, want ErrInvalidCredentials", err)
				}
				return
			}
			if err != nil || got != fixtureKeyInfo() {
				t.Fatalf("got (%+v, %v), want valid KeyInfo", got, err)
			}
		})
	}
}

func TestErrInvalidCredentialsSemantics(t *testing.T) {
	const wantText = "invalid credentials"
	if got := contractauth.ErrInvalidCredentials.Error(); got != wantText {
		t.Fatalf("sentinel text = %q, want %q", got, wantText)
	}
	wrapped := fmt.Errorf("authenticate: %w", contractauth.ErrInvalidCredentials)
	if !errors.Is(wrapped, contractauth.ErrInvalidCredentials) {
		t.Fatal("wrapped error must match the sentinel")
	}
	if errors.Is(errors.New(wantText), contractauth.ErrInvalidCredentials) {
		t.Fatal("an equal-text error must not be mistaken for the sentinel")
	}
}

func TestServiceShapeAndKeyInfoFields(t *testing.T) {
	svcType := reflect.TypeOf((*contractauth.Service)(nil)).Elem()
	if got := svcType.NumMethod(); got != 1 {
		t.Fatalf("Service method count = %d, want 1", got)
	}
	if _, ok := svcType.MethodByName("Authenticate"); !ok {
		t.Fatal("Service is missing Authenticate")
	}

	infoType := reflect.TypeOf(contractauth.KeyInfo{})
	if got := infoType.NumField(); got != 3 {
		t.Fatalf("KeyInfo field count = %d, want 3", got)
	}
	for i, name := range []string{"APIKeyID", "TenantID", "UserID"} {
		field := infoType.Field(i)
		if field.Name != name || field.Type.Kind() != reflect.String {
			t.Errorf("field %d = %s %s, want %s string", i, field.Name, field.Type, name)
		}
	}
}
