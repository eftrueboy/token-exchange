package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/config"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
)

func int64Ptr(v int64) *int64 { return &v }

type errBodyReader struct{ err error }

func (r errBodyReader) Read([]byte) (int, error) { return 0, r.err }

func newNonStreamRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	ctx := context.WithValue(req.Context(), KeyInfoKey, contractauth.KeyInfo{
		APIKeyID: "key_test", TenantID: "tenant_test", UserID: "user_test",
	})
	return req.WithContext(ctx)
}

func newNonStreamHandler(svc contractinference.Service) http.HandlerFunc {
	return chatCompletions(Deps{InferenceService: svc})
}

func paddedChatBody(t *testing.T, size int, stream bool) string {
	t.Helper()
	base := `{"model":"chat-default"}`
	if stream {
		base = `{"model":"chat-default","stream":true}`
	}
	if size < len(base) {
		t.Fatalf("size %d smaller than base body %d", size, len(base))
	}
	return base + strings.Repeat(" ", size-len(base))
}

func TestWriteOpenAIError(t *testing.T) {
	recorder := httptest.NewRecorder()

	writeOpenAIError(recorder, http.StatusBadGateway, "upstream unavailable")

	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if payload.Error.Message != "upstream unavailable" || payload.Error.Type != "gateway_error" {
		t.Fatalf("unexpected error payload: %#v", payload.Error)
	}
}

func TestChatCompletionsRequestIdentityAndBody(t *testing.T) {
	const body = `{"model":"chat-default","messages":[{"role":"user","content":"hello"}]}`
	const upstreamBody = `{"id":"chatcmpl-1"}`
	var gotReq contractinference.Request
	calls := 0
	svc := &contractinference.MockService{
		CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
			calls++
			gotReq = req
			return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(upstreamBody)}, nil
		},
		StreamFunc: func(context.Context, contractinference.Request, contractinference.StreamSink) (contractinference.StreamOutcome, error) {
			t.Fatal("Stream must not be called for non-stream request")
			return contractinference.StreamOutcome{}, nil
		},
	}
	handler := newNonStreamHandler(svc)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newNonStreamRequest(body))

	if calls != 1 {
		t.Fatalf("Complete called %d times, want 1", calls)
	}
	wantReq := contractinference.Request{
		TenantID: "tenant_test", UserID: "user_test", APIKeyID: "key_test",
		ModelAlias: "chat-default", Body: []byte(body), Stream: false,
	}
	if gotReq.TenantID != wantReq.TenantID || gotReq.UserID != wantReq.UserID ||
		gotReq.APIKeyID != wantReq.APIKeyID || gotReq.ModelAlias != wantReq.ModelAlias ||
		gotReq.Stream != wantReq.Stream || string(gotReq.Body) != string(wantReq.Body) ||
		gotReq.StartedAt.IsZero() {
		t.Fatalf("service request = %#v, want %#v with non-zero StartedAt", gotReq, wantReq)
	}
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json" ||
		recorder.Body.String() != upstreamBody {
		t.Fatalf("response = %d %q %q, want 200 application/json %q",
			recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String(), upstreamBody)
	}
}

func TestChatCompletionsErrorMapping(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		wantStatus  int
		wantMessage string
		wantBody    bool
	}{
		{
			name:        "unknown alias",
			err:         &contractinference.Error{Code: contractinference.CodeUnknownAlias, Cause: errors.New("no rows")},
			wantStatus:  http.StatusNotFound,
			wantMessage: "unknown model alias: chat-default",
			wantBody:    true,
		},
		{
			name:        "upstream unwraps cause",
			err:         &contractinference.Error{Code: contractinference.CodeUpstream, Cause: errors.New("upstream unavailable")},
			wantStatus:  http.StatusBadGateway,
			wantMessage: "upstream error: upstream unavailable",
			wantBody:    true,
		},
		{
			name: "structured provider error echoes only sanitized cause",
			err: &contractinference.Error{Code: contractinference.CodeUpstream, Cause: contractprovider.NewError(
				"internal-provider-name", contractprovider.KindHTTP4xx, 401, 0, errors.New("upstream status 401"))},
			wantStatus:  http.StatusBadGateway,
			wantMessage: "upstream error: upstream status 401",
			wantBody:    true,
		},
		{
			name: "structured provider error without cause hides internal metadata",
			err: &contractinference.Error{Code: contractinference.CodeUpstream, Cause: contractprovider.NewError(
				"internal-provider-name", contractprovider.KindConnection, 0, 0, nil)},
			wantStatus:  http.StatusBadGateway,
			wantMessage: "upstream error: upstream failure",
			wantBody:    true,
		},
		{
			name:        "fact persistence",
			err:         &contractinference.Error{Code: contractinference.CodeFactPersistence, Cause: errors.New("db unavailable")},
			wantStatus:  http.StatusInternalServerError,
			wantMessage: "fact persistence failed",
			wantBody:    true,
		},
		{
			name:        "client cancelled before response",
			err:         &contractinference.Error{Code: contractinference.CodeClientCancelled, Cause: context.Canceled},
			wantStatus:  0,
			wantMessage: "",
			wantBody:    false,
		},
		{
			name:        "unclassified error",
			err:         errors.New("service is not configured"),
			wantStatus:  http.StatusBadGateway,
			wantMessage: "service is not configured",
			wantBody:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &contractinference.MockService{
				CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
					return contractinference.Response{}, tc.err
				},
			}
			recorder := httptest.NewRecorder()
			newNonStreamHandler(svc).ServeHTTP(recorder, newNonStreamRequest(`{"model":"chat-default","messages":[]}`))

			if !tc.wantBody {
				if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
					t.Fatalf("response was written after cancellation: code=%d headers=%v body=%q",
						recorder.Code, recorder.Header(), recorder.Body.String())
				}
				return
			}
			assertErrorResponse(t, recorder, tc.wantStatus, tc.wantMessage, "gateway_error")
		})
	}
}

func TestChatCompletionsRequestValidation(t *testing.T) {
	t.Run("missing key info", func(t *testing.T) {
		svc := &contractinference.MockService{
			CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
				t.Fatal("Complete must not be called without key info")
				return contractinference.Response{}, nil
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"chat-default","messages":[]}`))
		recorder := httptest.NewRecorder()
		newNonStreamHandler(svc).ServeHTTP(recorder, req)
		assertErrorResponse(t, recorder, http.StatusUnauthorized, "unauthorized", "gateway_error")
	})

	t.Run("unreadable body", func(t *testing.T) {
		req := newNonStreamRequest("")
		req.Body = io.NopCloser(errBodyReader{err: errors.New("read failed")})
		recorder := httptest.NewRecorder()
		newNonStreamHandler(&contractinference.MockService{}).ServeHTTP(recorder, req)
		assertErrorResponse(t, recorder, http.StatusBadRequest, "invalid body", "gateway_error")
	})

	t.Run("invalid json", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		newNonStreamHandler(&contractinference.MockService{}).ServeHTTP(
			recorder, newNonStreamRequest(`{"model":`))
		assertErrorResponse(t, recorder, http.StatusBadRequest, "model is required", "gateway_error")
	})

	t.Run("missing model", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		newNonStreamHandler(&contractinference.MockService{}).ServeHTTP(
			recorder, newNonStreamRequest(`{"messages":[]}`))
		assertErrorResponse(t, recorder, http.StatusBadRequest, "model is required", "gateway_error")
	})

	t.Run("nil inference service", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		newNonStreamHandler(nil).ServeHTTP(recorder, newNonStreamRequest(`{"model":"chat-default"}`))
		assertErrorResponse(t, recorder, http.StatusInternalServerError,
			"alias lookup is not configured", "gateway_error")
	})

	t.Run("startedAt is passed to service", func(t *testing.T) {
		before := time.Now()
		var gotStart time.Time
		svc := &contractinference.MockService{
			CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
				gotStart = req.StartedAt
				return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{}`)}, nil
			},
		}
		recorder := httptest.NewRecorder()
		newNonStreamHandler(svc).ServeHTTP(recorder, newNonStreamRequest(`{"model":"chat-default"}`))
		after := time.Now()
		if gotStart.Before(before) || gotStart.After(after) {
			t.Fatalf("StartedAt = %v, want between %v and %v", gotStart, before, after)
		}
	})
}

func TestChatCompletionsBodyLimit(t *testing.T) {
	const limit = int64(config.DefaultMaxRequestBodyBytes)
	cases := []struct {
		name       string
		cfgLimit   int64
		bodySize   int
		stream     bool
		chunked    bool
		wantStatus int
	}{
		{name: "default limit at boundary passes", cfgLimit: 0, bodySize: int(limit), wantStatus: http.StatusOK},
		{name: "default limit exceeded returns 413", cfgLimit: 0, bodySize: int(limit) + 1, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "custom limit at boundary passes", cfgLimit: 64, bodySize: 64, wantStatus: http.StatusOK},
		{name: "custom limit exceeded returns 413", cfgLimit: 64, bodySize: 65, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "custom limit exceeded on stream returns 413", cfgLimit: 64, bodySize: 65, stream: true, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "custom limit exceeded on chunked body returns 413", cfgLimit: 64, bodySize: 65, chunked: true, wantStatus: http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			svc := &contractinference.MockService{
				CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
					calls++
					return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`)}, nil
				},
				StreamFunc: func(context.Context, contractinference.Request, contractinference.StreamSink) (contractinference.StreamOutcome, error) {
					calls++
					return contractinference.StreamOutcome{}, nil
				},
			}
			handler := chatCompletions(Deps{
				Cfg:              config.Config{MaxRequestBodyBytes: tc.cfgLimit},
				InferenceService: svc,
			})
			body := paddedChatBody(t, tc.bodySize, tc.stream)
			req := newNonStreamRequest(body)
			if tc.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)

			if tc.wantStatus == http.StatusOK {
				if calls != 1 || recorder.Code != http.StatusOK {
					t.Fatalf("calls=%d status=%d body=%s, want 1/200", calls, recorder.Code, recorder.Body.String())
				}
				return
			}
			assertErrorResponse(t, recorder, http.StatusRequestEntityTooLarge, "request body too large", "gateway_error")
			if calls != 0 {
				t.Fatalf("inference service called %d times on oversized body, want 0", calls)
			}
		})
	}
}
