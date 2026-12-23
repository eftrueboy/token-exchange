// Package provider is the public upstream chat provider contract. It is
// maintained by the contracts window; callers depend on this package instead
// of on a concrete provider implementation.
//
// The types and method signatures mirror gateway/internal/provider exactly.
// Structured error classification lives in error.go; this contract introduces
// no timeout parameter, streaming event abstraction, failover, circuit-breaker
// rejection or active probing.
package provider

import (
	"context"
	"io"
)

// ChatRequest carries the upstream model identity and the already-prepared
// request body. UpstreamModel is metadata supplied by the caller; existing
// implementations send Body as-is.
type ChatRequest struct {
	UpstreamModel string
	Body          []byte
}

// ChatResponse is a completed non-streaming upstream response. HTTPStatus is
// the upstream HTTP status code and Body is the raw response body.
type ChatResponse struct {
	Body       []byte
	HTTPStatus int
}

// Provider is the public upstream chat provider contract.
//
// Name returns the provider identifier. ChatCompletions performs a
// non-streaming request and returns a ChatResponse only for upstream status
// below 400; status >= 400 and transport errors are returned as errors, which
// may be structured as *Error (see error.go). ChatCompletionsStream returns
// the raw upstream response body as an io.ReadCloser; the caller owns closing
// it, no streaming event abstraction is introduced, and stream read failures
// may be classified as KindStreamInterrupted.
type Provider interface {
	Name() string
	ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	ChatCompletionsStream(ctx context.Context, req ChatRequest) (io.ReadCloser, error)
}
