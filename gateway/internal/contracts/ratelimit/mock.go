package ratelimit

import (
	"context"
	"errors"
)

// MockLimiter is the standard mock implementation of Limiter for caller-side
// tests. An unconfigured mock fails explicitly rather than silently allowing
// or denying a request.
type MockLimiter struct {
	AllowFunc func(context.Context, string) (Decision, error)
}

// Allow implements Limiter.
func (m *MockLimiter) Allow(ctx context.Context, subject string) (Decision, error) {
	if m.AllowFunc == nil {
		return Decision{}, errors.New("Allow is not configured")
	}
	return m.AllowFunc(ctx, subject)
}

var _ Limiter = (*MockLimiter)(nil)
