package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	contractrouting "token-exchange/gateway/internal/contracts/routing"

	"github.com/google/uuid"
	"go/parser"
	"go/token"
	"os"
)

func int64Ptr(v int64) *int64 { return &v }

// normalizeUsage mirrors the facts module's pure usage classifier for
// unit tests without importing another module's implementation.
func normalizeUsage(raw json.RawMessage) contractfacts.Usage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return contractfacts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var details map[string]any
	if err := decoder.Decode(&details); err != nil {
		return invalidUsage(trimmed)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return invalidUsage(trimmed)
	}
	if details == nil {
		return contractfacts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}
	prompt, promptOK, promptErr := normalizeToken(details, "prompt_tokens")
	completion, completionOK, completionErr := normalizeToken(details, "completion_tokens")
	if promptErr != nil || completionErr != nil {
		return contractfacts.Usage{Details: json.RawMessage(trimmed), Source: "invalid"}
	}
	source := "unknown"
	if promptOK || completionOK {
		source = "actual"
	}
	normalized, _ := json.Marshal(details)
	return contractfacts.Usage{Details: normalized, Source: source, PromptTokens: prompt, CompletionTokens: completion}
}

func invalidUsage(raw []byte) contractfacts.Usage {
	preserved, _ := json.Marshal(map[string]string{"raw_payload": string(raw)})
	return contractfacts.Usage{Details: preserved, Source: "invalid"}
}

func normalizeToken(details map[string]any, key string) (*int64, bool, error) {
	value, exists := details[key]
	if !exists || value == nil {
		return nil, false, nil
	}
	number, ok := value.(json.Number)
	if !ok || !tokenIntegerPattern.MatchString(number.String()) {
		return nil, false, fmt.Errorf("%s must be a non-negative int64", key)
	}
	parsed, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil {
		return nil, false, err
	}
	return &parsed, true, nil
}

type completedCall struct {
	modelAlias, providerName, status string
	duration                         time.Duration
	usage                            contractfacts.Usage
}

type failedCall struct {
	requestID, attemptID            string
	modelAlias, providerName, phase string
	err                             error
}

type providerHealthCall struct {
	providerName string
	kind         contractprovider.ErrorKind
}

type testObserver struct {
	completed      []completedCall
	failed         []failedCall
	providerHealth []providerHealthCall
}

func (o *testObserver) RequestCompleted(modelAlias, providerName, status string, duration time.Duration, usage contractfacts.Usage) {
	o.completed = append(o.completed, completedCall{modelAlias, providerName, status, duration, usage})
}

func (o *testObserver) FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase string, err error) {
	o.failed = append(o.failed, failedCall{requestID, attemptID, modelAlias, providerName, phase, err})
}

func (o *testObserver) ProviderRequestCompleted(providerName string, kind contractprovider.ErrorKind) {
	o.providerHealth = append(o.providerHealth, providerHealthCall{providerName, kind})
}

func (o *testObserver) assertProviderHealth(t *testing.T, want ...providerHealthCall) {
	t.Helper()
	if !reflect.DeepEqual(o.providerHealth, want) {
		t.Fatalf("ProviderRequestCompleted = %+v, want %+v", o.providerHealth, want)
	}
}

func (o *testObserver) assertFailed(t *testing.T, phase string, wantErr error, wantReq contractfacts.Request) {
	t.Helper()
	if len(o.failed) != 1 {
		t.Fatalf("FactPersistenceFailed calls = %d, want 1: %+v", len(o.failed), o.failed)
	}
	got := o.failed[0]
	if _, err := uuid.Parse(got.requestID); err != nil {
		t.Fatalf("FactPersistenceFailed requestID = %q is not a UUID: %v", got.requestID, err)
	}
	if _, err := uuid.Parse(got.attemptID); err != nil {
		t.Fatalf("FactPersistenceFailed attemptID = %q is not a UUID: %v", got.attemptID, err)
	}
	if got.requestID == got.attemptID {
		t.Fatal("FactPersistenceFailed requestID and attemptID must be distinct")
	}
	if got.phase != phase || !errors.Is(got.err, wantErr) {
		t.Fatalf("FactPersistenceFailed = %+v, want phase %q with err %v", got, phase, wantErr)
	}
	if wantReq.RequestID != "" && (got.requestID != wantReq.RequestID || got.attemptID != wantReq.AttemptID) {
		t.Fatalf("FactPersistenceFailed IDs = %s/%s, want finalized %s/%s",
			got.requestID, got.attemptID, wantReq.RequestID, wantReq.AttemptID)
	}
}

type fixture struct {
	svc            contractinference.Service
	routing        *contractrouting.MockService
	resolver       *contractinference.MockProviderResolver
	facts          *contractfacts.MockService
	observer       *testObserver
	provider       *contractprovider.MockProvider
	aliasCalls     int
	resolveNames   []string
	streamResults  []contractfacts.Result
	nonStreamCalls int
}

func newFixture() *fixture {
	f := &fixture{}
	f.routing = &contractrouting.MockService{
		LookupAliasFunc: func(_ context.Context, alias string) (contractrouting.Alias, error) {
			f.aliasCalls++
			if alias != "chat-default" {
				return contractrouting.Alias{}, fmt.Errorf("unknown alias %q", alias)
			}
			return contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}, nil
		},
	}
	f.resolver = &contractinference.MockProviderResolver{
		ResolveFunc: func(name string) (contractprovider.Provider, bool) {
			f.resolveNames = append(f.resolveNames, name)
			if f.provider == nil || name != "tokenhub" {
				return nil, false
			}
			return f.provider, true
		},
	}
	f.facts = &contractfacts.MockService{
		NormalizeUsageFunc: normalizeUsage,
		FinalizeNonStreamFunc: func(context.Context, contractfacts.Request, contractfacts.Result) error {
			f.nonStreamCalls++
			return nil
		},
		FinalizeStreamFunc: func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
			f.streamResults = append(f.streamResults, result)
			return nil
		},
	}
	f.observer = &testObserver{}
	f.svc = NewService(f.routing, f.resolver, f.facts, f.observer)
	return f
}

func fixtureRequest(stream bool) contractinference.Request {
	return contractinference.Request{
		TenantID:   "tenant_test",
		UserID:     "user_test",
		APIKeyID:   "key_test",
		ModelAlias: "chat-default",
		Body:       []byte(`{"model":"chat-default","messages":[]}`),
		Stream:     stream,
		StartedAt:  time.Now(),
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

type closeTrackingReader struct {
	io.Reader
	closes int
}

func (r *closeTrackingReader) Close() error { r.closes++; return nil }

type cancelReader struct {
	data   string
	cancel context.CancelFunc
	sent   bool
}

func (r *cancelReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.data), nil
	}
	r.cancel()
	return 0, io.EOF
}

func (r *cancelReader) Close() error { return nil }

var tokenIntegerPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// sinkRecorder implements contractinference.StreamSink, tracking call order,
// bytes and injected write failures.
type sinkRecorder struct {
	order       []string
	written     bytes.Buffer
	writeErr    error
	failOnWrite int // 1-based; 0 means fail on every write when writeErr != nil
	writes      int
	flushCalls  int
	startCalls  int
}

func (s *sinkRecorder) Start() {
	s.startCalls++
	s.order = append(s.order, "start")
}

func (s *sinkRecorder) Write(p []byte) (int, error) {
	s.writes++
	s.order = append(s.order, "write")
	if s.writeErr != nil && (s.failOnWrite == 0 || s.writes >= s.failOnWrite) {
		return 0, s.writeErr
	}
	return s.written.Write(p)
}

func (s *sinkRecorder) Flush() {
	s.flushCalls++
	s.order = append(s.order, "flush")
}

func TestReplaceModel(t *testing.T) {
	body := []byte(`{"model":"chat-default","messages":[{"role":"user","content":"hello"}],"temperature":0.2}`)
	got := replaceModel(body, "upstream-model")
	var payload map[string]any
	if err := json.Unmarshal(got, &payload); err != nil {
		t.Fatalf("replaceModel returned invalid JSON: %v", err)
	}
	if payload["model"] != "upstream-model" {
		t.Fatalf("model = %v, want upstream-model", payload["model"])
	}
	if messages, ok := payload["messages"].([]any); !ok || len(messages) != 1 {
		t.Fatalf("messages were not preserved: %#v", payload["messages"])
	}
	if payload["temperature"] != 0.2 {
		t.Fatalf("temperature was not preserved: %#v", payload["temperature"])
	}
	if got := replaceModel([]byte(`{"model":`), "upstream-model"); string(got) != `{"model":` {
		t.Fatalf("invalid body changed: %q", got)
	}
}

func TestInjectStreamUsageOptions(t *testing.T) {
	body := []byte(`{"model":"upstream-model","stream":true,"messages":[]}`)
	got := injectStreamUsageOptions(body)
	var payload map[string]any
	if err := json.Unmarshal(got, &payload); err != nil {
		t.Fatalf("injectStreamUsageOptions returned invalid JSON: %v", err)
	}
	options, ok := payload["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Fatalf("stream_options = %#v, want include_usage=true", payload["stream_options"])
	}
	if payload["stream"] != true {
		t.Fatalf("stream was not preserved: %#v", payload["stream"])
	}
	if got := injectStreamUsageOptions([]byte(`not-json`)); string(got) != `not-json` {
		t.Fatalf("invalid body changed: %q", got)
	}
}

func TestUsageRank(t *testing.T) {
	cases := []struct {
		name  string
		usage contractfacts.Usage
		want  int
	}{
		{"complete", contractfacts.Usage{Source: "actual", PromptTokens: int64Ptr(1), CompletionTokens: int64Ptr(2)}, 3},
		{"partial", contractfacts.Usage{Source: "actual", PromptTokens: int64Ptr(1)}, 2},
		{"unknown", contractfacts.Usage{Source: "unknown"}, 1},
		{"invalid", contractfacts.Usage{Source: "invalid"}, 0},
		{"unset", contractfacts.Usage{}, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := usageRank(tc.usage); got != tc.want {
				t.Fatalf("usageRank = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestClassifyStreamResult(t *testing.T) {
	cases := []struct {
		name                 string
		ctxErr, writeErr     error
		readErr              error
		wantStatus, wantCode string
	}{
		{"clean eof", nil, nil, io.EOF, "success", ""},
		{"client cancel over write and read", context.Canceled, errors.New("write"), io.ErrUnexpectedEOF, "error", errorCodeClientCancelled},
		{"request deadline is client cancellation", context.DeadlineExceeded, nil, io.EOF, "error", errorCodeClientCancelled},
		{"write error over read error", nil, errors.New("write"), io.EOF, "error", errorCodeDownstreamWrite},
		{"upstream disconnect", nil, nil, io.ErrUnexpectedEOF, "error", errorCodeUpstreamDisconnect},
		{"upstream timeout", nil, nil, context.DeadlineExceeded, "error", errorCodeUpstreamTimeout},
		{"upstream read cancel", nil, nil, context.Canceled, "error", errorCodeUpstreamRead},
		{"other read error", nil, nil, errors.New("connection reset"), "error", errorCodeUpstreamRead},
		{"wrapped eof", nil, nil, fmt.Errorf("read line: %w", io.EOF), "success", ""},
		{"wrapped unexpected eof", nil, nil, fmt.Errorf("read line: %w", io.ErrUnexpectedEOF), "error", errorCodeUpstreamDisconnect},
		{"wrapped deadline", nil, nil, fmt.Errorf("read line: %w", context.DeadlineExceeded), "error", errorCodeUpstreamTimeout},
		{"wrapped cancel", nil, nil, fmt.Errorf("read line: %w", context.Canceled), "error", errorCodeUpstreamRead},
	}
	usage := contractfacts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := classifyStreamResult(tc.ctxErr, tc.writeErr, tc.readErr, 7, usage)
			if result.Status != tc.wantStatus || result.ErrorCode != tc.wantCode {
				t.Fatalf("result status/code = %q/%q, want %q/%q",
					result.Status, result.ErrorCode, tc.wantStatus, tc.wantCode)
			}
			if result.HTTPStatus != httpStatusOK || result.LatencyMs != 7 {
				t.Fatalf("result http/latency = %d/%d, want 200/7", result.HTTPStatus, result.LatencyMs)
			}
		})
	}
}

func TestCompleteSuccess(t *testing.T) {
	f := newFixture()
	upstreamBody := []byte(`{"id":"chatcmpl-1","usage":{"prompt_tokens":12,"completion_tokens":3}}`)
	f.provider = &contractprovider.MockProvider{
		NameFunc: func() string { return "tokenhub" },
		ChatCompletionsFunc: func(_ context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			if req.UpstreamModel != "upstream-model" {
				t.Errorf("UpstreamModel = %q, want upstream-model", req.UpstreamModel)
			}
			var payload map[string]any
			if err := json.Unmarshal(req.Body, &payload); err != nil {
				t.Fatalf("upstream body invalid JSON: %v", err)
			}
			if payload["model"] != "upstream-model" || payload["messages"] == nil {
				t.Errorf("upstream body did not rewrite model correctly: %s", req.Body)
			}
			return &contractprovider.ChatResponse{Body: upstreamBody, HTTPStatus: httpStatusOK}, nil
		},
	}

	var gotReq contractfacts.Request
	var gotResult contractfacts.Result
	f.facts.FinalizeNonStreamFunc = func(_ context.Context, req contractfacts.Request, result contractfacts.Result) error {
		gotReq, gotResult = req, result
		return nil
	}

	req := fixtureRequest(false)
	resp, err := f.svc.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("Complete error = %v", err)
	}
	if resp.HTTPStatus != httpStatusOK || !bytes.Equal(resp.Body, upstreamBody) {
		t.Fatalf("response = %+v, want 200 with verbatim upstream body", resp)
	}
	wantUsage := normalizeUsage(json.RawMessage(`{"prompt_tokens":12,"completion_tokens":3}`))
	if !reflect.DeepEqual(resp.Usage, wantUsage) || !reflect.DeepEqual(resp.Facts.Usage, wantUsage) {
		t.Fatalf("usage = %+v / %+v, want %+v", resp.Usage, resp.Facts.Usage, wantUsage)
	}
	if _, err := uuid.Parse(gotReq.RequestID); err != nil {
		t.Fatalf("RequestID = %q is not a UUID: %v", gotReq.RequestID, err)
	}
	if _, err := uuid.Parse(gotReq.AttemptID); err != nil {
		t.Fatalf("AttemptID = %q is not a UUID: %v", gotReq.AttemptID, err)
	}
	if gotReq.RequestID == gotReq.AttemptID {
		t.Fatal("RequestID and AttemptID must be distinct UUIDs")
	}
	wantReq := contractfacts.Request{
		RequestID: gotReq.RequestID, AttemptID: gotReq.AttemptID,
		TenantID: "tenant_test", UserID: "user_test", APIKeyID: "key_test",
		ModelAlias: "chat-default", Provider: "tokenhub", UpstreamModel: "upstream-model",
		StartedAt: req.StartedAt,
	}
	if gotReq != wantReq {
		t.Fatalf("facts request = %#v, want %#v", gotReq, wantReq)
	}
	if gotResult.Status != "success" || gotResult.HTTPStatus != httpStatusOK ||
		gotResult.ErrorCode != "" || gotResult.LatencyMs < 0 || !reflect.DeepEqual(gotResult.Usage, wantUsage) {
		t.Fatalf("facts result = %#v, want success/200/%+v", gotResult, wantUsage)
	}
	if !reflect.DeepEqual(resp.Facts, gotResult) {
		t.Fatalf("response facts = %+v, want %+v", resp.Facts, gotResult)
	}
	if f.aliasCalls != 1 || !reflect.DeepEqual(f.resolveNames, []string{"tokenhub"}) {
		t.Fatalf("alias/provider resolution calls = %d/%v", f.aliasCalls, f.resolveNames)
	}
	if len(f.observer.completed) != 1 || len(f.observer.failed) != 0 {
		t.Fatalf("observer calls = completed:%d failed:%d, want 1/0", len(f.observer.completed), len(f.observer.failed))
	}
	call := f.observer.completed[0]
	if call.modelAlias != "chat-default" || call.providerName != "tokenhub" || call.status != "success" ||
		call.duration < 0 || !reflect.DeepEqual(call.usage, wantUsage) {
		t.Fatalf("observer RequestCompleted = %+v, want success with usage %+v", call, wantUsage)
	}
	f.observer.assertProviderHealth(t, providerHealthCall{"tokenhub", ""})
}

func TestCompleteUnknownAlias(t *testing.T) {
	f := newFixture()
	req := fixtureRequest(false)
	req.ModelAlias = "missing"
	_, err := f.svc.Complete(context.Background(), req)
	if !contractinference.IsCode(err, contractinference.CodeUnknownAlias) {
		t.Fatalf("err = %v, want unknown_alias", err)
	}
	if f.provider != nil || len(f.resolveNames) != 0 || f.nonStreamCalls != 0 ||
		len(f.observer.completed) != 0 || len(f.observer.failed) != 0 {
		t.Fatal("unknown alias must not resolve provider, finalize facts or notify observer")
	}
	f.observer.assertProviderHealth(t)
}

func TestCompleteUpstreamFailure(t *testing.T) {
	cases := []struct {
		name      string
		provider  *contractprovider.MockProvider
		wantCause error
	}{
		{
			name: "provider error",
			provider: &contractprovider.MockProvider{
				ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
					return nil, errUpstreamUnavailable
				},
			},
			wantCause: errUpstreamUnavailable,
		},
		{
			name:      "provider not configured",
			provider:  nil,
			wantCause: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.provider = tc.provider
			var gotResult contractfacts.Result
			var normalizedRaw json.RawMessage
			f.facts.NormalizeUsageFunc = func(raw json.RawMessage) contractfacts.Usage {
				normalizedRaw = raw
				return normalizeUsage(raw)
			}
			f.facts.FinalizeNonStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}

			resp, err := f.svc.Complete(context.Background(), fixtureRequest(false))
			if !contractinference.IsCode(err, contractinference.CodeUpstream) {
				t.Fatalf("err = %v, want upstream", err)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("cause = %v, want %v", err, tc.wantCause)
			}
			if resp.Body != nil || resp.HTTPStatus != 0 {
				t.Fatalf("response = %+v, want empty on upstream error", resp)
			}
			if len(normalizedRaw) != 0 {
				t.Fatalf("NormalizeUsage raw = %s, want nil for unknown usage", normalizedRaw)
			}
			if gotResult.Status != "error" || gotResult.HTTPStatus != httpStatusBadGateway ||
				gotResult.ErrorCode != errorCodeUpstreamError || gotResult.Usage.Source != "unknown" {
				t.Fatalf("facts result = %#v, want error/502/upstream_error/unknown", gotResult)
			}
			if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" ||
				f.observer.completed[0].usage.Source != "unknown" || len(f.observer.failed) != 0 {
				t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
			}
			if tc.provider == nil {
				f.observer.assertProviderHealth(t)
			} else {
				f.observer.assertProviderHealth(t, providerHealthCall{"tokenhub", contractprovider.KindUnknown})
			}
		})
	}
}

func TestCompleteUpstreamErrorEvenIfFinalizationFails(t *testing.T) {
	f := newFixture()
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			return nil, errUpstreamUnavailable
		},
	}
	finalizeErr := errors.New("insert usage fact: db unavailable")
	var gotReq contractfacts.Request
	f.facts.FinalizeNonStreamFunc = func(_ context.Context, req contractfacts.Request, _ contractfacts.Result) error {
		gotReq = req
		return finalizeErr
	}

	_, err := f.svc.Complete(context.Background(), fixtureRequest(false))
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, errUpstreamUnavailable) {
		t.Fatalf("err = %v, want upstream wrapping %v even when finalization fails", err, errUpstreamUnavailable)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" {
		t.Fatalf("observer RequestCompleted = %+v, want one error call", f.observer.completed)
	}
	f.observer.assertFailed(t, phaseNonStream, finalizeErr, gotReq)
}

func TestCompleteFactPersistenceFailure(t *testing.T) {
	cases := []struct {
		name        string
		finalizeErr error
	}{
		{"database failure", errors.New("insert usage fact: db unavailable")},
		{"contract conflict", fmt.Errorf("commit facts: %w", contractfacts.ErrFactConflict)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
					return &contractprovider.ChatResponse{
						Body: []byte(`{"id":"chatcmpl-1","usage":{"prompt_tokens":12}}`), HTTPStatus: httpStatusOK,
					}, nil
				},
			}
			var gotReq contractfacts.Request
			f.facts.FinalizeNonStreamFunc = func(_ context.Context, req contractfacts.Request, _ contractfacts.Result) error {
				gotReq = req
				return tc.finalizeErr
			}

			resp, err := f.svc.Complete(context.Background(), fixtureRequest(false))
			if !contractinference.IsCode(err, contractinference.CodeFactPersistence) || !errors.Is(err, tc.finalizeErr) {
				t.Fatalf("err = %v, want fact_persistence wrapping %v", err, tc.finalizeErr)
			}
			if resp.Body != nil || resp.HTTPStatus != 0 {
				t.Fatalf("response = %+v, want no body leaked on persistence failure", resp)
			}
			if len(f.observer.completed) != 0 {
				t.Fatalf("unexpected RequestCompleted calls: %+v", f.observer.completed)
			}
			f.observer.assertFailed(t, phaseNonStream, tc.finalizeErr, gotReq)
		})
	}
}

func TestStreamSuccess(t *testing.T) {
	f := newFixture()
	const sse = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	var gotProviderReq contractprovider.ChatRequest
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(_ context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
			gotProviderReq = req
			return io.NopCloser(strings.NewReader(sse)), nil
		},
	}
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
	if err != nil {
		t.Fatalf("Stream error = %v", err)
	}
	if !outcome.Started || len(sink.order) < 3 || sink.order[0] != "start" || sink.order[1] != "write" || sink.order[2] != "flush" {
		t.Fatalf("started=%v call order=%v, want start before write/flush", outcome.Started, sink.order)
	}
	if sink.written.String() != sse {
		t.Fatalf("SSE was not forwarded verbatim: got=%q want=%q", sink.written.String(), sse)
	}
	var payload map[string]any
	if err := json.Unmarshal(gotProviderReq.Body, &payload); err != nil {
		t.Fatalf("upstream body invalid JSON: %v", err)
	}
	if payload["model"] != "upstream-model" {
		t.Fatalf("model not rewritten: %s", gotProviderReq.Body)
	}
	options, ok := payload["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Fatalf("stream_options not injected: %s", gotProviderReq.Body)
	}
	if gotResult.Status != "success" || gotResult.HTTPStatus != httpStatusOK || gotResult.ErrorCode != "" {
		t.Fatalf("facts result = %#v, want success/200", gotResult)
	}
	if gotResult.Usage.Source != "actual" || *gotResult.Usage.PromptTokens != 12 || *gotResult.Usage.CompletionTokens != 3 {
		t.Fatalf("usage = %#v, want complete actual usage", gotResult.Usage)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "success" ||
		!reflect.DeepEqual(f.observer.completed[0].usage, gotResult.Usage) || len(f.observer.failed) != 0 {
		t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
	}
	f.observer.assertProviderHealth(t, providerHealthCall{"tokenhub", ""})
}

func TestStreamPreFirstChunkCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFixture()
	calls := 0
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			calls++
			return nil, errors.New("upstream must not be called")
		},
	}
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeClientCancelled) {
		t.Fatalf("err = %v, want client_cancelled", err)
	}
	if calls != 0 || len(f.resolveNames) != 0 || sink.startCalls != 0 || outcome.Started {
		t.Fatalf("providerCalls=%d resolveCalls=%d sink.StartCalls=%d outcome.Started=%v, want 0/0/0/false",
			calls, len(f.resolveNames), sink.startCalls, outcome.Started)
	}
	if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeClientCancelled ||
		gotResult.HTTPStatus != 0 || gotResult.Usage.Source != "unknown" {
		t.Fatalf("facts result = %#v, want error/client_cancelled/http_status=0/unknown", gotResult)
	}
	if outcome.Facts.Status != gotResult.Status || outcome.Facts.ErrorCode != gotResult.ErrorCode ||
		outcome.Facts.HTTPStatus != gotResult.HTTPStatus || outcome.Facts.LatencyMs != gotResult.LatencyMs ||
		!reflect.DeepEqual(outcome.Facts.Usage, gotResult.Usage) {
		t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" || len(f.observer.failed) != 0 {
		t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
	}
	f.observer.assertProviderHealth(t)
}

func TestStreamCancelDuringProviderCall(t *testing.T) {
	cases := []struct {
		name          string
		providerError func(context.Context) error
	}{
		{"wrapped context canceled", func(ctx context.Context) error {
			<-ctx.Done()
			return fmt.Errorf("upstream dial: %w", context.Canceled)
		}},
		{"generic transport error after cancellation", func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("dial timeout")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			f := newFixture()
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}
			providerCalls := 0
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(callCtx context.Context, _ contractprovider.ChatRequest) (io.ReadCloser, error) {
					providerCalls++
					close(entered)
					return nil, tc.providerError(callCtx)
				},
			}
			go func() {
				<-entered
				cancel()
			}()
			sink := &sinkRecorder{}

			outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
			if !contractinference.IsCode(err, contractinference.CodeClientCancelled) {
				t.Fatalf("err = %v, want client_cancelled", err)
			}
			if providerCalls != 1 || len(f.resolveNames) != 1 || outcome.Started ||
				sink.startCalls != 0 || sink.written.Len() != 0 {
				t.Fatalf("providerCalls=%d resolveCalls=%d outcome=%+v sink=start:%d written:%q",
					providerCalls, len(f.resolveNames), outcome, sink.startCalls, sink.written.String())
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeClientCancelled || gotResult.HTTPStatus != 0 {
				t.Fatalf("facts result = %#v, want error/client_cancelled/http_status=0", gotResult)
			}
			if !reflect.DeepEqual(outcome.Facts, gotResult) {
				t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
			}
			if len(f.observer.failed) != 0 {
				t.Fatalf("unexpected fact persistence failures: %+v", f.observer.failed)
			}
			f.observer.assertProviderHealth(t, providerHealthCall{"tokenhub", contractprovider.KindCanceled})
		})
	}
}

func TestStreamCancelAfterProviderReturnsStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	stream := &closeTrackingReader{Reader: strings.NewReader("data: {\"choices\":[]}\n")}
	f := newFixture()
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	providerCalls := 0
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			providerCalls++
			close(entered)
			<-release // Provider 忽略 ctx
			return stream, nil
		},
	}
	go func() {
		<-entered
		cancel()
		close(release)
	}()
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeClientCancelled) {
		t.Fatalf("err = %v, want client_cancelled", err)
	}
	if providerCalls != 1 || len(f.resolveNames) != 1 || outcome.Started ||
		sink.startCalls != 0 || sink.written.Len() != 0 || stream.closes != 1 {
		t.Fatalf("providerCalls=%d resolveCalls=%d outcome=%+v sink=start:%d written:%q closes=%d",
			providerCalls, len(f.resolveNames), outcome, sink.startCalls, sink.written.String(), stream.closes)
	}
	if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeClientCancelled ||
		gotResult.HTTPStatus != 0 || gotResult.Usage.Source != "unknown" {
		t.Fatalf("facts result = %#v, want error/client_cancelled/http_status=0/unknown", gotResult)
	}
	if !reflect.DeepEqual(outcome.Facts, gotResult) {
		t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
	}
}

func TestStreamPreFirstChunkUpstreamError(t *testing.T) {
	f := newFixture()
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return nil, errors.New("connection refused")
		},
	}
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v, want upstream with connection refused", err)
	}
	if outcome.Started || sink.startCalls != 0 || sink.written.Len() != 0 {
		t.Fatalf("outcome=%+v sink=start:%d written:%q", outcome, sink.startCalls, sink.written.String())
	}
	if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeUpstreamTransport ||
		gotResult.HTTPStatus != httpStatusBadGateway || gotResult.Usage.Source != "unknown" {
		t.Fatalf("facts result = %#v, want error/502/upstream_transport_error/unknown", gotResult)
	}
	if !reflect.DeepEqual(outcome.Facts, gotResult) {
		t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" {
		t.Fatalf("observer RequestCompleted = %+v, want one error call", f.observer.completed)
	}
}

func TestStreamPreFirstChunkFinalizationFailure(t *testing.T) {
	cases := []struct {
		name           string
		cancel         bool
		wantHTTPStatus int
		wantErrorCode  string
	}{
		{"upstream error", false, httpStatusBadGateway, errorCodeUpstreamTransport},
		{"cancellation", true, 0, errorCodeClientCancelled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := newFixture()
			finalizeErr := errors.New("insert usage fact: db unavailable")
			var gotResult contractfacts.Result
			var gotReq contractfacts.Request
			calls := 0
			f.facts.FinalizeStreamFunc = func(_ context.Context, req contractfacts.Request, result contractfacts.Result) error {
				calls++
				gotReq, gotResult = req, result
				return finalizeErr
			}
			providerCalls := 0
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
					providerCalls++
					return nil, errors.New("connection refused")
				},
			}
			if tc.cancel {
				cancel()
			}
			sink := &sinkRecorder{}

			outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
			if !contractinference.IsCode(err, contractinference.CodeFactPersistence) || !errors.Is(err, finalizeErr) {
				t.Fatalf("err = %v, want fact_persistence with %v", err, finalizeErr)
			}
			if outcome.Started || sink.startCalls != 0 || calls != 1 || providerCalls > 1 {
				t.Fatalf("outcome=%+v finalize=%d provider=%d start=%d", outcome, calls, providerCalls, sink.startCalls)
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != tc.wantErrorCode ||
				gotResult.HTTPStatus != tc.wantHTTPStatus {
				t.Fatalf("facts result = %#v, want error/%s/%d", gotResult, tc.wantErrorCode, tc.wantHTTPStatus)
			}
			if !reflect.DeepEqual(outcome.Facts, gotResult) {
				t.Fatalf("outcome.Facts = %#v, want finalized %#v even on finalization failure", outcome.Facts, gotResult)
			}
			if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" {
				t.Fatalf("request metrics must be recorded even on finalization failure: %+v", f.observer.completed)
			}
			f.observer.assertFailed(t, phaseStream, finalizeErr, gotReq)
		})
	}
}

func TestStreamClientCancellationRetainsActualUsage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &cancelReader{data: "data: {\"usage\":{\"prompt_tokens\":7}}\n", cancel: cancel}
	f := newFixture()
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return reader, nil
		},
	}
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeClientCancelled) {
		t.Fatalf("err = %v, want client_cancelled", err)
	}
	if !outcome.Started || strings.Contains(sink.written.String(), "[DONE]") {
		t.Fatalf("outcome=%+v written=%q, no fabricated [DONE] allowed", outcome, sink.written.String())
	}
	if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeClientCancelled ||
		gotResult.HTTPStatus != httpStatusOK {
		t.Fatalf("facts result = %#v, want error/client_cancelled/200", gotResult)
	}
	if gotResult.Usage.Source != "actual" || gotResult.Usage.PromptTokens == nil || *gotResult.Usage.PromptTokens != 7 {
		t.Fatalf("legal usage was not retained on cancel: %#v", gotResult.Usage)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" ||
		!reflect.DeepEqual(f.observer.completed[0].usage, gotResult.Usage) {
		t.Fatalf("observer RequestCompleted = %+v, want error with actual usage", f.observer.completed)
	}
	// Post-200 client cancellation must not report a Provider health signal.
	f.observer.assertProviderHealth(t)
}

func TestStreamWriteFailureRetainsUsage(t *testing.T) {
	cases := []struct {
		name        string
		sse         string
		failOnWrite int
	}{
		{
			name:        "usage on the write-failed line",
			sse:         "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4}}\n",
			failOnWrite: 1,
		},
		{
			name: "usage on an earlier line",
			sse: "data: {\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4}}\n" +
				"data: {\"choices\":[]}\n",
			failOnWrite: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader(tc.sse)), nil
				},
			}
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}
			writeErr := errors.New("downstream write failed")
			sink := &sinkRecorder{writeErr: writeErr, failOnWrite: tc.failOnWrite}

			outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
			if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, writeErr) {
				t.Fatalf("err = %v, want upstream wrapping %v", err, writeErr)
			}
			if !outcome.Started || sink.startCalls != 1 || strings.Contains(sink.written.String(), "[DONE]") {
				t.Fatalf("outcome=%+v written=%q, want Started=true and no fabricated [DONE]", outcome, sink.written.String())
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeDownstreamWrite ||
				gotResult.HTTPStatus != httpStatusOK {
				t.Fatalf("facts result = %#v, want error/downstream_write_error/200", gotResult)
			}
			if gotResult.Usage.Source != "actual" || *gotResult.Usage.PromptTokens != 9 ||
				*gotResult.Usage.CompletionTokens != 4 {
				t.Fatalf("legal usage was not retained on write failure: %#v", gotResult.Usage)
			}
			if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" ||
				len(f.observer.failed) != 0 {
				t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
			}
		})
	}
}

func TestStreamReadError(t *testing.T) {
	cases := []struct {
		name     string
		readErr  error
		wantCode string
	}{
		{"unexpected eof", io.ErrUnexpectedEOF, errorCodeUpstreamDisconnect},
		{"connection reset", errors.New("connection reset by peer"), errorCodeUpstreamRead},
		{"deadline exceeded", context.DeadlineExceeded, errorCodeUpstreamTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const forwarded = "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n" +
				"data: {\"usage\":{\"completion_tokens\":5}}\n"
			reader := io.NopCloser(io.MultiReader(strings.NewReader(forwarded), errReader{err: tc.readErr}))
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
					return reader, nil
				},
			}
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}
			sink := &sinkRecorder{}

			outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
			if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, tc.readErr) {
				t.Fatalf("err = %v, want upstream wrapping %v", err, tc.readErr)
			}
			if !outcome.Started || sink.written.String() != forwarded || strings.Contains(sink.written.String(), "[DONE]") {
				t.Fatalf("SSE body altered: got=%q want=%q", sink.written.String(), forwarded)
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != tc.wantCode {
				t.Fatalf("facts result = %#v, want error/%s", gotResult, tc.wantCode)
			}
			if gotResult.Usage.Source != "actual" || gotResult.Usage.CompletionTokens == nil ||
				*gotResult.Usage.CompletionTokens != 5 {
				t.Fatalf("legal usage was not retained on read error: %#v", gotResult.Usage)
			}
			if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" {
				t.Fatalf("observer RequestCompleted = %+v, want one error call", f.observer.completed)
			}
		})
	}
}

func TestStreamUsageChunkPriority(t *testing.T) {
	cases := []struct {
		name         string
		chunks       []string
		wantSource   string
		wantPrompt   *int64
		wantComplete *int64
	}{
		{
			name: "complete beats partial and invalid",
			chunks: []string{
				`{"usage":{"prompt_tokens":1}}`,
				`{"usage":{"prompt_tokens":2,"completion_tokens":3}}`,
				`{"usage":{"prompt_tokens":-1}}`,
			},
			wantSource: "actual", wantPrompt: int64Ptr(2), wantComplete: int64Ptr(3),
		},
		{
			name: "same rank takes latest",
			chunks: []string{
				`{"usage":{"prompt_tokens":10,"completion_tokens":20}}`,
				`{"usage":{"prompt_tokens":11,"completion_tokens":21}}`,
			},
			wantSource: "actual", wantPrompt: int64Ptr(11), wantComplete: int64Ptr(21),
		},
		{
			name: "no valid value keeps last invalid",
			chunks: []string{
				`{"usage":{"prompt_tokens":-1}}`,
				`{"usage":{"completion_tokens":-2}}`,
			},
			wantSource: "invalid",
		},
		{
			name:       "no usage yields unknown",
			chunks:     []string{`{"choices":[]}`, `{"usage":null}`},
			wantSource: "unknown",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stream strings.Builder
			for _, chunk := range tc.chunks {
				stream.WriteString("data: ")
				stream.WriteString(chunk)
				stream.WriteString("\n\n")
			}
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader(stream.String())), nil
				},
			}
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}
			sink := &sinkRecorder{}

			if _, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink); err != nil {
				t.Fatalf("Stream error = %v", err)
			}
			if sink.written.String() != stream.String() {
				t.Fatalf("SSE was altered: got=%q want=%q", sink.written.String(), stream.String())
			}
			if gotResult.Usage.Source != tc.wantSource {
				t.Fatalf("usage source = %q, want %q (usage=%#v)", gotResult.Usage.Source, tc.wantSource, gotResult.Usage)
			}
			if tc.wantPrompt != nil {
				if gotResult.Usage.PromptTokens == nil || *gotResult.Usage.PromptTokens != *tc.wantPrompt {
					t.Fatalf("prompt tokens = %v, want %d", gotResult.Usage.PromptTokens, *tc.wantPrompt)
				}
			}
			if tc.wantComplete != nil {
				if gotResult.Usage.CompletionTokens == nil || *gotResult.Usage.CompletionTokens != *tc.wantComplete {
					t.Fatalf("completion tokens = %v, want %d", gotResult.Usage.CompletionTokens, *tc.wantComplete)
				}
			}
		})
	}
}

func TestStreamFinalizationFailureAfterHeaders(t *testing.T) {
	const sse = "data: {\"usage\":{\"prompt_tokens\":2}}\n\ndata: [DONE]\n\n"
	f := newFixture()
	providerCalls := 0
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			providerCalls++
			return io.NopCloser(strings.NewReader(sse)), nil
		},
	}
	finalizeErr := errors.New("commit facts: db unavailable")
	finalizeCalls := 0
	var gotReq contractfacts.Request
	f.facts.FinalizeStreamFunc = func(_ context.Context, req contractfacts.Request, _ contractfacts.Result) error {
		finalizeCalls++
		gotReq = req
		return finalizeErr
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
	if err != nil {
		t.Fatalf("200 后最终化失败不得返回错误，got %v", err)
	}
	if !outcome.Started || sink.written.String() != sse || finalizeCalls != 1 || providerCalls != 1 {
		t.Fatalf("outcome=%+v written=%q finalize=%d provider=%d", outcome, sink.written.String(), finalizeCalls, providerCalls)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "success" {
		t.Fatalf("observer RequestCompleted = %+v, want success", f.observer.completed)
	}
	f.observer.assertFailed(t, phaseStream, finalizeErr, gotReq)
}

func TestStreamUnknownAliasAndMissingProvider(t *testing.T) {
	t.Run("unknown alias", func(t *testing.T) {
		f := newFixture()
		req := fixtureRequest(true)
		req.ModelAlias = "missing"
		sink := &sinkRecorder{}
		outcome, err := f.svc.Stream(context.Background(), req, sink)
		if !contractinference.IsCode(err, contractinference.CodeUnknownAlias) || outcome.Started || sink.startCalls != 0 {
			t.Fatalf("outcome=%+v err=%v sink.StartCalls=%d", outcome, err, sink.startCalls)
		}
		if len(f.observer.completed) != 0 || len(f.observer.failed) != 0 || len(f.streamResults) != 0 {
			t.Fatal("unknown alias must not finalize facts or notify observer")
		}
	})

	t.Run("provider not configured", func(t *testing.T) {
		f := newFixture()
		sink := &sinkRecorder{}
		outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
		if !contractinference.IsCode(err, contractinference.CodeUpstream) || outcome.Started || sink.startCalls != 0 {
			t.Fatalf("outcome=%+v err=%v sink.StartCalls=%d", outcome, err, sink.startCalls)
		}
		result := f.streamResults
		if len(result) != 1 || result[0].Status != "error" || result[0].HTTPStatus != httpStatusBadGateway ||
			result[0].ErrorCode != errorCodeUpstreamTransport || result[0].Usage.Source != "unknown" {
			t.Fatalf("facts results = %+v, want error/502/upstream_transport_error/unknown", result)
		}
		if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" {
			t.Fatalf("observer RequestCompleted = %+v", f.observer.completed)
		}
	})
}

func TestStreamTerminalErrorWithFinalizationFailureAfterHeaders(t *testing.T) {
	f := newFixture()
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("data: {\"usage\":{\"prompt_tokens\":4}}\n")), nil
		},
	}
	var gotResult contractfacts.Result
	finalizeErr := errors.New("commit facts: db unavailable")
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return finalizeErr
	}
	writeErr := errors.New("broken pipe")
	sink := &sinkRecorder{writeErr: writeErr}

	outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, writeErr) ||
		contractinference.IsCode(err, contractinference.CodeFactPersistence) {
		t.Fatalf("err = %v, want upstream with write cause and no fact_persistence", err)
	}
	if !outcome.Started || gotResult.Status != "error" || gotResult.ErrorCode != errorCodeDownstreamWrite ||
		gotResult.Usage.Source != "actual" || *gotResult.Usage.PromptTokens != 4 {
		t.Fatalf("outcome=%+v facts=%+v", outcome, gotResult)
	}
	if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" ||
		len(f.observer.failed) != 1 || f.observer.failed[0].phase != phaseStream {
		t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
	}
}

func TestStreamCancellationWinsOverUnregisteredProvider(t *testing.T) {
	cases := []struct {
		name     string
		resolver contractinference.ProviderResolver
	}{
		{"nil resolver", nil},
		{"provider not registered", &contractinference.MockProviderResolver{
			ResolveFunc: func(string) (contractprovider.Provider, bool) { return nil, false },
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			f := newFixture()
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return nil
			}
			sink := &sinkRecorder{}
			svc := NewService(f.routing, tc.resolver, f.facts, f.observer)

			outcome, err := svc.Stream(ctx, fixtureRequest(true), sink)
			if !contractinference.IsCode(err, contractinference.CodeClientCancelled) {
				t.Fatalf("err = %v, want client_cancelled before provider resolution", err)
			}
			if outcome.Started || sink.startCalls != 0 || sink.written.Len() != 0 {
				t.Fatalf("outcome=%+v sink=start:%d written:%q", outcome, sink.startCalls, sink.written.String())
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeClientCancelled ||
				gotResult.HTTPStatus != 0 || gotResult.Usage.Source != "unknown" {
				t.Fatalf("facts result = %#v, want error/client_cancelled/http_status=0/unknown", gotResult)
			}
			if outcome.Facts.Status != gotResult.Status || outcome.Facts.ErrorCode != gotResult.ErrorCode ||
				outcome.Facts.HTTPStatus != gotResult.HTTPStatus || !reflect.DeepEqual(outcome.Facts.Usage, gotResult.Usage) {
				t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
			}
			if len(f.observer.completed) != 1 || f.observer.completed[0].status != "error" ||
				len(f.observer.failed) != 0 {
				t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
			}
		})
	}
}

func TestStreamPreFirstChunkOutcomeFacts(t *testing.T) {
	cases := []struct {
		name           string
		cancel         bool
		providerErr    error
		finalizeErr    error
		wantCode       string
		wantHTTPStatus int
		wantErrCode    string
	}{
		{
			name: "cancellation", cancel: true,
			wantCode: contractinference.CodeClientCancelled, wantHTTPStatus: 0, wantErrCode: errorCodeClientCancelled,
		},
		{
			name: "upstream error", providerErr: errors.New("connection refused"),
			wantCode: contractinference.CodeUpstream, wantHTTPStatus: httpStatusBadGateway, wantErrCode: errorCodeUpstreamTransport,
		},
		{
			name: "finalization failure", providerErr: errors.New("connection refused"),
			finalizeErr: errors.New("db down"), wantCode: contractinference.CodeFactPersistence,
			wantHTTPStatus: httpStatusBadGateway, wantErrCode: errorCodeUpstreamTransport,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
					return nil, tc.providerErr
				},
			}
			var gotResult contractfacts.Result
			f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
				gotResult = result
				return tc.finalizeErr
			}
			if tc.cancel {
				cancel()
			}
			sink := &sinkRecorder{}

			outcome, err := f.svc.Stream(ctx, fixtureRequest(true), sink)
			if !contractinference.IsCode(err, tc.wantCode) {
				t.Fatalf("err = %v, want %s", err, tc.wantCode)
			}
			if outcome.Started {
				t.Fatal("Started must be false before sink.Start")
			}
			if gotResult.Status != "error" || gotResult.ErrorCode != tc.wantErrCode ||
				gotResult.HTTPStatus != tc.wantHTTPStatus {
				t.Fatalf("finalized result = %#v, want error/%s/%d", gotResult, tc.wantErrCode, tc.wantHTTPStatus)
			}
			if !reflect.DeepEqual(outcome.Facts, gotResult) {
				t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
			}
		})
	}
}

func TestNilDependenciesDoNotPanic(t *testing.T) {
	successProvider := func() *contractprovider.MockProvider {
		return &contractprovider.MockProvider{
			ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
				return &contractprovider.ChatResponse{Body: []byte(`{"usage":{"prompt_tokens":1}}`), HTTPStatus: httpStatusOK}, nil
			},
			ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("data: [DONE]\n\n")), nil
			},
		}
	}

	t.Run("nil routing", func(t *testing.T) {
		f := newFixture()
		f.provider = successProvider()
		svc := NewService(nil, f.resolver, f.facts, f.observer)
		if _, err := svc.Complete(context.Background(), fixtureRequest(false)); !contractinference.IsCode(err, contractinference.CodeUnknownAlias) {
			t.Fatalf("Complete err = %v, want unknown_alias", err)
		}
		if _, err := svc.Stream(context.Background(), fixtureRequest(true), &sinkRecorder{}); !contractinference.IsCode(err, contractinference.CodeUnknownAlias) {
			t.Fatalf("Stream err = %v, want unknown_alias", err)
		}
		if len(f.resolveNames) != 0 || len(f.streamResults) != 0 || f.nonStreamCalls != 0 ||
			len(f.observer.completed) != 0 || len(f.observer.failed) != 0 {
			t.Fatal("nil routing must not resolve provider, finalize facts or notify observer")
		}
	})

	t.Run("nil providers", func(t *testing.T) {
		f := newFixture()
		svc := NewService(f.routing, nil, f.facts, f.observer)
		if _, err := svc.Complete(context.Background(), fixtureRequest(false)); !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, errProvidersNotConfigured) {
			t.Fatalf("Complete err = %v, want upstream with %v", err, errProvidersNotConfigured)
		}
		if _, err := svc.Stream(context.Background(), fixtureRequest(true), &sinkRecorder{}); !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, errProvidersNotConfigured) {
			t.Fatalf("Stream err = %v, want upstream with %v", err, errProvidersNotConfigured)
		}
		if len(f.streamResults) != 1 || f.streamResults[0].ErrorCode != errorCodeUpstreamTransport ||
			f.streamResults[0].HTTPStatus != httpStatusBadGateway || f.streamResults[0].Usage.Source != "unknown" {
			t.Fatalf("stream facts = %+v, want error/502/upstream_transport_error/unknown", f.streamResults)
		}
		if len(f.observer.completed) != 2 || len(f.observer.failed) != 0 {
			t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
		}
	})

	t.Run("nil facts", func(t *testing.T) {
		f := newFixture()
		f.provider = successProvider()
		svc := NewService(f.routing, f.resolver, nil, f.observer)
		if _, err := svc.Complete(context.Background(), fixtureRequest(false)); !contractinference.IsCode(err, contractinference.CodeFactPersistence) || !errors.Is(err, errFactsNotConfigured) {
			t.Fatalf("Complete err = %v, want fact_persistence with %v", err, errFactsNotConfigured)
		}
		if _, err := svc.Stream(context.Background(), fixtureRequest(true), &sinkRecorder{}); !contractinference.IsCode(err, contractinference.CodeFactPersistence) || !errors.Is(err, errFactsNotConfigured) {
			t.Fatalf("Stream err = %v, want fact_persistence with %v", err, errFactsNotConfigured)
		}
		if len(f.observer.failed) != 2 || f.observer.failed[0].phase != phaseNonStream ||
			f.observer.failed[1].phase != phaseStream || len(f.observer.completed) != 0 {
			t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
		}
		for _, call := range f.observer.failed {
			if _, err := uuid.Parse(call.requestID); err != nil || call.requestID == "" {
				t.Fatalf("FactPersistenceFailed requestID = %q is not a UUID: %v", call.requestID, err)
			}
			if _, err := uuid.Parse(call.attemptID); err != nil || call.attemptID == "" {
				t.Fatalf("FactPersistenceFailed attemptID = %q is not a UUID: %v", call.attemptID, err)
			}
		}
	})

	t.Run("nil observer is no-op", func(t *testing.T) {
		f := newFixture()
		f.provider = successProvider()
		svc := NewService(f.routing, f.resolver, f.facts, nil)
		if resp, err := svc.Complete(context.Background(), fixtureRequest(false)); err != nil || resp.HTTPStatus != httpStatusOK {
			t.Fatalf("Complete with nil observer = (%+v, %v)", resp, err)
		}
		sink := &sinkRecorder{}
		if outcome, err := svc.Stream(context.Background(), fixtureRequest(true), sink); err != nil || !outcome.Started {
			t.Fatalf("Stream with nil observer = (%+v, %v)", outcome, err)
		}
		if len(f.observer.completed) != 0 || len(f.observer.failed) != 0 {
			t.Fatal("configured observer should not be called when nil observer was injected")
		}
	})

	t.Run("resolve returns nil,true", func(t *testing.T) {
		f := newFixture()
		resolver := &contractinference.MockProviderResolver{
			ResolveFunc: func(string) (contractprovider.Provider, bool) { return nil, true },
		}
		svc := NewService(f.routing, resolver, f.facts, f.observer)
		if _, err := svc.Complete(context.Background(), fixtureRequest(false)); !contractinference.IsCode(err, contractinference.CodeUpstream) {
			t.Fatalf("Complete err = %v, want upstream for (nil, true) provider", err)
		}
		if _, err := svc.Stream(context.Background(), fixtureRequest(true), &sinkRecorder{}); !contractinference.IsCode(err, contractinference.CodeUpstream) {
			t.Fatalf("Stream err = %v, want upstream for (nil, true) provider", err)
		}
		if len(f.streamResults) != 1 || f.streamResults[0].ErrorCode != errorCodeUpstreamTransport ||
			f.streamResults[0].HTTPStatus != httpStatusBadGateway || f.streamResults[0].Usage.Source != "unknown" {
			t.Fatalf("stream facts = %+v", f.streamResults)
		}
		if len(f.observer.completed) != 2 || len(f.observer.failed) != 0 {
			t.Fatalf("observer calls = %+v / %+v", f.observer.completed, f.observer.failed)
		}
	})
}

func TestStreamProviderReturnsStreamAndErrorClosesStream(t *testing.T) {
	stream := &closeTrackingReader{Reader: strings.NewReader("data: {\"choices\":[]}\n")}
	upstreamErr := errors.New("upstream status 502")
	f := newFixture()
	f.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return stream, upstreamErr
		},
	}
	var gotResult contractfacts.Result
	f.facts.FinalizeStreamFunc = func(_ context.Context, _ contractfacts.Request, result contractfacts.Result) error {
		gotResult = result
		return nil
	}
	sink := &sinkRecorder{}

	outcome, err := f.svc.Stream(context.Background(), fixtureRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, upstreamErr) {
		t.Fatalf("err = %v, want upstream with %v", err, upstreamErr)
	}
	if stream.closes != 1 || outcome.Started || sink.startCalls != 0 || sink.written.Len() != 0 {
		t.Fatalf("closes=%d outcome=%+v sink.StartCalls=%d written=%q", stream.closes, outcome, sink.startCalls, sink.written.String())
	}
	if gotResult.Status != "error" || gotResult.ErrorCode != errorCodeUpstreamTransport ||
		gotResult.HTTPStatus != httpStatusBadGateway || gotResult.Usage.Source != "unknown" {
		t.Fatalf("facts result = %#v, want error/502/upstream_transport_error/unknown", gotResult)
	}
	if !reflect.DeepEqual(outcome.Facts, gotResult) {
		t.Fatalf("outcome.Facts = %#v, want finalized %#v", outcome.Facts, gotResult)
	}
}

// TestDependencyBoundary guards the module's declared dependency boundary by
// parsing imports of every non-test Go source file in this package.
func TestDependencyBoundary(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import %s: %v", imp.Path.Value, err)
			}
			if path == "net/http" || strings.HasPrefix(path, "net/http/") ||
				strings.Contains(path, "prometheus") {
				t.Errorf("%s imports forbidden package %q", entry.Name(), path)
			}
			if strings.HasPrefix(path, "token-exchange/gateway/internal/") {
				allowed := strings.HasPrefix(path, "token-exchange/gateway/internal/contracts/") ||
					path == "token-exchange/gateway/internal/transport/sse"
				if !allowed {
					t.Errorf("%s imports internal package outside contracts and transport/sse: %q", entry.Name(), path)
				}
			}
		}
	}
}

var errUpstreamUnavailable = errors.New("upstream unavailable")

func TestCompleteProviderHealthObservation(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want contractprovider.ErrorKind
	}{
		{"success", nil, ""},
		{"http 5xx", contractprovider.NewError("tokenhub", contractprovider.KindHTTP5xx, 503, 0, errors.New("upstream status 503")), contractprovider.KindHTTP5xx},
		{"http 429", contractprovider.NewError("tokenhub", contractprovider.KindHTTP429, 429, time.Second, errors.New("upstream status 429")), contractprovider.KindHTTP429},
		{"timeout", contractprovider.NewError("tokenhub", contractprovider.KindTimeout, 0, 0, context.DeadlineExceeded), contractprovider.KindTimeout},
		{"canceled", contractprovider.NewError("tokenhub", contractprovider.KindCanceled, 0, 0, context.Canceled), contractprovider.KindCanceled},
		{"plain timeout", fmt.Errorf("read: %w", context.DeadlineExceeded), contractprovider.KindTimeout},
		{"unclassified", errors.New("unexpected failure"), contractprovider.KindUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.provider = &contractprovider.MockProvider{
				ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
					if tc.err != nil {
						return nil, tc.err
					}
					return &contractprovider.ChatResponse{Body: []byte(`{"usage":{"prompt_tokens":1,"completion_tokens":2}}`), HTTPStatus: 200}, nil
				},
			}
			_, _ = f.svc.Complete(context.Background(), fixtureRequest(false))
			f.observer.assertProviderHealth(t, providerHealthCall{"tokenhub", tc.want})
		})
	}
}

func TestStreamProviderHealthObservation(t *testing.T) {
	const chunk = "data: {\"choices\":[]}\n\n"
	cases := []struct {
		name         string
		streamFn     func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error)
		writeErr     error
		want         []providerHealthCall
	}{
		{
			name: "pre-first-chunk http 5xx",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return nil, contractprovider.NewError("tokenhub", contractprovider.KindHTTP5xx, 502, 0, errors.New("upstream status 502"))
			},
			want: []providerHealthCall{{"tokenhub", contractprovider.KindHTTP5xx}},
		},
		{
			name: "pre-first-chunk connection error",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return nil, contractprovider.NewError("tokenhub", contractprovider.KindConnection, 0, 0, errors.New("connection refused"))
			},
			want: []providerHealthCall{{"tokenhub", contractprovider.KindConnection}},
		},
		{
			name: "post-200 clean EOF",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(chunk)), nil
			},
			want: []providerHealthCall{{"tokenhub", ""}},
		},
		{
			name: "post-200 upstream disconnect",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return io.NopCloser(&errReader{err: io.ErrUnexpectedEOF}), nil
			},
			want: []providerHealthCall{{"tokenhub", contractprovider.KindStreamInterrupted}},
		},
		{
			name: "post-200 upstream timeout",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return io.NopCloser(&errReader{err: context.DeadlineExceeded}), nil
			},
			want: []providerHealthCall{{"tokenhub", contractprovider.KindTimeout}},
		},
		{
			name: "post-200 downstream write failure skipped",
			streamFn: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(chunk)), nil
			},
			writeErr: errors.New("client wire closed"),
			want:     nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.provider = &contractprovider.MockProvider{ChatCompletionsStreamFunc: tc.streamFn}
			sink := &sinkRecorder{writeErr: tc.writeErr}
			_, _ = f.svc.Stream(context.Background(), fixtureRequest(true), sink)
			f.observer.assertProviderHealth(t, tc.want...)
		})
	}
}
