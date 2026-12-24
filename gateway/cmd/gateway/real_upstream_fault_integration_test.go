package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"token-exchange/gateway/internal/config"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	"token-exchange/gateway/internal/modules/provider"
	"token-exchange/gateway/internal/observability"
)

func realUpstreamEnv(t *testing.T) (string, string, string) {
	t.Helper()
	if os.Getenv("PROVIDER_REAL_UPSTREAM") != "1" {
		t.Skip("PROVIDER_REAL_UPSTREAM=1 is not set")
	}
	baseURL := strings.TrimSpace(os.Getenv("PROVIDER_A_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("PROVIDER_A_API_KEY"))
	if baseURL == "" || apiKey == "" {
		t.Skip("PROVIDER_A_BASE_URL/PROVIDER_A_API_KEY are not set")
	}
	model := strings.TrimSpace(os.Getenv("PROVIDER_A_MODEL"))
	if model == "" {
		model = "hy4"
	}
	return baseURL, apiKey, model
}

func TestRealUpstreamFaultAndCancellationIntegration(t *testing.T) {
	baseURL, apiKey, model := realUpstreamEnv(t)
	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()
	rawKey := seedRuntimeAPIKey(t, pool)

	const sensitiveMarker = "SECRET_REAL_UPSTREAM_PROMPT"
	redact := func(text string) string {
		return redactRuntimeSecrets(text, baseURL, apiKey, sensitiveMarker)
	}
	assertNoSecret := func(t *testing.T, text string) {
		t.Helper()
		for _, secret := range []string{baseURL, apiKey, sensitiveMarker} {
			if secret != "" && strings.Contains(text, secret) {
				t.Fatalf("output leaked sensitive data: %s", redact(text))
			}
		}
	}

	t.Run("client_cancel_propagates_to_upstream_request", func(t *testing.T) {
		// Provider-level check: canceling the caller context aborts the real
		// upstream HTTP request promptly, whether cancellation lands before
		// response headers or while reading the SSE body.
		client, err := provider.NewOpenAICompatible("tokenhub-cancel-probe", baseURL, apiKey)
		if err != nil {
			t.Fatal(redact(err.Error()))
		}
		callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()
		body := fmt.Sprintf(`{"model":%q,"stream":true,"max_tokens":16,"messages":[{"role":"user","content":%q}]}`,
			model, sensitiveMarker)
		start := time.Now()
		stream, err := client.ChatCompletionsStream(callCtx, contractprovider.ChatRequest{
			UpstreamModel: model,
			Body:          []byte(body),
		})
		if err == nil && stream != nil {
			_, err = io.ReadAll(stream)
			_ = stream.Close()
		}
		elapsed := time.Since(start)
		if err == nil || (!errors.Is(err, context.Canceled) && !contractprovider.IsKind(err, contractprovider.KindCanceled)) {
			t.Fatalf("err = %s, want canceled/kind canceled", redact(fmt.Sprint(err)))
		}
		if elapsed > 5*time.Second {
			t.Fatalf("cancel took %v, want prompt upstream abort", elapsed)
		}
		assertNoSecret(t, err.Error())

		// Full HTTP chain check: post-200 client cancellation records
		// error/client_cancelled, retains legal usage, and is health-neutral.
		providerName := "tokenhub-real-cancel"
		alias := "real-cancel"
		t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[{"name":%q,"baseURL":%q,"apiKey":%q}]`, providerName, baseURL, apiKey))
		t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "30s")
		t.Setenv("PROVIDER_STREAM_IDLE_TIMEOUT", "30s")
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(redact(err.Error()))
		}
		handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)
		if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1,$2,$3)`,
			alias, providerName, model); err != nil {
			t.Fatal(err)
		}
		beforeSuccess := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success"))
		beforeFailure := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure"))

		callCtx, cancelHTTP := context.WithCancel(context.Background())
		defer cancelHTTP()
		httpBody := fmt.Sprintf(`{"model":%q,"stream":true,"max_tokens":16,"messages":[{"role":"user","content":%q}]}`, alias, sensitiveMarker)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(httpBody)).WithContext(callCtx)
		req.Header.Set("Authorization", "Bearer "+rawKey)
		writer := &cancelAfterFirstWriteWriter{ResponseRecorder: httptest.NewRecorder(), cancel: cancelHTTP}
		handler.ServeHTTP(writer, req)

		if writer.Body.Len() == 0 || !strings.Contains(writer.Body.String(), "data:") {
			t.Fatalf("expected SSE data before cancellation, got %q", redact(writer.Body.String()))
		}
		assertNoSecret(t, writer.Body.String())

		// A real upstream may or may not emit usage before the client cancels;
		// both actual and unknown are legal here, but the cancellation error code
		// and health neutrality must be stable.
		var status, errorCode, usageSource string
		var httpStatus int
		if err := pool.QueryRow(ctx, `SELECT status, COALESCE(http_status, 0), COALESCE(error_code, '') FROM request_logs WHERE model_alias=$1`, alias).
			Scan(&status, &httpStatus, &errorCode); err != nil {
			t.Fatalf("read request_logs(%s): %v", alias, err)
		}
		if status != "error" || httpStatus != 200 || errorCode != "client_cancelled" {
			t.Fatalf("request_logs(%s) = (%s,%d,%q), want (error,200,client_cancelled)", alias, status, httpStatus, errorCode)
		}
		if err := pool.QueryRow(ctx, `SELECT usage_source FROM usage_events WHERE request_id IN
			(SELECT request_id FROM request_logs WHERE model_alias=$1)`, alias).Scan(&usageSource); err != nil {
			t.Fatalf("read usage_events(%s): %v", alias, err)
		}
		if usageSource != "actual" && usageSource != "unknown" {
			t.Fatalf("usage_events(%s).usage_source = %q, want actual or unknown", alias, usageSource)
		}
		if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success")) - beforeSuccess; got != 0 {
			t.Fatalf("provider success metric delta = %v, want 0 (client cancel is health-neutral)", got)
		}
		if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure")) - beforeFailure; got != 0 {
			t.Fatalf("provider failure metric delta = %v, want 0 (client cancel is health-neutral)", got)
		}
	})

	t.Run("non_stream_timeout_is_bounded_and_sanitized", func(t *testing.T) {
		providerName := "tokenhub-real-timeout"
		alias := "real-timeout"
		t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[{"name":%q,"baseURL":%q,"apiKey":%q}]`, providerName, baseURL, apiKey))
		t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "1ms")
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(redact(err.Error()))
		}
		// Provider-level classification proves the real upstream call hit the
		// timeout path rather than a connection/DNS failure with identical HTTP facts.
		probe, err := provider.NewOpenAICompatibleWithTimeouts("tokenhub-timeout-probe", baseURL, apiKey,
			cfg.ProviderNonStreamTimeout, cfg.ProviderStreamIdleTimeout)
		if err != nil {
			t.Fatal(redact(err.Error()))
		}
		probeBody := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":%q}]}`, model, sensitiveMarker)
		_, probeErr := probe.ChatCompletions(context.Background(), contractprovider.ChatRequest{
			UpstreamModel: model,
			Body:          []byte(probeBody),
		})
		if !contractprovider.IsKind(probeErr, contractprovider.KindTimeout) {
			t.Fatalf("provider timeout kind = %s, want %s", redact(fmt.Sprint(probeErr)), contractprovider.KindTimeout)
		}
		assertNoSecret(t, probeErr.Error())

		handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)
		if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1,$2,$3)`,
			alias, providerName, model); err != nil {
			t.Fatal(err)
		}
		beforeFailure := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure"))

		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":%q}]}`, alias, sensitiveMarker)
		recorder := doMultiProviderChatRequest(t, handler, rawKey, body)
		if recorder.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body=%q", recorder.Code, redact(recorder.Body.String()))
		}
		assertNoSecret(t, recorder.Body.String())
		assertStreamingRegressionFacts(t, pool, alias, "error", 502, []string{"upstream_error"}, "unknown")
		if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure")) - beforeFailure; got != 1 {
			t.Fatalf("provider failure metric delta = %v, want 1", got)
		}
	})

	t.Run("upstream_4xx_is_sanitized_and_health_neutral", func(t *testing.T) {
		providerName := "tokenhub-real-4xx"
		alias := "real-4xx"
		t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[{"name":%q,"baseURL":%q,"apiKey":%q}]`,
			providerName, baseURL, apiKey+"_deliberately_invalid"))
		t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "30s")
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(redact(err.Error()))
		}
		handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)
		if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1,$2,$3)`,
			alias, providerName, model); err != nil {
			t.Fatal(err)
		}
		beforeFailure := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure"))

		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":%q}]}`, alias, sensitiveMarker)
		// Three consecutive 4xx responses exceed the degraded threshold (3 health
		// failures); health must still stay healthy because 4xx is neutral.
		for i := 0; i < 3; i++ {
			recorder := doMultiProviderChatRequest(t, handler, rawKey, body)
			if recorder.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502; body=%q", recorder.Code, redact(recorder.Body.String()))
			}
			if !strings.Contains(recorder.Body.String(), `"upstream error: upstream status 4`) {
				t.Fatalf("body = %q, want sanitized upstream 4xx status", redact(recorder.Body.String()))
			}
			if strings.Contains(recorder.Body.String(), "provider error:") {
				t.Fatalf("body = %q leaked internal provider metadata", redact(recorder.Body.String()))
			}
			assertNoSecret(t, recorder.Body.String())
		}
		// 4xx still counts as failed upstream request metrics, but is neutral
		// for passive health (no degraded transition).
		if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure")) - beforeFailure; got != 3 {
			t.Fatalf("provider failure metric delta = %v, want 3", got)
		}
		if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "healthy")); got != 1 {
			t.Fatalf("provider healthy gauge = %v, want 1 (4xx is health-neutral)", got)
		}
		if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "degraded")); got != 0 {
			t.Fatalf("provider degraded gauge = %v, want 0 (4xx is health-neutral)", got)
		}
		if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "unavailable")); got != 0 {
			t.Fatalf("provider unavailable gauge = %v, want 0 (4xx is health-neutral)", got)
		}
	})
}

// newRealUpstreamCutProxy forwards a streaming request to the real upstream and
// hijacks/closes the client connection immediately after the first SSE data
// line from that upstream. It produces a genuine mid-stream disconnect without
// modifying production code or the upstream service.
func newRealUpstreamCutProxy(t *testing.T, upstreamBaseURL string, cutCount *atomic.Int32) *httptest.Server {
	t.Helper()
	target, err := url.Parse(strings.TrimRight(upstreamBaseURL, "/") + "/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	upstreamClient := &http.Client{Timeout: 30 * time.Second}
	t.Cleanup(upstreamClient.CloseIdleConnections)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Helper()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, "upstream request", http.StatusBadGateway)
			return
		}
		upReq.Header.Set("Content-Type", "application/json")
		upReq.Header.Set("Accept", "text/event-stream")
		if auth := r.Header.Get("Authorization"); auth != "" {
			upReq.Header.Set("Authorization", auth)
		}
		upResp, err := upstreamClient.Do(upReq)
		if err != nil {
			http.Error(w, "upstream dial", http.StatusBadGateway)
			return
		}
		defer upResp.Body.Close()
		if upResp.StatusCode != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upResp.StatusCode)
			_, _ = io.Copy(w, upResp.Body)
			return
		}
		for key, values := range upResp.Header {
			if strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Transfer-Encoding") || strings.EqualFold(key, "Connection") {
				continue
			}
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Errorf("cut proxy does not support Flusher")
			return
		}
		reader := bufio.NewReader(upResp.Body)
		for {
			line, rerr := reader.ReadBytes('\n')
			if len(line) > 0 {
				if _, werr := w.Write(line); werr != nil {
					return
				}
				flusher.Flush()
				trimmed := strings.TrimSpace(string(line))
				if strings.HasPrefix(trimmed, "data:") && !strings.Contains(trimmed, "[DONE]") {
					hijacker, ok := w.(http.Hijacker)
					if !ok {
						t.Errorf("cut proxy does not support Hijacker")
						return
					}
					conn, _, herr := hijacker.Hijack()
					if herr != nil {
						t.Errorf("cut proxy hijack: %v", herr)
						return
					}
					cutCount.Add(1)
					_ = conn.Close()
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}))
}

func TestRealUpstreamMidStreamDisconnectIntegration(t *testing.T) {
	baseURL, apiKey, model := realUpstreamEnv(t)
	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()
	rawKey := seedRuntimeAPIKey(t, pool)

	const sensitiveMarker = "SECRET_REAL_MIDSTREAM_PROMPT"
	redact := func(text string) string {
		return redactRuntimeSecrets(text, baseURL, apiKey, sensitiveMarker)
	}
	assertNoSecret := func(t *testing.T, text string) {
		t.Helper()
		for _, secret := range []string{baseURL, apiKey, sensitiveMarker} {
			if secret != "" && strings.Contains(text, secret) {
				t.Fatalf("output leaked sensitive data: %s", redact(text))
			}
		}
	}

	var cutCount atomic.Int32
	proxy := newRealUpstreamCutProxy(t, baseURL, &cutCount)
	t.Cleanup(proxy.Close)

	providerName := "tokenhub-real-midstream-cut"
	alias := "real-midstream-cut"
	// The proxy injects the real Authorization header from the gateway provider,
	// so the gateway only needs to point at the local cutting proxy.
	t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[{"name":%q,"baseURL":%q,"apiKey":%q}]`, providerName, proxy.URL, apiKey))
	t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "30s")
	t.Setenv("PROVIDER_STREAM_IDLE_TIMEOUT", "30s")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(redact(err.Error()))
	}
	handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1,$2,$3)`,
		alias, providerName, model); err != nil {
		t.Fatal(err)
	}
	beforeSuccess := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success"))
	beforeFailure := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure"))

	body := fmt.Sprintf(`{"model":%q,"stream":true,"max_tokens":32,"messages":[{"role":"user","content":%q}]}`,
		alias, sensitiveMarker)
	callCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(callCtx)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(recorder, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(50 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("midstream disconnect handler did not exit after cancellation")
		}
		t.Fatal("midstream disconnect did not terminate within 50s")
	}

	if got := cutCount.Load(); got != 1 {
		t.Fatalf("real upstream cut count = %d, want 1 (test did not exercise a mid-stream disconnect)", got)
	}
	responseBody := recorder.Body.String()
	assertNoSecret(t, responseBody)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status/content-type = (%d,%q), want (200,text/event-stream); body=%q",
			recorder.Code, recorder.Header().Get("Content-Type"), redact(responseBody))
	}
	if !strings.Contains(responseBody, "data:") {
		t.Fatalf("expected real upstream SSE data before the cut, got %q", redact(responseBody))
	}
	if strings.Contains(responseBody, "data: [DONE]") {
		t.Fatal("gateway forged [DONE] after an abrupt upstream disconnect")
	}

	var status, errorCode, usageSource string
	var httpStatus, usageCount int
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(http_status, 0), COALESCE(error_code, '') FROM request_logs WHERE model_alias=$1`,
		alias).Scan(&status, &httpStatus, &errorCode); err != nil {
		t.Fatalf("read request_logs(%s): %v", alias, err)
	}
	if status != "error" || httpStatus != http.StatusOK || (errorCode != "upstream_disconnect" && errorCode != "upstream_read_error") {
		t.Fatalf("request_logs(%s) = (%s,%d,%q), want (error,200,upstream_disconnect|upstream_read_error)",
			alias, status, httpStatus, errorCode)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), min(usage_source) FROM usage_events WHERE request_id IN
		(SELECT request_id FROM request_logs WHERE model_alias=$1)`, alias).Scan(&usageCount, &usageSource); err != nil {
		t.Fatalf("read usage_events(%s): %v", alias, err)
	}
	if usageCount != 1 || (usageSource != "actual" && usageSource != "unknown" && usageSource != "invalid") {
		t.Fatalf("usage_events(%s) = (count=%d, usage_source=%q), want (1, actual|unknown|invalid)", alias, usageCount, usageSource)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success")) - beforeSuccess; got != 0 {
		t.Fatalf("provider success metric delta = %v, want 0", got)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure")) - beforeFailure; got != 1 {
		t.Fatalf("provider failure metric delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "healthy")); got != 1 {
		t.Fatalf("provider healthy gauge = %v, want 1 (single interruption below degraded threshold)", got)
	}
	if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "degraded")); got != 0 {
		t.Fatalf("provider degraded gauge = %v, want 0", got)
	}
	if got := testutil.ToFloat64(observability.ProviderHealthState.WithLabelValues(providerName, "unavailable")); got != 0 {
		t.Fatalf("provider unavailable gauge = %v, want 0", got)
	}
	t.Logf("real upstream mid-stream cut: cut_count=%d status=%s http_status=%d error_code=%s usage_source=%s usage_count=%d",
		cutCount.Load(), status, httpStatus, errorCode, usageSource, usageCount)
}

// sseDataLines extracts non-empty "data:" payloads in order from an SSE body.
func sseDataLines(raw string) []string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload != "" {
			lines = append(lines, payload)
		}
	}
	return lines
}

func assertRealSSEFirstChunkAndDone(t *testing.T, redact func(string) string, body string) {
	t.Helper()
	lines := sseDataLines(body)
	if len(lines) < 2 {
		t.Fatalf("sse data lines = %d, want at least one chunk plus [DONE]; body=%q", len(lines), redact(body))
	}
	type chunk struct {
		Object  string `json:"object"`
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	var first chunk
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("first SSE data line is not valid JSON: %s; body=%q", redact(err.Error()), redact(body))
	}
	if first.Object != "chat.completion.chunk" {
		t.Fatalf("first SSE chunk object = %q, want chat.completion.chunk; body=%q", first.Object, redact(body))
	}
	hasDelta := false
	doneCount := 0
	for i, line := range lines {
		if line == "[DONE]" {
			doneCount++
			if i != len(lines)-1 {
				t.Fatalf("SSE [DONE] appeared before the end at index %d/%d; body=%q", i, len(lines), redact(body))
			}
			continue
		}
		var parsed chunk
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			t.Fatalf("SSE data line %d is not valid JSON: %s", i, redact(err.Error()))
		}
		for _, choice := range parsed.Choices {
			if choice.Delta.Content != "" || choice.Delta.ReasoningContent != "" {
				hasDelta = true
			}
		}
	}
	if !hasDelta {
		t.Fatalf("SSE stream had no content/reasoning delta; body=%q", redact(body))
	}
	if doneCount != 1 {
		t.Fatalf("SSE [DONE] count = %d, want 1; body=%q", doneCount, redact(body))
	}
}

func TestRealUpstreamSSEFirstChunkAndDoneIntegration(t *testing.T) {
	baseURL, apiKey, model := realUpstreamEnv(t)
	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()
	rawKey := seedRuntimeAPIKey(t, pool)

	const sensitiveMarker = "SECRET_REAL_SSE_PROMPT"
	redact := func(text string) string {
		return redactRuntimeSecrets(text, baseURL, apiKey, sensitiveMarker)
	}

	// Provider-level check against the real upstream SSE stream.
	probe, err := provider.NewOpenAICompatible("tokenhub-sse-probe", baseURL, apiKey)
	if err != nil {
		t.Fatal(redact(err.Error()))
	}
	callCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	probeBody := fmt.Sprintf(`{"model":%q,"stream":true,"max_tokens":8,"messages":[{"role":"user","content":%q}]}`,
		model, sensitiveMarker)
	stream, err := probe.ChatCompletionsStream(callCtx, contractprovider.ChatRequest{
		UpstreamModel: model,
		Body:          []byte(probeBody),
	})
	if err != nil {
		t.Fatal(redact(err.Error()))
	}
	raw, err := io.ReadAll(stream)
	_ = stream.Close()
	if err != nil {
		t.Fatal(redact(err.Error()))
	}
	for _, secret := range []string{baseURL, apiKey, sensitiveMarker} {
		if secret != "" && strings.Contains(string(raw), secret) {
			t.Fatalf("real SSE stream leaked sensitive data: %s", redact(string(raw)))
		}
	}
	assertRealSSEFirstChunkAndDone(t, redact, string(raw))

	// Full HTTP chain: upstream SSE first chunk, [DONE] marker and final facts.
	providerName := "tokenhub-real-sse"
	alias := "real-sse"
	t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[{"name":%q,"baseURL":%q,"apiKey":%q}]`, providerName, baseURL, apiKey))
	t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "30s")
	t.Setenv("PROVIDER_STREAM_IDLE_TIMEOUT", "30s")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(redact(err.Error()))
	}
	handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1,$2,$3)`,
		alias, providerName, model); err != nil {
		t.Fatal(err)
	}
	beforeSuccess := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success"))
	beforeFailure := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure"))

	body := fmt.Sprintf(`{"model":%q,"stream":true,"max_tokens":8,"messages":[{"role":"user","content":%q}]}`,
		alias, sensitiveMarker)
	recorder := doMultiProviderChatRequest(t, handler, rawKey, body)
	responseBody := recorder.Body.String()
	for _, secret := range []string{baseURL, apiKey, sensitiveMarker} {
		if secret != "" && strings.Contains(responseBody, secret) {
			t.Fatalf("gateway SSE response leaked sensitive data: %s", redact(responseBody))
		}
	}
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status/content-type = (%d,%q), want (200,text/event-stream); body=%q",
			recorder.Code, recorder.Header().Get("Content-Type"), redact(responseBody))
	}
	assertRealSSEFirstChunkAndDone(t, redact, responseBody)

	var status, errorCode, usageSource string
	var httpStatus, usageCount int
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(http_status, 0), COALESCE(error_code, '') FROM request_logs WHERE model_alias=$1`,
		alias).Scan(&status, &httpStatus, &errorCode); err != nil {
		t.Fatalf("read request_logs(%s): %v", alias, err)
	}
	if status != "success" || httpStatus != http.StatusOK || errorCode != "" {
		t.Fatalf("request_logs(%s) = (%s,%d,%q), want (success,200,'')", alias, status, httpStatus, errorCode)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), min(usage_source) FROM usage_events WHERE request_id IN
		(SELECT request_id FROM request_logs WHERE model_alias=$1)`, alias).Scan(&usageCount, &usageSource); err != nil {
		t.Fatalf("read usage_events(%s): %v", alias, err)
	}
	if usageCount != 1 || (usageSource != "actual" && usageSource != "unknown" && usageSource != "invalid") {
		t.Fatalf("usage_events(%s) = (count=%d, usage_source=%q), want (1, actual|unknown|invalid)", alias, usageCount, usageSource)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "success")) - beforeSuccess; got != 1 {
		t.Fatalf("provider success metric delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues(providerName, "failure")) - beforeFailure; got != 0 {
		t.Fatalf("provider failure metric delta = %v, want 0", got)
	}
	t.Logf("real upstream SSE: data_lines=%d first_chunk=json_delta last=data:[DONE] status=%s usage_source=%s",
		len(sseDataLines(responseBody)), status, usageSource)
}
