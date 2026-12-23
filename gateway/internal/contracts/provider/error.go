package provider

import (
	"errors"
	"fmt"
	"time"
)

// ErrorKind classifies an upstream provider failure for structured logging,
// passive health observation and 502 response sanitization. It is
// HTTP-independent: classification never changes the caller's HTTP mapping and
// never triggers failover, circuit-breaker rejection or active probing.
type ErrorKind string

const (
	// KindHTTP4xx is an upstream status in 400..499 other than 429.
	KindHTTP4xx ErrorKind = "http_4xx"
	// KindHTTP429 is an upstream 429 Too Many Requests. RetryAfter may carry
	// the upstream Retry-After hint; callers still map this to HTTP 502.
	KindHTTP429 ErrorKind = "http_429"
	// KindHTTP5xx is an upstream status in 500..599.
	KindHTTP5xx ErrorKind = "http_5xx"
	// KindTimeout is a request/header/body timeout or context deadline
	// exceeded while waiting on the upstream.
	KindTimeout ErrorKind = "timeout"
	// KindConnection is a transport failure before upstream response headers,
	// such as dial, TLS or connection reset.
	KindConnection ErrorKind = "connection"
	// KindCanceled is cancellation of the request context (client canceled),
	// distinct from timeout.
	KindCanceled ErrorKind = "canceled"
	// KindStreamInterrupted is an abnormal termination while reading an
	// already-started upstream response stream.
	KindStreamInterrupted ErrorKind = "stream_interrupted"
	// KindUnknown is the fallback when a failure cannot be confidently
	// classified.
	KindUnknown ErrorKind = "unknown"
)

// Error is a structured upstream provider failure. Provider identifies the
// upstream implementation, Kind carries the stable classification, HTTPStatus
// holds the upstream status for http_* kinds (0 otherwise), RetryAfter holds
// an optional upstream retry hint, and Cause preserves the underlying error
// for errors.Is / errors.As tracing.
//
// Error is additive to the Provider method signatures: plain errors remain
// valid, and callers map upstream failures to HTTP 502 with a sanitized body.
type Error struct {
	Provider   string
	Kind       ErrorKind
	HTTPStatus int
	RetryAfter time.Duration
	Cause      error
}

// Error implements error. It reports classification metadata without echoing
// upstream response bodies.
func (e *Error) Error() string {
	msg := fmt.Sprintf("provider error: provider=%s kind=%s", e.Provider, e.Kind)
	if e.HTTPStatus != 0 {
		msg += fmt.Sprintf(" status=%d", e.HTTPStatus)
	}
	if e.RetryAfter > 0 {
		msg += fmt.Sprintf(" retry_after=%s", e.RetryAfter)
	}
	if e.Cause != nil {
		msg += fmt.Sprintf(": %v", e.Cause)
	}
	return msg
}

// Unwrap exposes Cause so errors.Is and errors.As can inspect the underlying
// transport, context or parse error.
func (e *Error) Unwrap() error { return e.Cause }

// NewError constructs a structured provider error with the classification
// metadata in the confirmed M1 reliability scope.
func NewError(provider string, kind ErrorKind, httpStatus int, retryAfter time.Duration, cause error) *Error {
	return &Error{
		Provider:   provider,
		Kind:       kind,
		HTTPStatus: httpStatus,
		RetryAfter: retryAfter,
		Cause:      cause,
	}
}

// IsKind reports whether err (or any error it wraps) is a *provider.Error with
// the given kind. It returns false for nil or unclassified errors.
func IsKind(err error, kind ErrorKind) bool {
	var providerErr *Error
	if !errors.As(err, &providerErr) {
		return false
	}
	return providerErr.Kind == kind
}
