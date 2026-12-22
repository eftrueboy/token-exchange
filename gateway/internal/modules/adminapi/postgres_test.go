package adminapi

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresRepositoryEmptyContract(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM model_aliases`); err != nil {
		t.Fatal(err)
	}

	requests, err := repo.ListRecentRequests(ctx, 20)
	if err != nil || requests != nil {
		t.Fatalf("requests=%v err=%v, want nil/nil", requests, err)
	}
	points, err := repo.GetTimeseries(ctx, 24)
	if err != nil || points != nil {
		t.Fatalf("points=%v err=%v, want nil/nil", points, err)
	}
	events, err := repo.ListUsageEvents(ctx, 20)
	if err != nil || events != nil {
		t.Fatalf("events=%v err=%v, want nil/nil", events, err)
	}
	aliases, prices, err := repo.ListModels(ctx)
	if err != nil || aliases != nil || prices != nil {
		t.Fatalf("models=%v/%v err=%v, want nil/nil/nil", aliases, prices, err)
	}
	providers, err := repo.ListProviders(ctx)
	if err != nil || providers != nil {
		t.Fatalf("providers=%v err=%v, want nil/nil", providers, err)
	}
	overview, err := repo.GetOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if overview.TotalRequests != 0 || overview.PromptTokens != 0 || overview.UsageSourceDist == nil {
		t.Fatalf("unexpected empty overview: %+v", overview)
	}
}

func TestPostgresRepositoryReadContract(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	seedRepositoryData(t, pool)

	requests, err := repo.ListRecentRequests(ctx, 1)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests=%v err=%v", requests, err)
	}
	if requests[0].RequestID == "" || requests[0].AttemptID == "" || requests[0].HTTPStatus != 200 {
		t.Fatalf("unexpected request: %+v", requests[0])
	}

	points, err := repo.GetTimeseries(ctx, 24)
	if err != nil || len(points) != 1 || points[0].Requests != 2 || points[0].Errors != 1 {
		t.Fatalf("points=%+v err=%v", points, err)
	}

	events, err := repo.ListUsageEvents(ctx, 20)
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%v err=%v", events, err)
	}
	if events[0].EventID == "" || events[0].UsageSource == "" || len(events[0].UsageDetails) == 0 {
		t.Fatalf("unexpected usage event: %+v", events[0])
	}

	aliases, prices, err := repo.ListModels(ctx)
	if err != nil || len(aliases) != 1 || len(prices) != 1 {
		t.Fatalf("models=%v/%v err=%v", aliases, prices, err)
	}
	if aliases[0].Alias != "chat-default" || prices[0].CostInputPer1M != 1.5 {
		t.Fatalf("unexpected model data: %+v / %+v", aliases, prices)
	}

	providers, err := repo.ListProviders(ctx)
	if err != nil || len(providers) != 1 || providers[0].Name != "tokenhub" || len(providers[0].Models) != 1 {
		t.Fatalf("providers=%+v err=%v", providers, err)
	}

	overview, err := repo.GetOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if overview.TotalRequests != 2 || overview.SuccessRequests != 1 || overview.ErrorRequests != 1 ||
		overview.PromptTokens != 12 || overview.CompletionTokens != 3 || overview.TotalTokens != 15 ||
		overview.UsageSourceDist["actual"] != 1 || overview.UsageSourceDist["unknown"] != 1 {
		t.Fatalf("unexpected overview: %+v", overview)
	}
}

func TestPostgresRepositoryInvalidTokensAndSaturation(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type,
		tenant_id, user_id, api_key_id, request_id, attempt_id, usage_details, usage_source, status)
		VALUES (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key', gen_random_uuid(), gen_random_uuid(),
		'{"prompt_tokens":"bad","completion_tokens":4,"total_tokens":-1,"completion_tokens_details":{"reasoning_tokens":"bad"}}',
		'actual', 'success')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type,
			tenant_id, user_id, api_key_id, request_id, attempt_id, usage_details, usage_source, status)
			VALUES (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key', gen_random_uuid(), gen_random_uuid(),
			'{"prompt_tokens":9223372036854775807,"completion_tokens":9223372036854775807}', 'actual', 'success')`); err != nil {
			t.Fatal(err)
		}
	}
	overview, err := repo.GetOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if overview.PromptTokens != math.MaxInt64 || overview.CompletionTokens != math.MaxInt64 ||
		overview.TotalTokens != math.MaxInt64 || overview.ReasoningTokens != 0 {
		t.Fatalf("unexpected saturated overview: %+v", overview)
	}
}

func newRepositoryTestDB(t *testing.T) (*PostgresRepository, *pgxpool.Pool) {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "adminapi_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	config = config.Copy()
	config.ConnConfig.RuntimeParams["search_path"] = fmt.Sprintf(`"%s", public`, schema)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql", "004_usage_idempotency.sql"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return NewPostgresRepository(pool), pool
}

func seedRequestLog(t *testing.T, pool *pgxpool.Pool, status string, createdExpr string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO request_logs(request_id, attempt_id, tenant_id, user_id, api_key_id,
		model_alias, provider, upstream_model, status, http_status, created_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), 'tenant', 'user', 'key', 'chat-default', 'tokenhub', 'hy4',
		       $1, 200, %s)`, createdExpr), status); err != nil {
		t.Fatal(err)
	}
}

func seedUsageEvent(t *testing.T, pool *pgxpool.Pool, usageDetails string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, usage_details, usage_source, status)
		VALUES (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key', gen_random_uuid(), gen_random_uuid(),
		       $1, 'actual', 'success')`, usageDetails); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresRepositoryListRecentRequestsOrdering(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	seedRequestLog(t, pool, "success", "now() - interval '2 hours'")
	seedRequestLog(t, pool, "success", "now()")

	all, err := repo.ListRecentRequests(ctx, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("requests=%+v err=%v", all, err)
	}
	if !all[0].CreatedAt.After(all[1].CreatedAt) {
		t.Fatalf("results not ordered by created_at DESC: %+v", all)
	}
	one, err := repo.ListRecentRequests(ctx, 1)
	if err != nil || len(one) != 1 || one[0].RequestID != all[0].RequestID {
		t.Fatalf("limit=1 did not return the newest row: %+v err=%v", one, err)
	}
}

func TestPostgresRepositoryTimeseriesWindow(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	seedRequestLog(t, pool, "success", "now() - interval '2 hours'")
	seedRequestLog(t, pool, "success", "now()")

	recent, err := repo.GetTimeseries(context.Background(), 1)
	if err != nil || len(recent) != 1 || recent[0].Requests != 1 {
		t.Fatalf("recent points=%+v err=%v, want one bucket with one request", recent, err)
	}
	wide, err := repo.GetTimeseries(context.Background(), 24)
	if err != nil || len(wide) != 2 || wide[0].Requests != 1 || wide[1].Requests != 1 {
		t.Fatalf("wide points=%+v err=%v", wide, err)
	}
}

func TestPostgresRepositoryOverviewSuccessRate(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	for i := 0; i < 3; i++ {
		seedRequestLog(t, pool, "success", "now()")
	}
	seedRequestLog(t, pool, "error", "now()")

	overview, err := repo.GetOverview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if overview.TotalRequests != 4 || overview.SuccessRequests != 3 || overview.ErrorRequests != 1 {
		t.Fatalf("unexpected counts: %+v", overview)
	}
	if math.Abs(overview.SuccessRate-75) > 1e-9 {
		t.Fatalf("success rate = %v, want 75", overview.SuccessRate)
	}
}

func TestPostgresRepositoryInvalidTokenVariants(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	seedUsageEvent(t, pool, `{"prompt_tokens":-5,"completion_tokens":1.5,"total_tokens":"007","completion_tokens_details":{"reasoning_tokens":-9}}`)
	seedUsageEvent(t, pool, `{"prompt_tokens":7,"completion_tokens":3}`)

	overview, err := repo.GetOverview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if overview.PromptTokens != 7 || overview.CompletionTokens != 3 || overview.TotalTokens != 10 || overview.ReasoningTokens != 0 {
		t.Fatalf("unexpected token totals: %+v", overview)
	}
}

func TestPostgresRepositoryListModelsOrdering(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model, priority) VALUES
		('zeta', 'tokenhub', 'z-model', 1), ('alpha', 'other', 'a-model', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO model_prices(model_alias, cost_input_per_1m, currency, effective_from) VALUES
		('chat-default', 1, 'CNY', now() - interval '1 day'),
		('chat-default', 2, 'CNY', now())`); err != nil {
		t.Fatal(err)
	}

	aliases, prices, err := repo.ListModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 3 || aliases[0].Alias != "alpha" || aliases[2].Alias != "zeta" {
		t.Fatalf("aliases not ordered by alias: %+v", aliases)
	}
	if len(prices) != 2 || prices[0].CostInputPer1M != 2 || prices[1].CostInputPer1M != 1 {
		t.Fatalf("prices not ordered by effective_from DESC: %+v", prices)
	}
}

func TestPostgresRepositoryListProvidersGrouping(t *testing.T) {
	repo, pool := newRepositoryTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model, enabled) VALUES
		('chat-default-2', 'tokenhub', 'hy5', FALSE)`); err != nil {
		t.Fatal(err)
	}

	providers, err := repo.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 || providers[0].Name != "tokenhub" {
		t.Fatalf("providers=%+v err=%v", providers, err)
	}
	if len(providers[0].Models) != 2 || providers[0].Models[0] != "hy4" || providers[0].Models[1] != "hy5" {
		t.Fatalf("models not aggregated and sorted: %+v", providers[0].Models)
	}
	if !providers[0].Enabled {
		t.Fatal("bool_or(enabled) should be true when any alias is enabled")
	}
}

func seedRepositoryData(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO request_logs(request_id, attempt_id, tenant_id, user_id, api_key_id,
		model_alias, provider, upstream_model, status, http_status, latency_ms, created_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), 'tenant', 'user', 'key', 'chat-default', 'tokenhub', 'hy4',
		       'success', 200, 10, date_trunc('hour', now()) + interval '1 minute'),
		       (gen_random_uuid(), gen_random_uuid(), 'tenant', 'user', 'key', 'chat-default', 'tokenhub', 'hy4',
		       'error', 502, 20, date_trunc('hour', now()))`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, resource_id, usage_details, usage_source, status)
		VALUES (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key', gen_random_uuid(), gen_random_uuid(), 'hy4',
		       '{"prompt_tokens":12,"completion_tokens":3}', 'actual', 'success'),
		       (gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key', gen_random_uuid(), gen_random_uuid(), 'hy4',
		       '{}', 'unknown', 'success')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO model_prices(model_alias, cost_input_per_1m, currency)
		VALUES ('chat-default', 1.5, 'CNY')`); err != nil {
		t.Fatal(err)
	}
}
