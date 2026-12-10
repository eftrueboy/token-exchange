package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

type TokenHub struct {
	baseUrl string
	apiKey  string
	client  *http.Client
}

func NewTokenHub(baseURL, apiKey string) *TokenHub {
	return &TokenHub{
		baseUrl: strings.TrimRight(baseURL, "/"),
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

func (p *TokenHub) Name() string { return "tokenhub" }

func (p *TokenHub) ChatCompletions(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	url := p.baseUrl + "/chat/completions"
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

func (p *TokenHub) ChatCompletionsStream(ctx context.Context, req ChatRequest) (
	io.ReadCloser, error) {
	url := p.baseUrl + "/chat/completions"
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
