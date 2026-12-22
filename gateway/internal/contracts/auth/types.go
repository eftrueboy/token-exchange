// Package auth is the public authentication contract. It is maintained by the
// contracts window; callers depend on this package instead of on the auth
// module or the store implementation.
//
// KeyInfo mirrors the exported store.KeyInfo field for field. It is a
// service-layer DTO with no JSON tags; the HTTP error schema is unchanged.
package auth

import (
	"context"
	"errors"
)

// ErrInvalidCredentials is the single failure sentinel of authentication.
// The provider converts key lookup failures (missing or inactive key and
// database errors alike) to this sentinel so callers can keep the current 401
// response for every invalid-credential case.
var ErrInvalidCredentials = errors.New("invalid credentials")

// Service is the public authentication contract.
//
// The provider hashes the raw token with SHA-256 (hex encoded) and queries
// api_keys by key_hash with status = 'active'. It never returns the token or
// its hash in an error. Missing or malformed Authorization headers remain the
// responsibility of the HTTP middleware and never reach this service.
type Service interface {
	Authenticate(ctx context.Context, token string) (KeyInfo, error)
}

// KeyInfo carries the identity facts resolved from an API key.
type KeyInfo struct {
	APIKeyID string
	TenantID string
	UserID   string
}
