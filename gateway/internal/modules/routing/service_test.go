package routing

import (
	"context"
	"errors"
	"testing"
)

// fakeRepository is a module-internal test double for Repository. It records
// the alias it receives and returns the configured result/error verbatim.
type fakeRepository struct {
	lookup   func(context.Context, string) (Alias, error)
	calls    int
	gotAlias string
	gotCtx   context.Context
}

func (f *fakeRepository) LookupAlias(ctx context.Context, alias string) (Alias, error) {
	f.calls++
	f.gotAlias = alias
	f.gotCtx = ctx
	return f.lookup(ctx, alias)
}

func TestNewServiceDelegatesAliasAndContextToRepository(t *testing.T) {
	want := Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}
	repo := &fakeRepository{lookup: func(context.Context, string) (Alias, error) {
		return want, nil
	}}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")

	got, err := NewService(repo).LookupAlias(ctx, "gpt-4o")
	if err != nil {
		t.Fatalf("LookupAlias error = %v, want nil", err)
	}
	if got != want {
		t.Fatalf("Alias = %+v, want %+v", got, want)
	}
	if repo.calls != 1 {
		t.Fatalf("repository called %d times, want 1", repo.calls)
	}
	if repo.gotAlias != "gpt-4o" {
		t.Errorf("repository received alias %q, want %q", repo.gotAlias, "gpt-4o")
	}
	if repo.gotCtx != ctx {
		t.Error("context was not passed to repository unchanged")
	}
}

type ctxKey struct{}

func TestLookupAliasReturnsRepositoryErrorUnchanged(t *testing.T) {
	wantErr := errors.New("upstream database failure")
	repo := &fakeRepository{lookup: func(context.Context, string) (Alias, error) {
		return Alias{}, wantErr
	}}

	got, err := NewService(repo).LookupAlias(context.Background(), "missing")
	if err != wantErr {
		t.Fatalf("error = %v, want the identical repository error %v", err, wantErr)
	}
	if got != (Alias{}) {
		t.Fatalf("Alias = %+v, want zero value", got)
	}
}
