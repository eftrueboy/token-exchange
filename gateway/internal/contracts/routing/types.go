// Package routing is the public model-alias routing contract. It is maintained
// by the contracts window; callers depend on this package instead of on the
// store implementation.
//
// Alias mirrors the exported store.Alias field for field. It is a
// service-layer DTO with no JSON tags; the HTTP error schema is unchanged.
package routing

import "context"

// Service is the public alias lookup contract.
//
// The provider resolves an alias to its provider and upstream model using the
// existing model_aliases lookup with enabled = TRUE. This contract introduces
// no new error semantics: callers keep mapping any lookup error to the current
// 404 response.
type Service interface {
	LookupAlias(ctx context.Context, alias string) (Alias, error)
}

// Alias carries the routing facts resolved from a model alias.
type Alias struct {
	Provider      string
	UpstreamModel string
}
