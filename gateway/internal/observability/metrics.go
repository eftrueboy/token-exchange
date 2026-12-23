package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	RequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gateway_requests_total",
			Help: "Total number of requests processed by the gateway.",
		},
		[]string{"model_alias", "provider", "status"},
	)

	RequestDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "gateway_request_duration_seconds",
			Help:    "Request latency in seconds.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"model_alias", "provider"},
	)

	TokensTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gateway_tokens_total",
			Help: "Total tokens consumed, divided by type (prompt/completion).",
		},
		[]string{"model_alias", "type"},
	)

	// FactPersistenceFailures counts failed fact finalizations. The phase label
	// distinguishes non-stream and stream paths; a failure is only logged and
	// measured, never retried and never allowed to fail-stop the gateway.
	FactPersistenceFailures = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gateway_fact_persistence_failures_total",
			Help: "Total number of request/usage fact finalization failures.",
		},
		[]string{"model_alias", "provider", "phase"},
	)

	// RateLimitChecksTotal counts rate-limit admission checks by outcome.
	// result is one of allowed, limited or error (error is fail-open).
	// Subject identifiers are never used as labels.
	RateLimitChecksTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gateway_rate_limit_checks_total",
			Help: "Total number of rate limit checks, partitioned by result (allowed/limited/error).",
		},
		[]string{"result"},
	)

	// ProviderRequestsTotal counts completed upstream provider calls by result
	// (success/failure). Client cancellations and downstream write failures are
	// excluded so they never count as provider faults.
	ProviderRequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gateway_provider_requests_total",
			Help: "Total number of upstream provider calls, partitioned by result (success/failure).",
		},
		[]string{"provider", "result"},
	)

	// ProviderHealthState exposes passive provider health as a 1/0 gauge per
	// (provider, state); state is one of healthy, degraded or unavailable.
	// It is observation-only: no request rejection, circuit breaking or failover.
	ProviderHealthState = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gateway_provider_health_state",
			Help: "Passive provider health state (1 for the current state, 0 otherwise).",
		},
		[]string{"provider", "state"},
	)
)
