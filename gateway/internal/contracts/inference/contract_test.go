package inference_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/contracts/facts"
	"token-exchange/gateway/internal/contracts/inference"
	"token-exchange/gateway/internal/contracts/provider"
)

var (
	_ inference.Service          = (*inference.MockService)(nil)
	_ inference.Service          = (*serviceStub)(nil)
	_ inference.Observer         = (*inference.MockObserver)(nil)
	_ inference.Observer         = (*observerStub)(nil)
	_ inference.ProviderResolver = (*inference.MockProviderResolver)(nil)
	_ inference.ProviderResolver = (*resolverStub)(nil)
	_ inference.StreamSink       = (*sinkStub)(nil)
	_ inference.StreamSink       = (*inference.MockStreamSink)(nil)
	_ provider.Provider          = (*providerStub)(nil)
)

type serviceStub struct {
	complete func(context.Context, inference.Request) (inference.Response, error)
	stream   func(context.Context, inference.Request, inference.StreamSink) (inference.StreamOutcome, error)
}

func (s *serviceStub) Complete(ctx context.Context, req inference.Request) (inference.Response, error) {
	return s.complete(ctx, req)
}

func (s *serviceStub) Stream(ctx context.Context, req inference.Request, sink inference.StreamSink) (inference.StreamOutcome, error) {
	return s.stream(ctx, req, sink)
}

type observerStub struct {
	completed           func(string, string, string, time.Duration, facts.Usage)
	failed              func(string, string, string, string, string, error)
	providerRequestDone func(string, provider.ErrorKind)
}

func (o *observerStub) RequestCompleted(modelAlias, providerName, status string, duration time.Duration, usage facts.Usage) {
	o.completed(modelAlias, providerName, status, duration, usage)
}

func (o *observerStub) FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase string, err error) {
	o.failed(requestID, attemptID, modelAlias, providerName, phase, err)
}

func (o *observerStub) ProviderRequestCompleted(providerName string, kind provider.ErrorKind) {
	o.providerRequestDone(providerName, kind)
}

type resolverStub struct {
	resolve func(string) (provider.Provider, bool)
}

func (r *resolverStub) Resolve(name string) (provider.Provider, bool) { return r.resolve(name) }

type providerStub struct{}

func (*providerStub) Name() string { return "tokenhub" }
func (*providerStub) ChatCompletions(context.Context, provider.ChatRequest) (*provider.ChatResponse, error) {
	return nil, nil
}
func (*providerStub) ChatCompletionsStream(context.Context, provider.ChatRequest) (io.ReadCloser, error) {
	return nil, nil
}

type sinkStub struct {
	data    bytes.Buffer
	starts  int
	started bool
	flushed int
	err     error
}

func (s *sinkStub) Start() {
	s.starts++
	s.started = true
}

func (s *sinkStub) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	return s.data.Write(p)
}

func (s *sinkStub) Flush() { s.flushed++ }

type caller struct{ svc inference.Service }

func (c caller) complete(ctx context.Context, req inference.Request) (inference.Response, error) {
	return c.svc.Complete(ctx, req)
}

func (c caller) stream(ctx context.Context, req inference.Request, sink inference.StreamSink) (inference.StreamOutcome, error) {
	return c.svc.Stream(ctx, req, sink)
}

func fixtureRequest() inference.Request {
	return inference.Request{
		TenantID:   "tenant-1",
		UserID:     "user-1",
		APIKeyID:   "key-1",
		ModelAlias: "alias-1",
		Body:       []byte(`{"model":"alias-1"}`),
		Stream:     false,
		StartedAt:  time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
	}
}

func fixtureUsage() facts.Usage {
	prompt := int64(11)
	return facts.Usage{
		Details:      json.RawMessage(`{"prompt_tokens":11}`),
		Source:       "actual",
		PromptTokens: &prompt,
	}
}

func fixtureFacts() facts.Result {
	return facts.Result{Status: "success", HTTPStatus: 200, LatencyMs: 42, Usage: fixtureUsage()}
}

func assertPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected explicit panic %q, got none", want)
		}
		if got, ok := r.(string); !ok || got != want {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	fn()
}

func TestMockServiceCompleteForwardsRequestAndResponse(t *testing.T) {
	type ctxKey string
	key := ctxKey("trace")
	ctx := context.WithValue(context.Background(), key, "complete")
	req := fixtureRequest()
	want := inference.Response{
		HTTPStatus: 200,
		Body:       []byte(`{"id":"1"}`),
		Usage:      fixtureUsage(),
		Facts:      fixtureFacts(),
	}

	var gotCtx context.Context
	var gotReq inference.Request
	called := 0
	mock := &inference.MockService{
		CompleteFunc: func(c context.Context, r inference.Request) (inference.Response, error) {
			called++
			gotCtx, gotReq = c, r
			return want, nil
		},
	}

	got, err := (caller{svc: mock}).complete(ctx, req)
	if err != nil {
		t.Fatalf("Complete returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("Complete called %d times, want 1", called)
	}
	if gotCtx.Value(key) != "complete" {
		t.Error("context was not forwarded")
	}
	if !reflect.DeepEqual(gotReq, req) {
		t.Errorf("request mismatch:\n got %+v\nwant %+v", gotReq, req)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("response mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestMockServiceCompletePropagatesErrorCodes(t *testing.T) {
	cause := errors.New("underlying failure")
	for _, code := range []string{
		inference.CodeUnknownAlias,
		inference.CodeUpstream,
		inference.CodeFactPersistence,
		inference.CodeClientCancelled,
	} {
		t.Run(code, func(t *testing.T) {
			mock := &inference.MockService{
				CompleteFunc: func(context.Context, inference.Request) (inference.Response, error) {
					return inference.Response{}, &inference.Error{Code: code, Cause: cause}
				},
			}
			_, err := (caller{svc: mock}).complete(context.Background(), fixtureRequest())
			if !inference.IsCode(err, code) {
				t.Fatalf("IsCode(%v, %q) = false", err, code)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("cause was not unwrapped: %v", err)
			}
			var appErr *inference.Error
			if !errors.As(err, &appErr) || appErr.Code != code {
				t.Fatalf("errors.As = (%+v, %v), want Code %q", appErr, err, code)
			}
		})
	}
}

func TestMockServiceCompleteUnconfiguredFailsExplicitly(t *testing.T) {
	_, err := (&inference.MockService{}).Complete(context.Background(), fixtureRequest())
	if err == nil || !strings.Contains(err.Error(), "Complete is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestMockServiceStreamForwardsRequestAndSink(t *testing.T) {
	type ctxKey string
	key := ctxKey("trace")
	ctx := context.WithValue(context.Background(), key, "stream")
	req := fixtureRequest()
	req.Stream = true
	want := inference.StreamOutcome{Started: true, Facts: fixtureFacts()}
	sink := &sinkStub{}

	var gotCtx context.Context
	var gotReq inference.Request
	var gotSink inference.StreamSink
	called := 0
	mock := &inference.MockService{
		StreamFunc: func(c context.Context, r inference.Request, s inference.StreamSink) (inference.StreamOutcome, error) {
			called++
			gotCtx, gotReq, gotSink = c, r, s
			s.Start()
			if _, err := s.Write([]byte("data: {}\n\n")); err != nil {
				return inference.StreamOutcome{Started: true}, err
			}
			s.Flush()
			return want, nil
		},
	}

	got, err := (caller{svc: mock}).stream(ctx, req, sink)
	if err != nil {
		t.Fatalf("Stream returned error: %v", err)
	}
	if called != 1 {
		t.Fatalf("Stream called %d times, want 1", called)
	}
	if gotCtx.Value(key) != "stream" {
		t.Error("context was not forwarded")
	}
	if !reflect.DeepEqual(gotReq, req) || gotSink != sink {
		t.Errorf("request/sink mismatch: req=%+v sink=%v", gotReq, gotSink)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("outcome mismatch:\n got %+v\nwant %+v", got, want)
	}
	if sink.starts != 1 || !sink.started {
		t.Errorf("sink Start calls = %d, started = %v, want 1/true", sink.starts, sink.started)
	}
	if sink.data.String() != "data: {}\n\n" || sink.flushed != 1 {
		t.Errorf("sink writes = %q, flushes = %d", sink.data.String(), sink.flushed)
	}
}

func TestMockServiceStreamPropagatesErrorCodes(t *testing.T) {
	cause := errors.New("commit facts: connection lost")
	for _, code := range []string{
		inference.CodeUpstream,
		inference.CodeFactPersistence,
		inference.CodeClientCancelled,
	} {
		t.Run(code, func(t *testing.T) {
			mock := &inference.MockService{
				StreamFunc: func(context.Context, inference.Request, inference.StreamSink) (inference.StreamOutcome, error) {
					return inference.StreamOutcome{Started: true, Facts: fixtureFacts()},
						&inference.Error{Code: code, Cause: cause}
				},
			}
			outcome, err := (caller{svc: mock}).stream(context.Background(), fixtureRequest(), &sinkStub{})
			if !inference.IsCode(err, code) || !errors.Is(err, cause) {
				t.Fatalf("returned error = %v, want %s with cause", err, code)
			}
			if !outcome.Started || outcome.Facts.Status != "success" {
				t.Fatalf("outcome = %+v, want Started and Facts preserved", outcome)
			}
		})
	}
}

func TestStreamOutcomeStartedSemantics(t *testing.T) {
	t.Run("headers committed then first Write fails", func(t *testing.T) {
		writeErr := errors.New("broken pipe")
		mock := &inference.MockService{
			StreamFunc: func(_ context.Context, _ inference.Request, sink inference.StreamSink) (inference.StreamOutcome, error) {
				// HTTP 200 headers are committed before the first Write; that Write fails.
				_, err := sink.Write([]byte("data: {}\n\n"))
				return inference.StreamOutcome{Started: true, Facts: fixtureFacts()},
					&inference.Error{Code: inference.CodeUpstream, Cause: err}
			},
		}
		sink := &sinkStub{err: writeErr}
		outcome, err := (caller{svc: mock}).stream(context.Background(), fixtureRequest(), sink)
		if !inference.IsCode(err, inference.CodeUpstream) || !errors.Is(err, writeErr) {
			t.Fatalf("terminal error = %v, want upstream with write cause", err)
		}
		if !outcome.Started {
			t.Fatal("Started must be true after headers are committed even when the first Write fails")
		}
		if sink.flushed != 0 || sink.data.Len() != 0 {
			t.Errorf("sink unexpectedly wrote/flushed: %q %d", sink.data.String(), sink.flushed)
		}
	})

	t.Run("before headers committed", func(t *testing.T) {
		cause := errors.New("upstream status 502")
		mock := &inference.MockService{
			StreamFunc: func(context.Context, inference.Request, inference.StreamSink) (inference.StreamOutcome, error) {
				return inference.StreamOutcome{}, &inference.Error{Code: inference.CodeUpstream, Cause: cause}
			},
		}
		outcome, err := (caller{svc: mock}).stream(context.Background(), fixtureRequest(), &sinkStub{})
		if outcome.Started {
			t.Fatal("Started must be false before streaming headers are committed")
		}
		if !inference.IsCode(err, inference.CodeUpstream) || !errors.Is(err, cause) {
			t.Fatalf("terminal error = %v, want upstream with cause", err)
		}
	})
}

func TestMockStreamSinkRecordsCallsAndHooks(t *testing.T) {
	sink := &inference.MockStreamSink{}
	sink.Start()
	chunk1 := []byte("data: one\n\n")
	chunk2 := []byte("data: two\n\n")
	if n, err := sink.Write(chunk1); err != nil || n != len(chunk1) {
		t.Fatalf("default Write = (%d, %v)", n, err)
	}
	if n, err := sink.Write(chunk2); err != nil || n != len(chunk2) {
		t.Fatalf("default Write = (%d, %v)", n, err)
	}
	sink.Flush()
	wantWritten := append(append([]byte(nil), chunk1...), chunk2...)
	if sink.StartCalls != 1 || !sink.Started || sink.WriteCalls != 2 || sink.FlushCalls != 1 ||
		string(sink.Written) != string(wantWritten) {
		t.Fatalf("recorded calls = Start:%d Started:%v Write:%d Flush:%d Written:%q",
			sink.StartCalls, sink.Started, sink.WriteCalls, sink.FlushCalls, sink.Written)
	}

	writeErr := errors.New("write failed")
	var hookStarts, hookFlushes int
	hooked := &inference.MockStreamSink{
		StartFunc: func() { hookStarts++ },
		WriteFunc: func([]byte) (int, error) { return 0, writeErr },
		FlushFunc: func() { hookFlushes++ },
	}
	hooked.Start()
	if n, err := hooked.Write([]byte("data: {}\n\n")); n != 0 || !errors.Is(err, writeErr) {
		t.Fatalf("hooked Write = (%d, %v), want writeErr", n, err)
	}
	hooked.Flush()
	if hooked.StartCalls != 1 || !hooked.Started || hookStarts != 1 ||
		hooked.WriteCalls != 1 || hooked.FlushCalls != 1 || hookFlushes != 1 || len(hooked.Written) != 0 {
		t.Fatalf("hooked calls = Start:%d/%d Started:%v Write:%d Flush:%d/%d Written:%q",
			hooked.StartCalls, hookStarts, hooked.Started, hooked.WriteCalls, hooked.FlushCalls, hookFlushes, hooked.Written)
	}
}

func TestStreamStartOrderingAndStartedSemantics(t *testing.T) {
	t.Run("Start after upstream available and cancellation check", func(t *testing.T) {
		writeErr := errors.New("broken pipe")
		sink := &inference.MockStreamSink{
			WriteFunc: func([]byte) (int, error) { return 0, writeErr },
		}
		mock := &inference.MockService{
			StreamFunc: func(ctx context.Context, _ inference.Request, s inference.StreamSink) (inference.StreamOutcome, error) {
				if ctx.Err() != nil {
					return inference.StreamOutcome{}, &inference.Error{Code: inference.CodeClientCancelled, Cause: ctx.Err()}
				}
				// Upstream stream is available and cancellation has been checked.
				s.Start()
				_, err := s.Write([]byte("data: {}\n\n"))
				return inference.StreamOutcome{Started: true, Facts: fixtureFacts()},
					&inference.Error{Code: inference.CodeUpstream, Cause: err}
			},
		}
		outcome, err := (caller{svc: mock}).stream(context.Background(), fixtureRequest(), sink)
		if !inference.IsCode(err, inference.CodeUpstream) || !errors.Is(err, writeErr) {
			t.Fatalf("terminal error = %v, want upstream with write cause", err)
		}
		if !outcome.Started || sink.StartCalls != 1 || !sink.Started || sink.WriteCalls != 1 || sink.FlushCalls != 0 {
			t.Fatalf("outcome.Started=%v sink=Start:%d Started:%v Write:%d Flush:%d",
				outcome.Started, sink.StartCalls, sink.Started, sink.WriteCalls, sink.FlushCalls)
		}
	})

	t.Run("no Start when cancelled before upstream stream", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		sink := &inference.MockStreamSink{}
		mock := &inference.MockService{
			StreamFunc: func(c context.Context, _ inference.Request, _ inference.StreamSink) (inference.StreamOutcome, error) {
				if c.Err() != nil {
					return inference.StreamOutcome{}, &inference.Error{Code: inference.CodeClientCancelled, Cause: c.Err()}
				}
				panic("Start must not be called without an available upstream stream and passed cancellation check")
			},
		}
		outcome, err := (caller{svc: mock}).stream(ctx, fixtureRequest(), sink)
		if !inference.IsCode(err, inference.CodeClientCancelled) {
			t.Fatalf("terminal error = %v, want client_cancelled", err)
		}
		if outcome.Started || sink.StartCalls != 0 || sink.Started {
			t.Fatalf("Started/StartCalls must be false/0: outcome=%+v sink.StartCalls=%d", outcome, sink.StartCalls)
		}
	})
}

func TestMockServiceStreamUnconfiguredFailsExplicitly(t *testing.T) {
	_, err := (&inference.MockService{}).Stream(context.Background(), fixtureRequest(), &sinkStub{})
	if err == nil || !strings.Contains(err.Error(), "Stream is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestErrorSemantics(t *testing.T) {
	cause := errors.New("no rows")
	withCause := &inference.Error{Code: inference.CodeUnknownAlias, Cause: cause}
	if got, want := withCause.Error(), "inference error: unknown_alias: no rows"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	withoutCause := &inference.Error{Code: inference.CodeUpstream}
	if got, want := withoutCause.Error(), "inference error: upstream"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	wrapped := fmt.Errorf("complete: %w", withCause)
	if !errors.Is(wrapped, cause) || !inference.IsCode(wrapped, inference.CodeUnknownAlias) {
		t.Fatal("wrapped error must expose both cause and code")
	}
	if inference.IsCode(wrapped, inference.CodeUpstream) {
		t.Fatal("wrong code must not match")
	}
	if inference.IsCode(errors.New("inference error: unknown_alias: no rows"), inference.CodeUnknownAlias) {
		t.Fatal("an equal-text plain error must not be mistaken for *Error")
	}
}

func TestMockObserverForwardsAndPanicsWhenUnconfigured(t *testing.T) {
	usage := fixtureUsage()
	duration := 120 * time.Millisecond
	failure := errors.New("commit facts")
	var gotRequestID, gotAttemptID, gotAlias, gotProvider, gotStatus, gotPhase string
	var gotDuration time.Duration
	var gotUsage facts.Usage
	var gotErr error
	var gotProviderName string
	var gotKind provider.ErrorKind
	providerCalls := 0
	mock := &inference.MockObserver{
		RequestCompletedFunc: func(alias, providerName, status string, d time.Duration, u facts.Usage) {
			gotAlias, gotProvider, gotStatus, gotDuration, gotUsage = alias, providerName, status, d, u
		},
		FactPersistenceFailedFunc: func(requestID, attemptID, alias, providerName, phase string, err error) {
			gotRequestID, gotAttemptID, gotAlias, gotProvider, gotPhase, gotErr = requestID, attemptID, alias, providerName, phase, err
		},
		ProviderRequestCompletedFunc: func(providerName string, kind provider.ErrorKind) {
			providerCalls++
			gotProviderName, gotKind = providerName, kind
		},
	}
	mock.RequestCompleted("alias-1", "tokenhub", "success", duration, usage)
	if gotAlias != "alias-1" || gotProvider != "tokenhub" || gotStatus != "success" ||
		gotDuration != duration || !reflect.DeepEqual(gotUsage, usage) {
		t.Errorf("RequestCompleted args mismatch: %q %q %q %v %+v", gotAlias, gotProvider, gotStatus, gotDuration, gotUsage)
	}
	mock.FactPersistenceFailed("req-1", "att-1", "alias-1", "tokenhub", "finalize", failure)
	if gotRequestID != "req-1" || gotAttemptID != "att-1" || gotAlias != "alias-1" ||
		gotProvider != "tokenhub" || gotPhase != "finalize" || !errors.Is(gotErr, failure) {
		t.Errorf("FactPersistenceFailed args mismatch: %q %q %q %q %q %v",
			gotRequestID, gotAttemptID, gotAlias, gotProvider, gotPhase, gotErr)
	}
	mock.ProviderRequestCompleted("tokenhub", provider.KindHTTP5xx)
	if providerCalls != 1 || gotProviderName != "tokenhub" || gotKind != provider.KindHTTP5xx {
		t.Errorf("ProviderRequestCompleted args mismatch: calls=%d provider=%q kind=%q",
			providerCalls, gotProviderName, gotKind)
	}

	assertPanic(t, "RequestCompleted is not configured", func() {
		(&inference.MockObserver{}).RequestCompleted("a", "p", "success", 0, usage)
	})
	assertPanic(t, "FactPersistenceFailed is not configured", func() {
		(&inference.MockObserver{}).FactPersistenceFailed("req-1", "att-1", "a", "p", "finalize", failure)
	})
	assertPanic(t, "ProviderRequestCompleted is not configured", func() {
		(&inference.MockObserver{}).ProviderRequestCompleted("tokenhub", "")
	})
}

func TestProviderRequestCompletedObservation(t *testing.T) {
	cases := []struct {
		name string
		kind provider.ErrorKind
	}{
		{"success", ""},
		{"http_4xx", provider.KindHTTP4xx},
		{"http_429", provider.KindHTTP429},
		{"http_5xx", provider.KindHTTP5xx},
		{"timeout", provider.KindTimeout},
		{"connection", provider.KindConnection},
		{"canceled", provider.KindCanceled},
		{"stream_interrupted", provider.KindStreamInterrupted},
		{"unknown", provider.KindUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotProvider string
			var gotKind provider.ErrorKind
			calls := 0
			mock := &inference.MockObserver{
				ProviderRequestCompletedFunc: func(providerName string, kind provider.ErrorKind) {
					calls++
					gotProvider, gotKind = providerName, kind
				},
			}
			var observer inference.Observer = mock
			observer.ProviderRequestCompleted("tokenhub", tc.kind)
			if calls != 1 || gotProvider != "tokenhub" || gotKind != tc.kind {
				t.Fatalf("ProviderRequestCompleted = (calls=%d, provider=%q, kind=%q), want (1, tokenhub, %q)",
					calls, gotProvider, gotKind, tc.kind)
			}
		})
	}
}

func TestMockProviderResolverForwardsAndPanicsWhenUnconfigured(t *testing.T) {
	wantProvider := &providerStub{}
	resolver := &inference.MockProviderResolver{
		ResolveFunc: func(name string) (provider.Provider, bool) {
			if name == "tokenhub" {
				return wantProvider, true
			}
			return nil, false
		},
	}
	got, ok := resolver.Resolve("tokenhub")
	if !ok || got != wantProvider {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want configured provider", got, ok)
	}
	if got, ok := resolver.Resolve("unknown"); ok || got != nil {
		t.Fatalf("Resolve(unknown) = (%v, %v), want (nil, false)", got, ok)
	}
	assertPanic(t, "Resolve is not configured", func() {
		(&inference.MockProviderResolver{}).Resolve("tokenhub")
	})
}

func TestProviderSideThroughInterfaces(t *testing.T) {
	var observedStatus, failedRequestID, failedAttemptID, failedPhase string
	var observedProvider string
	var observedKind provider.ErrorKind
	providerObservations := 0
	observer := &observerStub{
		completed: func(_, _, status string, _ time.Duration, _ facts.Usage) { observedStatus = status },
		failed: func(requestID, attemptID, _, _, phase string, _ error) {
			failedRequestID, failedAttemptID, failedPhase = requestID, attemptID, phase
		},
		providerRequestDone: func(providerName string, kind provider.ErrorKind) {
			providerObservations++
			observedProvider, observedKind = providerName, kind
		},
	}
	resolver := &resolverStub{resolve: func(name string) (provider.Provider, bool) {
		if name == "tokenhub" {
			return &providerStub{}, true
		}
		return nil, false
	}}
	sink := &sinkStub{}
	svc := &serviceStub{
		complete: func(_ context.Context, req inference.Request) (inference.Response, error) {
			if _, ok := resolver.Resolve("tokenhub"); !ok {
				observer.ProviderRequestCompleted("tokenhub", provider.KindUnknown)
				return inference.Response{}, &inference.Error{Code: inference.CodeUpstream}
			}
			observer.ProviderRequestCompleted("tokenhub", "")
			return inference.Response{HTTPStatus: 200, Body: []byte("ok"), Usage: fixtureUsage(), Facts: fixtureFacts()}, nil
		},
		stream: func(_ context.Context, _ inference.Request, s inference.StreamSink) (inference.StreamOutcome, error) {
			s.Start()
			if _, err := s.Write([]byte("data: {}\n\n")); err != nil {
				observer.ProviderRequestCompleted("tokenhub", provider.KindStreamInterrupted)
				return inference.StreamOutcome{Started: true}, err
			}
			s.Flush()
			observer.ProviderRequestCompleted("tokenhub", "")
			observer.FactPersistenceFailed("req-1", "att-1", "alias-1", "tokenhub", "finalize", errors.New("db down"))
			return inference.StreamOutcome{Started: true, Facts: fixtureFacts()}, nil
		},
	}

	c := caller{svc: svc}
	resp, err := c.complete(context.Background(), fixtureRequest())
	if err != nil || resp.HTTPStatus != 200 || string(resp.Body) != "ok" {
		t.Fatalf("Complete = (%+v, %v), want 200 ok", resp, err)
	}
	observer.RequestCompleted("alias-1", "tokenhub", "success", time.Second, resp.Usage)
	if observedStatus != "success" {
		t.Errorf("observed status = %q, want success", observedStatus)
	}
	if providerObservations != 1 || observedProvider != "tokenhub" || observedKind != "" {
		t.Errorf("complete provider observation = (calls=%d, provider=%q, kind=%q), want success",
			providerObservations, observedProvider, observedKind)
	}

	req := fixtureRequest()
	req.Stream = true
	outcome, err := c.stream(context.Background(), req, sink)
	if err != nil || !outcome.Started || sink.data.String() != "data: {}\n\n" || sink.flushed != 1 {
		t.Fatalf("Stream = (%+v, %v), sink = %q", outcome, err, sink.data.String())
	}
	if failedRequestID != "req-1" || failedAttemptID != "att-1" || failedPhase != "finalize" {
		t.Errorf("FactPersistenceFailed ids/phase = %q %q %q, want req-1 att-1 finalize",
			failedRequestID, failedAttemptID, failedPhase)
	}
	if providerObservations != 2 || observedProvider != "tokenhub" || observedKind != "" {
		t.Errorf("stream provider observation = (calls=%d, provider=%q, kind=%q), want success",
			providerObservations, observedProvider, observedKind)
	}
}

type fieldSpec struct {
	name string
	typ  reflect.Type
}

func TestContractShape(t *testing.T) {
	stringType := reflect.TypeOf("")
	bytesType := reflect.TypeOf([]byte(nil))
	boolType := reflect.TypeOf(false)
	intType := reflect.TypeOf(0)
	timeType := reflect.TypeOf(time.Time{})
	usageType := reflect.TypeOf(facts.Usage{})
	resultType := reflect.TypeOf(facts.Result{})

	cases := []struct {
		name string
		typ  reflect.Type
		want []fieldSpec
	}{
		{
			name: "Request",
			typ:  reflect.TypeOf(inference.Request{}),
			want: []fieldSpec{
				{"TenantID", stringType}, {"UserID", stringType}, {"APIKeyID", stringType},
				{"ModelAlias", stringType}, {"Body", bytesType}, {"Stream", boolType}, {"StartedAt", timeType},
			},
		},
		{
			name: "Response",
			typ:  reflect.TypeOf(inference.Response{}),
			want: []fieldSpec{
				{"HTTPStatus", intType}, {"Body", bytesType}, {"Usage", usageType}, {"Facts", resultType},
			},
		},
		{
			name: "StreamOutcome",
			typ:  reflect.TypeOf(inference.StreamOutcome{}),
			want: []fieldSpec{
				{"Started", boolType}, {"Facts", resultType},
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

	for _, tc := range []struct {
		name string
		typ  reflect.Type
		want []string
	}{
		{"Service", reflect.TypeOf((*inference.Service)(nil)).Elem(), []string{"Complete", "Stream"}},
		{"StreamSink", reflect.TypeOf((*inference.StreamSink)(nil)).Elem(), []string{"Start", "Write", "Flush"}},
		{"ProviderResolver", reflect.TypeOf((*inference.ProviderResolver)(nil)).Elem(), []string{"Resolve"}},
		{"Observer", reflect.TypeOf((*inference.Observer)(nil)).Elem(), []string{"RequestCompleted", "FactPersistenceFailed", "ProviderRequestCompleted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.typ.NumMethod(); got != len(tc.want) {
				t.Fatalf("method count = %d, want %d", got, len(tc.want))
			}
			for _, name := range tc.want {
				if _, ok := tc.typ.MethodByName(name); !ok {
					t.Errorf("missing method %s", name)
				}
			}
		})
	}

	providerCompleted, ok := reflect.TypeOf((*inference.Observer)(nil)).Elem().MethodByName("ProviderRequestCompleted")
	if !ok {
		t.Fatal("Observer is missing ProviderRequestCompleted")
	}
	if providerCompleted.Type.NumIn() != 2 || providerCompleted.Type.NumOut() != 0 ||
		providerCompleted.Type.In(0) != stringType ||
		providerCompleted.Type.In(1) != reflect.TypeOf(provider.ErrorKind("")) {
		t.Errorf("ProviderRequestCompleted signature = %s, want (string, provider.ErrorKind)", providerCompleted.Type)
	}

	codes := map[string]string{
		"unknown_alias":    inference.CodeUnknownAlias,
		"upstream":         inference.CodeUpstream,
		"fact_persistence": inference.CodeFactPersistence,
		"client_cancelled": inference.CodeClientCancelled,
	}
	for want, got := range codes {
		if got != want {
			t.Errorf("code = %q, want %q", got, want)
		}
	}
}
