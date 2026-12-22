package inference

import (
	"errors"
	"fmt"
)

// HTTP-independent error codes. The HTTP adapter maps each code to existing
// status and message semantics; modules/inference never writes HTTP statuses.
const (
	CodeUnknownAlias    = "unknown_alias"
	CodeUpstream        = "upstream"
	CodeFactPersistence = "fact_persistence"
	CodeClientCancelled = "client_cancelled"
)

// Error is the HTTP-independent application error carrying a stable Code and
// an optional underlying Cause. Use errors.As to inspect Code and errors.Is on
// the unwrapped Cause.
type Error struct {
	Code  string
	Cause error
}

func (e *Error) Error() string {
	if e.Cause == nil {
		return "inference error: " + e.Code
	}
	return fmt.Sprintf("inference error: %s: %v", e.Code, e.Cause)
}

func (e *Error) Unwrap() error { return e.Cause }

// IsCode reports whether err (or any error it wraps) is an *Error with code.
func IsCode(err error, code string) bool {
	var appErr *Error
	if !errors.As(err, &appErr) {
		return false
	}
	return appErr.Code == code
}
