// Package provider owns the OpenAI-compatible upstream chat provider
// implementation and its TokenHub compatibility alias.
//
// It is a behavior-preserving extraction of gateway/internal/provider: request
// headers, the 30-second ResponseHeaderTimeout, status-code handling and raw
// body semantics are unchanged. Public DTOs and Provider are aliases of the
// shared contract in internal/contracts/provider. Upstream failures are
// returned as *contractprovider.Error with a sanitized Cause for passive error
// classification; no new error sentinel, timeout parameter or streaming event
// abstraction is introduced.
package provider

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	contractprovider "token-exchange/gateway/internal/contracts/provider"
)

// ChatRequest is the module-local name for the shared contract DTO.
type ChatRequest = contractprovider.ChatRequest

// ChatResponse is the module-local name for the shared contract DTO.
type ChatResponse = contractprovider.ChatResponse

// Provider is the public upstream chat provider contract implemented by this module.
type Provider = contractprovider.Provider

// OpenAICompatible implements contractprovider.Provider for any upstream API
// exposing the OpenAI-compatible /chat/completions interface.
type OpenAICompatible struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
}

// TokenHub is the backwards-compatible name for the OpenAI-compatible provider
// configured with the fixed "tokenhub" identifier.
type TokenHub = OpenAICompatible

var (
	_ Provider                  = (*OpenAICompatible)(nil)
	_ contractprovider.Provider = (*OpenAICompatible)(nil)
	_ Provider                  = (*TokenHub)(nil)
	_ contractprovider.Provider = (*TokenHub)(nil)
)

// NewOpenAICompatible creates an OpenAI-compatible provider with the existing
// header timeout and no overall client timeout so streaming responses can stay
// open. name is trimmed of surrounding whitespace; baseURL is trimmed of
// surrounding whitespace and trailing slashes. Both must be non-empty after
// trimming, and baseURL must parse as a valid http or https URL with a host.
// Validation errors are plain errors.
func NewOpenAICompatible(name, baseURL, apiKey string) (*OpenAICompatible, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("provider name must not be empty")
	}
	trimmedBaseURL := strings.TrimSpace(baseURL)
	if trimmedBaseURL == "" || strings.TrimRight(trimmedBaseURL, "/") == "" {
		return nil, fmt.Errorf("provider base URL must not be empty")
	}
	parsed, err := url.Parse(trimmedBaseURL)
	if err != nil {
		return nil, fmt.Errorf("provider base URL is invalid: %v", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("provider base URL must be an http or https URL with a host")
	}
	return newOpenAICompatible(name, trimmedBaseURL, apiKey), nil
}

func newOpenAICompatible(name, baseURL, apiKey string) *OpenAICompatible {
	return &OpenAICompatible{
		name:    name,
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		client: &http.Client{
			// 流式请求不能用 Timeout, 因为不知道客户端要持续多久。
			// 这里只限制: 如果 30 秒内上游连 Response Header 都没返回，才算超时。
			Transport: &http.Transport{
				ResponseHeaderTimeout: 30 * time.Second,
			},
		},
	}
}

// NewTokenHub creates a TokenHub client with the existing header timeout and
// no overall client timeout so streaming responses can stay open. Its signature
// and behavior (including unvalidated baseURL) are unchanged.
func NewTokenHub(baseURL, apiKey string) *TokenHub {
	return newOpenAICompatible("tokenhub", baseURL, apiKey)
}

// Name implements contractprovider.Provider.
func (p *OpenAICompatible) Name() string { return p.name }

// ChatCompletions implements contractprovider.Provider. It sends the caller's
// Body as-is and returns the raw response body for status < 400; status >= 400
// and transport errors are returned as *contractprovider.Error whose Cause is
// sanitized and never contains upstream response body bytes.
func (p *OpenAICompatible) ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	url := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		url, bytes.NewReader(req.Body))
	if err != nil {
		return nil, p.classifyError(ctx, err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("User-Agent", "curl/8.0")
	httpReq.Header.Set("Content-Type", "application/json")

	log.Printf("upstream url=%s body=%s", url, string(req.Body))

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, p.classifyError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, p.httpStatusError(resp.StatusCode, resp.Header)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, p.classifyError(ctx, err)
	}
	return &ChatResponse{Body: body, HTTPStatus: resp.StatusCode}, nil
}

// ChatCompletionsStream implements contractprovider.Provider. It adds the
// streaming Accept header and returns the raw response body for status < 400;
// the caller owns closing it, and read errors after return are classified by
// the caller. For status >= 400 it drains and closes the body before returning
// a sanitized *contractprovider.Error; connection and response header errors
// are classified the same way as non-streaming transport errors.
func (p *OpenAICompatible) ChatCompletionsStream(ctx context.Context, req ChatRequest) (
	io.ReadCloser, error) {
	url := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url,
		bytes.NewReader(req.Body))
	if err != nil {
		return nil, p.classifyError(ctx, err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("User-Agent", "curl/8.0")
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, p.classifyError(ctx, err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, p.httpStatusError(resp.StatusCode, resp.Header)
	}
	return resp.Body, nil
}

// httpStatusError classifies an upstream HTTP status >= 400 without exposing
// any response body content. Retry-After is parsed only for 429 responses.
func (p *OpenAICompatible) httpStatusError(status int, header http.Header) *contractprovider.Error {
	kind := contractprovider.KindUnknown
	var retryAfter time.Duration
	switch {
	case status == http.StatusTooManyRequests:
		kind = contractprovider.KindHTTP429
		retryAfter = parseRetryAfter(header.Get("Retry-After"), time.Now())
	case status >= 400 && status < 500:
		kind = contractprovider.KindHTTP4xx
	case status >= 500 && status < 600:
		kind = contractprovider.KindHTTP5xx
	}
	return contractprovider.NewError(p.name, kind, status, retryAfter,
		fmt.Errorf("upstream status %d", status))
}

// parseRetryAfter parses an RFC 9110 Retry-After value as either delay-seconds
// or an HTTP-date. Unparseable, negative, past or overflowing values yield 0.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		const maxSeconds = int64(math.MaxInt64 / int64(time.Second))
		if seconds < 0 || seconds > maxSeconds {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		if delay := date.Sub(now); delay > 0 {
			return delay
		}
	}
	return 0
}

// classifyError classifies a transport, context or body-read failure and keeps
// the underlying error reachable through Unwrap for errors.Is / errors.As.
func (p *OpenAICompatible) classifyError(ctx context.Context, err error) *contractprovider.Error {
	if err == nil {
		return nil
	}
	cause := sanitizeTransportCause(err)
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	kind := contractprovider.KindUnknown
	switch {
	case errors.Is(cause, context.Canceled) || errors.Is(ctxErr, context.Canceled):
		kind = contractprovider.KindCanceled
	case errors.Is(cause, context.DeadlineExceeded) || errors.Is(ctxErr, context.DeadlineExceeded):
		kind = contractprovider.KindTimeout
	default:
		var netErr net.Error
		if errors.As(cause, &netErr) && netErr.Timeout() {
			kind = contractprovider.KindTimeout
		} else if isConnectionError(cause) {
			kind = contractprovider.KindConnection
		}
	}
	return contractprovider.NewError(p.name, kind, 0, 0, cause)
}

// sanitizeTransportCause strips the *url.Error wrapper added by http.Client so
// the request URL is not echoed through Error(). The underlying transport,
// context or net.Error is preserved for errors.Is / errors.As tracing.
func sanitizeTransportCause(err error) error {
	for {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil && urlErr.Err != err {
			err = urlErr.Err
			continue
		}
		return err
	}
}

// isConnectionError reports whether err is a dial, DNS, TLS, reset or premature
// close failure that occurred before/instead of a usable upstream response.
func isConnectionError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return true
	}
	var recordErr tls.RecordHeaderError
	if errors.As(err, &recordErr) {
		return true
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED,
			syscall.EPIPE, syscall.ENOTCONN, syscall.EHOSTUNREACH, syscall.ENETUNREACH:
			return true
		}
	}
	return false
}
