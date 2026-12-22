// Package provider owns the OpenAI-compatible upstream chat provider
// implementation and its TokenHub compatibility alias.
//
// It is a behavior-preserving extraction of gateway/internal/provider: request
// headers, the 30-second ResponseHeaderTimeout, status-code handling and raw
// body semantics are unchanged. Public DTOs and Provider are aliases of the
// shared contract in internal/contracts/provider, and no new error sentinel,
// timeout parameter or streaming event abstraction is introduced.
package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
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
// and transport errors are returned as plain errors.
func (p *OpenAICompatible) ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	url := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		url, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("User-Agent", "curl/8.0")
	httpReq.Header.Set("Content-Type", "application/json")

	log.Printf("upstream url=%s body=%s", url, string(req.Body))

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("upstream status %d: %s", resp.StatusCode, string(body))
	}
	return &ChatResponse{Body: body, HTTPStatus: resp.StatusCode}, nil
}

// ChatCompletionsStream implements contractprovider.Provider. It adds the
// streaming Accept header and returns the raw response body for status < 400;
// the caller owns closing it. For status >= 400 it reads and closes the body
// before returning a plain error.
func (p *OpenAICompatible) ChatCompletionsStream(ctx context.Context, req ChatRequest) (
	io.ReadCloser, error) {
	url := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url,
		bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("User-Agent", "curl/8.0")
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("upstream status %d: %s", resp.StatusCode, string(body))
	}
	return resp.Body, nil
}
