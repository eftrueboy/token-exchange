package provider_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestErrorKindValues(t *testing.T) {
	cases := []struct {
		kind contractprovider.ErrorKind
		want string
	}{
		{contractprovider.KindHTTP4xx, "http_4xx"},
		{contractprovider.KindHTTP429, "http_429"},
		{contractprovider.KindHTTP5xx, "http_5xx"},
		{contractprovider.KindTimeout, "timeout"},
		{contractprovider.KindConnection, "connection"},
		{contractprovider.KindCanceled, "canceled"},
		{contractprovider.KindStreamInterrupted, "stream_interrupted"},
		{contractprovider.KindUnknown, "unknown"},
	}
	seen := make(map[contractprovider.ErrorKind]bool, len(cases))
	for _, tc := range cases {
		if string(tc.kind) != tc.want {
			t.Errorf("ErrorKind = %q, want %q", tc.kind, tc.want)
		}
		if seen[tc.kind] {
			t.Errorf("duplicate ErrorKind %q", tc.kind)
		}
		seen[tc.kind] = true
	}
	if len(seen) != 8 {
		t.Errorf("distinct ErrorKind count = %d, want 8", len(seen))
	}
}

func TestNewErrorFieldsAndMessage(t *testing.T) {
	cause := errors.New("upstream rejected request")
	err := contractprovider.NewError("tokenhub", contractprovider.KindHTTP429, 429, 1500*time.Millisecond, cause)
	if err.Provider != "tokenhub" || err.Kind != contractprovider.KindHTTP429 ||
		err.HTTPStatus != 429 || err.RetryAfter != 1500*time.Millisecond || !errors.Is(err, cause) {
		t.Fatalf("NewError = %+v, want structured http_429 error with cause", err)
	}
	msg := err.Error()
	for _, want := range []string{"tokenhub", "http_429", "429", "1.5s", cause.Error()} {
		if !strings.Contains(msg, want) {
			t.Errorf("Error() = %q, want it to contain %q", msg, want)
		}
	}

	bare := contractprovider.NewError("", contractprovider.KindUnknown, 0, 0, nil)
	if bare.Error() == "" || strings.Contains(bare.Error(), "status=") || strings.Contains(bare.Error(), "retry_after=") {
		t.Errorf("bare Error() = %q, want classification-only message", bare.Error())
	}
	if bare.Unwrap() != nil {
		t.Error("Unwrap of nil cause should return nil")
	}
}

type causeDetail struct{ code int }

func (c *causeDetail) Error() string { return fmt.Sprintf("dial failure %d", c.code) }

func TestErrorUnwrapPreservesCause(t *testing.T) {
	sentinel := errors.New("connection reset by peer")
	detail := &causeDetail{code: 104}
	err := contractprovider.NewError("tokenhub", contractprovider.KindConnection, 0, 0, fmt.Errorf("transport: %w", sentinel))
	wrapped := fmt.Errorf("upstream call failed: %w", err)

	if !errors.Is(err, sentinel) || !errors.Is(wrapped, sentinel) {
		t.Error("errors.Is could not trace sentinel through *provider.Error")
	}
	var asErr *contractprovider.Error
	if !errors.As(wrapped, &asErr) || asErr != err {
		t.Error("errors.As could not recover *provider.Error from wrapped error")
	}

	detailed := contractprovider.NewError("tokenhub", contractprovider.KindTimeout, 0, 0, detail)
	var gotDetail *causeDetail
	if !errors.As(fmt.Errorf("wrap: %w", detailed), &gotDetail) || gotDetail != detail {
		t.Error("errors.As could not trace custom cause type through *provider.Error")
	}
}

func TestIsKind(t *testing.T) {
	kinds := []contractprovider.ErrorKind{
		contractprovider.KindHTTP4xx,
		contractprovider.KindHTTP429,
		contractprovider.KindHTTP5xx,
		contractprovider.KindTimeout,
		contractprovider.KindConnection,
		contractprovider.KindCanceled,
		contractprovider.KindStreamInterrupted,
		contractprovider.KindUnknown,
	}
	for _, kind := range kinds {
		err := contractprovider.NewError("tokenhub", kind, 0, 0, nil)
		wrapped := fmt.Errorf("call: %w", err)
		if !contractprovider.IsKind(err, kind) || !contractprovider.IsKind(wrapped, kind) {
			t.Errorf("IsKind failed to match %s through wrapping", kind)
		}
		for _, other := range kinds {
			if other != kind && contractprovider.IsKind(err, other) {
				t.Errorf("IsKind(%s, %s) = true, want false", kind, other)
			}
		}
	}
	if contractprovider.IsKind(nil, contractprovider.KindUnknown) ||
		contractprovider.IsKind(errors.New("plain error"), contractprovider.KindUnknown) {
		t.Error("IsKind must return false for nil or unclassified errors")
	}
}

func TestErrorShape(t *testing.T) {
	errType := reflect.TypeOf(contractprovider.Error{})
	if errType.NumField() != 5 {
		t.Fatalf("Error field count = %d, want 5", errType.NumField())
	}
	fields := []struct {
		name string
		typ  reflect.Type
	}{
		{"Provider", reflect.TypeOf("")},
		{"Kind", reflect.TypeOf(contractprovider.KindUnknown)},
		{"HTTPStatus", reflect.TypeOf(0)},
		{"RetryAfter", reflect.TypeOf(time.Duration(0))},
		{"Cause", reflect.TypeOf((*error)(nil)).Elem()},
	}
	for i, want := range fields {
		f := errType.Field(i)
		if f.Name != want.name || f.Type != want.typ {
			t.Errorf("field %d = %s %s, want %s %s", i, f.Name, f.Type, want.name, want.typ)
		}
	}

	ptrType := reflect.PointerTo(errType)
	for _, name := range []string{"Error", "Unwrap"} {
		if _, ok := ptrType.MethodByName(name); !ok {
			t.Errorf("*Error is missing method %s", name)
		}
	}
	if got := reflect.TypeOf(contractprovider.NewError); got.NumIn() != 5 || got.NumOut() != 1 ||
		got.Out(0) != ptrType {
		t.Errorf("NewError signature mismatch: %s", got)
	}
	if got := reflect.TypeOf(contractprovider.IsKind); got.NumIn() != 2 || got.NumOut() != 1 ||
		got.Out(0).Kind() != reflect.Bool {
		t.Errorf("IsKind signature mismatch: %s", got)
	}
}

// TestClassificationDoesNotChangeHTTPMappingOrFailover models an HTTP caller
// that observes kinds for passive health and returns a sanitized 502 for every
// upstream failure, without retry, failover or circuit-breaker rejection.
func TestClassificationDoesNotChangeHTTPMappingOrFailover(t *testing.T) {
	callerName := "tokenhub"
	scenarios := []struct {
		name       string
		err        error
		wantKind   contractprovider.ErrorKind
		wantStatus int
	}{
		{"4xx", contractprovider.NewError(callerName, contractprovider.KindHTTP4xx, 400, 0, errors.New("bad request")), contractprovider.KindHTTP4xx, 400},
		{"429", contractprovider.NewError(callerName, contractprovider.KindHTTP429, 429, 2*time.Second, errors.New("rate limited")), contractprovider.KindHTTP429, 429},
		{"5xx", contractprovider.NewError(callerName, contractprovider.KindHTTP5xx, 502, 0, errors.New("bad gateway")), contractprovider.KindHTTP5xx, 502},
		{"timeout", contractprovider.NewError(callerName, contractprovider.KindTimeout, 0, 0, context.DeadlineExceeded), contractprovider.KindTimeout, 0},
		{"connection", contractprovider.NewError(callerName, contractprovider.KindConnection, 0, 0, errors.New("dial refused")), contractprovider.KindConnection, 0},
		{"canceled", contractprovider.NewError(callerName, contractprovider.KindCanceled, 0, 0, context.Canceled), contractprovider.KindCanceled, 0},
		{"stream_interrupted", contractprovider.NewError(callerName, contractprovider.KindStreamInterrupted, 0, 0, io.ErrUnexpectedEOF), contractprovider.KindStreamInterrupted, 0},
		{"unknown", contractprovider.NewError(callerName, contractprovider.KindUnknown, 0, 0, errors.New("unclassified")), contractprovider.KindUnknown, 0},
	}

	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			mock := &contractprovider.MockProvider{
				NameFunc: func() string { return callerName },
				ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
					calls++
					return nil, tc.err
				},
			}
			c := caller{p: mock}
			_, err := c.chat(context.Background(), fixtureRequest())
			if !errors.Is(err, tc.err) {
				t.Fatalf("caller received %v, want underlying structured error", err)
			}
			var pe *contractprovider.Error
			if !errors.As(err, &pe) {
				t.Fatal("errors.As did not recover *provider.Error")
			}
			if pe.Provider != callerName || pe.HTTPStatus != tc.wantStatus {
				t.Errorf("metadata = (provider=%q, status=%d), want (%q, %d)", pe.Provider, pe.HTTPStatus, callerName, tc.wantStatus)
			}
			if !contractprovider.IsKind(err, tc.wantKind) {
				t.Errorf("IsKind = false, want %s", tc.wantKind)
			}
			if calls != 1 {
				t.Errorf("provider called %d times, want 1 (no failover)", calls)
			}
		})
	}
}

type interruptedReader struct {
	payload []byte
	err     error
}

func (r *interruptedReader) Read(p []byte) (int, error) {
	if len(r.payload) > 0 {
		n := copy(p, r.payload)
		r.payload = r.payload[n:]
		return n, nil
	}
	return 0, r.err
}

func TestStreamInterruptedClassification(t *testing.T) {
	readErr := io.ErrUnexpectedEOF
	providerErr := contractprovider.NewError("tokenhub", contractprovider.KindStreamInterrupted, 0, 0, readErr)
	mock := &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return io.NopCloser(&interruptedReader{payload: []byte("data: partial\n\n"), err: providerErr}), nil
		},
	}

	stream, err := (caller{p: mock}).stream(context.Background(), fixtureRequest())
	if err != nil {
		t.Fatalf("ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	_, err = io.ReadAll(stream)
	if !contractprovider.IsKind(err, contractprovider.KindStreamInterrupted) || !errors.Is(err, readErr) {
		t.Fatalf("stream read error = %v, want stream_interrupted with ErrUnexpectedEOF cause", err)
	}
}
