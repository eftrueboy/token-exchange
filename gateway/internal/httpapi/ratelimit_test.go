package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/config"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contract "token-exchange/gateway/internal/contracts/adminapi"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractratelimit "token-exchange/gateway/internal/contracts/ratelimit"
	"token-exchange/gateway/internal/observability"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func rateLimitMetric(t *testing.T, result string) float64 {
	t.Helper()
	return testutil.ToFloat64(observability.RateLimitChecksTotal.WithLabelValues(result))
}

func newRateLimitTestHandler(t *testing.T, limiter contractratelimit.Limiter,
	inferenceSvc contractinference.Service) http.Handler {
	t.Helper()
	return New(Deps{
		Cfg: config.Config{
			AdminToken:       "test-admin-token",
			RateLimitTimeout: 100 * time.Millisecond,
		},
		AdminRepository: &contract.MockRepository{},
		AuthService: &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}, nil
			},
		},
		InferenceService: inferenceSvc,
		RateLimiter:      limiter,
	})
}

func newRateLimitChatRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer raw-token")
	return req
}

func TestRateLimitMiddlewareAllowsWithServerSideAPIKeyID(t *testing.T) {
	before := rateLimitMetric(t, "allowed")
	allowCalls, inferenceCalls := 0, 0
	limiter := &contractratelimit.MockLimiter{
		AllowFunc: func(ctx context.Context, subject string) (contractratelimit.Decision, error) {
			allowCalls++
			if subject != "key-1" {
				t.Fatalf("subject = %q, want server-side APIKeyID key-1", subject)
			}
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("Allow context has no deadline")
			}
			if remaining := time.Until(deadline); remaining <= 0 || remaining > 100*time.Millisecond {
				t.Fatalf("Allow context deadline in %v, want bounded by 100ms", remaining)
			}
			return contractratelimit.Decision{Allowed: true}, nil
		},
	}
	inferenceSvc := &contractinference.MockService{
		CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
			inferenceCalls++
			if req.APIKeyID != "key-1" {
				t.Fatalf("inference APIKeyID = %q, want key-1", req.APIKeyID)
			}
			return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`)}, nil
		},
	}
	handler := newRateLimitTestHandler(t, limiter, inferenceSvc)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(`{"model":"chat-default","messages":[]}`))

	if recorder.Code != http.StatusOK || allowCalls != 1 || inferenceCalls != 1 {
		t.Fatalf("status=%d allowCalls=%d inferenceCalls=%d, want 200/1/1; body=%s",
			recorder.Code, allowCalls, inferenceCalls, recorder.Body.String())
	}
	if got := rateLimitMetric(t, "allowed") - before; got != 1 {
		t.Fatalf("allowed metric delta = %v, want 1", got)
	}
}

func TestRateLimitMiddlewareReturns429WithoutInference(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"non-stream", `{"model":"chat-default","messages":[]}`},
		{"stream", `{"model":"chat-default","stream":true,"messages":[]}`},
		{"invalid body before model check", `{"messages":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := rateLimitMetric(t, "limited")
			allowCalls, inferenceCalls := 0, 0
			limiter := &contractratelimit.MockLimiter{
				AllowFunc: func(context.Context, string) (contractratelimit.Decision, error) {
					allowCalls++
					return contractratelimit.Decision{Allowed: false, RetryAfter: 1500 * time.Millisecond}, nil
				},
			}
			inferenceSvc := &contractinference.MockService{
				CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
					inferenceCalls++
					t.Fatal("Complete must not be called on 429")
					return contractinference.Response{}, nil
				},
				StreamFunc: func(context.Context, contractinference.Request, contractinference.StreamSink) (contractinference.StreamOutcome, error) {
					inferenceCalls++
					t.Fatal("Stream must not be called on 429")
					return contractinference.StreamOutcome{}, nil
				},
			}
			handler := newRateLimitTestHandler(t, limiter, inferenceSvc)

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, newRateLimitChatRequest(tc.body))

			assertErrorResponse(t, recorder, http.StatusTooManyRequests,
				"rate limit exceeded", "rate_limit_error")
			if got := recorder.Header().Get("Retry-After"); got != "2" {
				t.Fatalf("Retry-After = %q, want 2", got)
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			if allowCalls != 1 || inferenceCalls != 0 {
				t.Fatalf("allowCalls=%d inferenceCalls=%d, want 1/0", allowCalls, inferenceCalls)
			}
			if got := rateLimitMetric(t, "limited") - before; got != 1 {
				t.Fatalf("limited metric delta = %v, want 1", got)
			}
		})
	}
}

func TestRateLimitMiddlewareFailOpenOnBackendError(t *testing.T) {
	before := rateLimitMetric(t, "error")
	allowCalls, inferenceCalls := 0, 0
	limiter := &contractratelimit.MockLimiter{
		AllowFunc: func(context.Context, string) (contractratelimit.Decision, error) {
			allowCalls++
			return contractratelimit.Decision{}, errors.New("redis timeout")
		},
	}
	inferenceSvc := &contractinference.MockService{
		CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
			inferenceCalls++
			return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`)}, nil
		},
	}
	handler := newRateLimitTestHandler(t, limiter, inferenceSvc)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(`{"model":"chat-default","messages":[]}`))

	if recorder.Code != http.StatusOK || allowCalls != 1 || inferenceCalls != 1 {
		t.Fatalf("status=%d allowCalls=%d inferenceCalls=%d, want 200/1/1; body=%s",
			recorder.Code, allowCalls, inferenceCalls, recorder.Body.String())
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After = %q, want empty on fail-open", got)
	}
	if got := rateLimitMetric(t, "error") - before; got != 1 {
		t.Fatalf("error metric delta = %v, want 1", got)
	}
}

func TestAuthFailureDoesNotConsumeRateLimit(t *testing.T) {
	allowedBefore := rateLimitMetric(t, "allowed")
	limitedBefore := rateLimitMetric(t, "limited")
	errorBefore := rateLimitMetric(t, "error")

	handler := New(Deps{
		AdminRepository: &contract.MockRepository{},
		AuthService: &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
			},
		},
		RateLimiter: &contractratelimit.MockLimiter{
			AllowFunc: func(context.Context, string) (contractratelimit.Decision, error) {
				t.Fatal("Allow must not be called before authentication succeeds")
				return contractratelimit.Decision{}, nil
			},
		},
	})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(`{"model":"chat-default","messages":[]}`))

	assertErrorResponse(t, recorder, http.StatusUnauthorized, "invalid API key", "invalid_request_error")
	if rateLimitMetric(t, "allowed") != allowedBefore ||
		rateLimitMetric(t, "limited") != limitedBefore ||
		rateLimitMetric(t, "error") != errorBefore {
		t.Fatal("rate limit metrics changed on 401")
	}
}

func TestRateLimitMiddlewareWithoutSubjectOrLimiter(t *testing.T) {
	t.Run("missing key info", func(t *testing.T) {
		nextCalls := 0
		handler := rateLimitMiddleware(&contractratelimit.MockLimiter{
			AllowFunc: func(context.Context, string) (contractratelimit.Decision, error) {
				t.Fatal("Allow must not be called without authenticated KeyInfo")
				return contractratelimit.Decision{}, nil
			},
		}, 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls++
			w.WriteHeader(http.StatusUnauthorized)
		}))

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
		if recorder.Code != http.StatusUnauthorized || nextCalls != 1 {
			t.Fatalf("status=%d nextCalls=%d, want 401/1", recorder.Code, nextCalls)
		}
	})

	t.Run("nil limiter", func(t *testing.T) {
		nextCalls := 0
		handler := rateLimitMiddleware(nil, 0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls++
			w.WriteHeader(http.StatusOK)
		}))

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
		if recorder.Code != http.StatusOK || nextCalls != 1 {
			t.Fatalf("status=%d nextCalls=%d, want 200/1", recorder.Code, nextCalls)
		}
	})
}
