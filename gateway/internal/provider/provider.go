package provider

import (
	"context"
	"io"
)

type ChatRequest struct {
	UpstreamModel string
	Body          []byte
}

type ChatResponse struct {
	Body       []byte
	HTTPStatus int
}

type Provider interface {
	Name() string
	ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	ChatCompletionsStream(ctx context.Context, req ChatRequest) (io.ReadCloser, error)
}
