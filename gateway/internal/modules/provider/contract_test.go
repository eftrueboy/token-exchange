package provider_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	moduleprovider "token-exchange/gateway/internal/modules/provider"
)

// Compile-time checks that the real implementation and its exported aliases
// match the shared provider contract exactly.
var (
	_ contractprovider.Provider                                              = (*moduleprovider.OpenAICompatible)(nil)
	_ contractprovider.Provider                                              = (*moduleprovider.TokenHub)(nil)
	_ contractprovider.Provider                                              = moduleprovider.NewTokenHub("", "")
	_ moduleprovider.Provider                                                = (*moduleprovider.OpenAICompatible)(nil)
	_ moduleprovider.Provider                                                = (*moduleprovider.TokenHub)(nil)
	_ contractprovider.ChatRequest                                           = moduleprovider.ChatRequest{}
	_ contractprovider.ChatResponse                                          = moduleprovider.ChatResponse{}
	_ func(string, string) *moduleprovider.TokenHub                          = moduleprovider.NewTokenHub
	_ func(string, string, string) (*moduleprovider.OpenAICompatible, error) = moduleprovider.NewOpenAICompatible
	_ *moduleprovider.OpenAICompatible                                       = moduleprovider.NewTokenHub("", "")
)

// caller only knows the public contract, mirroring httpapi's dependency shape.
type caller struct{ p contractprovider.Provider }

func (c caller) chat(ctx context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
	return c.p.ChatCompletions(ctx, req)
}

func (c caller) stream(ctx context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
	return c.p.ChatCompletionsStream(ctx, req)
}

func TestTokenHubImplementsContract(t *testing.T) {
	const requestBody = `{"model":"upstream-model","messages":[{"role":"user","content":"hi"}]}`
	const responseBody = `{"id":"chat-1","choices":[]}`
	const streamBody = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if string(body) != requestBody {
			t.Errorf("body = %q, want %q", body, requestBody)
		}
		switch r.Header.Get("Accept") {
		case "text/event-stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamBody))
		case "":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(responseBody))
		default:
			t.Errorf("unexpected Accept = %q", r.Header.Get("Accept"))
		}
	}))
	defer server.Close()

	var svc contractprovider.Provider = moduleprovider.NewTokenHub(server.URL, "test-key")
	c := caller{p: svc}
	if got := svc.Name(); got != "tokenhub" {
		t.Fatalf("Name() = %q, want tokenhub", got)
	}

	req := contractprovider.ChatRequest{
		UpstreamModel: "upstream-model",
		Body:          []byte(requestBody),
	}
	resp, err := c.chat(context.Background(), req)
	if err != nil {
		t.Fatalf("contract ChatCompletions returned error: %v", err)
	}
	if resp.HTTPStatus != http.StatusOK || string(resp.Body) != responseBody {
		t.Fatalf("contract ChatCompletions = (%+v, %v), want HTTP 200 and raw body", resp, err)
	}

	stream, err := c.stream(context.Background(), req)
	if err != nil {
		t.Fatalf("contract ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	gotStream, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read contract stream: %v", err)
	}
	if string(gotStream) != streamBody {
		t.Fatalf("contract stream = %q, want %q", gotStream, streamBody)
	}
}

func TestTokenHubContractUpstreamErrorsArePlain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream unavailable"}`))
	}))
	defer server.Close()

	var svc contractprovider.Provider = moduleprovider.NewTokenHub(server.URL, "test-key")
	c := caller{p: svc}
	req := contractprovider.ChatRequest{Body: []byte(`{}`)}

	resp, err := c.chat(context.Background(), req)
	if resp != nil || err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "upstream unavailable") {
		t.Fatalf("contract ChatCompletions error = (%+v, %v), want plain 502 error", resp, err)
	}
	if errors.Unwrap(err) != nil {
		t.Fatalf("contract ChatCompletions error %q wrapped a cause or sentinel", err)
	}

	stream, err := c.stream(context.Background(), req)
	if stream != nil || err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "upstream unavailable") {
		t.Fatalf("contract ChatCompletionsStream error = (%v, %v), want plain 502 error", stream, err)
	}
	if errors.Unwrap(err) != nil {
		t.Fatalf("contract ChatCompletionsStream error %q wrapped a cause or sentinel", err)
	}
}

func TestMockProviderSubstitutableWithTokenHub(t *testing.T) {
	mock := &contractprovider.MockProvider{
		NameFunc: func() string { return "tokenhub" },
		ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			return &contractprovider.ChatResponse{Body: []byte(`{"id":"mock"}`), HTTPStatus: http.StatusOK}, nil
		},
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("data: [DONE]\n\n")), nil
		},
	}
	providers := []contractprovider.Provider{
		mock,
		moduleprovider.NewTokenHub("https://example.invalid", "test-key"),
	}
	for _, p := range providers {
		if p.Name() != "tokenhub" {
			t.Errorf("provider Name() = %q, want tokenhub", p.Name())
		}
	}
}

func TestOpenAICompatibleImplementsContractWithCustomName(t *testing.T) {
	const responseBody = `{"id":"from-partner"}`
	const streamBody = "data: [DONE]\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer partner-key" {
			t.Errorf("Authorization = %q, want Bearer partner-key", got)
		}
		if got := r.Header.Get("User-Agent"); got != "curl/8.0" {
			t.Errorf("User-Agent = %q, want curl/8.0", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamBody))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
	defer server.Close()

	p, err := moduleprovider.NewOpenAICompatible(" partner-a ", server.URL, "partner-key")
	if err != nil {
		t.Fatalf("NewOpenAICompatible returned error: %v", err)
	}
	var svc contractprovider.Provider = p
	if got := svc.Name(); got != "partner-a" {
		t.Fatalf("Name() = %q, want partner-a", got)
	}

	reg := moduleprovider.NewRegistry()
	if err := reg.Register(svc.Name(), svc); err != nil {
		t.Fatalf("Register(partner-a): %v", err)
	}
	var resolver contractinference.ProviderResolver = reg
	resolved, ok := resolver.Resolve("partner-a")
	if !ok || resolved != svc {
		t.Fatalf("Resolve(partner-a) = (%v, %v), want registered provider", resolved, ok)
	}

	c := caller{p: resolved}
	req := contractprovider.ChatRequest{Body: []byte(`{}`)}
	resp, err := c.chat(context.Background(), req)
	if err != nil {
		t.Fatalf("contract ChatCompletions returned error: %v", err)
	}
	if resp.HTTPStatus != http.StatusOK || string(resp.Body) != responseBody {
		t.Fatalf("contract ChatCompletions = (%+v, %v), want 200 and %q", resp, err, responseBody)
	}
	stream, err := c.stream(context.Background(), req)
	if err != nil {
		t.Fatalf("contract ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	gotStream, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read contract stream: %v", err)
	}
	if string(gotStream) != streamBody {
		t.Fatalf("contract stream = %q, want %q", gotStream, streamBody)
	}
}
