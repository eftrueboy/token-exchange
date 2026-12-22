// Package ratelimit is the public rate-limiting contract. It is maintained by
// the contracts window; callers and Redis-backed providers depend on this
// package instead of on each other's implementations.
//
// The limit is a sliding-window RPM keyed by server-side APIKeyID. Redis
// backend failures are returned as errors so the caller can apply fail-open;
// denied decisions are mapped to HTTP 429 without writing request/usage facts.
package ratelimit

import (
	"context"
	"time"
)

// Decision is the outcome of one rate-limit check. RetryAfter is the remaining
// time until the subject may retry; it is meaningful when Allowed is false.
type Decision struct {
	Allowed    bool
	RetryAfter time.Duration
}

// RetryAfterSeconds returns the retry-after hint in whole seconds, rounded up
// and at least 1 second. It is safe to call on any Decision.
func (d Decision) RetryAfterSeconds() int {
	if d.RetryAfter <= 0 {
		return 1
	}
	secs := int64(d.RetryAfter / time.Second)
	if d.RetryAfter%time.Second != 0 {
		secs++
	}
	maxInt := int64(int(^uint(0) >> 1))
	if secs > maxInt {
		return int(maxInt)
	}
	if secs < 1 {
		return 1
	}
	return int(secs)
}

// Limiter is the public rate-limit contract. subject is the server-side
// APIKeyID; implementations never receive or inspect raw keys or key hashes.
// Errors represent Redis backend failures and are handled as fail-open by the
// caller. Allowed=false is a normal denial that the caller maps to HTTP 429
// with RetryAfterSeconds(), without writing request or usage facts.
type Limiter interface {
	Allow(ctx context.Context, subject string) (Decision, error)
}
