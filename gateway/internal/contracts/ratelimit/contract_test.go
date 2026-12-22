package ratelimit_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/contracts/ratelimit"
)

var (
	_ ratelimit.Limiter = (*ratelimit.MockLimiter)(nil)
	_ ratelimit.Limiter = (*limiterStub)(nil)
)

type limiterStub struct {
	allow func(context.Context, string) (ratelimit.Decision, error)
}

func (s *limiterStub) Allow(ctx context.Context, subject string) (ratelimit.Decision, error) {
	return s.allow(ctx, subject)
}

// caller models a consumer applying the confirmed fail-open and 429-no-facts
// policies.
type caller struct{ limiter ratelimit.Limiter }

func (c caller) check(ctx context.Context, subject string) (allowed bool, status int, retryAfter int, failOpen bool, err error) {
	decision, err := c.limiter.Allow(ctx, subject)
	if err != nil {
		// Redis backend error: fail-open.
		return true, 0, 0, true, err
	}
	if !decision.Allowed {
		// HTTP 429: no request/usage facts are written.
		return false, http.StatusTooManyRequests, decision.RetryAfterSeconds(), false, nil
	}
	return true, 0, 0, false, nil
}

func TestDecisionRetryAfterSeconds(t *testing.T) {
	maxInt := int64(int(^uint(0) >> 1))
	wantMax := int64(math.MaxInt64)/int64(time.Second) + 1
	if wantMax > maxInt {
		wantMax = maxInt
	}
	cases := []struct {
		name string
		d    time.Duration
		want int
	}{
		{"zero", 0, 1},
		{"negative", -5 * time.Second, 1},
		{"sub-second", time.Nanosecond, 1},
		{"500ms", 500 * time.Millisecond, 1},
		{"exact second", time.Second, 1},
		{"just over second", time.Second + time.Nanosecond, 2},
		{"1500ms", 1500 * time.Millisecond, 2},
		{"exact two seconds", 2 * time.Second, 2},
		{"max duration", time.Duration(math.MaxInt64), int(wantMax)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (ratelimit.Decision{Allowed: false, RetryAfter: tc.d}).RetryAfterSeconds(); got != tc.want {
				t.Errorf("RetryAfterSeconds(%v) = %d, want %d", tc.d, got, tc.want)
			}
		})
	}
}

func TestMockLimiterForwardsSubjectAndDecision(t *testing.T) {
	type ctxKey string
	key := ctxKey("trace")
	ctx := context.WithValue(context.Background(), key, "allow")
	want := ratelimit.Decision{Allowed: true}

	var gotCtx context.Context
	var gotSubject string
	called := 0
	mock := &ratelimit.MockLimiter{
		AllowFunc: func(c context.Context, subject string) (ratelimit.Decision, error) {
			called++
			gotCtx, gotSubject = c, subject
			return want, nil
		},
	}

	allowed, status, retryAfter, failOpen, err := (caller{limiter: mock}).check(ctx, "key-1")
	if err != nil || !allowed || status != 0 || retryAfter != 0 || failOpen {
		t.Fatalf("check = (%v, %d, %d, %v, %v), want allowed", allowed, status, retryAfter, failOpen, err)
	}
	if called != 1 {
		t.Fatalf("Allow called %d times, want 1", called)
	}
	if gotCtx.Value(key) != "allow" {
		t.Error("context was not forwarded")
	}
	if gotSubject != "key-1" {
		t.Errorf("subject = %q, want server-side APIKeyID %q", gotSubject, "key-1")
	}
}

func TestMockLimiterDeniedDecisionMapsTo429WithoutFacts(t *testing.T) {
	mock := &ratelimit.MockLimiter{
		AllowFunc: func(context.Context, string) (ratelimit.Decision, error) {
			return ratelimit.Decision{Allowed: false, RetryAfter: 1500 * time.Millisecond}, nil
		},
	}
	allowed, status, retryAfter, failOpen, err := (caller{limiter: mock}).check(context.Background(), "key-1")
	factsWritten := allowed
	if err != nil || allowed || status != http.StatusTooManyRequests || retryAfter != 2 || failOpen {
		t.Fatalf("check = (%v, %d, %d, %v, %v), want 429 with RetryAfter 2s",
			allowed, status, retryAfter, failOpen, err)
	}
	if factsWritten {
		t.Fatal("HTTP 429 must not write request/usage facts")
	}
}

func TestMockLimiterBackendErrorFailOpen(t *testing.T) {
	backendErr := errors.New("redis timeout")
	mock := &ratelimit.MockLimiter{
		AllowFunc: func(context.Context, string) (ratelimit.Decision, error) {
			return ratelimit.Decision{}, backendErr
		},
	}
	allowed, status, retryAfter, failOpen, err := (caller{limiter: mock}).check(context.Background(), "key-1")
	if !allowed || !failOpen || status != 0 || retryAfter != 0 || !errors.Is(err, backendErr) {
		t.Fatalf("check = (%v, %d, %d, %v, %v), want fail-open with backend error",
			allowed, status, retryAfter, failOpen, err)
	}
}

func TestMockLimiterUnconfiguredFailsExplicitly(t *testing.T) {
	_, err := (&ratelimit.MockLimiter{}).Allow(context.Background(), "key-1")
	if err == nil || !strings.Contains(err.Error(), "Allow is not configured") {
		t.Fatalf("unconfigured mock error = %v, want explicit not-configured error", err)
	}
}

func TestProviderSideThroughContract(t *testing.T) {
	var gotSubject string
	stub := &limiterStub{allow: func(_ context.Context, subject string) (ratelimit.Decision, error) {
		gotSubject = subject
		return ratelimit.Decision{Allowed: true}, nil
	}}
	allowed, status, _, failOpen, err := (caller{limiter: stub}).check(context.Background(), "key-2")
	if err != nil || !allowed || status != 0 || failOpen || gotSubject != "key-2" {
		t.Fatalf("provider check = (%v, %d, %v, %v), subject = %q", allowed, status, failOpen, err, gotSubject)
	}
}

func TestContractShape(t *testing.T) {
	decisionType := reflect.TypeOf(ratelimit.Decision{})
	if got := decisionType.NumField(); got != 2 {
		t.Fatalf("Decision field count = %d, want 2", got)
	}
	if f := decisionType.Field(0); f.Name != "Allowed" || f.Type.Kind() != reflect.Bool {
		t.Errorf("field 0 = %s %s, want Allowed bool", f.Name, f.Type)
	}
	if f := decisionType.Field(1); f.Name != "RetryAfter" || f.Type != reflect.TypeOf(time.Duration(0)) {
		t.Errorf("field 1 = %s %s, want RetryAfter time.Duration", f.Name, f.Type)
	}
	if _, ok := reflect.TypeOf(ratelimit.Decision{}).MethodByName("RetryAfterSeconds"); !ok {
		t.Error("Decision is missing RetryAfterSeconds")
	}

	iface := reflect.TypeOf((*ratelimit.Limiter)(nil)).Elem()
	if got := iface.NumMethod(); got != 1 {
		t.Fatalf("Limiter method count = %d, want 1", got)
	}
	if _, ok := iface.MethodByName("Allow"); !ok {
		t.Error("Limiter is missing Allow")
	}
}
