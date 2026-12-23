package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"

	contractauth "token-exchange/gateway/internal/contracts/auth"
)

// service implements the public authentication contract.
type service struct {
	repo             Repository
	blockedKeyHashes [][]byte
}

var _ contractauth.Service = (*service)(nil)

// NewService constructs a contractauth.Service from a module Repository.
// Optional blockedKeyHashes are SHA-256 hex hashes rejected before any
// repository lookup (for example config.DemoAPIKeyHash in production).
// Production wiring: NewService(NewPostgresRepository(store.DB())).
func NewService(repo Repository, blockedKeyHashes ...string) contractauth.Service {
	blocked := make([][]byte, 0, len(blockedKeyHashes))
	for _, raw := range blockedKeyHashes {
		normalized := strings.ToLower(strings.TrimSpace(raw))
		if normalized == "" {
			continue
		}
		blocked = append(blocked, []byte(normalized))
	}
	return &service{repo: repo, blockedKeyHashes: blocked}
}

// Authenticate hashes the raw token with SHA-256 (hex encoded), rejects
// configured blocked hashes via constant-time comparison without querying the
// repository, and otherwise resolves the active API key identity. Every lookup
// failure (missing key, inactive key, database error) is converted to
// contractauth.ErrInvalidCredentials; neither the token, its hash, nor the
// underlying error is returned or logged.
func (s *service) Authenticate(ctx context.Context, token string) (contractauth.KeyInfo, error) {
	keyHash := hashToken(token)
	if s.isBlockedHash(keyHash) {
		return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
	}
	info, err := s.repo.GetAPIKeyInfo(ctx, keyHash)
	if err != nil {
		return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
	}
	return info, nil
}

// isBlockedHash compares the SHA-256 hex hash against every configured blocked
// hash with subtle.ConstantTimeCompare. It intentionally does not short-circuit
// on the first match so the number of comparisons does not depend on which
// entry matched.
func (s *service) isBlockedHash(keyHash string) bool {
	candidate := []byte(keyHash)
	blocked := false
	for _, hash := range s.blockedKeyHashes {
		if subtle.ConstantTimeCompare(candidate, hash) == 1 {
			blocked = true
		}
	}
	return blocked
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
