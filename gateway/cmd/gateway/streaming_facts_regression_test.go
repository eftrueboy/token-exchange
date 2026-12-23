package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"token-exchange/gateway/internal/config"
	contractfacts "token-exchange/gateway/internal/contracts/facts"
	"token-exchange/gateway/internal/httpapi"
	"token-exchange/gateway/internal/modules/auth"
	"token-exchange/gateway/internal/modules/facts"
	inferencemodule "token-exchange/gateway/internal/modules/inference"
	"token-exchange/gateway/internal/modules/routing"
	"token-exchange/gateway/internal/observability"
	"token-exchange/gateway/internal/store"
)

const (
	streamUsageChunk = "data: {\"id\":\"chatcmpl-sr\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n"
)

// failingFinalizeFacts wraps the real facts service to inject a finalization
// failure without altering the database or the production implementation.
type failingFinalizeFacts struct {
	contractfacts.Service
	calls atomic.Int32
}

func (f *failingFinalizeFacts) FinalizeStream(ctx context.Context, req contractfacts.Request, result contractfacts.Result) error {
	f.calls.Add(1)
	return errors.New("injected finalization failure")
}

// cancelAfterFirstWriteWriter cancels the request context once the first
// response bytes are written, simulating a client disconnect after SSE starts.
type cancelAfterFirstWriteWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *cancelAfterFirstWriteWriter) Write(body []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(body)
	w.cancel()
	return n, err
}

func (w *cancelAfterFirstWriteWriter) Flush() {
	w.ResponseRecorder.Flush()
}

func newStreamingRegressionUpstream(t *testing.T, cancelCh chan<- struct{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch req.Model {
		case "case-ok", "case-finalize-fail-after":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamUsageChunk))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case "case-500", "case-finalize-fail-before":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"secret upstream detail"}}`))
		case "case-disconnect":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamUsageChunk))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("stream disconnect stub does not support Hijacker")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack disconnect stub: %v", err)
				return
			}
			_ = conn.Close()
		case "case-cancel-before":
			cancelCh <- struct{}{}
			<-r.Context().Done()
		case "case-cancel-after":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(streamUsageChunk))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
		default:
			http.Error(w, "unknown case", http.StatusBadRequest)
		}
	}))
}

func newStreamingRegressionHandler(t *testing.T, ctx context.Context, dsn, upstreamURL string, failFinalize bool) (http.Handler, *failingFinalizeFacts) {
	t.Helper()
	st, err := store.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	registry, err := newProviderRegistry([]config.ProviderConfig{
		{Name: "provider-a", BaseURL: upstreamURL, APIKey: "stream-regression-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var factSvc contractfacts.Service = facts.NewService(st)
	var failing *failingFinalizeFacts
	if failFinalize {
		failing = &failingFinalizeFacts{Service: factSvc}
		factSvc = failing
	}
	inferenceSvc := inferencemodule.NewService(
		routing.NewService(routing.NewPostgresRepository(st.DB())),
		registry,
		factSvc,
		observability.NewObserver(),
	)
	handler := httpapi.New(httpapi.Deps{
		Cfg:              config.Config{AdminToken: "test-admin-token"},
		Store:            st,
		AuthService:      auth.NewService(auth.NewPostgresRepository(st.DB())),
		InferenceService: inferenceSvc,
	})
	return handler, failing
}

func assertStreamingRegressionFacts(t *testing.T, pool *pgxpool.Pool, alias, wantStatus string,
	wantHTTPStatus int, wantErrorCodes []string, wantUsageSource string) {
	t.Helper()
	ctx := context.Background()
	var status, errorCode, usageSource string
	var httpStatus int
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(http_status, 0), COALESCE(error_code, '') FROM request_logs WHERE model_alias=$1`, alias).
		Scan(&status, &httpStatus, &errorCode); err != nil {
		t.Fatalf("read request_logs(%s): %v", alias, err)
	}
	matchedCode := len(wantErrorCodes) == 0 && errorCode == ""
	for _, code := range wantErrorCodes {
		if errorCode == code {
			matchedCode = true
			break
		}
	}
	if status != wantStatus || httpStatus != wantHTTPStatus || !matchedCode {
		t.Fatalf("request_logs(%s) = (%s,%d,%q), want (%s,%d,%v)", alias, status, httpStatus, errorCode, wantStatus, wantHTTPStatus, wantErrorCodes)
	}
	if err := pool.QueryRow(ctx, `SELECT usage_source FROM usage_events WHERE request_id IN
		(SELECT request_id FROM request_logs WHERE model_alias=$1)`, alias).Scan(&usageSource); err != nil {
		t.Fatalf("read usage_events(%s): %v", alias, err)
	}
	if usageSource != wantUsageSource {
		t.Fatalf("usage_events(%s).usage_source = %q, want %q", alias, usageSource, wantUsageSource)
	}
}

func TestStreamingFactsHTTPRegressionPostgres(t *testing.T) {
	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()
	cancelCh := make(chan struct{}, 1)
	upstream := newStreamingRegressionUpstream(t, cancelCh)
	defer upstream.Close()

	rawKey := seedRuntimeAPIKey(t, pool)
	handler, failing := newStreamingRegressionHandler(t, ctx, dsn, upstream.URL, false)
	handlerFinalizeFail, failingFinalize := newStreamingRegressionHandler(t, ctx, dsn, upstream.URL, true)

	cases := []struct {
		name           string
		caseModel      string
		handler        http.Handler
		wantStatus     int
		wantBody       string
		wantNoBody     string
		wantFactStatus string
		wantHTTPStatus int
		wantErrorCodes []string
		wantUsage      string
		cancelBefore   bool
		cancelAfter    bool
		skipFacts      bool
	}{
		{
			name: "sse_success", caseModel: "case-ok", handler: handler,
			wantStatus: http.StatusOK, wantBody: streamUsageChunk + "data: [DONE]\n\n",
			wantFactStatus: "success", wantHTTPStatus: 200, wantErrorCodes: nil, wantUsage: "actual",
		},
		{
			name: "pre_first_chunk_upstream_error", caseModel: "case-500", handler: handler,
			wantStatus: http.StatusBadGateway, wantNoBody: "secret upstream detail",
			wantFactStatus: "error", wantHTTPStatus: 502, wantErrorCodes: []string{"upstream_transport_error"}, wantUsage: "unknown",
		},
		{
			name: "upstream_disconnect_after_headers", caseModel: "case-disconnect", handler: handler,
			wantStatus: http.StatusOK, wantBody: streamUsageChunk, wantNoBody: "[DONE]",
			wantFactStatus: "error", wantHTTPStatus: 200, wantErrorCodes: []string{"upstream_disconnect", "upstream_read_error"}, wantUsage: "actual",
		},
		{
			name: "client_cancel_before_first_chunk", caseModel: "case-cancel-before", handler: handler,
			wantFactStatus: "error", wantHTTPStatus: 0, wantErrorCodes: []string{"client_cancelled"}, wantUsage: "unknown",
			cancelBefore: true,
		},
		{
			name: "client_cancel_after_usage", caseModel: "case-cancel-after", handler: handler,
			wantStatus: http.StatusOK, wantBody: "data: {\"id\":\"chatcmpl-sr\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n", wantNoBody: "[DONE]",
			wantFactStatus: "error", wantHTTPStatus: 200, wantErrorCodes: []string{"client_cancelled"}, wantUsage: "actual",
			cancelAfter: true,
		},
		{
			name: "finalization_failure_before_headers", caseModel: "case-finalize-fail-before", handler: handlerFinalizeFail, skipFacts: true,
			wantStatus: http.StatusInternalServerError, wantNoBody: "secret upstream detail",
		},
		{
			name: "finalization_failure_after_headers", caseModel: "case-finalize-fail-after", handler: handlerFinalizeFail, skipFacts: true,
			wantStatus: http.StatusOK, wantBody: streamUsageChunk + "data: [DONE]\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alias := "sr_" + tc.name
			if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES ($1, 'provider-a', $2)`,
				alias, tc.caseModel); err != nil {
				t.Fatal(err)
			}
			beforeFailures := testutil.ToFloat64(observability.FactPersistenceFailures.WithLabelValues(alias, "provider-a", "stream"))

			body := fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"ping"}]}`, alias)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+rawKey)
			var recorder *httptest.ResponseRecorder
			switch {
			case tc.cancelBefore:
				callCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req = req.WithContext(callCtx)
				go func() {
					select {
					case <-cancelCh:
					case <-callCtx.Done():
					}
					cancel()
				}()
				recorder = httptest.NewRecorder()
				tc.handler.ServeHTTP(recorder, req)
			case tc.cancelAfter:
				callCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req = req.WithContext(callCtx)
				writer := &cancelAfterFirstWriteWriter{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
				tc.handler.ServeHTTP(writer, req)
				recorder = writer.ResponseRecorder
			default:
				recorder = httptest.NewRecorder()
				tc.handler.ServeHTTP(recorder, req)
			}

			// Pre-first-chunk cancellation is not a server response; no 200/SSE
			// headers are committed and recorder.Code stays at its default 200.
			if !tc.cancelBefore && recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%q", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if tc.cancelBefore && recorder.Body.Len() != 0 {
				t.Fatalf("pre-first-chunk cancellation wrote body %q", recorder.Body.String())
			}
			if tc.wantBody != "" && recorder.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want verbatim %q", recorder.Body.String(), tc.wantBody)
			}
			if tc.wantNoBody != "" && strings.Contains(recorder.Body.String(), tc.wantNoBody) {
				t.Fatalf("body = %q must not contain %q", recorder.Body.String(), tc.wantNoBody)
			}
			if !tc.skipFacts {
				assertStreamingRegressionFacts(t, pool, alias, tc.wantFactStatus, tc.wantHTTPStatus, tc.wantErrorCodes, tc.wantUsage)
			}

			var logCount, usageCount int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM request_logs WHERE model_alias=$1`, alias).Scan(&logCount); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM usage_events WHERE request_id IN
				(SELECT request_id FROM request_logs WHERE model_alias=$1)`, alias).Scan(&usageCount); err != nil {
				t.Fatal(err)
			}
			wantRows := 1
			if tc.skipFacts {
				wantRows = 0
			}
			if logCount != wantRows || usageCount != wantRows {
				t.Fatalf("facts rows = (%d request_logs, %d usage_events), want (%d,%d)", logCount, usageCount, wantRows, wantRows)
			}
			if strings.HasPrefix(tc.name, "finalization_failure") {
				if got := testutil.ToFloat64(observability.FactPersistenceFailures.WithLabelValues(alias, "provider-a", "stream")) - beforeFailures; got != 1 {
					t.Fatalf("fact persistence failure metric delta = %v, want 1", got)
				}
			}
		})
	}

	if failing != nil && failing.calls.Load() != 0 {
		t.Fatalf("normal handler FinalizeStream calls = %d, want 0", failing.calls.Load())
	}
	if failingFinalize == nil || failingFinalize.calls.Load() != 2 {
		t.Fatalf("finalization-failure handler FinalizeStream calls = %d, want 2 (no retry)", failingFinalize.calls.Load())
	}
}
