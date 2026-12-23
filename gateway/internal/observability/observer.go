// Package observability adapts Prometheus metrics and structured logs to the
// HTTP-independent contractinference.Observer interface.
package observability

import (
	"errors"
	"log"
	"sync"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
)

const (
	healthHealthy     = "healthy"
	healthDegraded    = "degraded"
	healthUnavailable = "unavailable"

	degradedThreshold    = 3
	unavailableThreshold = 5
)

var healthStates = []string{healthHealthy, healthDegraded, healthUnavailable}

type providerHealth struct {
	consecutiveFailures int
	state               string
}

// PrometheusObserver implements contractinference.Observer using the existing
// gateway metric vectors, keeping inference orchestration free of Prometheus.
// It also maintains in-process passive provider health from real request
// outcomes; health is observation-only and never rejects requests, trips a
// circuit breaker or triggers failover.
type PrometheusObserver struct {
	mu     sync.Mutex
	health map[string]providerHealth
}

// NewObserver returns the Prometheus-backed contractinference.Observer.
func NewObserver() *PrometheusObserver {
	return &PrometheusObserver{health: make(map[string]providerHealth)}
}

var _ contractinference.Observer = (*PrometheusObserver)(nil)

// RequestCompleted maps one completed inference call to the request count,
// latency histogram and token counters. Only actual usage contributes tokens.
func (*PrometheusObserver) RequestCompleted(modelAlias, providerName, status string,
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
func (*PrometheusObserver) FactPersistenceFailed(requestID, attemptID, modelAlias,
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

// isHealthFailure reports whether an error kind counts as an upstream fault for
// passive health. Business-level 4xx and 429 are counted in request metrics but
// are neutral to health; only 5xx, timeout, connection, stream_interrupted and
// unknown advance the consecutive failure counter.
func isHealthFailure(kind contractprovider.ErrorKind) bool {
	switch kind {
	case contractprovider.KindHTTP5xx,
		contractprovider.KindTimeout,
		contractprovider.KindConnection,
		contractprovider.KindStreamInterrupted,
		contractprovider.KindUnknown:
		return true
	default:
		return false
	}
}

// ProviderRequestCompleted records one upstream provider call for passive
// health observation. kind is "" on success, a contractprovider.ErrorKind on
// failure, and contractprovider.KindCanceled for client cancellation (which is
// skipped so it never counts as a provider fault or a request result). Every
// non-canceled call increments gateway_provider_requests_total by result, but
// only health failures advance the consecutive failure counter: healthy
// (0..2), degraded (3..4), unavailable (>=5); a success resets the counter.
// http_4xx and http_429 are neutral to health. State changes emit a sanitized
// structured log.
func (o *PrometheusObserver) ProviderRequestCompleted(providerName string, kind contractprovider.ErrorKind) {
	if kind == contractprovider.KindCanceled {
		return
	}
	result := "failure"
	if kind == "" {
		result = "success"
	}
	ProviderRequestsTotal.WithLabelValues(providerName, result).Inc()

	o.mu.Lock()
	if o.health == nil {
		o.health = make(map[string]providerHealth)
	}
	h := o.health[providerName]
	from := h.state
	if from == "" {
		from = healthHealthy
	}
	switch {
	case kind == "":
		h.consecutiveFailures = 0
		h.state = healthHealthy
	case isHealthFailure(kind):
		h.consecutiveFailures++
		switch {
		case h.consecutiveFailures >= unavailableThreshold:
			h.state = healthUnavailable
		case h.consecutiveFailures >= degradedThreshold:
			h.state = healthDegraded
		default:
			h.state = healthHealthy
		}
	default:
		// http_4xx / http_429: keep consecutiveFailures and state unchanged,
		// but initialize the zero-value state to healthy so the first
		// observation sets the healthy gauge and emits no transition log.
		if h.state == "" {
			h.state = from
		}
	}
	o.health[providerName] = h
	to := h.state
	failures := h.consecutiveFailures
	for _, state := range healthStates {
		value := float64(0)
		if state == to {
			value = 1
		}
		ProviderHealthState.WithLabelValues(providerName, state).Set(value)
	}
	o.mu.Unlock()

	if from != to {
		reason := result
		if result == "failure" {
			reason = string(kind)
		}
		log.Printf("event=provider_health_transition provider=%s from=%s to=%s consecutive_failures=%d reason=%s",
			providerName, from, to, failures, reason)
	}
}

// healthSnapshot returns the current passive health state and consecutive
// failure count for a provider. It is used by tests and remains read-only.
func (o *PrometheusObserver) healthSnapshot(providerName string) (string, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	h := o.health[providerName]
	if h.state == "" {
		return healthHealthy, 0
	}
	return h.state, h.consecutiveFailures
}
