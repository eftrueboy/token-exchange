package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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
