package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	contractprovider "token-exchange/gateway/internal/contracts/provider"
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

func assertStructuredError(t *testing.T, err error, wantProvider string, wantKind contractprovider.ErrorKind, wantStatus int) *contractprovider.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected a structured provider error, got nil")
	}
	var pe *contractprovider.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error = %q (%T), want *contractprovider.Error", err, err)
	}
	if pe.Provider != wantProvider {
		t.Errorf("Provider = %q, want %q", pe.Provider, wantProvider)
	}
	if pe.Kind != wantKind {
		t.Errorf("Kind = %q, want %q", pe.Kind, wantKind)
	}
	if pe.HTTPStatus != wantStatus {
		t.Errorf("HTTPStatus = %d, want %d", pe.HTTPStatus, wantStatus)
	}
	if pe.Cause == nil {
		t.Error("Cause = nil, want sanitized cause preserved for errors.Is")
	} else {
		if errors.Unwrap(err) != pe.Cause {
			t.Errorf("errors.Unwrap(err) = %v, want Cause %v", errors.Unwrap(err), pe.Cause)
		}
		if !errors.Is(err, pe.Cause) {
			t.Error("errors.Is(err, Cause) = false, want true")
		}
	}
	if !contractprovider.IsKind(err, wantKind) {
		t.Errorf("IsKind(err, %q) = false, want true", wantKind)
	}
	return pe
}

type timeoutError struct{ msg string }

func (e *timeoutError) Error() string   { return e.msg }
func (e *timeoutError) Timeout() bool   { return true }
func (e *timeoutError) Temporary() bool { return true }

type failingBody struct {
	prefix    []byte
	err       error
	readBytes int
	closed    int
}

func (b *failingBody) Read(p []byte) (int, error) {
	if len(b.prefix) > 0 {
		n := copy(p, b.prefix)
		b.prefix = b.prefix[n:]
		b.readBytes += n
		return n, nil
	}
	return 0, b.err
}

func (b *failingBody) Close() error {
	b.closed++
	return nil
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
	const secret = "rate limited secret body"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"` + secret + `"}`))
	}))
	defer server.Close()

	client := NewTokenHub(server.URL, "test-key")
	resp, err := client.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	pe := assertStructuredError(t, err, "tokenhub", contractprovider.KindHTTP429, http.StatusTooManyRequests)
	if strings.Contains(err.Error(), secret) || strings.Contains(pe.Cause.Error(), secret) {
		t.Fatalf("error = %q, Cause = %q, must not expose upstream response body", err, pe.Cause)
	}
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
	assertStructuredError(t, err, "tokenhub", contractprovider.KindCanceled, 0)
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
	const errorBody = "upstream failed secret"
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
	pe := assertStructuredError(t, err, "tokenhub", contractprovider.KindHTTP5xx, http.StatusInternalServerError)
	if strings.Contains(err.Error(), errorBody) || strings.Contains(pe.Cause.Error(), errorBody) {
		t.Fatalf("error = %q, Cause = %q, must not expose upstream response body", err, pe.Cause)
	}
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
	assertStructuredError(t, err, "tokenhub", contractprovider.KindCanceled, 0)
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
	wantLog := "event=provider_upstream_call provider=partner-b status=201 response_bytes=" +
		strconv.Itoa(len(responseBody))
	if !strings.Contains(logged, wantLog) {
		t.Fatalf("log = %q, want it to contain %q", logged, wantLog)
	}
	for _, secret := range []string{server.URL, requestBody, "custom-key"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log = %q leaked %q", logged, secret)
		}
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
	const errorBody = `{"error":"rate limited secret"}`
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
	pe := assertStructuredError(t, err, "partner-c", contractprovider.KindHTTP429, http.StatusTooManyRequests)
	if strings.Contains(err.Error(), "rate limited secret") || strings.Contains(pe.Cause.Error(), "rate limited secret") {
		t.Fatalf("error = %q, Cause = %q, must not expose upstream response body", err, pe.Cause)
	}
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
	pe = assertStructuredError(t, err, "partner-c", contractprovider.KindHTTP429, http.StatusTooManyRequests)
	if strings.Contains(err.Error(), "rate limited secret") || strings.Contains(pe.Cause.Error(), "rate limited secret") {
		t.Fatalf("error = %q, Cause = %q, must not expose upstream response body", err, pe.Cause)
	}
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

func TestOpenAICompatibleHTTPStatusClassification(t *testing.T) {
	cases := []struct {
		status int
		kind   contractprovider.ErrorKind
	}{
		{http.StatusBadRequest, contractprovider.KindHTTP4xx},
		{http.StatusUnauthorized, contractprovider.KindHTTP4xx},
		{http.StatusForbidden, contractprovider.KindHTTP4xx},
		{http.StatusNotFound, contractprovider.KindHTTP4xx},
		{http.StatusUnprocessableEntity, contractprovider.KindHTTP4xx},
		{http.StatusTooManyRequests, contractprovider.KindHTTP429},
		{http.StatusInternalServerError, contractprovider.KindHTTP5xx},
		{http.StatusBadGateway, contractprovider.KindHTTP5xx},
		{http.StatusServiceUnavailable, contractprovider.KindHTTP5xx},
	}
	const secret = "upstream-secret-body"

	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			for _, streaming := range []bool{false, true} {
				name := "non_stream"
				if streaming {
					name = "stream"
				}
				t.Run(name, func(t *testing.T) {
					body := &trackingBody{Reader: strings.NewReader(`{"error":"` + secret + `"}`)}
					p := NewTokenHub("https://example.invalid", "test-key")
					p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: tc.status,
							Body:       body,
							Header:     make(http.Header),
							Request:    r,
						}, nil
					})
					req := ChatRequest{Body: []byte(`{}`)}
					var err error
					if streaming {
						var stream io.ReadCloser
						stream, err = p.ChatCompletionsStream(context.Background(), req)
						if stream != nil {
							t.Fatalf("stream = %#v, want nil", stream)
						}
					} else {
						var resp *ChatResponse
						resp, err = p.ChatCompletions(context.Background(), req)
						if resp != nil {
							t.Fatalf("response = %#v, want nil", resp)
						}
					}
					pe := assertStructuredError(t, err, "tokenhub", tc.kind, tc.status)
					if pe.RetryAfter != 0 {
						t.Errorf("RetryAfter = %v, want 0 without Retry-After header", pe.RetryAfter)
					}
					if strings.Contains(err.Error(), secret) || strings.Contains(pe.Cause.Error(), secret) {
						t.Fatalf("error = %q, Cause = %q, must not expose upstream response body", err, pe.Cause)
					}
					if body.closed != 1 {
						t.Errorf("body closed %d times, want 1", body.closed)
					}
				})
			}
		})
	}
}

func TestOpenAICompatibleRetryAfterParsing(t *testing.T) {
	cases := []struct {
		name   string
		header string
		check  func(t *testing.T, got time.Duration)
	}{
		{name: "seconds", header: "5", check: func(t *testing.T, got time.Duration) {
			if got != 5*time.Second {
				t.Errorf("RetryAfter = %v, want 5s", got)
			}
		}},
		{name: "zero seconds", header: "0", check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
		{name: "negative seconds", header: "-3", check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
		{name: "invalid text", header: "soon", check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
		{name: "overflow seconds", header: "999999999999999999999", check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
		{name: "http date in future", header: time.Now().UTC().Add(3 * time.Second).Format(http.TimeFormat), check: func(t *testing.T, got time.Duration) {
			if got <= 0 || got > 3*time.Second {
				t.Errorf("RetryAfter = %v, want (0, 3s]", got)
			}
		}},
		{name: "http date in past", header: time.Now().UTC().Add(-10 * time.Second).Format(http.TimeFormat), check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
		{name: "missing header", header: "", check: func(t *testing.T, got time.Duration) {
			if got != 0 {
				t.Errorf("RetryAfter = %v, want 0", got)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, streaming := range []bool{false, true} {
				name := "non_stream"
				if streaming {
					name = "stream"
				}
				t.Run(name, func(t *testing.T) {
					body := &trackingBody{Reader: strings.NewReader(`{"error":"slow down secret"}`)}
					p := NewTokenHub("https://example.invalid", "test-key")
					p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						h := make(http.Header)
						if tc.header != "" {
							h.Set("Retry-After", tc.header)
						}
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Body:       body,
							Header:     h,
							Request:    r,
						}, nil
					})
					req := ChatRequest{Body: []byte(`{}`)}
					var err error
					if streaming {
						var stream io.ReadCloser
						stream, err = p.ChatCompletionsStream(context.Background(), req)
						if stream != nil {
							t.Fatalf("stream = %#v, want nil", stream)
						}
					} else {
						var resp *ChatResponse
						resp, err = p.ChatCompletions(context.Background(), req)
						if resp != nil {
							t.Fatalf("response = %#v, want nil", resp)
						}
					}
					pe := assertStructuredError(t, err, "tokenhub", contractprovider.KindHTTP429, http.StatusTooManyRequests)
					tc.check(t, pe.RetryAfter)
					if strings.Contains(err.Error(), "slow down secret") {
						t.Errorf("error = %q, must not expose upstream response body", err)
					}
					if body.closed != 1 {
						t.Errorf("body closed %d times, want 1", body.closed)
					}
				})
			}
		})
	}
}

func TestOpenAICompatibleTransportErrorClassification(t *testing.T) {
	unknownErr := errors.New("unclassified transport failure")
	cases := []struct {
		name      string
		transport error
		kind      contractprovider.ErrorKind
		wantIs    error
		wantOmit  string
	}{
		{
			name:      "context canceled",
			transport: context.Canceled,
			kind:      contractprovider.KindCanceled,
			wantIs:    context.Canceled,
		},
		{
			name:      "context deadline exceeded",
			transport: context.DeadlineExceeded,
			kind:      contractprovider.KindTimeout,
			wantIs:    context.DeadlineExceeded,
		},
		{
			name:      "net.Error timeout",
			transport: &timeoutError{msg: "net/http: timeout awaiting response headers"},
			kind:      contractprovider.KindTimeout,
		},
		{
			name:      "dial refused",
			transport: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
			kind:      contractprovider.KindConnection,
		},
		{
			name:      "connection reset",
			transport: syscall.ECONNRESET,
			kind:      contractprovider.KindConnection,
			wantIs:    syscall.ECONNRESET,
		},
		{
			name:      "unexpected EOF before headers",
			transport: io.ErrUnexpectedEOF,
			kind:      contractprovider.KindConnection,
			wantIs:    io.ErrUnexpectedEOF,
		},
		{
			name:      "url.Error strips request URL",
			transport: &url.Error{Op: "Post", URL: "https://user:topsecret@example.invalid/chat/completions", Err: syscall.ECONNREFUSED},
			kind:      contractprovider.KindConnection,
			wantOmit:  "topsecret",
		},
		{
			name:      "unclassified",
			transport: unknownErr,
			kind:      contractprovider.KindUnknown,
			wantIs:    unknownErr,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, streaming := range []bool{false, true} {
				name := "non_stream"
				if streaming {
					name = "stream"
				}
				t.Run(name, func(t *testing.T) {
					p := NewTokenHub("https://example.invalid", "test-key")
					p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return nil, tc.transport
					})
					req := ChatRequest{Body: []byte(`{}`)}
					var err error
					if streaming {
						var stream io.ReadCloser
						stream, err = p.ChatCompletionsStream(context.Background(), req)
						if stream != nil {
							t.Fatalf("stream = %#v, want nil", stream)
						}
					} else {
						var resp *ChatResponse
						resp, err = p.ChatCompletions(context.Background(), req)
						if resp != nil {
							t.Fatalf("response = %#v, want nil", resp)
						}
					}
					pe := assertStructuredError(t, err, "tokenhub", tc.kind, 0)
					if pe.RetryAfter != 0 {
						t.Errorf("RetryAfter = %v, want 0", pe.RetryAfter)
					}
					if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
						t.Errorf("error = %v, want errors.Is(err, %v)", err, tc.wantIs)
					}
					if tc.wantOmit != "" && (strings.Contains(err.Error(), tc.wantOmit) || strings.Contains(pe.Cause.Error(), tc.wantOmit)) {
						t.Errorf("error = %q, Cause = %q, must not contain %q", err, pe.Cause, tc.wantOmit)
					}
				})
			}
		})
	}
}

func TestOpenAICompatibleRealDialAndDeadlineClassification(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := server.URL
	server.Close()

	p := NewTokenHub(closedURL, "test-key")
	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	assertStructuredError(t, err, "tokenhub", contractprovider.KindConnection, 0)

	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if stream != nil {
		t.Fatalf("stream = %#v, want nil", stream)
	}
	assertStructuredError(t, err, "tokenhub", contractprovider.KindConnection, 0)

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		slow.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	resp, err = NewTokenHub(slow.URL, "test-key").ChatCompletions(ctx, ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("response = %#v, want nil", resp)
	}
	assertStructuredError(t, err, "tokenhub", contractprovider.KindTimeout, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
}

func TestOpenAICompatibleNonStreamBodyReadClassification(t *testing.T) {
	readErr := errors.New("body read exploded")
	cases := []struct {
		name string
		err  error
		kind contractprovider.ErrorKind
	}{
		{name: "timeout", err: &timeoutError{msg: "body read timeout"}, kind: contractprovider.KindTimeout},
		{name: "context deadline", err: context.DeadlineExceeded, kind: contractprovider.KindTimeout},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF, kind: contractprovider.KindConnection},
		{name: "connection reset", err: syscall.ECONNRESET, kind: contractprovider.KindConnection},
		{name: "unknown", err: readErr, kind: contractprovider.KindUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := &failingBody{prefix: []byte("secret partial body"), err: tc.err}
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
			if resp != nil {
				t.Fatalf("response = %#v, want nil", resp)
			}
			pe := assertStructuredError(t, err, "tokenhub", tc.kind, 0)
			if !errors.Is(err, tc.err) {
				t.Errorf("error = %v, want errors.Is(err, %v)", err, tc.err)
			}
			if strings.Contains(err.Error(), "secret partial body") || strings.Contains(pe.Cause.Error(), "secret partial body") {
				t.Fatalf("error = %q, Cause = %q, must not expose body content", err, pe.Cause)
			}
			if body.closed != 1 {
				t.Errorf("body closed %d times, want 1", body.closed)
			}
		})
	}
}

func TestOpenAICompatibleStreamReadErrorAfterReturnIsNotWrapped(t *testing.T) {
	readErr := errors.New("stream read exploded after return")
	body := &failingBody{prefix: []byte("data: partial\n\n"), err: readErr}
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
	if stream == body {
		t.Fatalf("stream = %T, want idle-timeout ReadCloser wrapping resp.Body", stream)
	}
	got, err := io.ReadAll(stream)
	if !errors.Is(err, readErr) {
		t.Fatalf("stream read error = %v, want raw %v", err, readErr)
	}
	var pe *contractprovider.Error
	if errors.As(err, &pe) {
		t.Fatalf("provider wrapped stream read error %v, want caller-side classification", err)
	}
	if string(got) != "data: partial\n\n" {
		t.Errorf("partial stream = %q, want %q", got, "data: partial\n\n")
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("caller Close: %v", err)
	}
	if body.closed != 1 {
		t.Errorf("body closed %d times, want 1", body.closed)
	}
}

func TestNewOpenAICompatibleWithTimeouts(t *testing.T) {
	t.Run("defaults via constructors", func(t *testing.T) {
		p, err := NewOpenAICompatible("partner", "https://example.invalid/v1/", "key")
		if err != nil {
			t.Fatalf("NewOpenAICompatible() error = %v", err)
		}
		if p.nonStreamTimeout != DefaultNonStreamTimeout || p.streamIdleTimeout != DefaultStreamIdleTimeout {
			t.Fatalf("timeouts = (%v, %v), want (%v, %v)", p.nonStreamTimeout, p.streamIdleTimeout,
				DefaultNonStreamTimeout, DefaultStreamIdleTimeout)
		}
		hub := NewTokenHub("https://example.invalid/v1", "key")
		if hub.nonStreamTimeout != DefaultNonStreamTimeout || hub.streamIdleTimeout != DefaultStreamIdleTimeout {
			t.Fatalf("TokenHub timeouts = (%v, %v), want (%v, %v)", hub.nonStreamTimeout, hub.streamIdleTimeout,
				DefaultNonStreamTimeout, DefaultStreamIdleTimeout)
		}
	})

	t.Run("custom durations", func(t *testing.T) {
		p, err := NewOpenAICompatibleWithTimeouts(" partner ", " https://example.invalid/v1/ ", "key",
			15*time.Second, 45*time.Second)
		if err != nil {
			t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
		}
		if p.Name() != "partner" || p.baseURL != "https://example.invalid/v1" {
			t.Fatalf("name/baseURL = (%q, %q), want normalized values", p.Name(), p.baseURL)
		}
		if p.nonStreamTimeout != 15*time.Second || p.streamIdleTimeout != 45*time.Second {
			t.Fatalf("timeouts = (%v, %v), want (15s, 45s)", p.nonStreamTimeout, p.streamIdleTimeout)
		}
	})

	t.Run("non-positive durations fall back to defaults", func(t *testing.T) {
		cases := []struct {
			name       string
			nonStream  time.Duration
			streamIdle time.Duration
		}{
			{name: "both zero", nonStream: 0, streamIdle: 0},
			{name: "both negative", nonStream: -time.Second, streamIdle: -time.Minute},
			{name: "non stream only", nonStream: 0, streamIdle: 30 * time.Second},
			{name: "stream only", nonStream: 10 * time.Second, streamIdle: -1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p, err := NewOpenAICompatibleWithTimeouts("partner", "https://example.invalid/v1", "key",
					tc.nonStream, tc.streamIdle)
				if err != nil {
					t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
				}
				wantNonStream := tc.nonStream
				if wantNonStream <= 0 {
					wantNonStream = DefaultNonStreamTimeout
				}
				wantStreamIdle := tc.streamIdle
				if wantStreamIdle <= 0 {
					wantStreamIdle = DefaultStreamIdleTimeout
				}
				if p.nonStreamTimeout != wantNonStream || p.streamIdleTimeout != wantStreamIdle {
					t.Fatalf("timeouts = (%v, %v), want (%v, %v)",
						p.nonStreamTimeout, p.streamIdleTimeout, wantNonStream, wantStreamIdle)
				}
			})
		}
	})

	t.Run("invalid identity still rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			baseURL string
		}{
			{name: "  ", baseURL: "https://example.invalid/v1"},
			{name: "partner", baseURL: "  "},
			{name: "partner", baseURL: "ftp://example.invalid"},
		} {
			p, err := NewOpenAICompatibleWithTimeouts(tc.name, tc.baseURL, "key", 10*time.Second, 20*time.Second)
			if err == nil || p != nil {
				t.Fatalf("NewOpenAICompatibleWithTimeouts(%q, %q) = (%v, %v), want plain error and nil",
					tc.name, tc.baseURL, p, err)
			}
			assertUnwrappedError(t, err)
		}
	})

	t.Run("invalid URL error does not echo credentials", func(t *testing.T) {
		const urlMarker = "SECRET_URL_TOKEN"
		p, err := NewOpenAICompatibleWithTimeouts("partner", "https://"+urlMarker+"@%zz", "key", 10*time.Second, 20*time.Second)
		if err == nil || p != nil {
			t.Fatal("want plain error and nil provider for malformed base URL")
		}
		assertUnwrappedError(t, err)
		if strings.Contains(err.Error(), urlMarker) || strings.Contains(err.Error(), "%zz") {
			t.Fatalf("error echoed raw base URL: %v", err)
		}
	})
}

func TestOpenAICompatibleNonStreamTotalTimeoutCoversBodyRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	p, err := NewOpenAICompatibleWithTimeouts("slow", server.URL, "key", 120*time.Millisecond, 0)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
	}
	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("resp = %#v, want nil", resp)
	}
	assertStructuredError(t, err, "slow", contractprovider.KindTimeout, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
}

func TestOpenAICompatibleNonStreamClientCancelStaysCanceled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	p, err := NewOpenAICompatibleWithTimeouts("slow", server.URL, "key", 30*time.Second, 0)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	resp, err := p.ChatCompletions(ctx, ChatRequest{Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("resp = %#v, want nil", resp)
	}
	assertStructuredError(t, err, "slow", contractprovider.KindCanceled, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want errors.Is(err, context.Canceled)", err)
	}
}

func TestOpenAICompatibleStreamIdleTimeoutBetweenChunks(t *testing.T) {
	const firstChunk = "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(firstChunk))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	p, err := NewOpenAICompatibleWithTimeouts("idle-stream", server.URL, "key", 0, 120*time.Millisecond)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
	}
	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatalf("ChatCompletionsStream() error = %v", err)
	}
	defer stream.Close()

	reader := bufio.NewReader(stream)
	line, err := reader.ReadString('\n')
	if err != nil || line != "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n" {
		t.Fatalf("first line = %q, err = %v; want first chunk without error", line, err)
	}
	blank, err := reader.ReadString('\n')
	if err != nil || blank != "\n" {
		t.Fatalf("blank line = %q, err = %v; want SSE separator", blank, err)
	}
	_, err = reader.ReadString('\n')
	if err == nil {
		t.Fatal("idle read returned nil error, want idle timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stream read error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	var pe *contractprovider.Error
	if errors.As(err, &pe) {
		t.Fatalf("provider wrapped stream read error %v, want caller-side classification", err)
	}
}

func TestOpenAICompatibleShortTimeoutsDoNotBreakFastResponses(t *testing.T) {
	const nonStreamBody = `{"id":"chatcmpl-1"}`
	const streamBody = "data: first\n\ndata: second\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: first\n\n"))
			w.(http.Flusher).Flush()
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte("data: second\n\n"))
			return
		}
		_, _ = w.Write([]byte(nonStreamBody))
	}))
	defer server.Close()

	p, err := NewOpenAICompatibleWithTimeouts("fast", server.URL, "key", 2*time.Second, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleWithTimeouts() error = %v", err)
	}
	resp, err := p.ChatCompletions(context.Background(), ChatRequest{Body: []byte(`{}`)})
	if err != nil {
		t.Fatalf("ChatCompletions() error = %v", err)
	}
	if resp.HTTPStatus != http.StatusOK || string(resp.Body) != nonStreamBody {
		t.Fatalf("response = (%d, %q), want (200, %q)", resp.HTTPStatus, resp.Body, nonStreamBody)
	}

	stream, err := p.ChatCompletionsStream(context.Background(), ChatRequest{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatalf("ChatCompletionsStream() error = %v", err)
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

func TestOpenAICompatibleNeverLogsSensitiveData(t *testing.T) {
	const (
		promptMarker = "SECRET_PROMPT_MARKER_DO_NOT_LOG"
		queryMarker  = "SECRET_QUERY_TOKEN"
		apiKey       = "sk-secret-provider-key"
		errorMarker  = "SECRET_UPSTREAM_ERROR_BODY"
	)

	var logBuf bytes.Buffer
	origWriter := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origWriter)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode string `json:"mode"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Mode {
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"` + errorMarker + `"}`))
		case "stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {}\n\ndata: [DONE]\n\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chat-ok"}`))
		}
	}))
	defer server.Close()

	requestBody := `{"mode":"%s","model":"upstream-model","messages":[{"role":"user","content":"` + promptMarker + `"}]}`
	cases := []struct {
		name   string
		mode   string
		stream bool
	}{
		{"non_stream_success", "ok", false},
		{"non_stream_upstream_error", "error", false},
		{"stream_success", "stream", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			p, err := NewOpenAICompatible("safe-provider", server.URL, apiKey)
			if err != nil {
				t.Fatal(err)
			}
			p.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				q := r.URL.Query()
				q.Set("token", queryMarker)
				r.URL.RawQuery = q.Encode()
				return http.DefaultTransport.RoundTrip(r)
			})
			body := []byte(fmt.Sprintf(requestBody, tc.mode))
			var callErr error
			if tc.stream {
				var stream io.ReadCloser
				stream, callErr = p.ChatCompletionsStream(context.Background(), ChatRequest{Body: body})
				if callErr == nil {
					_, callErr = io.ReadAll(stream)
					_ = stream.Close()
				}
			} else {
				_, callErr = p.ChatCompletions(context.Background(), ChatRequest{Body: body})
			}
			if tc.mode == "error" {
				var providerErr *contractprovider.Error
				if !errors.As(callErr, &providerErr) {
					t.Fatalf("error = %v, want *contractprovider.Error", callErr)
				}
			} else if callErr != nil {
				t.Fatal(callErr)
			}
			logged := logBuf.String()
			for _, secret := range []string{promptMarker, queryMarker, apiKey, errorMarker, server.URL, string(body)} {
				if strings.Contains(logged, secret) {
					t.Fatalf("log = %q leaked %q", logged, secret)
				}
			}
			if tc.stream {
				if logged != "" {
					t.Fatalf("streaming wrote logs = %q, want none", logged)
				}
			} else if !strings.Contains(logged, "event=provider_upstream_call provider=safe-provider") {
				t.Fatalf("log = %q, want structured provider call event", logged)
			}
		})
	}
}
