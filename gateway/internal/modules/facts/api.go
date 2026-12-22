// Package facts owns the non-streaming request/usage fact chain.
//
// The module is the sole writer of request_logs and usage_events for a finalized
// non-streaming Chat Completions request. It persists the request result and its
// single llm_call Usage in one local transaction, relies on the existing database
// unique constraint for idempotency, and never modifies the database schema.
//
// Public DTOs, Service and ErrFactConflict are aliases of the shared contract
// in internal/contracts/facts so that providers and callers depend on the same
// types and sentinel error.
package facts

import (
	"context"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"

	"github.com/jackc/pgx/v5"
)

// FinalizeTimeout bounds a single fact finalization. The bound is deliberately
// detached from the caller's cancellation so a disconnected client cannot abort
// a fact write that has already started. This preserves the 10-second detached
// context previously applied by the HTTP integration layer.
const FinalizeTimeout = 10 * time.Second

// ErrFactConflict is an alias of the shared contract sentinel. Returning it
// allows callers to detect conflicts with errors.Is on contractfacts.ErrFactConflict.
var ErrFactConflict = contractfacts.ErrFactConflict

// Service is the public write contract implemented by this module.
type Service = contractfacts.Service

// Request carries the request identity and routing facts used to write one
// request_logs row and its usage_events row.
type Request = contractfacts.Request

// Result carries the terminal request outcome and its normalized Usage.
type Result = contractfacts.Result

// Usage is the normalized usage fact.
type Usage = contractfacts.Usage

// Transactor begins the single database transaction used by a finalization.
// *pgxpool.Pool satisfies this interface; the integration window injects it.
type Transactor interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// service is the module-owned implementation of the contract Service.
type service struct {
	db Transactor
}

var (
	_ Service               = (*service)(nil)
	_ contractfacts.Service = (*service)(nil)
	_ Service               = (*contractfacts.MockService)(nil)
)

// NewService creates a facts Service backed by db.
func NewService(db Transactor) Service {
	return &service{db: db}
}

// finalizeContext returns the context used for database work. It strips the
// caller's cancellation and applies the fixed FinalizeTimeout bound.
func finalizeContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), FinalizeTimeout)
}
