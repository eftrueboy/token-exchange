package inference_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	contractrouting "token-exchange/gateway/internal/contracts/routing"
	moduleinference "token-exchange/gateway/internal/modules/inference"
)

// Compile-time checks that the real provider and NewService match the shared
// inference contract exactly, and that standard contract mocks are usable.
var (
	_ contractinference.Service = moduleinference.NewService(nil, nil, nil, nil)
	_ func(
		contractrouting.Service,
		contractinference.ProviderResolver,
		contractfacts.Service,
		contractinference.Observer,
	) contractinference.Service = moduleinference.NewService
	_ contractinference.Service          = (*contractinference.MockService)(nil)
	_ contractinference.Observer         = (*contractinference.MockObserver)(nil)
	_ contractinference.ProviderResolver = (*contractinference.MockProviderResolver)(nil)
	_ contractinference.StreamSink       = (*contractinference.MockStreamSink)(nil)
)

// caller depends only on the public contract, mirroring the HTTP adapter.
type caller struct{ svc contractinference.Service }

func (c caller) complete(ctx context.Context, req contractinference.Request) (contractinference.Response, error) {
	return c.svc.Complete(ctx, req)
}

func (c caller) stream(ctx context.Context, req contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
	return c.svc.Stream(ctx, req, sink)
}

func contractNormalizeUsage(raw json.RawMessage) contractfacts.Usage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return contractfacts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		preserved, _ := json.Marshal(map[string]string{"raw_payload": string(trimmed)})
		return contractfacts.Usage{Details: preserved, Source: "invalid"}
	}
	var prompt, completion *int64
	for key, target := range map[string]**int64{"prompt_tokens": &prompt, "completion_tokens": &completion} {
		value, ok := obj[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		var n int64
		if json.Unmarshal(value, &n) != nil || n < 0 {
			return contractfacts.Usage{Details: json.RawMessage(trimmed), Source: "invalid"}
		}
		*target = &n
	}
	if prompt == nil && completion == nil {
		return contractfacts.Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}
	normalized, _ := json.Marshal(obj)
	return contractfacts.Usage{Details: normalized, Source: "actual", PromptTokens: prompt, CompletionTokens: completion}
}

func contractRequest(stream bool) contractinference.Request {
	return contractinference.Request{
		TenantID:   "tenant-contract",
		UserID:     "user-contract",
		APIKeyID:   "key-contract",
		ModelAlias: "chat-default",
		Body:       []byte(`{"model":"chat-default","messages":[]}`),
		Stream:     stream,
		StartedAt:  time.Now(),
	}
}

type contractFailedCall struct {
	requestID, attemptID, phase string
}

type contractDeps struct {
	routing        *contractrouting.MockService
	resolver       *contractinference.MockProviderResolver
	facts          *contractfacts.MockService
	observer       *contractinference.MockObserver
	provider       *contractprovider.MockProvider
	completed      []string
	failed         []contractFailedCall
	providerHealth []contractprovider.ErrorKind
	results        []contractfacts.Result
	reqs           []contractfacts.Request
}

func newContractDeps() *contractDeps {
	d := &contractDeps{}
	d.routing = &contractrouting.MockService{
		LookupAliasFunc: func(_ context.Context, alias string) (contractrouting.Alias, error) {
			if alias != "chat-default" {
				return contractrouting.Alias{}, errors.New("unknown alias")
			}
			return contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}, nil
		},
	}
	d.resolver = &contractinference.MockProviderResolver{
		ResolveFunc: func(name string) (contractprovider.Provider, bool) {
			if name != "tokenhub" || d.provider == nil {
				return nil, false
			}
			return d.provider, true
		},
	}
	d.facts = &contractfacts.MockService{
		NormalizeUsageFunc: contractNormalizeUsage,
		FinalizeNonStreamFunc: func(_ context.Context, req contractfacts.Request, result contractfacts.Result) error {
			d.reqs = append(d.reqs, req)
			d.results = append(d.results, result)
			return nil
		},
		FinalizeStreamFunc: func(_ context.Context, req contractfacts.Request, result contractfacts.Result) error {
			d.reqs = append(d.reqs, req)
			d.results = append(d.results, result)
			return nil
		},
	}
	d.observer = &contractinference.MockObserver{
		RequestCompletedFunc: func(_, _, status string, _ time.Duration, _ contractfacts.Usage) {
			d.completed = append(d.completed, status)
		},
		FactPersistenceFailedFunc: func(requestID, attemptID, _, _, phase string, _ error) {
			d.failed = append(d.failed, contractFailedCall{requestID, attemptID, phase})
		},
		ProviderRequestCompletedFunc: func(_ string, kind contractprovider.ErrorKind) {
			d.providerHealth = append(d.providerHealth, kind)
		},
	}
	return d
}

func (d *contractDeps) service() contractinference.Service {
	return moduleinference.NewService(d.routing, d.resolver, d.facts, d.observer)
}

// TestRealProviderCompleteThroughContract calls the real NewService provider
// solely through contractinference.Service and the standard contract mocks.
func TestRealProviderCompleteThroughContract(t *testing.T) {
	d := newContractDeps()
	c := caller{svc: d.service()}

	const body = `{"id":"chat-1","usage":{"prompt_tokens":12,"completion_tokens":3}}`
	d.provider = &contractprovider.MockProvider{
		NameFunc: func() string { return "tokenhub" },
		ChatCompletionsFunc: func(_ context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			if req.UpstreamModel != "upstream-model" || !strings.Contains(string(req.Body), `"model":"upstream-model"`) {
				t.Errorf("upstream request not rewritten: %+v", req)
			}
			return &contractprovider.ChatResponse{Body: []byte(body), HTTPStatus: 200}, nil
		},
	}
	resp, err := c.complete(context.Background(), contractRequest(false))
	if err != nil {
		t.Fatalf("contract Complete error = %v", err)
	}
	if resp.HTTPStatus != 200 || string(resp.Body) != body || resp.Usage.Source != "actual" ||
		resp.Usage.PromptTokens == nil || *resp.Usage.PromptTokens != 12 {
		t.Fatalf("contract Complete response = %+v, want 200 with actual usage", resp)
	}
	if len(d.results) != 1 || d.results[0].Status != "success" || d.results[0].HTTPStatus != 200 {
		t.Fatalf("finalized results = %+v", d.results)
	}
	if !reflect.DeepEqual(d.completed, []string{"success"}) || len(d.failed) != 0 ||
		!reflect.DeepEqual(d.providerHealth, []contractprovider.ErrorKind{""}) {
		t.Fatalf("observer calls completed=%v failed=%v providerHealth=%v",
			d.completed, d.failed, d.providerHealth)
	}

	// Upstream error: unknown usage, error/502 facts, upstream code even when
	// fact finalization fails.
	upstreamErr := errors.New("upstream 502")
	d.provider = &contractprovider.MockProvider{
		ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			return nil, upstreamErr
		},
	}
	failErr := errors.New("db down")
	d.facts.FinalizeNonStreamFunc = func(_ context.Context, req contractfacts.Request, result contractfacts.Result) error {
		d.reqs = append(d.reqs, req)
		d.results = append(d.results, result)
		return failErr
	}
	_, err = c.complete(context.Background(), contractRequest(false))
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, upstreamErr) {
		t.Fatalf("contract Complete error = %v, want upstream with cause %v", err, upstreamErr)
	}
	if got := d.results[len(d.results)-1]; got.Status != "error" || got.HTTPStatus != 502 ||
		got.ErrorCode != "upstream_error" || got.Usage.Source != "unknown" {
		t.Fatalf("upstream error facts = %+v", got)
	}
	if !reflect.DeepEqual(d.completed, []string{"success", "error"}) || len(d.failed) != 1 ||
		d.failed[0].phase != "non_stream" ||
		!reflect.DeepEqual(d.providerHealth, []contractprovider.ErrorKind{"", contractprovider.KindUnknown}) {
		t.Fatalf("observer calls completed=%v failed=%v providerHealth=%v",
			d.completed, d.failed, d.providerHealth)
	}
	if last := d.reqs[len(d.reqs)-1]; d.failed[0].requestID != last.RequestID ||
		d.failed[0].attemptID != last.AttemptID || d.failed[0].requestID == "" ||
		d.failed[0].requestID == d.failed[0].attemptID {
		t.Fatalf("FactPersistenceFailed IDs = %s/%s, want finalized %s/%s",
			d.failed[0].requestID, d.failed[0].attemptID, last.RequestID, last.AttemptID)
	}

	// Success with fact persistence failure returns fact_persistence.
	d.provider = &contractprovider.MockProvider{
		ChatCompletionsFunc: func(context.Context, contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
			return &contractprovider.ChatResponse{Body: []byte(body), HTTPStatus: 200}, nil
		},
	}
	_, err = c.complete(context.Background(), contractRequest(false))
	if !contractinference.IsCode(err, contractinference.CodeFactPersistence) || !errors.Is(err, failErr) {
		t.Fatalf("contract Complete error = %v, want fact_persistence with %v", err, failErr)
	}
}

// TestRealProviderStreamThroughContract verifies Started ordering, pre-first
// chunk error codes, terminal classification and post-200 finalization failure
// through the standard MockStreamSink and MockObserver.
func TestRealProviderStreamThroughContract(t *testing.T) {
	d := newContractDeps()
	c := caller{svc: d.service()}
	const sse = "data: {\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n"
	d.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(_ context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
			var payload map[string]any
			if err := json.Unmarshal(req.Body, &payload); err != nil {
				t.Errorf("stream body invalid JSON: %v", err)
			}
			options, ok := payload["stream_options"].(map[string]any)
			if !ok || options["include_usage"] != true {
				t.Errorf("stream_options not injected: %s", req.Body)
			}
			return io.NopCloser(strings.NewReader(sse)), nil
		},
	}

	sink := &contractinference.MockStreamSink{}
	outcome, err := c.stream(context.Background(), contractRequest(true), sink)
	if err != nil {
		t.Fatalf("contract Stream error = %v", err)
	}
	if !outcome.Started || sink.StartCalls != 1 || !sink.Started ||
		string(sink.Written) != sse || sink.FlushCalls != 4 {
		t.Fatalf("outcome=%+v sink=Start:%d Started:%v Written:%q Flush:%d",
			outcome, sink.StartCalls, sink.Started, sink.Written, sink.FlushCalls)
	}
	if got := d.results[len(d.results)-1]; got.Status != "success" || got.Usage.Source != "actual" ||
		got.Usage.PromptTokens == nil || *got.Usage.PromptTokens != 2 {
		t.Fatalf("stream facts = %+v, want success with actual usage", got)
	}

	// Pre-first-chunk upstream error: no Start, upstream code, 502 facts.
	upstreamErr := errors.New("connection refused")
	d.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return nil, upstreamErr
		},
	}
	sink = &contractinference.MockStreamSink{}
	outcome, err = c.stream(context.Background(), contractRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeUpstream) || !errors.Is(err, upstreamErr) {
		t.Fatalf("pre-first-chunk error = %v, want upstream with cause", err)
	}
	if outcome.Started || sink.StartCalls != 0 || sink.WriteCalls != 0 {
		t.Fatalf("outcome=%+v sink=Start:%d Write:%d, want not started", outcome, sink.StartCalls, sink.WriteCalls)
	}
	if got := d.results[len(d.results)-1]; got.Status != "error" || got.HTTPStatus != 502 ||
		got.ErrorCode != "upstream_transport_error" || got.Usage.Source != "unknown" {
		t.Fatalf("pre-first-chunk facts = %+v", got)
	}

	// Pre-first-chunk cancellation: client_cancelled code and http_status=0.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sink = &contractinference.MockStreamSink{}
	outcome, err = c.stream(ctx, contractRequest(true), sink)
	if !contractinference.IsCode(err, contractinference.CodeClientCancelled) || outcome.Started || sink.StartCalls != 0 {
		t.Fatalf("cancellation outcome=%+v err=%v sink.StartCalls=%d", outcome, err, sink.StartCalls)
	}
	if got := d.results[len(d.results)-1]; got.ErrorCode != "client_cancelled" || got.HTTPStatus != 0 {
		t.Fatalf("cancellation facts = %+v, want http_status=0", got)
	}

	// Fact finalization failure after 200: observer notified, no error returned.
	d.provider = &contractprovider.MockProvider{
		ChatCompletionsStreamFunc: func(context.Context, contractprovider.ChatRequest) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(sse)), nil
		},
	}
	finalizeErr := errors.New("commit facts: db unavailable")
	d.facts.FinalizeStreamFunc = func(_ context.Context, req contractfacts.Request, _ contractfacts.Result) error {
		d.reqs = append(d.reqs, req)
		return finalizeErr
	}
	before := len(d.failed)
	sink = &contractinference.MockStreamSink{}
	outcome, err = c.stream(context.Background(), contractRequest(true), sink)
	if err != nil || !outcome.Started || string(sink.Written) != sse {
		t.Fatalf("post-200 finalization failure: outcome=%+v err=%v written=%q", outcome, err, sink.Written)
	}
	if len(d.failed) != before+1 {
		t.Fatalf("FactPersistenceFailed calls = %d, want %d", len(d.failed), before+1)
	}
	last := d.reqs[len(d.reqs)-1]
	got := d.failed[len(d.failed)-1]
	if got.phase != "stream" || got.requestID != last.RequestID || got.attemptID != last.AttemptID ||
		got.requestID == "" || got.requestID == got.attemptID {
		t.Fatalf("FactPersistenceFailed = %+v, want stream with finalized IDs %s/%s", got, last.RequestID, last.AttemptID)
	}
}
