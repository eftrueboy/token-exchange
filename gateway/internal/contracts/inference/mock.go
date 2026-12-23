package inference

import (
	"context"
	"errors"
	"time"

	"token-exchange/gateway/internal/contracts/facts"
	"token-exchange/gateway/internal/contracts/provider"
)

// MockService is the standard mock of Service for caller-side tests.
// StreamFunc reports the terminal stream error solely through its error return;
// StreamOutcome.Started means StreamSink.Start was called (HTTP 200 headers
// committed), even if the first Write afterwards fails.
type MockService struct {
	CompleteFunc func(context.Context, Request) (Response, error)
	StreamFunc   func(context.Context, Request, StreamSink) (StreamOutcome, error)
}

// Complete implements Service.
func (m *MockService) Complete(ctx context.Context, req Request) (Response, error) {
	if m.CompleteFunc == nil {
		return Response{}, errors.New("Complete is not configured")
	}
	return m.CompleteFunc(ctx, req)
}

// Stream implements Service.
func (m *MockService) Stream(ctx context.Context, req Request, sink StreamSink) (StreamOutcome, error) {
	if m.StreamFunc == nil {
		return StreamOutcome{}, errors.New("Stream is not configured")
	}
	return m.StreamFunc(ctx, req, sink)
}

// MockObserver is the standard mock of Observer. Its methods have no error
// return, so unconfigured calls panic explicitly.
type MockObserver struct {
	RequestCompletedFunc         func(modelAlias, providerName, status string, duration time.Duration, usage facts.Usage)
	FactPersistenceFailedFunc    func(requestID, attemptID, modelAlias, providerName, phase string, err error)
	ProviderRequestCompletedFunc func(providerName string, kind provider.ErrorKind)
}

// RequestCompleted implements Observer.
func (m *MockObserver) RequestCompleted(modelAlias, providerName, status string, duration time.Duration, usage facts.Usage) {
	if m.RequestCompletedFunc == nil {
		panic("RequestCompleted is not configured")
	}
	m.RequestCompletedFunc(modelAlias, providerName, status, duration, usage)
}

// FactPersistenceFailed implements Observer.
func (m *MockObserver) FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase string, err error) {
	if m.FactPersistenceFailedFunc == nil {
		panic("FactPersistenceFailed is not configured")
	}
	m.FactPersistenceFailedFunc(requestID, attemptID, modelAlias, providerName, phase, err)
}

// ProviderRequestCompleted implements Observer.
func (m *MockObserver) ProviderRequestCompleted(providerName string, kind provider.ErrorKind) {
	if m.ProviderRequestCompletedFunc == nil {
		panic("ProviderRequestCompleted is not configured")
	}
	m.ProviderRequestCompletedFunc(providerName, kind)
}

// MockProviderResolver is the standard mock of ProviderResolver. Resolve has
// no error return, so an unconfigured call panics explicitly.
type MockProviderResolver struct {
	ResolveFunc func(name string) (provider.Provider, bool)
}

// Resolve implements ProviderResolver.
func (m *MockProviderResolver) Resolve(name string) (provider.Provider, bool) {
	if m.ResolveFunc == nil {
		panic("Resolve is not configured")
	}
	return m.ResolveFunc(name)
}

// MockStreamSink is the standard mock of StreamSink for caller-side tests. It
// records Start/Write/Flush calls by default; optional *Func hooks override the
// default behavior. StartCalls and Started let tests assert that headers were
// committed before any Write and that Started tracks Start.
type MockStreamSink struct {
	StartFunc func()
	WriteFunc func([]byte) (int, error)
	FlushFunc func()

	StartCalls int
	WriteCalls int
	FlushCalls int
	Started    bool
	Written    []byte
}

// Start implements StreamSink.
func (m *MockStreamSink) Start() {
	m.StartCalls++
	m.Started = true
	if m.StartFunc != nil {
		m.StartFunc()
	}
}

// Write implements StreamSink.
func (m *MockStreamSink) Write(p []byte) (int, error) {
	m.WriteCalls++
	if m.WriteFunc != nil {
		return m.WriteFunc(p)
	}
	m.Written = append(m.Written, p...)
	return len(p), nil
}

// Flush implements StreamSink.
func (m *MockStreamSink) Flush() {
	m.FlushCalls++
	if m.FlushFunc != nil {
		m.FlushFunc()
	}
}

var (
	_ Service          = (*MockService)(nil)
	_ Observer         = (*MockObserver)(nil)
	_ ProviderResolver = (*MockProviderResolver)(nil)
	_ StreamSink       = (*MockStreamSink)(nil)
)
