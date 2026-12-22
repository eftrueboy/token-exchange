package facts

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Fixed, valid UUIDs shared by unit and PostgreSQL tests. Each PostgreSQL test
// runs in its own temporary schema, so stability does not cause cross-test leakage.
const (
	testRequestID  = "5a4b0e1c-3d2f-4a6b-8c5d-1e2f3a4b5c6d"
	testAttemptID  = "7c8d9e0f-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	testRequestID2 = "1b2c3d4e-5f60-4718-9a2b-3c4d5e6f7a80"
	testAttemptID2 = "2c3d4e5f-6a71-4829-8b3c-4d5e6f7a8091"
	testRequestID3 = "3d4e5f60-7a82-493a-9c4d-5e6f7a8091a2"
	testAttemptID3 = "4e5f6a71-8b93-4a4b-8d5e-6f7a8091a2b3"
	testRequestID4 = "5f6a7b82-9ca4-4b5c-9e6f-7a8091a2b3c4"
	testAttemptID4 = "6a7b8c93-adb5-4c6d-8f70-8091a2b3c4d5"

	actualInvariantError  = "actual usage requires a valid prompt_tokens or completion_tokens and no illegal token"
	unknownInvariantError = "unknown usage must not contain"
)

// capturingTransactor records the context the service passes to the database
// layer. In unit tests it stops the transaction before touching a real database.
type capturingTransactor struct {
	calls            int
	ctx              context.Context
	err              error
	cancelParent     context.CancelFunc
	capturedErr      error
	capturedDeadline time.Time
	hasDeadline      bool
}

func (c *capturingTransactor) Begin(ctx context.Context) (pgx.Tx, error) {
	c.calls++
	c.ctx = ctx
	if c.cancelParent != nil {
		c.cancelParent()
	}
	c.capturedErr = ctx.Err()
	c.capturedDeadline, c.hasDeadline = ctx.Deadline()
	return nil, c.err
}

func TestFinalizeNonStreamValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Request, *Result)
		want   string
	}{
		{
			name:   "invalid status",
			mutate: func(_ *Request, result *Result) { result.Status = "pending" },
			want:   "invalid non-stream status",
		},
		{
			name:   "missing upstream model",
			mutate: func(req *Request, _ *Result) { req.UpstreamModel = "" },
			want:   "upstream model is required",
		},
		{
			name:   "invalid usage json",
			mutate: func(_ *Request, result *Result) { result.Usage.Details = json.RawMessage(`{`) },
			want:   "usage details must be valid JSON",
		},
		{
			name:   "invalid usage source",
			mutate: func(_ *Request, result *Result) { result.Usage.Source = "bogus" },
			want:   "invalid usage source",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &capturingTransactor{err: errors.New("must not be reached")}
			req, result := validRequest(), validResult()
			tt.mutate(&req, &result)

			err := NewService(tr).FinalizeNonStream(context.Background(), req, result)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
			if tr.calls != 0 {
				t.Fatalf("Begin called %d times for invalid input", tr.calls)
			}
		})
	}
}

func TestFinalizeNonStreamDetachesCancellationAndBoundsContext(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := &capturingTransactor{err: errors.New("halt"), cancelParent: cancel}

	err := NewService(tr).FinalizeNonStream(parent, validRequest(), validResult())
	if err == nil || !strings.Contains(err.Error(), "halt") {
		t.Fatalf("err = %v, want wrapped halt", err)
	}
	if parent.Err() == nil {
		t.Fatal("parent context was not cancelled")
	}
	if tr.calls != 1 {
		t.Fatalf("Begin called %d times, want 1", tr.calls)
	}
	if tr.capturedErr != nil {
		t.Fatalf("finalization context inherited caller cancellation: %v", tr.capturedErr)
	}
	if !tr.hasDeadline {
		t.Fatal("finalization context has no deadline")
	}
	remaining := time.Until(tr.capturedDeadline)
	if remaining <= 0 || remaining > FinalizeTimeout {
		t.Fatalf("deadline in %v, want (0, %v]", remaining, FinalizeTimeout)
	}
}

func TestFixtureRequestIDsAreValidUUIDs(t *testing.T) {
	for _, id := range []string{
		testRequestID, testAttemptID, testRequestID2, testAttemptID2,
		testRequestID3, testAttemptID3, testRequestID4, testAttemptID4,
	} {
		if _, err := uuid.Parse(id); err != nil {
			t.Fatalf("fixture UUID %q is not valid: %v", id, err)
		}
	}
}

func TestFinalizeNonStreamInvariants(t *testing.T) {
	tests := []struct {
		name    string
		status  string
		details string
		source  string
		want    string // empty means validation must pass and reach Begin
	}{
		{
			name: "error status with unknown usage", status: "error", details: `{}`, source: "unknown",
		},
		{
			name: "error status with actual usage", status: "error",
			details: `{"prompt_tokens":1}`, source: "actual",
			want: "error status requires unknown usage source",
		},
		{
			name: "error status with invalid usage", status: "error",
			details: `{"raw_payload":"{"}`, source: "invalid",
			want: "error status requires unknown usage source",
		},
		{
			name: "actual with valid tokens", status: "success",
			details: `{"prompt_tokens":12,"completion_tokens":3}`, source: "actual",
		},
		{
			name: "actual with only prompt", status: "success",
			details: `{"prompt_tokens":0}`, source: "actual",
		},
		{
			name: "actual without tokens", status: "success",
			details: `{"total_tokens":10}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "actual with only illegal token", status: "success",
			details: `{"prompt_tokens":-1}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "actual with valid prompt and illegal completion", status: "success",
			details: `{"prompt_tokens":12,"completion_tokens":-1}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "actual with illegal prompt and valid completion", status: "success",
			details: `{"prompt_tokens":"12","completion_tokens":3}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "actual with non-object details", status: "success",
			details: `[]`, source: "actual",
			want: "usage details must be a JSON object",
		},
		{
			name: "unknown empty object", status: "success",
			details: `{}`, source: "unknown",
		},
		{
			name: "unknown with null tokens", status: "success",
			details: `{"prompt_tokens":null,"completion_tokens":null}`, source: "unknown",
		},
		{
			name: "unknown with unrelated fields", status: "success",
			details: `{"total_tokens":10,"model":"hy4"}`, source: "unknown",
		},
		{
			name: "unknown with valid token", status: "success",
			details: `{"prompt_tokens":12}`, source: "unknown",
			want: unknownInvariantError,
		},
		{
			name: "unknown with illegal token", status: "success",
			details: `{"completion_tokens":-1}`, source: "unknown",
			want: unknownInvariantError,
		},
		{
			name: "invalid with raw_payload", status: "success",
			details: `{"raw_payload":"{"}`, source: "invalid",
		},
		{
			name: "invalid with illegal token value", status: "success",
			details: `{"prompt_tokens":-1,"completion_tokens":3}`, source: "invalid",
		},
		{
			name: "invalid with empty object", status: "success",
			details: `{}`, source: "invalid",
			want: "invalid usage must preserve raw_payload or an illegal token value",
		},
		{
			name: "invalid with non-object details", status: "success",
			details: `[]`, source: "invalid",
			want: "usage details must be a JSON object",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &capturingTransactor{err: errors.New("halt")}
			result := Result{
				Status: tt.status, HTTPStatus: 200, LatencyMs: 10,
				Usage: Usage{Details: json.RawMessage(tt.details), Source: tt.source},
			}
			err := NewService(tr).FinalizeNonStream(context.Background(), validRequest(), result)
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), "halt") {
					t.Fatalf("err = %v, want validation to pass and reach Begin", err)
				}
				if tr.calls != 1 {
					t.Fatalf("Begin called %d times, want 1", tr.calls)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
			if tr.calls != 0 {
				t.Fatalf("Begin called %d times for invalid input", tr.calls)
			}
		})
	}
}

func TestFinalizeStreamInvariants(t *testing.T) {
	tests := []struct {
		name    string
		status  string
		details string
		source  string
		want    string // empty means validation must pass and reach Begin
	}{
		{
			name: "cancelled with actual usage", status: "error",
			details: `{"prompt_tokens":12,"completion_tokens":3}`, source: "actual",
		},
		{
			name: "upstream failure with actual usage", status: "error",
			details: `{"prompt_tokens":0}`, source: "actual",
		},
		{
			name: "error with unknown usage", status: "error",
			details: `{}`, source: "unknown",
		},
		{
			name: "error with invalid usage", status: "error",
			details: `{"raw_payload":"{"}`, source: "invalid",
		},
		{
			name: "error with actual illegal token", status: "error",
			details: `{"prompt_tokens":12,"completion_tokens":-1}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "error with forged actual without tokens", status: "error",
			details: `{"total_tokens":10}`, source: "actual",
			want: actualInvariantError,
		},
		{
			name: "error with actual non-object details", status: "error",
			details: `[]`, source: "actual",
			want: "usage details must be a JSON object",
		},
		{
			name: "error with unknown containing token", status: "error",
			details: `{"prompt_tokens":12}`, source: "unknown",
			want: unknownInvariantError,
		},
		{
			name: "error with invalid empty object", status: "error",
			details: `{}`, source: "invalid",
			want: "invalid usage must preserve raw_payload or an illegal token value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &capturingTransactor{err: errors.New("halt")}
			result := Result{
				Status: tt.status, HTTPStatus: 200, LatencyMs: 10,
				Usage: Usage{Details: json.RawMessage(tt.details), Source: tt.source},
			}
			err := NewService(tr).FinalizeStream(context.Background(), validRequest(), result)
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), "halt") {
					t.Fatalf("err = %v, want validation to pass and reach Begin", err)
				}
				if tr.calls != 1 {
					t.Fatalf("Begin called %d times, want 1", tr.calls)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
			if tr.calls != 0 {
				t.Fatalf("Begin called %d times for invalid input", tr.calls)
			}
		})
	}
}

func TestNormalizeUsageSatisfiesInvariants(t *testing.T) {
	raws := []string{
		"", "null", "{}", `{"total_tokens":10}`, `{"prompt_tokens":null}`,
		`{"total_tokens":10,"model":"hy4"}`,
		`{"prompt_tokens":12,"completion_tokens":3}`,
		`{"prompt_tokens":0}`,
		`{"prompt_tokens":-1}`,
		`{"prompt_tokens":"12"}`,
		`{"prompt_tokens":9223372036854775808}`,
		`{"prompt_tokens":`, `[]`, `{} {}`, `null {}`,
	}
	for _, raw := range raws {
		usage := NormalizeUsage(json.RawMessage(raw))
		if err := validateNonStream(validRequest(), Result{Status: "success", Usage: usage}); err != nil {
			t.Fatalf("raw=%s normalized=%s/%s violates invariant: %v", raw, usage.Details, usage.Source, err)
		}
		if err := validateStream(validRequest(), Result{Status: "error", Usage: usage}); err != nil {
			t.Fatalf("raw=%s normalized=%s/%s violates streaming error invariant: %v", raw, usage.Details, usage.Source, err)
		}
		if usage.Source == "unknown" {
			if err := validateNonStream(validRequest(), Result{Status: "error", Usage: usage}); err != nil {
				t.Fatalf("raw=%s normalized=%s/%s violates non-stream error invariant: %v", raw, usage.Details, usage.Source, err)
			}
		}
	}
}

func validRequest() Request {
	return Request{
		RequestID:     testRequestID,
		AttemptID:     testAttemptID,
		TenantID:      "tenant",
		UserID:        "user",
		APIKeyID:      "key",
		ModelAlias:    "chat-default",
		Provider:      "tokenhub",
		UpstreamModel: "test-model",
	}
}

func validResult() Result {
	return Result{
		Status:     "success",
		HTTPStatus: 200,
		LatencyMs:  10,
		Usage:      NormalizeUsage(json.RawMessage(`{"prompt_tokens":12,"completion_tokens":3}`)),
	}
}

func validRequest2() Request {
	req := validRequest()
	req.RequestID = testRequestID2
	req.AttemptID = testAttemptID2
	return req
}

func validRequest3() Request {
	req := validRequest()
	req.RequestID = testRequestID3
	req.AttemptID = testAttemptID3
	return req
}

func validRequest4() Request {
	req := validRequest()
	req.RequestID = testRequestID4
	req.AttemptID = testAttemptID4
	return req
}

// cancelResult models a client cancellation fixed by the caller with valid
// actual Usage already received before cancellation.
func cancelResult() Result {
	return Result{
		Status:     "error",
		HTTPStatus: 200,
		LatencyMs:  55,
		ErrorCode:  "client_cancelled",
		Usage:      validResult().Usage,
	}
}

// cancelUnknownResult models a cancellation with no confirmed token usage.
func cancelUnknownResult() Result {
	result := cancelResult()
	result.Usage = NormalizeUsage(nil)
	return result
}
