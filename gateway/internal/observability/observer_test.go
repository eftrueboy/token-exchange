package observability

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"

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
