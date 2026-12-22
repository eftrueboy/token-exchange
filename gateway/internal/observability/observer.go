// Package observability adapts Prometheus metrics and structured logs to the
// HTTP-independent contractinference.Observer interface.
package observability

import (
	"errors"
	"log"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
)

// PrometheusObserver implements contractinference.Observer using the existing
// gateway metric vectors, keeping inference orchestration free of Prometheus.
type PrometheusObserver struct{}

// NewObserver returns the Prometheus-backed contractinference.Observer.
func NewObserver() *PrometheusObserver { return &PrometheusObserver{} }

var _ contractinference.Observer = (*PrometheusObserver)(nil)

// RequestCompleted maps one completed inference call to the request count,
// latency histogram and token counters. Only actual usage contributes tokens.
func (PrometheusObserver) RequestCompleted(modelAlias, providerName, status string,
	duration time.Duration, usage contractfacts.Usage) {
	RequestsTotal.WithLabelValues(modelAlias, providerName, status).Inc()
	RequestDuration.WithLabelValues(modelAlias, providerName).Observe(duration.Seconds())
	if usage.Source != "actual" {
		return
	}
	if usage.PromptTokens != nil {
		TokensTotal.WithLabelValues(modelAlias, "prompt").Add(float64(*usage.PromptTokens))
	}
	if usage.CompletionTokens != nil {
		TokensTotal.WithLabelValues(modelAlias, "completion").Add(float64(*usage.CompletionTokens))
	}
}

// FactPersistenceFailed records a failed fact finalization (including
// conflicts) and emits a structured key=value log carrying request_id,
// attempt_id and phase without sensitive payloads.
func (PrometheusObserver) FactPersistenceFailed(requestID, attemptID, modelAlias,
	providerName, phase string, err error) {
	FactPersistenceFailures.WithLabelValues(modelAlias, providerName, phase).Inc()
	if errors.Is(err, contractfacts.ErrFactConflict) {
		log.Printf("fact conflict phase=%s request_id=%s attempt_id=%s model_alias=%s provider=%s: %v",
			phase, requestID, attemptID, modelAlias, providerName, err)
		return
	}
	log.Printf("persist facts failed phase=%s request_id=%s attempt_id=%s model_alias=%s provider=%s: %v",
		phase, requestID, attemptID, modelAlias, providerName, err)
}
