package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"token-exchange/gateway/internal/contracts/adminapi"
	"token-exchange/gateway/internal/infra/database"
)

type PostgresRepository struct {
	db database.Querier
}

var _ adminapi.Repository = (*PostgresRepository)(nil)

func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) ListRecentRequests(ctx context.Context, limit int) ([]adminapi.RequestLogView, error) {
	rows, err := r.db.Query(ctx, `
		SELECT request_id, attempt_id, tenant_id, user_id, api_key_id,
		       model_alias, provider, upstream_model, status,
		       COALESCE(http_status, 0), COALESCE(latency_ms, 0),
		       COALESCE(error_code, ''), created_at
		FROM request_logs
		ORDER BY created_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []adminapi.RequestLogView
	for rows.Next() {
		var v adminapi.RequestLogView
		if err := rows.Scan(&v.RequestID, &v.AttemptID, &v.TenantID, &v.UserID, &v.APIKeyID,
			&v.ModelAlias, &v.Provider, &v.UpstreamModel, &v.Status,
			&v.HTTPStatus, &v.LatencyMs, &v.ErrorCode, &v.CreatedAt); err != nil {
			return nil, err
		}
		results = append(results, v)
	}
	return results, rows.Err()
}

func (r *PostgresRepository) GetOverview(ctx context.Context) (adminapi.Overview, error) {
	var o adminapi.Overview

	err := r.db.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE status = 'success'),
		       COUNT(*) FILTER (WHERE status = 'error'),
		       COALESCE(AVG(latency_ms)::float8, 0),
		       COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY latency_ms), 0)
		FROM request_logs
	`).Scan(&o.TotalRequests, &o.SuccessRequests, &o.ErrorRequests, &o.AvgLatencyMs, &o.P95LatencyMs)
	if err != nil {
		return o, err
	}
	if o.TotalRequests > 0 {
		o.SuccessRate = float64(o.SuccessRequests) / float64(o.TotalRequests) * 100
	}

	promptSQL := safeTokenNumber("usage_details->'prompt_tokens'")
	completionSQL := safeTokenNumber("usage_details->'completion_tokens'")
	totalSQL := safeTokenNumber("usage_details->'total_tokens'")
	reasoningSQL := safeTokenNumber("usage_details->'completion_tokens_details'->'reasoning_tokens'")
	err = r.db.QueryRow(ctx, fmt.Sprintf(`
		WITH tokens AS (
			SELECT %s AS prompt, %s AS completion, %s AS total, %s AS reasoning
			FROM usage_events
			WHERE event_type = 'llm_call' AND usage_source = 'actual'
		)
		SELECT LEAST(COALESCE(SUM(prompt), 0), 9223372036854775807),
		       LEAST(COALESCE(SUM(completion), 0), 9223372036854775807),
		       LEAST(COALESCE(SUM(COALESCE(total, prompt + completion)), 0), 9223372036854775807),
		       LEAST(COALESCE(SUM(reasoning), 0), 9223372036854775807)
		FROM tokens
	`, promptSQL, completionSQL, totalSQL, reasoningSQL)).Scan(
		&o.PromptTokens, &o.CompletionTokens, &o.TotalTokens, &o.ReasoningTokens)
	if err != nil {
		return o, err
	}

	rows, err := r.db.Query(ctx, `SELECT usage_source, COUNT(*) FROM usage_events GROUP BY usage_source`)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	o.UsageSourceDist = make(map[string]int64)
	for rows.Next() {
		var src string
		var cnt int64
		if err := rows.Scan(&src, &cnt); err != nil {
			return o, err
		}
		o.UsageSourceDist[src] = cnt
	}
	if err := rows.Err(); err != nil {
		return o, err
	}

	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM model_aliases WHERE enabled = TRUE`).Scan(&o.ModelCount); err != nil {
		return o, err
	}
	if err := r.db.QueryRow(ctx, `SELECT COUNT(DISTINCT provider) FROM model_aliases`).Scan(&o.ProviderCount); err != nil {
		return o, err
	}
	return o, nil
}

func (r *PostgresRepository) GetTimeseries(ctx context.Context, hours int) ([]adminapi.TimeseriesPoint, error) {
	since := time.Now().Add(-time.Duration(hours) * time.Hour)
	rows, err := r.db.Query(ctx, `
		SELECT date_trunc('hour', created_at) AS bucket,
		       COUNT(*) AS requests,
		       COUNT(*) FILTER (WHERE status = 'error') AS errors,
		       COALESCE(AVG(latency_ms)::float8, 0) AS avg_latency_ms
		FROM request_logs
		WHERE created_at >= $1
		GROUP BY bucket
		ORDER BY bucket
	`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var points []adminapi.TimeseriesPoint
	for rows.Next() {
		var p adminapi.TimeseriesPoint
		if err := rows.Scan(&p.Bucket, &p.Requests, &p.Errors, &p.AvgLatencyMs); err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	return points, rows.Err()
}

func (r *PostgresRepository) ListUsageEvents(ctx context.Context, limit int) ([]adminapi.UsageEventView, error) {
	rows, err := r.db.Query(ctx, `
		SELECT event_id, event_type, tenant_id, user_id, api_key_id, request_id, attempt_id,
		       COALESCE(resource_id, ''), usage_details, usage_source, status, created_at
		FROM usage_events
		ORDER BY created_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []adminapi.UsageEventView
	for rows.Next() {
		var e adminapi.UsageEventView
		var rawUsage []byte
		if err := rows.Scan(&e.EventID, &e.EventType, &e.TenantID, &e.UserID, &e.APIKeyID,
			&e.RequestID, &e.AttemptID, &e.ResourceID, &rawUsage, &e.UsageSource,
			&e.Status, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.UsageDetails = json.RawMessage(rawUsage)
		events = append(events, e)
	}
	return events, rows.Err()
}

func (r *PostgresRepository) ListModels(ctx context.Context) ([]adminapi.ModelAliasView, []adminapi.ModelPriceView, error) {
	aliasRows, err := r.db.Query(ctx, `
		SELECT alias, provider, upstream_model, priority, enabled, created_at
		FROM model_aliases ORDER BY alias
	`)
	if err != nil {
		return nil, nil, err
	}
	defer aliasRows.Close()

	var aliases []adminapi.ModelAliasView
	for aliasRows.Next() {
		var m adminapi.ModelAliasView
		if err := aliasRows.Scan(&m.Alias, &m.Provider, &m.UpstreamModel, &m.Priority, &m.Enabled, &m.CreatedAt); err != nil {
			return nil, nil, err
		}
		aliases = append(aliases, m)
	}
	if err := aliasRows.Err(); err != nil {
		return nil, nil, err
	}

	priceRows, err := r.db.Query(ctx, `
		SELECT model_alias,
		       COALESCE(cost_input_per_1m, 0)::float8,
		       COALESCE(cost_output_per_1m, 0)::float8,
		       COALESCE(sell_input_per_1m, 0)::float8,
		       COALESCE(sell_output_per_1m, 0)::float8,
		       currency
		FROM model_prices ORDER BY model_alias, effective_from DESC
	`)
	if err != nil {
		return nil, nil, err
	}
	defer priceRows.Close()

	var prices []adminapi.ModelPriceView
	for priceRows.Next() {
		var p adminapi.ModelPriceView
		if err := priceRows.Scan(&p.ModelAlias, &p.CostInputPer1M, &p.CostOutputPer1M,
			&p.SellInputPer1M, &p.SellOutputPer1M, &p.Currency); err != nil {
			return nil, nil, err
		}
		prices = append(prices, p)
	}
	return aliases, prices, priceRows.Err()
}

func (r *PostgresRepository) ListProviders(ctx context.Context) ([]adminapi.ProviderView, error) {
	rows, err := r.db.Query(ctx, `
		SELECT provider,
		       array_agg(DISTINCT upstream_model ORDER BY upstream_model),
		       bool_or(enabled)
		FROM model_aliases
		GROUP BY provider
		ORDER BY provider
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var providers []adminapi.ProviderView
	for rows.Next() {
		var p adminapi.ProviderView
		if err := rows.Scan(&p.Name, &p.Models, &p.Enabled); err != nil {
			return nil, err
		}
		providers = append(providers, p)
	}
	return providers, rows.Err()
}

func safeTokenNumber(path string) string {
	const maxInt64 = "9223372036854775807"
	return fmt.Sprintf(`CASE
		WHEN jsonb_typeof(%[1]s) = 'number' AND (%[1]s)::text ~ '^(0|[1-9][0-9]*)$'
		THEN CASE WHEN ((%[1]s)::text)::numeric <= %[2]s
			THEN ((%[1]s)::text)::numeric END
	END`, path, maxInt64)
}
