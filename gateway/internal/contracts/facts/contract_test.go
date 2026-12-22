package facts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/contracts/facts"
)

var (
	_ facts.Service = (*facts.MockService)(nil)
	_ facts.Service = (*providerStub)(nil)
)

// providerStub stands in for a provider implementation. The real facts module
// lives in a separate worktree and is not present in the contracts worktree.
type providerStub struct {
	finalize       func(context.Context, facts.Request, facts.Result) error
	finalizeStream func(context.Context, facts.Request, facts.Result) error
	normalize      func(json.RawMessage) facts.Usage
}

func (p *providerStub) FinalizeNonStream(ctx context.Context, req facts.Request, result facts.Result) error {
	return p.finalize(ctx, req, result)
}

func (p *providerStub) FinalizeStream(ctx context.Context, req facts.Request, result facts.Result) error {
	return p.finalizeStream(ctx, req, result)
}

func (p *providerStub) NormalizeUsage(raw json.RawMessage) facts.Usage {
	return p.normalize(raw)
}

// caller models a consumer that only knows the public contract.
type caller struct{ svc facts.Service }

func (c caller) finalize(ctx context.Context, req facts.Request, result facts.Result) error {
	return c.svc.FinalizeNonStream(ctx, req, result)
}

func (c caller) finalizeStream(ctx context.Context, req facts.Request, result facts.Result) error {
	return c.svc.FinalizeStream(ctx, req, result)
}

func (c caller) normalizeUsage(raw json.RawMessage) facts.Usage {
	return c.svc.NormalizeUsage(raw)
}

func fixtureRequest() facts.Request {
	return facts.Request{
		RequestID:     "req-1",
		AttemptID:     "att-1",
		TenantID:      "tenant-1",
		UserID:        "user-1",
		APIKeyID:      "key-1",
		ModelAlias:    "alias-1",
		Provider:      "tokenhub",
		UpstreamModel: "upstream-1",
		StartedAt:     time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
	}
}

func fixtureResult() facts.Result {
	prompt := int64(123)
	return facts.Result{
		Status:     "success",
		HTTPStatus: 200,
		LatencyMs:  45,
		Usage: facts.Usage{
			Details:      json.RawMessage(`{"prompt_tokens":123}`),
			Source:       "actual",
			PromptTokens: &prompt,
		},
	}
}

func TestMockServiceForwardsArgsAndResult(t *testing.T) {
	type ctxKey string
	key := ctxKey("trace")
	ctx := context.WithValue(context.Background(), key, "abc")
	req, result := fixtureRequest(), fixtureResult()

	var gotCtx context.Context
	var gotReq facts.Request
	var gotResult facts.Result
	called := 0
	mock := &facts.MockService{
		FinalizeNonStreamFunc: func(c context.Context, r facts.Request, res facts.Result) error {
			called++
			gotCtx, gotReq, gotResult = c, r, res
			return nil
		},
	}

	if err := (caller{svc: mock}).finalize(ctx, req, result); err != nil {
		t.Fatalf("finalize returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("FinalizeNonStream called %d times, want 1", called)
	}
	if gotCtx.Value(key) != "abc" {
		t.Errorf("context was not forwarded")
	}
	if !reflect.DeepEqual(gotReq, req) {
		t.Errorf("request mismatch:\n got %+v\nwant %+v", gotReq, req)
	}
	if !reflect.DeepEqual(gotResult, result) {
		t.Errorf("result mismatch:\n got %+v\nwant %+v", gotResult, result)
	}
}

func TestMockServicePropagatesConflict(t *testing.T) {
	mock := &facts.MockService{
		FinalizeNonStreamFunc: func(context.Context, facts.Request, facts.Result) error {
			return facts.ErrFactConflict
		},
	}
	err := (caller{svc: mock}).finalize(context.Background(), fixtureRequest(), fixtureResult())
	if !errors.Is(err, facts.ErrFactConflict) {
		t.Fatalf("conflict error was not propagated: %v", err)
	}
}

func TestMockServiceUnconfiguredFailsExplicitly(t *testing.T) {
	err := (&facts.MockService{}).FinalizeNonStream(context.Background(), fixtureRequest(), fixtureResult())
	if err == nil || !strings.Contains(err.Error(), "FinalizeNonStream is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestMockFinalizeStreamForwardsArgsAndResult(t *testing.T) {
	type ctxKey string
	key := ctxKey("trace")
	ctx := context.WithValue(context.Background(), key, "stream")
	req := fixtureRequest()
	result := fixtureResult()
	result.Status = "error"
	result.ErrorCode = "client_cancelled"
	result.HTTPStatus = 200
	result.Usage = facts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}

	var gotCtx context.Context
	var gotReq facts.Request
	var gotResult facts.Result
	called := 0
	mock := &facts.MockService{
		FinalizeStreamFunc: func(c context.Context, r facts.Request, res facts.Result) error {
			called++
			gotCtx, gotReq, gotResult = c, r, res
			return nil
		},
	}

	if err := (caller{svc: mock}).finalizeStream(ctx, req, result); err != nil {
		t.Fatalf("finalizeStream returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("FinalizeStream called %d times, want 1", called)
	}
	if gotCtx.Value(key) != "stream" {
		t.Errorf("context was not forwarded")
	}
	if !reflect.DeepEqual(gotReq, req) {
		t.Errorf("request mismatch:\n got %+v\nwant %+v", gotReq, req)
	}
	if !reflect.DeepEqual(gotResult, result) {
		t.Errorf("result mismatch:\n got %+v\nwant %+v", gotResult, result)
	}
}

func TestMockFinalizeStreamPropagatesErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		wantIs error
	}{
		{name: "conflict", err: facts.ErrFactConflict, wantIs: facts.ErrFactConflict},
		{name: "finalization failure", err: errors.New("commit facts: connection lost")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &facts.MockService{
				FinalizeStreamFunc: func(context.Context, facts.Request, facts.Result) error {
					return tc.err
				},
			}
			err := (caller{svc: mock}).finalizeStream(context.Background(), fixtureRequest(), fixtureResult())
			if tc.wantIs != nil {
				if !errors.Is(err, tc.wantIs) {
					t.Fatalf("error = %v, want %v", err, tc.wantIs)
				}
				return
			}
			if err != tc.err {
				t.Fatalf("error = %v, want raw error %v", err, tc.err)
			}
		})
	}
}

func TestMockFinalizeStreamUnconfiguredFailsExplicitly(t *testing.T) {
	err := (&facts.MockService{}).FinalizeStream(context.Background(), fixtureRequest(), fixtureResult())
	if err == nil || !strings.Contains(err.Error(), "FinalizeStream is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
	// Non-stream configuration must not implicitly enable FinalizeStream.
	mock := &facts.MockService{
		FinalizeNonStreamFunc: func(context.Context, facts.Request, facts.Result) error { return nil },
	}
	if err := mock.FinalizeStream(context.Background(), fixtureRequest(), fixtureResult()); err == nil ||
		!strings.Contains(err.Error(), "FinalizeStream is not configured") {
		t.Fatalf("FinalizeStream with only non-stream configured = %v, want not-configured error", err)
	}
}

func TestProviderFinalizeStreamThroughContract(t *testing.T) {
	var gotErrorCode string
	provider := &providerStub{
		finalizeStream: func(_ context.Context, req facts.Request, result facts.Result) error {
			if req.RequestID != "req-1" {
				t.Errorf("provider received RequestID %q", req.RequestID)
			}
			gotErrorCode = result.ErrorCode
			if result.Status == "error" && result.ErrorCode != "client_cancelled" {
				return fmt.Errorf("unexpected error code %q", result.ErrorCode)
			}
			return facts.ErrFactConflict
		},
	}
	result := fixtureResult()
	result.Status = "error"
	result.ErrorCode = "client_cancelled"
	result.Usage = facts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	err := (caller{svc: provider}).finalizeStream(context.Background(), fixtureRequest(), result)
	if gotErrorCode != "client_cancelled" {
		t.Errorf("provider saw ErrorCode %q, want client_cancelled", gotErrorCode)
	}
	if !errors.Is(err, facts.ErrFactConflict) {
		t.Fatalf("conflict error was not propagated: %v", err)
	}
}

func TestMockNormalizeUsageThroughService(t *testing.T) {
	raw := json.RawMessage(`{"prompt_tokens":7}`)
	tokens := int64(7)
	want := facts.Usage{
		Details:      json.RawMessage(`{"prompt_tokens":7}`),
		Source:       "actual",
		PromptTokens: &tokens,
	}
	var called int
	var gotRaw json.RawMessage
	mock := &facts.MockService{
		NormalizeUsageFunc: func(r json.RawMessage) facts.Usage {
			called++
			gotRaw = r
			return want
		},
	}

	got := (caller{svc: mock}).normalizeUsage(raw)
	if called != 1 {
		t.Fatalf("NormalizeUsage called %d times, want 1", called)
	}
	if string(gotRaw) != string(raw) {
		t.Errorf("raw payload mismatch: got %s, want %s", gotRaw, raw)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("usage mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestProviderNormalizeUsageThroughContract(t *testing.T) {
	raw := json.RawMessage(`{"completion_tokens":9}`)
	tokens := int64(9)
	want := facts.Usage{Details: raw, Source: "actual", CompletionTokens: &tokens}
	provider := &providerStub{
		normalize: func(r json.RawMessage) facts.Usage {
			if string(r) != string(raw) {
				t.Errorf("provider received raw %s, want %s", r, raw)
			}
			return want
		},
	}

	got := (caller{svc: provider}).normalizeUsage(raw)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("usage mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestMockNormalizeUsageUnconfiguredPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("unconfigured NormalizeUsage must panic explicitly")
		}
		if got, ok := r.(string); !ok || got != "NormalizeUsage is not configured" {
			t.Fatalf("panic = %v, want explicit not-configured message", r)
		}
	}()
	_ = (&facts.MockService{}).NormalizeUsage(json.RawMessage(`{}`))
}

func TestServiceShape(t *testing.T) {
	typ := reflect.TypeOf((*facts.Service)(nil)).Elem()
	if got := typ.NumMethod(); got != 3 {
		t.Fatalf("Service method count = %d, want 3", got)
	}
	for _, name := range []string{"FinalizeNonStream", "FinalizeStream", "NormalizeUsage"} {
		if _, ok := typ.MethodByName(name); !ok {
			t.Errorf("Service is missing method %s", name)
		}
	}
}

// validateAsProvider mirrors the provider-side semantics documented by the
// facts module without importing the module implementation.
func validateAsProvider(req facts.Request, result facts.Result) error {
	if result.Status != "success" && result.Status != "error" {
		return fmt.Errorf("invalid non-stream status %q", result.Status)
	}
	if req.UpstreamModel == "" {
		return errors.New("upstream model is required")
	}
	if !json.Valid(result.Usage.Details) {
		return errors.New("usage details must be valid JSON")
	}
	switch result.Usage.Source {
	case "actual", "unknown", "invalid":
	default:
		return fmt.Errorf("invalid usage source %q", result.Usage.Source)
	}
	if result.Status == "error" && result.Usage.Source != "unknown" {
		return errors.New("error status requires unknown usage source")
	}
	return nil
}

func TestProviderSideValidationThroughContract(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*facts.Result)
		wantErr  string
		conflict bool
	}{
		{name: "valid", mutate: func(*facts.Result) {}},
		{name: "invalid status", mutate: func(r *facts.Result) { r.Status = "pending" }, wantErr: `invalid non-stream status "pending"`},
		{name: "error with actual usage", mutate: func(r *facts.Result) {
			r.Status = "error"
			r.Usage.Source = "actual"
		}, wantErr: "error status requires unknown usage source"},
		{name: "malformed usage json", mutate: func(r *facts.Result) {
			r.Usage.Details = json.RawMessage(`{`)
		}, wantErr: "usage details must be valid JSON"},
		{name: "conflict", mutate: func(*facts.Result) {}, wantErr: "request facts conflict with an existing terminal record", conflict: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := fixtureResult()
			tc.mutate(&result)
			provider := &providerStub{finalize: func(_ context.Context, _ facts.Request, res facts.Result) error {
				if tc.conflict {
					return facts.ErrFactConflict
				}
				return validateAsProvider(fixtureRequest(), res)
			}}
			err := (caller{svc: provider}).finalize(context.Background(), fixtureRequest(), result)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("finalize returned error: %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("finalize error = %v, want %q", err, tc.wantErr)
			}
			if tc.conflict && !errors.Is(err, facts.ErrFactConflict) {
				t.Fatalf("conflict error must match the contract sentinel: %v", err)
			}
		})
	}
}

func TestErrFactConflictSemantics(t *testing.T) {
	const wantText = "request facts conflict with an existing terminal record"
	if got := facts.ErrFactConflict.Error(); got != wantText {
		t.Fatalf("sentinel text = %q, want %q", got, wantText)
	}
	wrapped := fmt.Errorf("finalize facts: %w", facts.ErrFactConflict)
	if !errors.Is(wrapped, facts.ErrFactConflict) {
		t.Fatal("wrapped conflict must be detectable with errors.Is")
	}
	// Document the current limitation: a distinct error with identical text is
	// not the same sentinel. See README section 5.
	if errors.Is(errors.New(wantText), facts.ErrFactConflict) {
		t.Fatal("an equal-text error must not be mistaken for the contract sentinel")
	}
}

type fieldSpec struct {
	name string
	typ  reflect.Type
}

func TestDTOShapeMirrorsFactsModule(t *testing.T) {
	stringType := reflect.TypeOf("")
	intType := reflect.TypeOf(0)
	tokenPtrType := reflect.TypeOf((*int64)(nil))

	cases := []struct {
		name string
		typ  reflect.Type
		want []fieldSpec
	}{
		{
			name: "Request",
			typ:  reflect.TypeOf(facts.Request{}),
			want: []fieldSpec{
				{"RequestID", stringType},
				{"AttemptID", stringType},
				{"TenantID", stringType},
				{"UserID", stringType},
				{"APIKeyID", stringType},
				{"ModelAlias", stringType},
				{"Provider", stringType},
				{"UpstreamModel", stringType},
				{"StartedAt", reflect.TypeOf(time.Time{})},
			},
		},
		{
			name: "Result",
			typ:  reflect.TypeOf(facts.Result{}),
			want: []fieldSpec{
				{"Status", stringType},
				{"HTTPStatus", intType},
				{"LatencyMs", intType},
				{"ErrorCode", stringType},
				{"Usage", reflect.TypeOf(facts.Usage{})},
			},
		},
		{
			name: "Usage",
			typ:  reflect.TypeOf(facts.Usage{}),
			want: []fieldSpec{
				{"Details", reflect.TypeOf(json.RawMessage(nil))},
				{"Source", stringType},
				{"PromptTokens", tokenPtrType},
				{"CompletionTokens", tokenPtrType},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.typ.NumField(); got != len(tc.want) {
				t.Fatalf("field count = %d, want %d", got, len(tc.want))
			}
			for i, want := range tc.want {
				f := tc.typ.Field(i)
				if f.Name != want.name || f.Type != want.typ {
					t.Errorf("field %d = %s %s, want %s %s", i, f.Name, f.Type, want.name, want.typ)
				}
			}
		})
	}
}
