package facts

import (
	"context"
	"encoding/json"
	"errors"
)

// MockService is the standard mock implementation of Service for caller-side
// tests (for example httpapi). It stores no state by itself: configure
// FinalizeNonStreamFunc / FinalizeStreamFunc to capture arguments or inject
// outcomes such as ErrFactConflict, and NormalizeUsageFunc to simulate usage
// classification. An unconfigured mock fails explicitly rather than silently
// reporting success.
type MockService struct {
	FinalizeNonStreamFunc func(context.Context, Request, Result) error
	FinalizeStreamFunc    func(context.Context, Request, Result) error
	NormalizeUsageFunc    func(json.RawMessage) Usage
}

// FinalizeNonStream implements Service.
func (m *MockService) FinalizeNonStream(ctx context.Context, req Request, result Result) error {
	if m.FinalizeNonStreamFunc == nil {
		return errors.New("FinalizeNonStream is not configured")
	}
	return m.FinalizeNonStreamFunc(ctx, req, result)
}

// FinalizeStream implements Service.
func (m *MockService) FinalizeStream(ctx context.Context, req Request, result Result) error {
	if m.FinalizeStreamFunc == nil {
		return errors.New("FinalizeStream is not configured")
	}
	return m.FinalizeStreamFunc(ctx, req, result)
}

// NormalizeUsage implements Service. The method has no error return, so an
// unconfigured mock panics explicitly instead of returning a zero Usage that
// could be mistaken for a normalized result.
func (m *MockService) NormalizeUsage(raw json.RawMessage) Usage {
	if m.NormalizeUsageFunc == nil {
		panic("NormalizeUsage is not configured")
	}
	return m.NormalizeUsageFunc(raw)
}

var _ Service = (*MockService)(nil)
