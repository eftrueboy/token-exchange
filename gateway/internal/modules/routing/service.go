// Package routing owns the model-alias lookup used by Chat Completions.
//
// The module is a behavior-preserving extraction of the existing
// store.Store.LookupAlias query. It resolves an enabled alias to its provider
// and upstream model and introduces no new error semantics: query errors are
// returned unchanged, and the caller keeps mapping any error to 404.
//
// Public DTO and Service are aliases of the shared contract in
// internal/contracts/routing so that providers and callers depend on the same
// types. The module does not modify the database schema or the HTTP API.
package routing

import (
	"context"

	contractrouting "token-exchange/gateway/internal/contracts/routing"
)

// Alias is the module-local name for the shared contract DTO.
type Alias = contractrouting.Alias

// Service is the public alias lookup contract implemented by this module.
type Service = contractrouting.Service

// Repository resolves an enabled alias to its provider and upstream model.
// It is module-internal: callers depend on Service, not on Repository.
// Implementations must return query errors unchanged.
type Repository interface {
	LookupAlias(ctx context.Context, alias string) (Alias, error)
}

// service implements the contract by delegating to a Repository without
// adding wrapping, sentinels or fallback values.
type service struct {
	repo Repository
}

var (
	_ Service                 = (*service)(nil)
	_ contractrouting.Service = (*service)(nil)
)

// NewService creates a routing Service backed by repo.
func NewService(repo Repository) Service {
	return &service{repo: repo}
}

// LookupAlias implements contractrouting.Service. The repository error is
// returned as-is, including pgx.ErrNoRows and database failures.
func (s *service) LookupAlias(ctx context.Context, alias string) (Alias, error) {
	return s.repo.LookupAlias(ctx, alias)
}
