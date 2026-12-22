// Package facts is the public contract of the request/usage fact chain
// (non-streaming and streaming phase 1). It is maintained by the contracts
// window; providers and callers depend on this package instead of on each
// other's internal implementations.
//
// The DTOs below mirror the exported API of gateway/internal/modules/facts
// field for field. They are service-layer types and intentionally carry no
// JSON tags: this contract defines no HTTP Schema and changes no database
// structure or fact behavior.
package facts

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrFactConflict reports that a terminal record for the same request already
// exists and its facts differ from the facts being finalized. Callers should
// detect it with errors.Is. The sentinel text is identical to the one exposed
// by the facts module.
var ErrFactConflict = errors.New("request facts conflict with an existing terminal record")

// Service is the public contract of the facts module. It exposes both writing
// finalized facts and normalizing raw upstream usage, so callers never need to
// import the provider implementation.
//
// A finalization either commits the request result together with exactly one
// llm_call Usage, or returns an error. Repeating identical facts is a no-op;
// finalizing conflicting facts returns ErrFactConflict. A provider detaches
// from the caller's cancellation and applies its own bounded timeout (10s in
// the current module), so passing a cancellable request context is safe.
//
// FinalizeStream persists the terminal facts of a streaming request using the
// same Request/Result/Usage fields (phase 1, zero migration). The provider
// applies a 10-second context detached from caller cancellation and commits
// facts idempotently; conflicting facts return ErrFactConflict. Client
// cancellation is recorded as Result.Status="error" with
// Result.ErrorCode="client_cancelled". Finalization failure is only logged and
// measured by the provider: before the first chunk the caller returns 500,
// after the first chunk no already-sent HTTP status may be changed. Provider
// status code, first-chunk time and TTFT are deferred to later phases.
//
// NormalizeUsage is a pure classification of a raw upstream usage object. It
// must not drop data: missing/null becomes an empty object with source
// "unknown"; malformed JSON is preserved under raw_payload with source
// "invalid"; valid JSON with illegal token values is preserved as-is with
// source "invalid"; valid non-negative int64 prompt/completion tokens yield
// source "actual".
type Service interface {
	FinalizeNonStream(ctx context.Context, req Request, result Result) error
	FinalizeStream(ctx context.Context, req Request, result Result) error
	NormalizeUsage(raw json.RawMessage) Usage
}

// Request carries the request identity and routing facts used to persist one
// request_logs row and its usage_events row.
type Request struct {
	RequestID     string
	AttemptID     string
	TenantID      string
	UserID        string
	APIKeyID      string
	ModelAlias    string
	Provider      string
	UpstreamModel string
	StartedAt     time.Time
}

// Result carries the terminal request outcome and its normalized Usage.
type Result struct {
	Status     string
	HTTPStatus int
	LatencyMs  int
	ErrorCode  string
	Usage      Usage
}

// Usage is the normalized usage fact. Details is always valid JSON; Source is
// "actual", "unknown" or "invalid". Token counters are non-negative int64, or
// nil when missing, unknown or invalid.
type Usage struct {
	Details          json.RawMessage
	Source           string
	PromptTokens     *int64
	CompletionTokens *int64
}
