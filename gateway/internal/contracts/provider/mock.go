package provider

import (
	"context"
	"errors"
	"io"
)

// MockProvider is the standard mock implementation of Provider for caller-side
// tests (for example chat handler tests). Unconfigured call methods fail
// explicitly rather than silently reporting success.
type MockProvider struct {
	NameFunc                  func() string
	ChatCompletionsFunc       func(context.Context, ChatRequest) (*ChatResponse, error)
	ChatCompletionsStreamFunc func(context.Context, ChatRequest) (io.ReadCloser, error)
}

// Name implements Provider. It returns "mock" when NameFunc is not configured.
func (m *MockProvider) Name() string {
	if m.NameFunc == nil {
		return "mock"
	}
	return m.NameFunc()
}

// ChatCompletions implements Provider.
func (m *MockProvider) ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if m.ChatCompletionsFunc == nil {
		return nil, errors.New("ChatCompletions is not configured")
	}
	return m.ChatCompletionsFunc(ctx, req)
}

// ChatCompletionsStream implements Provider.
func (m *MockProvider) ChatCompletionsStream(ctx context.Context, req ChatRequest) (io.ReadCloser, error) {
	if m.ChatCompletionsStreamFunc == nil {
		return nil, errors.New("ChatCompletionsStream is not configured")
	}
	return m.ChatCompletionsStreamFunc(ctx, req)
}

var _ Provider = (*MockProvider)(nil)
