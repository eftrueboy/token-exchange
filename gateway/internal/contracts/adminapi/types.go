package adminapi

import (
	"context"
	"encoding/json"
	"time"
)

type Repository interface {
	ListRecentRequests(ctx context.Context, limit int) ([]RequestLogView, error)
	GetOverview(ctx context.Context) (Overview, error)
	GetTimeseries(ctx context.Context, hours int) ([]TimeseriesPoint, error)
	ListUsageEvents(ctx context.Context, limit int) ([]UsageEventView, error)
	ListModels(ctx context.Context) ([]ModelAliasView, []ModelPriceView, error)
	ListProviders(ctx context.Context) ([]ProviderView, error)
}

type RequestLogView struct {
	RequestID     string    `json:"request_id"`
	AttemptID     string    `json:"attempt_id"`
	TenantID      string    `json:"tenant_id"`
	UserID        string    `json:"user_id"`
	APIKeyID      string    `json:"api_key_id"`
	ModelAlias    string    `json:"model_alias"`
	Provider      string    `json:"provider"`
	UpstreamModel string    `json:"upstream_model"`
	Status        string    `json:"status"`
	HTTPStatus    int       `json:"http_status"`
	LatencyMs     int       `json:"latency_ms"`
	ErrorCode     string    `json:"error_code"`
	CreatedAt     time.Time `json:"created_at"`
}

type Overview struct {
	TotalRequests    int64            `json:"total_requests"`
	SuccessRequests  int64            `json:"success_requests"`
	ErrorRequests    int64            `json:"error_requests"`
	SuccessRate      float64          `json:"success_rate"`
	AvgLatencyMs     float64          `json:"avg_latency_ms"`
	P95LatencyMs     float64          `json:"p95_latency_ms"`
	PromptTokens     int64            `json:"prompt_tokens"`
	CompletionTokens int64            `json:"completion_tokens"`
	TotalTokens      int64            `json:"total_tokens"`
	ReasoningTokens  int64            `json:"reasoning_tokens"`
	UsageSourceDist  map[string]int64 `json:"usage_source_dist"`
	ModelCount       int64            `json:"model_count"`
	ProviderCount    int64            `json:"provider_count"`
}

type TimeseriesPoint struct {
	Bucket       time.Time `json:"bucket"`
	Requests     int64     `json:"requests"`
	Errors       int64     `json:"errors"`
	AvgLatencyMs float64   `json:"avg_latency_ms"`
}

type UsageEventView struct {
	EventID      string          `json:"event_id"`
	EventType    string          `json:"event_type"`
	TenantID     string          `json:"tenant_id"`
	UserID       string          `json:"user_id"`
	APIKeyID     string          `json:"api_key_id"`
	RequestID    string          `json:"request_id"`
	AttemptID    string          `json:"attempt_id"`
	ResourceID   string          `json:"resource_id"`
	UsageDetails json.RawMessage `json:"usage_details"`
	UsageSource  string          `json:"usage_source"`
	Status       string          `json:"status"`
	CreatedAt    time.Time       `json:"created_at"`
}

type ModelAliasView struct {
	Alias         string    `json:"alias"`
	Provider      string    `json:"provider"`
	UpstreamModel string    `json:"upstream_model"`
	Priority      int       `json:"priority"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
}

type ModelPriceView struct {
	ModelAlias      string  `json:"model_alias"`
	CostInputPer1M  float64 `json:"cost_input_per_1m"`
	CostOutputPer1M float64 `json:"cost_output_per_1m"`
	SellInputPer1M  float64 `json:"sell_input_per_1m"`
	SellOutputPer1M float64 `json:"sell_output_per_1m"`
	Currency        string  `json:"currency"`
}

type ProviderView struct {
	Name          string   `json:"name"`
	BaseURL       string   `json:"base_url"`
	Models        []string `json:"models"`
	Enabled       bool     `json:"enabled"`
	KeyConfigured bool     `json:"key_configured"`
}
