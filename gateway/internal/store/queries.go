package store

import (
	"context"
	"token-exchange/gateway/internal/lifecycle"
)

type Alias struct {
	Provider      string
	UpstreamModel string
}

type KeyInfo struct {
	APIKeyID string
	TenantID string
	UserID   string
}

func (s *Store) LookupAlias(ctx context.Context, alias string) (Alias, error) {
	var a Alias
	err := s.pool.QueryRow(ctx,
		`SELECT provider, upstream_model FROM model_aliases WHERE alias = $1 AND enabled=TRUE`,
		alias).Scan(&a.Provider, &a.UpstreamModel)
	return a, err
}

func (s *Store) InsertRequestLog(ctx context.Context, lc lifecycle.Request,
	status string, httpStatus, latencyMs int, errCode string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO request_logs(
                         request_id, attempt_id, tenant_id, user_id, api_key_id,
                         model_alias, provider, upstream_model, status, http_status,
                         latency_ms, error_code)
                         values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		lc.RequestID, lc.AttemptID, lc.TenantID, lc.UserID, lc.APIKeyID,
		lc.ModelAlias, lc.Provider, lc.UpstreamModel, status, httpStatus,
		latencyMs, nullIfempty(errCode))
	return err
}

func (s *Store) InsertUsageEvent(ctx context.Context, lc lifecycle.Request, usageDetailsJSON []byte) error {
	source := "actual"
	// 如果为空或者是{}
	if len(usageDetailsJSON) == 0 || string(usageDetailsJSON) == "{}" || string(usageDetailsJSON) == "null" {
		usageDetailsJSON = []byte(`{}`)
		source = "unknown"
	}
	_, err := s.pool.Exec(ctx, `insert into usage_events(event_id, event_type,
                         tenant_id, user_id, api_key_id, request_id, attempt_id,
                         resource_id, usage_details, usage_source, status)
                         values (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		"llm_call", lc.TenantID, lc.UserID, lc.APIKeyID, lc.RequestID,
		lc.AttemptID, lc.UpstreamModel, string(usageDetailsJSON), source, "success")
	return err
}

func nullIfempty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Store) GetAPIKeyInfo(ctx context.Context, keyHash string) (KeyInfo, error) {
	var info KeyInfo
	err := s.pool.QueryRow(ctx, `SELECT id, tenant_id, user_id FROM api_keys
                              where key_hash = $1 and status = 'active'`, keyHash).Scan(
		&info.APIKeyID, &info.TenantID, &info.UserID)
	if err != nil {
		return info, err
	}
	return info, nil
}
