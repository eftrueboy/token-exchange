// Package auth is the authentication provider module. It resolves the identity
// of a raw API key token according to the shared contract in contracts/auth.
package auth

import (
	"context"

	contractauth "token-exchange/gateway/internal/contracts/auth"
	"token-exchange/gateway/internal/infra/database"
)

// Repository is the module-internal read port for active API keys.
// keyHash is the SHA-256 hex digest of the raw token.
type Repository interface {
	GetAPIKeyInfo(ctx context.Context, keyHash string) (contractauth.KeyInfo, error)
}

// PostgresRepository reads api_keys through the shared read-only Querier.
type PostgresRepository struct {
	db database.Querier
}

var _ Repository = (*PostgresRepository)(nil)

// NewPostgresRepository returns a Repository backed by database.Querier.
// *pgxpool.Pool (returned by store.Store.DB()) satisfies database.Querier.
func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

// GetAPIKeyInfo selects id, tenant_id, user_id for an active key by hash.
// It returns raw database errors to the service, which converts them to the
// contract failure sentinel without exposing details.
func (r *PostgresRepository) GetAPIKeyInfo(ctx context.Context, keyHash string) (contractauth.KeyInfo, error) {
	var info contractauth.KeyInfo
	err := r.db.QueryRow(ctx, `SELECT id, tenant_id, user_id FROM api_keys
                              WHERE key_hash = $1 AND status = 'active'`, keyHash).Scan(
		&info.APIKeyID, &info.TenantID, &info.UserID)
	if err != nil {
		return contractauth.KeyInfo{}, err
	}
	return info, nil
}
