package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTokenHubRealUpstreamNonStream(t *testing.T) {
	baseURL, apiKey := realUpstreamConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := NewTokenHub(baseURL, apiKey)
	resp, err := client.ChatCompletions(ctx, ChatRequest{
		UpstreamModel: realUpstreamModel(),
		Body:          realUpstreamBody(false),
	})
	if err != nil {
		t.Fatalf("ChatCompletions: %v", err)
	}
	if resp.HTTPStatus != http.StatusOK {
		t.Fatalf("HTTP status = %d, body=%s", resp.HTTPStatus, resp.Body)
	}
	var payload struct {
		Choices []json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, resp.Body)
	}
	if len(payload.Choices) == 0 {
		t.Fatalf("response has no choices: %s", resp.Body)
	}
}

func TestTokenHubRealUpstreamStream(t *testing.T) {
	baseURL, apiKey := realUpstreamConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := NewTokenHub(baseURL, apiKey)
	stream, err := client.ChatCompletionsStream(ctx, ChatRequest{
		UpstreamModel: realUpstreamModel(),
		Body:          realUpstreamBody(true),
	})
	if err != nil {
		t.Fatalf("ChatCompletionsStream: %v", err)
	}
	defer stream.Close()
	body, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if !bytes.Contains(body, []byte("data:")) {
		t.Fatalf("stream has no SSE data: %q", body)
	}
	if !bytes.Contains(body, []byte("[DONE]")) {
		t.Fatalf("stream has no [DONE]: %q", body)
	}
}

func realUpstreamConfig(t *testing.T) (string, string) {
	t.Helper()
	if os.Getenv("PROVIDER_REAL_UPSTREAM") != "1" {
		t.Skip("PROVIDER_REAL_UPSTREAM=1 is not set")
	}
	baseURL := strings.TrimSpace(os.Getenv("PROVIDER_A_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("PROVIDER_A_API_KEY"))
	if baseURL == "" || apiKey == "" {
		t.Skip("PROVIDER_A_BASE_URL/PROVIDER_A_API_KEY are not set")
	}
	return baseURL, apiKey
}

func realUpstreamModel() string {
	if model := strings.TrimSpace(os.Getenv("PROVIDER_A_MODEL")); model != "" {
		return model
	}
	return "hy4"
}

func realUpstreamBody(stream bool) []byte {
	body, _ := json.Marshal(map[string]any{
		"model":      realUpstreamModel(),
		"messages":   []map[string]string{{"role": "user", "content": "Reply with OK"}},
		"max_tokens": 1,
		"stream":     stream,
	})
	return body
}
