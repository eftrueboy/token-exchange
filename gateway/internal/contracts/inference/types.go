// Package inference is the public application orchestration contract of the
// inference module. It is maintained by the contracts window; the HTTP adapter
// depends on this package instead of on modules/inference.
//
// Dependencies are limited to the public contracts/provider and contracts/facts
// packages. No net/http, Prometheus or store types appear in this contract.
package inference

import (
	"context"
	"time"

	"token-exchange/gateway/internal/contracts/facts"
	"token-exchange/gateway/internal/contracts/provider"
)

// Request carries the identity and already-parsed body of one inference call.
type Request struct {
	TenantID   string
	UserID     string
	APIKeyID   string
	ModelAlias string
	Body       []byte
	Stream     bool
	StartedAt  time.Time
}

// Response is the outcome of a non-streaming completion. HTTPStatus and Body
// are the upstream facts to relay; Usage and Facts are the normalized fact data
// produced by the module.
type Response struct {
	HTTPStatus int
	Body       []byte
	Usage      facts.Usage
	Facts      facts.Result
}

// StreamOutcome is the outcome of a streaming completion. Started reports
// whether the streaming response headers have been committed via
// StreamSink.Start (HTTP 200 sent), not whether any bytes were written to the
// sink: even if the first Write fails after Start, Started is true. Facts
// carries the terminal facts. Terminal errors are reported solely through
// Service.Stream's error return, never through this struct.
type StreamOutcome struct {
	Started bool
	Facts   facts.Result
}

// StreamSink is the HTTP-independent output seam used by Stream. Implementations
// adapt http.ResponseWriter; the module writes raw bytes and flushes after each
// chunk without buffering the entire stream.
//
// Start commits the streaming response headers (HTTP 200). Service calls Start
// only after the upstream stream is available and cancellation checks have
// passed; once Start returns, StreamOutcome.Started is true. Write and Flush
// keep their existing semantics.
type StreamSink interface {
	Start()
	Write([]byte) (int, error)
	Flush()
}

// ProviderResolver resolves a configured provider name for future multi-provider
// routing. ok=false means no provider is registered under that name.
type ProviderResolver interface {
	Resolve(name string) (provider.Provider, bool)
}

// Observer receives request-completion, fact-persistence-failure and
// provider-request-completion signals without the inference module depending on
// Prometheus or structured logging. FactPersistenceFailed carries requestID and
// attemptID so structured logs remain traceable to the affected request and
// attempt.
//
// ProviderRequestCompleted reports one upstream provider call for passive
// health observation: kind is the empty string on success, or a
// provider.ErrorKind value on failure. It never triggers failover,
// circuit-breaker rejection or active probing.
type Observer interface {
	RequestCompleted(modelAlias, providerName, status string, duration time.Duration, usage facts.Usage)
	FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase string, err error)
	ProviderRequestCompleted(providerName string, kind provider.ErrorKind)
}

// Service is the public inference orchestration contract. It reports
// HTTP-independent errors as *Error codes so the adapter keeps the existing
// HTTP status mapping. Stream's error return is the sole carrier of the
// terminal stream classification.
type Service interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Stream(ctx context.Context, req Request, sink StreamSink) (StreamOutcome, error)
}
