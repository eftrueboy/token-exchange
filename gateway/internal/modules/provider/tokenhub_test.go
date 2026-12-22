package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingBody struct {
	io.Reader
	readBytes int
	closed    int
}

func (b *trackingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.readBytes += n
	return n, err
}

func (b *trackingBody) Close() error {
	b.closed++
	return nil
}

func assertPlainError(t *testing.T, err error, wantParts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a plain error, got nil")
	}
	for _, part := range wantParts {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want it to contain %q", err, part)
		}
	}
}

func assertUnwrappedError(t *testing.T, err error) {
	t.Helper()
	if errors.Unwrap(err) != nil {
		t.Fatalf("error %q must not wrap a cause or sentinel", err)
	}
}

func TestTokenHubClientConfigAndName(t *testing.T) {
	p := NewTokenHub("https://example.invalid/v1/", "test-key")
	if got := p.Name(); got != "tokenhub" {
		t.Fatalf("Name() = %q, want tokenhub", got)
	}
	if p.client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0 (no overall timeout)", p.client.Timeout)
	}
	tr, ok := p.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", p.client.Transport)
	}
	if got := tr.ResponseHeaderTimeout; got != 30*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 30s", got)
	}
}

func TestTokenHubChatCompletions(t *testing.T) {
	requestBody := `{"model":"upstream-model","messages":[]}`
	responseBody := `{"id":"chat-1","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s, want /v1/chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q, want Bearer test-key", got)
		}
		if got := r.Header.Get("User-Agent"); got != "curl/8.0" {
			t.Errorf("User-Agent = %q, want curl/8.0", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		if got := r.Header.Get("Accept"); got != "" {
			t.Errorf("Accept = %q, want empty for non-streaming request", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if string(body) != requestBody {
			t.Errorf("body = %q, want %q", body, requestBody)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(responseBody))
	}))
	defer server.Close()

	client := NewTokenHub(server.URL+"/v1/", "test-key")
	resp, err := client.ChatCompletions(context.Background(), ChatRequest{
		UpstreamModel: "upstream-model",
		Body:          []byte(requestBody),
	})
	if err != nil {
		t.Fatalf("ChatCompletions returned error: %v", err)
	}
	if resp.HTTPStatus != http.StatusCreated {
		t.Fatalf("status = %d, want %d", resp.HTTPStatus, http.StatusCreated)
	}
	if string(resp.Body) != responseBody {
		t.Fatalf("body = %q, want %q", resp.Body, responseBody)
	}
}

func TestTokenHubChatCompletionsReadsAndClosesBody(t *testing.T) {
	const payload = `{"id":"chat-1"}`
	body := &trackingBody{Reader: strings.NewReader(payload)}
	p := NewTokenHub("https://example.invalid", "test-key")
	p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       body,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if err != nil {
		t.Fatalf("ChatCompletions returned error: %v", err)
	}
	if string(resp.Body) != payload || body.readBytes != len(payload) {
		t.Fatalf("body = %q, read %d bytes, want %q (%d bytes)", resp.Body, body.readBytes, payload, len(payload))
	}
	if body.closed != 1 {
		t.Fatalf("body closed %d times, want 1", body.closed)
	}
}

func TestTokenHubChatCompletionsUpstreamError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer server.Close()

	client := NewTokenHub(server.URL, "test-key")
	resp, err := client.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	assertPlainError(t, err, "429", "rate limited")
	assertUnwrappedError(t, err)
}

func TestTokenHubChatCompletionsTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewTokenHub(server.URL, "test-key")
	resp, err := client.ChatCompletions(ctx, ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	assertPlainError(t, err, "context canceled")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want standard context.Canceled propagation", err)
	}
}

func TestTokenHubChatCompletionsStream(t *testing.T) {
	streamBody := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s, want /chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q, want Bearer test-key", got)
		}
		if got := r.Header.Get("User-Agent"); got != "curl/8.0" {
			t.Errorf("User-Agent = %q, want curl/8.0", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		if got := r.Header.Get("Accept"); got != "text/event-stream" {
			t.Errorf("Accept = %q, want text/event-stream", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if string(body) != `{"stream":true}` {
			t.Errorf("body = %q, want %q", body, `{"stream":true}`)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(streamBody))
	}))
	defer server.Close()

	client := NewTokenHub(server.URL, "test-key")
	stream, err := client.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatalf("ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	body, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if string(body) != streamBody {
		t.Fatalf("stream = %q, want %q", body, streamBody)
	}
}

func TestTokenHubChatCompletionsStreamBodyOwnedByCaller(t *testing.T) {
	body := &trackingBody{Reader: strings.NewReader("data: {}\n\n")}
	p := NewTokenHub("https://example.invalid", "test-key")
	p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       body,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatalf("ChatCompletionsStream returned error: %v", err)
	}
	if body.closed != 0 {
		t.Fatalf("provider closed stream body before returning it (%d closes), want 0", body.closed)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("caller Close: %v", err)
	}
	if body.closed != 1 {
		t.Fatalf("body closed %d times after caller Close, want 1", body.closed)
	}
}

func TestTokenHubChatCompletionsStreamUpstreamError(t *testing.T) {
	const errorBody = "upstream failed"
	body := &trackingBody{Reader: strings.NewReader(errorBody)}
	p := NewTokenHub("https://example.invalid", "test-key")
	p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Body:       body,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if stream != nil {
		t.Fatalf("stream = %#v, want nil", stream)
	}
	assertPlainError(t, err, "500", errorBody)
	assertUnwrappedError(t, err)
	if body.readBytes != len(errorBody) {
		t.Fatalf("error body read %d bytes, want %d", body.readBytes, len(errorBody))
	}
	if body.closed != 1 {
		t.Fatalf("error body closed %d times, want 1", body.closed)
	}
}

func TestTokenHubChatCompletionsStreamTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("data: {}\n\n"))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewTokenHub(server.URL, "test-key")
	stream, err := client.ChatCompletionsStream(ctx, ChatRequest{Body: []byte(`{"stream":true}`)})
	if stream != nil {
		t.Fatalf("stream = %#v, want nil", stream)
	}
	assertPlainError(t, err, "context canceled")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want standard context.Canceled propagation", err)
	}
}

func TestNewOpenAICompatibleCustomNameAndClientConfig(t *testing.T) {
	p, err := NewOpenAICompatible("  partner-a \t\n", "https://example.invalid/v1/", "test-key")
	if err != nil {
		t.Fatalf("NewOpenAICompatible returned error: %v", err)
	}
	if p == nil {
		t.Fatal("NewOpenAICompatible returned nil provider")
	}
	if got := p.Name(); got != "partner-a" {
		t.Fatalf("Name() = %q, want trimmed partner-a", got)
	}
	if p.name != "partner-a" || p.baseURL != "https://example.invalid/v1" || p.apiKey != "test-key" {
		t.Fatalf("config = (name=%q, baseURL=%q, apiKey=%q), want trimmed name, trimmed baseURL and apiKey",
			p.name, p.baseURL, p.apiKey)
	}
	if p.client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0 (no overall timeout)", p.client.Timeout)
	}
	tr, ok := p.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", p.client.Transport)
	}
	if got := tr.ResponseHeaderTimeout; got != 30*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 30s", got)
	}

	trimmed, err := NewOpenAICompatible("partner-a", "  https://example.invalid/v1///  ", "test-key")
	if err != nil {
		t.Fatalf("NewOpenAICompatible with whitespace base URL returned error: %v", err)
	}
	if trimmed.baseURL != "https://example.invalid/v1" {
		t.Fatalf("baseURL = %q, want trimmed https://example.invalid/v1", trimmed.baseURL)
	}
	if _, err := NewOpenAICompatible("partner-a", "HTTP://EXAMPLE.INVALID/v1", "test-key"); err != nil {
		t.Fatalf("NewOpenAICompatible with uppercase HTTP scheme returned error: %v", err)
	}
}

func TestNewOpenAICompatibleInvalidConfig(t *testing.T) {
	cases := []struct {
		name    string
		argName string
		baseURL string
		want    string
	}{
		{name: "empty name", argName: "", baseURL: "https://example.invalid", want: "name"},
		{name: "whitespace name", argName: " \t\n ", baseURL: "https://example.invalid", want: "name"},
		{name: "empty base URL", argName: "partner-a", baseURL: "", want: "base URL"},
		{name: "whitespace base URL", argName: "partner-a", baseURL: " \t\n ", want: "base URL"},
		{name: "slashes base URL", argName: "partner-a", baseURL: "///", want: "base URL"},
		{name: "whitespace and slashes base URL", argName: "partner-a", baseURL: " \t///\n ", want: "base URL"},
		{name: "both empty", argName: "", baseURL: "", want: "name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewOpenAICompatible(tc.argName, tc.baseURL, "test-key")
			if p != nil {
				t.Fatalf("provider = %#v, want nil", p)
			}
			assertPlainError(t, err, tc.want, "empty")
			assertUnwrappedError(t, err)
		})
	}
}

func TestNewOpenAICompatibleInvalidBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		want    string
	}{
		{name: "http without host", baseURL: "http://", want: "http or https URL with a host"},
		{name: "https without host", baseURL: "https://", want: "http or https URL with a host"},
		{name: "scheme with slashes only", baseURL: "http://///", want: "http or https URL with a host"},
		{name: "relative URL", baseURL: "not-a-url", want: "http or https URL with a host"},
		{name: "path only", baseURL: "/v1/chat/completions", want: "http or https URL with a host"},
		{name: "unsupported scheme", baseURL: "ftp://example.invalid", want: "http or https URL with a host"},
		{name: "malformed URL", baseURL: "://bad", want: "invalid"},
		{name: "invalid port", baseURL: "http://example.invalid:notaport", want: "invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewOpenAICompatible("partner-a", tc.baseURL, "test-key")
			if p != nil {
				t.Fatalf("provider = %#v, want nil", p)
			}
			assertPlainError(t, err, tc.want)
			assertUnwrappedError(t, err)
		})
	}
}

func TestOpenAICompatibleCustomNameHTTPBehavior(t *testing.T) {
	const requestBody = `{"model":"upstream-model","messages":[]}`
	const responseBody = `{"id":"chat-1"}`
	const streamBody = "data: {}\n\ndata: [DONE]\n\n"

	var logBuf bytes.Buffer
	origWriter := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origWriter)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("request = %s %s, want POST /v1/chat/completions", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer custom-key" {
			t.Errorf("Authorization = %q, want Bearer custom-key", got)
		}
		if got := r.Header.Get("User-Agent"); got != "curl/8.0" {
			t.Errorf("User-Agent = %q, want curl/8.0", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		switch r.Header.Get("Accept") {
		case "":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(responseBody))
		case "text/event-stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamBody))
		default:
			t.Errorf("Accept = %q, want empty or text/event-stream", r.Header.Get("Accept"))
		}
	}))
	defer server.Close()

	p, err := NewOpenAICompatible(" partner-b ", server.URL+"/v1/", "custom-key")
	if err != nil {
		t.Fatalf("NewOpenAICompatible returned error: %v", err)
	}
	if got := p.Name(); got != "partner-b" {
		t.Fatalf("Name() = %q, want partner-b", got)
	}

	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(requestBody)})
	if err != nil {
		t.Fatalf("ChatCompletions returned error: %v", err)
	}
	if resp.HTTPStatus != http.StatusCreated || string(resp.Body) != responseBody {
		t.Fatalf("ChatCompletions = (%+v, %v), want 201 and %q", resp, err, responseBody)
	}
	logged := logBuf.String()
	wantLog := "upstream url=" + server.URL + "/v1/chat/completions body=" + requestBody
	if !strings.Contains(logged, wantLog) {
		t.Fatalf("log = %q, want it to contain %q", logged, wantLog)
	}

	logBuf.Reset()
	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatalf("ChatCompletionsStream returned error: %v", err)
	}
	defer stream.Close()
	gotStream, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if string(gotStream) != streamBody {
		t.Fatalf("stream = %q, want %q", gotStream, streamBody)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("streaming wrote logs = %q, want none", logBuf.String())
	}
}

func TestOpenAICompatibleCustomNameUpstreamErrors(t *testing.T) {
	const errorBody = `{"error":"rate limited"}`
	body := &trackingBody{Reader: strings.NewReader(errorBody)}
	p, err := NewOpenAICompatible("partner-c", "https://example.invalid", "test-key")
	if err != nil {
		t.Fatalf("NewOpenAICompatible returned error: %v", err)
	}
	p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Body:       body,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	assertPlainError(t, err, "429", "rate limited")
	assertUnwrappedError(t, err)
	if body.closed != 1 {
		t.Fatalf("body closed %d times, want 1", body.closed)
	}

	streamBody := &trackingBody{Reader: strings.NewReader(errorBody)}
	p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Body:       streamBody,
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})
	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if stream != nil {
		t.Fatalf("stream = %#v, want nil", stream)
	}
	assertPlainError(t, err, "429", "rate limited")
	assertUnwrappedError(t, err)
	if streamBody.readBytes != len(errorBody) || streamBody.closed != 1 {
		t.Fatalf("stream error body read %d bytes and closed %d times, want %d bytes and 1 close",
			streamBody.readBytes, streamBody.closed, len(errorBody))
	}
}

func TestTokenHubAliasCompatibility(t *testing.T) {
	var p *TokenHub = NewTokenHub("https://example.invalid/v1/", "test-key")
	var oci *OpenAICompatible = p
	if oci != p {
		t.Fatal("TokenHub is not an alias of OpenAICompatible")
	}
	if got := p.Name(); got != "tokenhub" {
		t.Fatalf("Name() = %q, want tokenhub", got)
	}
	if p.name != "tokenhub" || p.baseURL != "https://example.invalid/v1" {
		t.Fatalf("config = (name=%q, baseURL=%q), want tokenhub and trimmed baseURL", p.name, p.baseURL)
	}
	if p.client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0", p.client.Timeout)
	}
	tr, ok := p.client.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("client.Transport = %#v, want *http.Transport with 30s ResponseHeaderTimeout", p.client.Transport)
	}

	// NewTokenHub keeps its no-error signature and unvalidated baseURL behavior.
	empty := NewTokenHub("", "test-key")
	if empty == nil || empty.Name() != "tokenhub" {
		t.Fatalf("NewTokenHub(\"\") = %#v, want non-nil provider named tokenhub", empty)
	}
	unvalidated := NewTokenHub("not-a-url", "test-key")
	if unvalidated == nil || unvalidated.Name() != "tokenhub" || unvalidated.baseURL != "not-a-url" {
		t.Fatalf("NewTokenHub(\"not-a-url\") = %#v, want non-nil tokenhub with unchanged baseURL", unvalidated)
	}
}
