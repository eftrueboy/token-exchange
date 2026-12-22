package auth

import (
	"context"
	"errors"
)

// MockService is the standard mock implementation of Service for caller-side
// tests (for example HTTP middleware tests).
type MockService struct {
	AuthenticateFunc func(context.Context, string) (KeyInfo, error)
}

// Authenticate implements Service.
func (m *MockService) Authenticate(ctx context.Context, token string) (KeyInfo, error) {
	if m.AuthenticateFunc == nil {
		return KeyInfo{}, errors.New("Authenticate is not configured")
	}
	return m.AuthenticateFunc(ctx, token)
}

var _ Service = (*MockService)(nil)
