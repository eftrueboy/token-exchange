package observability

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return 0
	}
	return m.GetCounter().GetValue()
}

func gaugeValue(g prometheus.Gauge) float64 {
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		return 0
	}
	return m.GetGauge().GetValue()
}

func histogramCount(o prometheus.Observer) uint64 {
	m, ok := o.(prometheus.Metric)
	if !ok {
		return 0
	}
	var metric dto.Metric
	if err := m.Write(&metric); err != nil {
		return 0
	}
	return metric.GetHistogram().GetSampleCount()
}

func TestObserverRequestCompletedMetrics(t *testing.T) {
	observer := NewObserver()
	var _ contractinference.Observer = observer

	reqTotal := RequestsTotal.WithLabelValues("chat-default", "tokenhub", "success")
	duration := RequestDuration.WithLabelValues("chat-default", "tokenhub")
	promptTokens := TokensTotal.WithLabelValues("chat-default", "prompt")
	completionTokens := TokensTotal.WithLabelValues("chat-default", "completion")

	beforeReq := counterValue(reqTotal)
	beforeDur := histogramCount(duration)
	beforePrompt := counterValue(promptTokens)
	beforeCompletion := counterValue(completionTokens)

	usage := contractfacts.Usage{
		Source:           "actual",
		PromptTokens:     int64Ptr(12),
		CompletionTokens: int64Ptr(3),
	}
	observer.RequestCompleted("chat-default", "tokenhub", "success", 150*time.Millisecond, usage)

	if got := counterValue(reqTotal) - beforeReq; got != 1 {
		t.Fatalf("RequestsTotal delta = %v, want 1", got)
	}
	if got := histogramCount(duration) - beforeDur; got != 1 {
		t.Fatalf("RequestDuration sample delta = %d, want 1", got)
	}
	if got := counterValue(promptTokens) - beforePrompt; got != 12 {
		t.Fatalf("TokensTotal prompt delta = %v, want 12", got)
	}
	if got := counterValue(completionTokens) - beforeCompletion; got != 3 {
		t.Fatalf("TokensTotal completion delta = %v, want 3", got)
	}

	// Error status and unknown usage must not add tokens but still count the request.
	errTotal := RequestsTotal.WithLabelValues("chat-default", "tokenhub", "error")
	beforeErr := counterValue(errTotal)
	observer.RequestCompleted("chat-default", "tokenhub", "error", time.Millisecond,
		contractfacts.Usage{Details: nil, Source: "unknown"})
	if got := counterValue(errTotal) - beforeErr; got != 1 {
		t.Fatalf("error RequestsTotal delta = %v, want 1", got)
	}
	if got := counterValue(promptTokens) - beforePrompt; got != 12 {
		t.Fatalf("TokensTotal prompt delta after unknown usage = %v, want 12", got)
	}
	if got := counterValue(completionTokens) - beforeCompletion; got != 3 {
		t.Fatalf("TokensTotal completion delta after unknown usage = %v, want 3", got)
	}

	// Partial actual usage only adds the present token type.
	observer.RequestCompleted("chat-default", "tokenhub", "success", time.Millisecond,
		contractfacts.Usage{Source: "actual", PromptTokens: int64Ptr(5)})
	if got := counterValue(promptTokens) - beforePrompt; got != 17 {
		t.Fatalf("TokensTotal prompt delta after partial usage = %v, want 17", got)
	}
	if got := counterValue(completionTokens) - beforeCompletion; got != 3 {
		t.Fatalf("TokensTotal completion delta after partial usage = %v, want 3", got)
	}
}

func TestObserverFactPersistenceFailedMetricsAndLogs(t *testing.T) {
	observer := NewObserver()
	streamCounter := FactPersistenceFailures.WithLabelValues("chat-default", "tokenhub", "stream")
	nonStreamCounter := FactPersistenceFailures.WithLabelValues("chat-default", "tokenhub", "non_stream")
	beforeStream := counterValue(streamCounter)
	beforeNonStream := counterValue(nonStreamCounter)

	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	err := fmt.Errorf("commit facts: %w", contractfacts.ErrFactConflict)
	observer.FactPersistenceFailed("req-1", "att-1", "chat-default", "tokenhub", "stream", err)
	if got := counterValue(streamCounter) - beforeStream; got != 1 {
		t.Fatalf("FactPersistenceFailures stream delta = %v, want 1", got)
	}
	output := buf.String()
	if !strings.Contains(output,
		"fact conflict phase=stream request_id=req-1 attempt_id=att-1 model_alias=chat-default provider=tokenhub:") {
		t.Fatalf("conflict log = %q, want fact conflict prefix and request_id/attempt_id/phase/labels", output)
	}

	buf.Reset()
	observer.FactPersistenceFailed("req-2", "att-2", "chat-default", "tokenhub",
		"non_stream", errors.New("db unavailable"))
	if got := counterValue(streamCounter) - beforeStream; got != 1 {
		t.Fatalf("FactPersistenceFailures stream delta = %v, want unchanged 1", got)
	}
	if got := counterValue(nonStreamCounter) - beforeNonStream; got != 1 {
		t.Fatalf("FactPersistenceFailures non_stream delta = %v, want 1", got)
	}
	output = buf.String()
	if !strings.Contains(output,
		"persist facts failed phase=non_stream request_id=req-2 attempt_id=att-2 model_alias=chat-default provider=tokenhub: db unavailable") {
		t.Fatalf("generic log = %q, want persist facts failed prefix and request_id/attempt_id/phase/labels", output)
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestObserverProviderRequestCompletedHealthThresholds(t *testing.T) {
	observer := NewObserver()
	var _ contractinference.Observer = observer
	const providerName = "health-threshold-provider"

	successCounter := ProviderRequestsTotal.WithLabelValues(providerName, "success")
	failureCounter := ProviderRequestsTotal.WithLabelValues(providerName, "failure")
	gauges := map[string]prometheus.Gauge{
		healthHealthy:     ProviderHealthState.WithLabelValues(providerName, healthHealthy),
		healthDegraded:    ProviderHealthState.WithLabelValues(providerName, healthDegraded),
		healthUnavailable: ProviderHealthState.WithLabelValues(providerName, healthUnavailable),
	}
	beforeSuccess := counterValue(successCounter)
	beforeFailure := counterValue(failureCounter)

	assertState := func(step int, want string, wantFailures int) {
		t.Helper()
		got, failures := observer.healthSnapshot(providerName)
		if got != want || failures != wantFailures {
			t.Fatalf("step %d: health = (%q, %d), want (%q, %d)", step, got, failures, want, wantFailures)
		}
		for _, state := range healthStates {
			wantValue := float64(0)
			if state == want {
				wantValue = 1
			}
			if v := gaugeValue(gauges[state]); v != wantValue {
				t.Fatalf("step %d: gauge state=%s = %v, want %v", step, state, v, wantValue)
			}
		}
	}

	observer.ProviderRequestCompleted(providerName, "")
	assertState(0, healthHealthy, 0)
	for i := 1; i <= 7; i++ {
		observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
		want, failures := healthHealthy, i
		switch {
		case i >= unavailableThreshold:
			want = healthUnavailable
		case i >= degradedThreshold:
			want = healthDegraded
		}
		assertState(i, want, failures)
	}
	if got := counterValue(failureCounter) - beforeFailure; got != 7 {
		t.Fatalf("failure delta = %v, want 7", got)
	}
	if got := counterValue(successCounter) - beforeSuccess; got != 1 {
		t.Fatalf("success delta = %v, want 1", got)
	}

	observer.ProviderRequestCompleted(providerName, "")
	assertState(8, healthHealthy, 0)
	if got := counterValue(successCounter) - beforeSuccess; got != 2 {
		t.Fatalf("success delta = %v, want 2", got)
	}
	if got := counterValue(failureCounter) - beforeFailure; got != 7 {
		t.Fatalf("failure delta after success = %v, want 7", got)
	}

	// Client cancellation is skipped: no counter increment and no state change.
	observer.ProviderRequestCompleted(providerName, contractprovider.KindCanceled)
	assertState(9, healthHealthy, 0)
	if got := counterValue(failureCounter) - beforeFailure; got != 7 {
		t.Fatalf("failure delta after canceled = %v, want 7", got)
	}
	if got := counterValue(successCounter) - beforeSuccess; got != 2 {
		t.Fatalf("success delta after canceled = %v, want 2", got)
	}
}

func assertProviderHealthState(t *testing.T, o *PrometheusObserver, providerName, wantState string, wantFailures int) {
	t.Helper()
	got, failures := o.healthSnapshot(providerName)
	if got != wantState || failures != wantFailures {
		t.Fatalf("health = (%q, %d), want (%q, %d)", got, failures, wantState, wantFailures)
	}
	for _, state := range healthStates {
		wantValue := float64(0)
		if state == wantState {
			wantValue = 1
		}
		if v := gaugeValue(ProviderHealthState.WithLabelValues(providerName, state)); v != wantValue {
			t.Fatalf("gauge state=%s = %v, want %v", state, v, wantValue)
		}
	}
}

func TestObserverProvider4xxAnd429AreHealthNeutral(t *testing.T) {
	observer := NewObserver()
	const providerName = "health-neutral-provider"
	successCounter := ProviderRequestsTotal.WithLabelValues(providerName, "success")
	failureCounter := ProviderRequestsTotal.WithLabelValues(providerName, "failure")
	beforeSuccess := counterValue(successCounter)
	beforeFailure := counterValue(failureCounter)

	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	observer.ProviderRequestCompleted(providerName, "")
	assertProviderHealthState(t, observer, providerName, healthHealthy, 0)
	if got := counterValue(successCounter) - beforeSuccess; got != 1 {
		t.Fatalf("success delta = %v, want 1", got)
	}

	// 4xx/429 from healthy: counted as failures, neutral to health.
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP4xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP429)
	assertProviderHealthState(t, observer, providerName, healthHealthy, 0)
	if got := counterValue(failureCounter) - beforeFailure; got != 2 {
		t.Fatalf("failure delta = %v, want 2", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("neutral 4xx/429 must not emit transition logs: %q", buf.String())
	}

	// 5xx degradation, then 4xx/429 must not advance or recover the counter.
	buf.Reset()
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	assertProviderHealthState(t, observer, providerName, healthDegraded, degradedThreshold)
	if !strings.Contains(buf.String(), fmt.Sprintf("from=healthy to=degraded consecutive_failures=%d reason=http_5xx", degradedThreshold)) {
		t.Fatalf("degraded transition log = %q", buf.String())
	}

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP4xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP429)
	assertProviderHealthState(t, observer, providerName, healthDegraded, degradedThreshold)
	if got := counterValue(failureCounter) - beforeFailure; got != 7 {
		t.Fatalf("failure delta = %v, want 7", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("neutral 4xx/429 while degraded must not emit logs: %q", buf.String())
	}

	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP429)
	assertProviderHealthState(t, observer, providerName, healthDegraded, degradedThreshold+1)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	assertProviderHealthState(t, observer, providerName, healthUnavailable, unavailableThreshold)

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP4xx)
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP429)
	assertProviderHealthState(t, observer, providerName, healthUnavailable, unavailableThreshold)
	if got := counterValue(failureCounter) - beforeFailure; got != 12 {
		t.Fatalf("failure delta = %v, want 12", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("neutral 4xx/429 while unavailable must not emit logs: %q", buf.String())
	}

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, "")
	assertProviderHealthState(t, observer, providerName, healthHealthy, 0)
	if got := counterValue(successCounter) - beforeSuccess; got != 2 {
		t.Fatalf("success delta after reset = %v, want 2", got)
	}
	if !strings.Contains(buf.String(), "from=unavailable to=healthy consecutive_failures=0 reason=success") {
		t.Fatalf("recovery transition log = %q", buf.String())
	}

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, contractprovider.KindCanceled)
	assertProviderHealthState(t, observer, providerName, healthHealthy, 0)
	if got := counterValue(failureCounter) - beforeFailure; got != 12 {
		t.Fatalf("failure delta after canceled = %v, want 12", got)
	}
	if got := counterValue(successCounter) - beforeSuccess; got != 2 {
		t.Fatalf("success delta after canceled = %v, want 2", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("canceled must not emit transition logs: %q", buf.String())
	}
}

func TestObserverProviderFirstEvent4xxOr429InitializesHealthy(t *testing.T) {
	cases := []struct {
		name string
		kind contractprovider.ErrorKind
	}{
		{"http_4xx", contractprovider.KindHTTP4xx},
		{"http_429", contractprovider.KindHTTP429},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observer := NewObserver()
			providerName := "health-first-event-" + tc.name
			failureCounter := ProviderRequestsTotal.WithLabelValues(providerName, "failure")
			successCounter := ProviderRequestsTotal.WithLabelValues(providerName, "success")
			beforeFailure := counterValue(failureCounter)
			beforeSuccess := counterValue(successCounter)

			var buf bytes.Buffer
			orig := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(orig)

			observer.ProviderRequestCompleted(providerName, tc.kind)
			assertProviderHealthState(t, observer, providerName, healthHealthy, 0)
			if got := counterValue(failureCounter) - beforeFailure; got != 1 {
				t.Fatalf("failure delta = %v, want 1", got)
			}
			if got := counterValue(successCounter) - beforeSuccess; got != 0 {
				t.Fatalf("success delta = %v, want 0", got)
			}
			if got := gaugeValue(ProviderHealthState.WithLabelValues(providerName, healthHealthy)); got != 1 {
				t.Fatalf("healthy gauge = %v, want 1", got)
			}
			if buf.Len() != 0 {
				t.Fatalf("first neutral event must not emit transition log: %q", buf.String())
			}

			// Subsequent 5xx failures must transition from healthy, not from "".
			for i := 0; i < degradedThreshold; i++ {
				observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
			}
			want := fmt.Sprintf("event=provider_health_transition provider=%s from=healthy to=degraded consecutive_failures=%d reason=http_5xx",
				providerName, degradedThreshold)
			if !strings.Contains(buf.String(), want) {
				t.Fatalf("transition log = %q, want %q", buf.String(), want)
			}
		})
	}
}

func TestObserverProviderHealthTransitionLogsAreSanitized(t *testing.T) {
	observer := NewObserver()
	const providerName = "health-log-provider"
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	for i := 0; i < degradedThreshold; i++ {
		observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP5xx)
	}
	output := buf.String()
	want := fmt.Sprintf("event=provider_health_transition provider=%s from=healthy to=degraded consecutive_failures=%d reason=http_5xx",
		providerName, degradedThreshold)
	if !strings.Contains(output, want) {
		t.Fatalf("transition log = %q, want %q", output, want)
	}
	for _, forbidden := range []string{"Authorization", "Bearer", "api_key", "request_id", "body="} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("transition log leaked %q: %q", forbidden, output)
		}
	}

	buf.Reset()
	for i := degradedThreshold; i < unavailableThreshold; i++ {
		observer.ProviderRequestCompleted(providerName, contractprovider.KindConnection)
	}
	if !strings.Contains(buf.String(), "from=degraded to=unavailable consecutive_failures=5 reason=connection") {
		t.Fatalf("unavailable transition log = %q", buf.String())
	}

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, "")
	if !strings.Contains(buf.String(), "from=unavailable to=healthy consecutive_failures=0 reason=success") {
		t.Fatalf("recovery transition log = %q", buf.String())
	}

	buf.Reset()
	observer.ProviderRequestCompleted(providerName, "")
	observer.ProviderRequestCompleted(providerName, contractprovider.KindHTTP429)
	if buf.Len() != 0 {
		t.Fatalf("steady-state requests must not log transitions: %q", buf.String())
	}
}

func TestObserverProviderHealthConcurrentUpdates(t *testing.T) {
	observer := NewObserver()
	const providerName = "health-concurrent-provider"
	const workers = 32
	const healthFailureCalls = workers / 2 // i%4 == 2 or 3
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			switch i % 4 {
			case 0:
				observer.ProviderRequestCompleted(providerName, "")
			case 1:
				observer.ProviderRequestCompleted(providerName, contractprovider.KindCanceled)
			default:
				observer.ProviderRequestCompleted(providerName, contractprovider.KindTimeout)
			}
		}(i)
	}
	wg.Wait()
	state, failures := observer.healthSnapshot(providerName)
	// The final consecutive failure run cannot exceed the total number of
	// health-failure calls, regardless of goroutine interleaving.
	if failures < 0 || failures > healthFailureCalls {
		t.Fatalf("concurrent consecutive failures = %d, want 0..%d", failures, healthFailureCalls)
	}
	wantState := healthHealthy
	switch {
	case failures >= unavailableThreshold:
		wantState = healthUnavailable
	case failures >= degradedThreshold:
		wantState = healthDegraded
	}
	if state != wantState {
		t.Fatalf("concurrent health state = %q, want %q (failures=%d)", state, wantState, failures)
	}
	assertProviderHealthState(t, observer, providerName, wantState, failures)
}
