package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	contractinference "token-exchange/gateway/internal/contracts/inference"
)

func TestStreamSuccessForwardsVerbatim(t *testing.T) {
	const sse = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	rec := newStreamRecorder()
	schemaOK := false
	svc := &contractinference.MockService{
		StreamFunc: func(_ context.Context, req contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
			schemaOK = req.Stream
			sink.Start()
			if _, err := sink.Write([]byte(sse)); err != nil {
				t.Fatalf("sink.Write: %v", err)
			}
			sink.Flush()
			return contractinference.StreamOutcome{Started: true}, nil
		},
	}

	newNonStreamHandler(svc).ServeHTTP(rec, newNonStreamRequest(`{"model":"chat-default","messages":[],"stream":true}`))

	if !schemaOK {
		t.Fatal("Request.Stream was false, want true")
	}
	if rec.statusCalls != 1 || rec.status != http.StatusOK {
		t.Fatalf("WriteHeader calls=%d status=%d, want 1/200", rec.statusCalls, rec.status)
	}
	if got := rec.header.Get("Content-Type"); got != "text/event-stream" ||
		rec.header.Get("Cache-Control") != "no-cache" || rec.header.Get("Connection") != "keep-alive" {
		t.Fatalf("unexpected SSE headers: %v", rec.header)
	}
	if rec.body.String() != sse {
		t.Fatalf("SSE was not forwarded verbatim: got=%q want=%q", rec.body.String(), sse)
	}
	if rec.flushes < 2 {
		t.Fatalf("Flush calls=%d, want at least 2 (Start + chunk)", rec.flushes)
	}
}

func TestStreamUnsupportedFlusher(t *testing.T) {
	svc := &contractinference.MockService{
		StreamFunc: func(context.Context, contractinference.Request, contractinference.StreamSink) (contractinference.StreamOutcome, error) {
			t.Fatal("Stream must not be called when ResponseWriter is not a Flusher")
			return contractinference.StreamOutcome{}, nil
		},
	}
	// Wrapping the interface hides Flush from the concrete method set.
	writer := struct{ http.ResponseWriter }{ResponseWriter: httptest.NewRecorder()}

	newNonStreamHandler(svc).ServeHTTP(writer, newNonStreamRequest(`{"model":"chat-default","stream":true}`))

	recorder := writer.ResponseWriter.(*httptest.ResponseRecorder)
	assertErrorResponse(t, recorder, http.StatusInternalServerError, "streaming unsupported", "gateway_error")
}

func TestStreamPreFirstChunkErrorMapping(t *testing.T) {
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
			err:         &contractinference.Error{Code: contractinference.CodeUpstream, Cause: errors.New("connection refused")},
			wantStatus:  http.StatusBadGateway,
			wantMessage: "upstream error: connection refused",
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
			name:        "client cancelled writes nothing",
			err:         &contractinference.Error{Code: contractinference.CodeClientCancelled, Cause: context.Canceled},
			wantStatus:  0,
			wantMessage: "",
			wantBody:    false,
		},
		{
			name:        "unclassified error",
			err:         errors.New("provider resolver is not configured"),
			wantStatus:  http.StatusBadGateway,
			wantMessage: "provider resolver is not configured",
			wantBody:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &contractinference.MockService{
				StreamFunc: func(context.Context, contractinference.Request, contractinference.StreamSink) (contractinference.StreamOutcome, error) {
					return contractinference.StreamOutcome{Started: false}, tc.err
				},
			}
			rec := newStreamRecorder()
			newNonStreamHandler(svc).ServeHTTP(rec, newNonStreamRequest(`{"model":"chat-default","messages":[],"stream":true}`))

			if !tc.wantBody {
				if rec.statusCalls != 0 || rec.body.Len() != 0 || rec.header.Get("Content-Type") != "" {
					t.Fatalf("response written after cancellation: statusCalls=%d headers=%v body=%q",
						rec.statusCalls, rec.header, rec.body.String())
				}
				return
			}
			assertErrorResponse(t, &httptest.ResponseRecorder{
				Code: rec.status, HeaderMap: rec.header, Body: &rec.body,
			}, tc.wantStatus, tc.wantMessage, "gateway_error")
			if rec.statusCalls != 1 {
				t.Fatalf("WriteHeader calls = %d, want 1", rec.statusCalls)
			}
		})
	}
}

func TestStreamAfterStartNeverWritesHTTPErrorStatus(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"client cancelled", &contractinference.Error{Code: contractinference.CodeClientCancelled, Cause: context.Canceled}},
		{"upstream terminal failure", &contractinference.Error{Code: contractinference.CodeUpstream, Cause: errors.New("connection reset")}},
		{"fact persistence", &contractinference.Error{Code: contractinference.CodeFactPersistence, Cause: errors.New("db unavailable")}},
		{"unclassified", errors.New("unexpected stream failure")},
	}
	const firstLine = "data: {\"choices\":[]}\n\n"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &contractinference.MockService{
				StreamFunc: func(_ context.Context, _ contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
					sink.Start()
					_, err := sink.Write([]byte(firstLine))
					if err != nil {
						t.Fatalf("sink.Write: %v", err)
					}
					sink.Flush()
					return contractinference.StreamOutcome{Started: true}, tc.err
				},
			}
			rec := newStreamRecorder()
			newNonStreamHandler(svc).ServeHTTP(rec, newNonStreamRequest(`{"model":"chat-default","messages":[],"stream":true}`))

			if rec.statusCalls != 1 || rec.status != http.StatusOK {
				t.Fatalf("WriteHeader calls=%d status=%d, want 1/200 (no HTTP error after Start)",
					rec.statusCalls, rec.status)
			}
			if rec.body.String() != firstLine {
				t.Fatalf("body = %q, want verbatim %q (no error body or fabricated [DONE])",
					rec.body.String(), firstLine)
			}
			if rec.header.Get("Content-Type") != "text/event-stream" {
				t.Fatalf("Content-Type changed after Start: %v", rec.header)
			}
		})
	}
}

func TestStreamStartedSinkWithoutOutcomeStillNoErrorStatus(t *testing.T) {
	// Defensive guard: even if a service forgets to set Started, a started
	// sink means 200 was committed and no HTTP error status may be written.
	svc := &contractinference.MockService{
		StreamFunc: func(_ context.Context, _ contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
			sink.Start()
			return contractinference.StreamOutcome{Started: false},
				&contractinference.Error{Code: contractinference.CodeFactPersistence, Cause: errors.New("db unavailable")}
		},
	}
	rec := newStreamRecorder()
	newNonStreamHandler(svc).ServeHTTP(rec, newNonStreamRequest(`{"model":"chat-default","messages":[],"stream":true}`))

	if rec.statusCalls != 1 || rec.status != http.StatusOK || rec.body.Len() != 0 {
		t.Fatalf("statusCalls=%d status=%d body=%q, want one 200 and empty body",
			rec.statusCalls, rec.status, rec.body.String())
	}
}

func TestStreamWriteFailurePropagatesThroughSink(t *testing.T) {
	wantErr := errors.New("downstream write failed")
	svc := &contractinference.MockService{
		StreamFunc: func(_ context.Context, _ contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
			sink.Start()
			_, err := sink.Write([]byte("data: {}\n\n"))
			return contractinference.StreamOutcome{Started: true},
				&contractinference.Error{Code: contractinference.CodeUpstream, Cause: err}
		},
	}
	rec := newStreamRecorder()
	rec.writeErr = wantErr
	newNonStreamHandler(svc).ServeHTTP(rec, newNonStreamRequest(`{"model":"chat-default","messages":[],"stream":true}`))

	if rec.statusCalls != 1 || rec.status != http.StatusOK {
		t.Fatalf("WriteHeader calls=%d status=%d, want 1/200", rec.statusCalls, rec.status)
	}
	if rec.body.Len() != 0 {
		t.Fatalf("body = %q, want empty after downstream write failure", rec.body.String())
	}
}
