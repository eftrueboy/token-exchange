package routing

import (
	"context"

	"token-exchange/gateway/internal/infra/database"
)

// lookupAliasSQL is byte-for-byte the query used by the pre-extraction
// store.Store.LookupAlias: alias = $1 AND enabled=TRUE. It deliberately keeps
// the original spelling so behavior is preserved.
const lookupAliasSQL = `SELECT provider, upstream_model FROM model_aliases WHERE alias = $1 AND enabled=TRUE`

// postgresRepository is the module-owned Repository implementation. It only
// needs database.Querier (Query/QueryRow), so it cannot issue writes at the
// type level.
type postgresRepository struct {
	db database.Querier
}

var _ Repository = (*postgresRepository)(nil)

// NewPostgresRepository creates a Repository backed by db. The integration
// window can pass deps.Store.DB(), which satisfies database.Querier.
func NewPostgresRepository(db database.Querier) Repository {
	return &postgresRepository{db: db}
}

// LookupAlias returns the provider and upstream model of the enabled row.
// Scan errors (including pgx.ErrNoRows) and query errors are returned
// unchanged: no wrapping, no sentinel, no default alias.
func (r *postgresRepository) LookupAlias(ctx context.Context, alias string) (Alias, error) {
	var a Alias
	err := r.db.QueryRow(ctx, lookupAliasSQL, alias).Scan(&a.Provider, &a.UpstreamModel)
	return a, err
}
