package facts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
)

// Compile-time checks that the real provider and its exported aliases are
// identical to the shared contract.
var (
	_ contractfacts.Service                  = (*service)(nil)
	_ func(Transactor) contractfacts.Service = NewService
	_ Service                                = (*contractfacts.MockService)(nil)
	_ contractfacts.Request                  = Request{}
	_ contractfacts.Result                   = Result{}
	_ contractfacts.Usage                    = Usage{}
)

func TestErrFactConflictIsContractSentinel(t *testing.T) {
	if ErrFactConflict != contractfacts.ErrFactConflict {
		t.Fatal("module ErrFactConflict must be the contract sentinel")
	}
	if !errors.Is(ErrFactConflict, contractfacts.ErrFactConflict) {
		t.Fatal("errors.Is failed on module sentinel vs contract sentinel")
	}
	wrapped := fmt.Errorf("finalize facts: %w", ErrFactConflict)
	if !errors.Is(wrapped, contractfacts.ErrFactConflict) {
		t.Fatal("wrapped module conflict error must be detectable with contractfacts.ErrFactConflict")
	}
}

func TestProviderImplementsContractService(t *testing.T) {
	tr := &capturingTransactor{err: errors.New("halt")}
	var svc contractfacts.Service = NewService(tr)

	err := svc.FinalizeNonStream(context.Background(), validRequest(), validResult())
	if err == nil || !strings.Contains(err.Error(), "halt") {
		t.Fatalf("err = %v, want validation to pass and reach Begin", err)
	}
	if tr.calls != 1 {
		t.Fatalf("Begin called %d times, want 1", tr.calls)
	}
}

func TestProviderFinalizeStreamThroughContract(t *testing.T) {
	tr := &capturingTransactor{err: errors.New("halt")}
	var svc contractfacts.Service = NewService(tr)

	err := svc.FinalizeStream(context.Background(), validRequest(), validResult())
	if err == nil || !strings.Contains(err.Error(), "halt") {
		t.Fatalf("err = %v, want validation to pass and reach Begin", err)
	}
	if tr.calls != 1 {
		t.Fatalf("Begin called %d times, want 1", tr.calls)
	}
}

func TestProviderFinalizeStreamDetachesCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	tr := &capturingTransactor{err: errors.New("halt")}
	var svc contractfacts.Service = NewService(tr)

	err := svc.FinalizeStream(parent, validRequest2(), cancelResult())
	if err == nil || !strings.Contains(err.Error(), "halt") {
		t.Fatalf("err = %v, want cancellation fact to pass validation and reach Begin", err)
	}
	if tr.capturedErr != nil {
		t.Fatalf("finalization context inherited caller cancellation: %v", tr.capturedErr)
	}
	if !tr.hasDeadline {
		t.Fatal("finalization context has no deadline")
	}
}

func TestProviderNormalizeUsageThroughContract(t *testing.T) {
	var svc contractfacts.Service = NewService(&capturingTransactor{})
	tests := []struct {
		name       string
		raw        string
		source     string
		prompt     *int64
		completion *int64
	}{
		{name: "missing", raw: "", source: "unknown"},
		{name: "actual", raw: `{"prompt_tokens":12,"completion_tokens":3}`, source: "actual",
			prompt: int64Ptr(12), completion: int64Ptr(3)},
		{name: "illegal token", raw: `{"prompt_tokens":-1}`, source: "invalid"},
		{name: "malformed", raw: `{"prompt_tokens":`, source: "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.NormalizeUsage(json.RawMessage(tt.raw))
			want := NormalizeUsage(json.RawMessage(tt.raw))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("service NormalizeUsage = %+v, want package NormalizeUsage %+v", got, want)
			}
			if got.Source != tt.source {
				t.Fatalf("source = %q, want %q", got.Source, tt.source)
			}
			assertToken(t, "prompt", got.PromptTokens, tt.prompt)
			assertToken(t, "completion", got.CompletionTokens, tt.completion)
		})
	}
}

func TestProviderConflictMatchesContractPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	impl, _ := newTestService(t)
	var svc contractfacts.Service = impl
	req, result := validRequest(), validResult()
	if err := svc.FinalizeNonStream(context.Background(), req, result); err != nil {
		t.Fatal(err)
	}
	conflict := result
	conflict.Usage = NormalizeUsage(json.RawMessage(`{"prompt_tokens":99}`))
	err := svc.FinalizeNonStream(context.Background(), req, conflict)
	if !errors.Is(err, contractfacts.ErrFactConflict) {
		t.Fatalf("conflict error = %v, want contractfacts.ErrFactConflict", err)
	}
}

func TestProviderStreamContractPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	impl, _ := newTestService(t)
	var svc contractfacts.Service = impl
	ctx := context.Background()

	// Success and repeat idempotency through the contract interface.
	req, result := validRequest(), validResult()
	if err := svc.FinalizeStream(ctx, req, result); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeStream(ctx, req, result); err != nil {
		t.Fatalf("repeat streaming finalization: %v", err)
	}

	conflict := result
	conflict.Usage = svc.NormalizeUsage(json.RawMessage(`{"prompt_tokens":99}`))
	if err := svc.FinalizeStream(ctx, req, conflict); !errors.Is(err, contractfacts.ErrFactConflict) {
		t.Fatalf("conflict error = %v, want contractfacts.ErrFactConflict", err)
	}

	// Cancellation fact with caller-fixed error + client_cancelled and valid actual usage.
	cancelReq, cancel := validRequest2(), cancelResult()
	cancel.Usage = svc.NormalizeUsage(json.RawMessage(`{"prompt_tokens":12,"completion_tokens":3}`))
	if err := svc.FinalizeStream(ctx, cancelReq, cancel); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeStream(ctx, cancelReq, cancel); err != nil {
		t.Fatalf("repeat cancellation finalization: %v", err)
	}
	conflictCancel := cancel
	conflictCancel.ErrorCode = "other_error"
	if err := svc.FinalizeStream(ctx, cancelReq, conflictCancel); !errors.Is(err, contractfacts.ErrFactConflict) {
		t.Fatalf("cancel conflict error = %v, want contractfacts.ErrFactConflict", err)
	}

	// Upstream failure after receiving valid usage also keeps actual.
	failedReq, failed := validRequest3(), cancelResult()
	failed.ErrorCode = "upstream_error"
	failed.Usage = svc.NormalizeUsage(json.RawMessage(`{"prompt_tokens":7}`))
	if err := svc.FinalizeStream(ctx, failedReq, failed); err != nil {
		t.Fatal(err)
	}
}
