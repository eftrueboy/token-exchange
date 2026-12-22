package provider_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	contractprovider "token-exchange/gateway/internal/contracts/provider"
)

var (
	_ contractprovider.Provider = (*contractprovider.MockProvider)(nil)
	_ contractprovider.Provider = (*providerStub)(nil)
)

// providerStub stands in for a provider implementation; no provider module is
// present in the contracts worktree.
type providerStub struct {
	name   func() string
	chat   func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error)
	stream func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error)
}

func (p *providerStub) Name() string { return p.name() }

func (p *providerStub) ChatCompletions(ctx context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
	return p.chat(ctx, req)
}

func (p *providerStub) ChatCompletionsStream(ctx context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
	return p.stream(ctx, req)
}

// caller models a consumer that only knows the public contract.
type caller struct{ p contractprovider.Provider }

func (c caller) name() string { return c.p.Name() }

func (c caller) chat(ctx context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
	return c.p.ChatCompletions(ctx, req)
}

func (c caller) stream(ctx context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
	return c.p.ChatCompletionsStream(ctx, req)
}

func fixtureRequest() contractprovider.ChatRequest {
	return contractprovider.ChatRequest{
		UpstreamModel: "upstream-model",
		Body:          []byte(`{"model":"upstream-model","stream":false}`),
	}
}

func TestMockProviderName(t *testing.T) {
	if got := (caller{p: &contractprovider.MockProvider{}}).name(); got != "mock" {
		t.Fatalf("default Name() = %q, want %q", got, "mock")
	}
	mock := &contractprovider.MockProvider{NameFunc: func() string { return "tokenhub" }}
	if got := (caller{p: mock}).name(); got != "tokenhub" {
		t.Fatalf("Name() = %q, want %q", got, "tokenhub")
	}
}

func TestMockProviderChatCompletionsForwardsRequest(t *testing.T) {
	req := fixtureRequest()
	want := &contractprovider.ChatResponse{Body: []byte(`{"id":"1"}`), HTTPStatus: 200}
	var gotReq contractprovider.ChatRequest
	called := 0
	mock := &contractprovider.MockProvider{
		ChatCompletionsFunc: func(_ context.Context, r contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			called++
			gotReq = r
			return want, nil
		},
	}

	got, err := (caller{p: mock}).chat(context.Background(), req)
	if err != nil {
		t.Fatalf("ChatCompletions returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("ChatCompletions called %d times, want 1", called)
	}
	if got != want {
		t.Errorf("ChatResponse = %+v, want the configured pointer", got)
	}
	if gotReq.UpstreamModel != req.UpstreamModel || string(gotReq.Body) != string(req.Body) {
		t.Errorf("request mismatch:\n got %+v\nwant %+v", gotReq, req)
	}
}

func TestMockProviderChatCompletionsUnconfiguredFailsExplicitly(t *testing.T) {
	got, err := (&contractprovider.MockProvider{}).ChatCompletions(context.Background(), fixtureRequest())
	if got != nil || err == nil || !strings.Contains(err.Error(), "ChatCompletions is not configured") {
		t.Fatalf("unconfigured mock = (%+v, %v), want explicit not-configured error", got, err)
	}
}

func TestMockProviderChatCompletionsStreamForwardsRawBody(t *testing.T) {
	const payload = "data: {\"ok\":true}\n\n"
	req := fixtureRequest()
	var gotReq contractprovider.ChatRequest
	called := 0
	mock := &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(_ context.Context, r contractprovider.ChatRequest) (io.ReadCloser, error) {
			called++
			gotReq = r
			return io.NopCloser(strings.NewReader(payload)), nil
		},
	}

	stream, err := (caller{p: mock}).stream(context.Background(), req)
	if err != nil {
		t.Fatalf("ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	body, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if called != 1 {
		t.Fatalf("ChatCompletionsStream called %d times, want 1", called)
	}
	if gotReq.UpstreamModel != req.UpstreamModel || string(gotReq.Body) != string(req.Body) {
		t.Errorf("request mismatch:\n got %+v\nwant %+v", gotReq, req)
	}
	if string(body) != payload {
		t.Errorf("stream body = %q, want %q", body, payload)
	}
}

func TestMockProviderChatCompletionsStreamUnconfiguredFailsExplicitly(t *testing.T) {
	got, err := (&contractprovider.MockProvider{}).ChatCompletionsStream(context.Background(), fixtureRequest())
	if got != nil || err == nil || !strings.Contains(err.Error(), "ChatCompletionsStream is not configured") {
		t.Fatalf("unconfigured mock = (%v, %v), want explicit not-configured error", got, err)
	}
}

func TestProviderStubThroughContract(t *testing.T) {
	upstreamErr := errors.New("upstream status 502: bad gateway")
	stub := &providerStub{
		name: func() string { return "tokenhub" },
		chat: func(_ context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			if req.UpstreamModel != "upstream-model" {
				t.Errorf("provider received UpstreamModel %q", req.UpstreamModel)
			}
			return &contractprovider.ChatResponse{Body: []byte(`{"ok":true}`), HTTPStatus: 200}, nil
		},
		stream: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return nil, upstreamErr
		},
	}
	c := caller{p: stub}
	if c.name() != "tokenhub" {
		t.Errorf("Name() = %q, want %q", c.name(), "tokenhub")
	}

	resp, err := c.chat(context.Background(), fixtureRequest())
	if err != nil || resp == nil || resp.HTTPStatus != 200 || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("ChatCompletions = (%+v, %v), want HTTP 200 response", resp, err)
	}

	stream, err := c.stream(context.Background(), fixtureRequest())
	if stream != nil || !errors.Is(err, upstreamErr) {
		t.Fatalf("ChatCompletionsStream = (%v, %v), want raw upstream error", stream, err)
	}
}

func TestContractShape(t *testing.T) {
	iface := reflect.TypeOf((*contractprovider.Provider)(nil)).Elem()
	if got := iface.NumMethod(); got != 3 {
		t.Fatalf("Provider method count = %d, want 3", got)
	}
	for _, name := range []string{"Name", "ChatCompletions", "ChatCompletionsStream"} {
		if _, ok := iface.MethodByName(name); !ok {
			t.Errorf("Provider is missing method %s", name)
		}
	}

	reqType := reflect.TypeOf(contractprovider.ChatRequest{})
	if reqType.NumField() != 2 ||
		reqType.Field(0).Name != "UpstreamModel" || reqType.Field(0).Type.Kind() != reflect.String ||
		reqType.Field(1).Name != "Body" || reqType.Field(1).Type != reflect.TypeOf([]byte(nil)) {
		t.Errorf("ChatRequest shape mismatch: %+v", reqType)
	}

	respType := reflect.TypeOf(contractprovider.ChatResponse{})
	if respType.NumField() != 2 ||
		respType.Field(0).Name != "Body" || respType.Field(0).Type != reflect.TypeOf([]byte(nil)) ||
		respType.Field(1).Name != "HTTPStatus" || respType.Field(1).Type.Kind() != reflect.Int {
		t.Errorf("ChatResponse shape mismatch: %+v", respType)
	}
}
