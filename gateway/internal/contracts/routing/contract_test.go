package routing_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	contractrouting "token-exchange/gateway/internal/contracts/routing"
)

var (
	_ contractrouting.Service = (*contractrouting.MockService)(nil)
	_ contractrouting.Service = (*providerStub)(nil)
)

// providerStub stands in for a provider implementation; no routing module is
// present in the contracts worktree.
type providerStub struct {
	lookup func(context.Context, string) (contractrouting.Alias, error)
}

func (p *providerStub) LookupAlias(ctx context.Context, alias string) (contractrouting.Alias, error) {
	return p.lookup(ctx, alias)
}

type caller struct{ svc contractrouting.Service }

// resolve mirrors the current chat handler: any lookup error becomes 404.
func (c caller) resolve(ctx context.Context, alias string) (contractrouting.Alias, int) {
	resolved, err := c.svc.LookupAlias(ctx, alias)
	if err != nil {
		return contractrouting.Alias{}, http.StatusNotFound
	}
	return resolved, http.StatusOK
}

func TestMockLookupAliasForwardsAlias(t *testing.T) {
	const alias = "gpt-4o"
	want := contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}
	var gotAlias string
	called := 0
	mock := &contractrouting.MockService{
		LookupAliasFunc: func(_ context.Context, a string) (contractrouting.Alias, error) {
			called++
			gotAlias = a
			return want, nil
		},
	}

	got, status := (caller{svc: mock}).resolve(context.Background(), alias)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	if called != 1 {
		t.Fatalf("LookupAlias called %d times, want 1", called)
	}
	if gotAlias != alias {
		t.Errorf("provider received alias %q, want %q", gotAlias, alias)
	}
	if got != want {
		t.Errorf("Alias mismatch: got %+v, want %+v", got, want)
	}
}

func TestMockLookupAliasUnconfiguredFailsExplicitly(t *testing.T) {
	_, err := (&contractrouting.MockService{}).LookupAlias(context.Background(), "alias")
	if err == nil || !strings.Contains(err.Error(), "LookupAlias is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestCallerMapsProviderErrorToNotFound(t *testing.T) {
	provider := &providerStub{lookup: func(context.Context, string) (contractrouting.Alias, error) {
		return contractrouting.Alias{}, errors.New("no rows in result set")
	}}
	got, status := (caller{svc: provider}).resolve(context.Background(), "missing")
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", status, http.StatusNotFound)
	}
	if got != (contractrouting.Alias{}) {
		t.Errorf("Alias = %+v, want zero value", got)
	}
}

func TestProviderAliasThroughContract(t *testing.T) {
	want := contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}
	provider := &providerStub{lookup: func(_ context.Context, alias string) (contractrouting.Alias, error) {
		if alias != "gpt-4o" {
			t.Errorf("provider received alias %q, want %q", alias, "gpt-4o")
		}
		return want, nil
	}}
	got, status := (caller{svc: provider}).resolve(context.Background(), "gpt-4o")
	if status != http.StatusOK || got != want {
		t.Fatalf("got (%+v, %d), want (%+v, %d)", got, status, want, http.StatusOK)
	}
}

func TestServiceShapeAndAliasFields(t *testing.T) {
	svcType := reflect.TypeOf((*contractrouting.Service)(nil)).Elem()
	if got := svcType.NumMethod(); got != 1 {
		t.Fatalf("Service method count = %d, want 1", got)
	}
	if _, ok := svcType.MethodByName("LookupAlias"); !ok {
		t.Fatal("Service is missing LookupAlias")
	}

	aliasType := reflect.TypeOf(contractrouting.Alias{})
	if got := aliasType.NumField(); got != 2 {
		t.Fatalf("Alias field count = %d, want 2", got)
	}
	for i, name := range []string{"Provider", "UpstreamModel"} {
		field := aliasType.Field(i)
		if field.Name != name || field.Type.Kind() != reflect.String {
			t.Errorf("field %d = %s %s, want %s string", i, field.Name, field.Type, name)
		}
	}
}
