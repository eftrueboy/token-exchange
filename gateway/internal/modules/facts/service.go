package facts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// FinalizeNonStream persists one finalized non-stream request and its Usage.
// The request result and the llm_call usage fact are committed in one local
// transaction. Identical repeated finalizations are idempotent; conflicting
// facts return ErrFactConflict.
func (s *service) FinalizeNonStream(ctx context.Context, req Request, result Result) error {
	return s.finalize(ctx, req, result, validateNonStream)
}

// FinalizeStream implements contractfacts.Service for streaming phase 1.
// Callers fix Result.Status="error" and Result.ErrorCode="client_cancelled" for
// client cancellations; the module does not infer cancellation from ctx.
// Unlike non-streaming errors, a streaming error may retain a valid actual Usage
// already received from the upstream. It reuses the same 10-second detached
// context, transaction, idempotency and conflict semantics with zero schema change.
func (s *service) FinalizeStream(ctx context.Context, req Request, result Result) error {
	return s.finalize(ctx, req, result, validateStream)
}

func (s *service) finalize(ctx context.Context, req Request, result Result,
	validateFn func(Request, Result) error) error {
	if err := validateFn(req, result); err != nil {
		return err
	}

	finalizeCtx, cancel := finalizeContext(ctx)
	defer cancel()

	tx, err := s.db.Begin(finalizeCtx)
	if err != nil {
		return fmt.Errorf("begin fact transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	_, err = tx.Exec(finalizeCtx, `INSERT INTO request_logs(
		request_id, attempt_id, tenant_id, user_id, api_key_id,
		model_alias, provider, upstream_model, status, http_status,
		latency_ms, error_code)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (request_id) DO NOTHING`,
		req.RequestID, req.AttemptID, req.TenantID, req.UserID, req.APIKeyID,
		req.ModelAlias, req.Provider, req.UpstreamModel, result.Status,
		result.HTTPStatus, result.LatencyMs, nullIfEmpty(result.ErrorCode))
	if err != nil {
		return fmt.Errorf("insert request fact: %w", err)
	}

	var existingAttempt, existingTenant, existingUser, existingKey, existingAlias, existingProvider, existingModel, existingStatus string
	var existingHTTPStatus, existingLatency sql.NullInt64
	var existingErrorCode sql.NullString
	if err := tx.QueryRow(finalizeCtx, `SELECT attempt_id, tenant_id, user_id, api_key_id,
		model_alias, provider, upstream_model, status, http_status, latency_ms, error_code
		FROM request_logs WHERE request_id = $1 FOR UPDATE`, req.RequestID).Scan(
		&existingAttempt, &existingTenant, &existingUser, &existingKey,
		&existingAlias, &existingProvider, &existingModel, &existingStatus,
		&existingHTTPStatus, &existingLatency, &existingErrorCode); err != nil {
		return fmt.Errorf("lock request fact: %w", err)
	}
	expectedErrorCode := sql.NullString{String: result.ErrorCode, Valid: result.ErrorCode != ""}
	if existingAttempt != req.AttemptID || existingTenant != req.TenantID ||
		existingUser != req.UserID || existingKey != req.APIKeyID ||
		existingAlias != req.ModelAlias || existingProvider != req.Provider ||
		existingModel != req.UpstreamModel || existingStatus != result.Status ||
		!existingHTTPStatus.Valid || existingHTTPStatus.Int64 != int64(result.HTTPStatus) ||
		!existingLatency.Valid || existingLatency.Int64 != int64(result.LatencyMs) ||
		existingErrorCode != expectedErrorCode {
		return ErrFactConflict
	}

	_, err = tx.Exec(finalizeCtx, `INSERT INTO usage_events(event_id, event_type,
		tenant_id, user_id, api_key_id, request_id, attempt_id,
		resource_id, usage_details, usage_source, status)
		VALUES (gen_random_uuid(), 'llm_call', $1, $2, $3, $4, $5, $6, $7::jsonb, $8, 'success')
		ON CONFLICT (request_id, attempt_id, event_type) DO NOTHING`,
		req.TenantID, req.UserID, req.APIKeyID, req.RequestID, req.AttemptID,
		req.UpstreamModel, string(result.Usage.Details), result.Usage.Source)
	if err != nil {
		return fmt.Errorf("insert usage fact: %w", err)
	}

	var detailsEqual bool
	var existingSource, usageTenant, usageUser, usageKey, usageStatus string
	var existingResource sql.NullString
	if err := tx.QueryRow(finalizeCtx, `SELECT usage_details = $3::jsonb, usage_source,
		tenant_id, user_id, api_key_id, resource_id, status FROM usage_events
		WHERE request_id = $1 AND attempt_id = $2 AND event_type = 'llm_call'
		FOR UPDATE`, req.RequestID, req.AttemptID, string(result.Usage.Details)).Scan(
		&detailsEqual, &existingSource, &usageTenant, &usageUser, &usageKey,
		&existingResource, &usageStatus); err != nil {
		return fmt.Errorf("lock usage fact: %w", err)
	}
	expectedResource := sql.NullString{String: req.UpstreamModel, Valid: true}
	if existingSource != result.Usage.Source || !detailsEqual ||
		usageTenant != req.TenantID || usageUser != req.UserID || usageKey != req.APIKeyID ||
		existingResource != expectedResource || usageStatus != "success" {
		return ErrFactConflict
	}

	if err := tx.Commit(finalizeCtx); err != nil {
		return fmt.Errorf("commit facts: %w", err)
	}
	return nil
}

// NormalizeUsage implements contractfacts.Service by delegating to the
// package-level normalization function.
func (s *service) NormalizeUsage(raw json.RawMessage) Usage {
	return NormalizeUsage(raw)
}

func validateNonStream(req Request, result Result) error {
	return validate(req, result, false)
}

func validateStream(req Request, result Result) error {
	return validate(req, result, true)
}

func validate(req Request, result Result, allowErrorWithUsage bool) error {
	if result.Status != "success" && result.Status != "error" {
		return fmt.Errorf("invalid non-stream status %q", result.Status)
	}
	if req.UpstreamModel == "" {
		return fmt.Errorf("upstream model is required")
	}
	if !json.Valid(result.Usage.Details) {
		return fmt.Errorf("usage details must be valid JSON")
	}
	switch result.Usage.Source {
	case "actual", "unknown", "invalid":
	default:
		return fmt.Errorf("invalid usage source %q", result.Usage.Source)
	}
	if result.Status == "error" && !allowErrorWithUsage && result.Usage.Source != "unknown" {
		return fmt.Errorf("error status requires unknown usage source, got %q", result.Usage.Source)
	}
	return validateUsageInvariant(result.Usage)
}

// validateUsageInvariant checks the module's fact invariants without requiring
// full canonical equality with NormalizeUsage output.
func validateUsageInvariant(usage Usage) error {
	details, err := decodeUsageObject(usage.Details)
	if err != nil {
		return err
	}
	switch usage.Source {
	case "actual":
		prompt, _, promptErr := normalizeToken(details, "prompt_tokens")
		completion, _, completionErr := normalizeToken(details, "completion_tokens")
		if promptErr != nil || completionErr != nil || (prompt == nil && completion == nil) {
			return errors.New("actual usage requires a valid prompt_tokens or completion_tokens and no illegal token")
		}
	case "unknown":
		for _, key := range []string{"prompt_tokens", "completion_tokens"} {
			if value, exists := details[key]; exists && value != nil {
				return fmt.Errorf("unknown usage must not contain %s", key)
			}
		}
	case "invalid":
		if _, ok := details["raw_payload"].(string); ok {
			return nil
		}
		if hasIllegalToken(details, "prompt_tokens") || hasIllegalToken(details, "completion_tokens") {
			return nil
		}
		return errors.New("invalid usage must preserve raw_payload or an illegal token value")
	}
	return nil
}

func decodeUsageObject(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var details map[string]any
	if err := decoder.Decode(&details); err != nil {
		return nil, fmt.Errorf("usage details must be a JSON object: %w", err)
	}
	if details == nil {
		return nil, errors.New("usage details must be a JSON object")
	}
	return details, nil
}

func hasIllegalToken(details map[string]any, key string) bool {
	if _, exists := details[key]; !exists {
		return false
	}
	_, _, err := normalizeToken(details, key)
	return err != nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
