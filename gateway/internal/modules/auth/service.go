package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	contractauth "token-exchange/gateway/internal/contracts/auth"
)

// service implements the public authentication contract.
type service struct {
	repo Repository
}

var _ contractauth.Service = (*service)(nil)

// NewService constructs a contractauth.Service from a module Repository.
// Production wiring: NewService(NewPostgresRepository(store.DB())).
func NewService(repo Repository) contractauth.Service {
	return &service{repo: repo}
}

// Authenticate hashes the raw token with SHA-256 (hex encoded) and resolves
// the active API key identity. Every lookup failure (missing key, inactive key,
// database error) is converted to contractauth.ErrInvalidCredentials; neither
// the token, its hash, nor the underlying error is returned or logged.
func (s *service) Authenticate(ctx context.Context, token string) (contractauth.KeyInfo, error) {
	info, err := s.repo.GetAPIKeyInfo(ctx, hashToken(token))
	if err != nil {
		return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
	}
	return info, nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
