package routing

import (
	"context"
	"errors"
)

// MockService is the standard mock implementation of Service for caller-side
// tests (for example chat handler tests).
type MockService struct {
	LookupAliasFunc func(context.Context, string) (Alias, error)
}

// LookupAlias implements Service.
func (m *MockService) LookupAlias(ctx context.Context, alias string) (Alias, error) {
	if m.LookupAliasFunc == nil {
		return Alias{}, errors.New("LookupAlias is not configured")
	}
	return m.LookupAliasFunc(ctx, alias)
}

var _ Service = (*MockService)(nil)
