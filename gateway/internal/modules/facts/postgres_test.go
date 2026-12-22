package facts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFinalizeNonStreamPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)

	req, result := validRequest(), validResult()
	if err := svc.FinalizeNonStream(context.Background(), req, result); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeNonStream(context.Background(), req, result); err != nil {
		t.Fatalf("repeat finalization: %v", err)
	}
	assertFactCounts(t, pool, 1, 1)

	var source string
	var prompt int64
	if err := pool.QueryRow(context.Background(), `SELECT usage_source, (usage_details->>'prompt_tokens')::bigint
		FROM usage_events`).Scan(&source, &prompt); err != nil {
		t.Fatal(err)
	}
	if source != "actual" || prompt != 12 {
		t.Fatalf("source=%q prompt=%d", source, prompt)
	}

	conflict := result
	conflict.Usage = NormalizeUsage(jsonRaw(`{"prompt_tokens":99}`))
	if err := svc.FinalizeNonStream(context.Background(), req, conflict); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("conflict error = %v, want ErrFactConflict", err)
	}
	conflict = result
	conflict.HTTPStatus = 201
	if err := svc.FinalizeNonStream(context.Background(), req, conflict); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("HTTP status conflict = %v, want ErrFactConflict", err)
	}
	conflict = result
	conflict.LatencyMs++
	if err := svc.FinalizeNonStream(context.Background(), req, conflict); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("latency conflict = %v, want ErrFactConflict", err)
	}
	conflict = result
	conflict.ErrorCode = "different_error"
	if err := svc.FinalizeNonStream(context.Background(), req, conflict); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("error code conflict = %v, want ErrFactConflict", err)
	}
	assertFactCounts(t, pool, 1, 1)
}

func TestFinalizeNonStreamRollbackPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	if _, err := pool.Exec(context.Background(), `CREATE FUNCTION reject_usage() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected usage failure'; END $$;
		CREATE TRIGGER reject_usage BEFORE INSERT ON usage_events FOR EACH ROW EXECUTE FUNCTION reject_usage()`); err != nil {
		t.Fatal(err)
	}

	err := svc.FinalizeNonStream(context.Background(), validRequest(), validResult())
	if err == nil {
		t.Fatal("expected injected failure")
	}
	if !strings.Contains(err.Error(), "insert usage fact") || !strings.Contains(err.Error(), "injected usage failure") {
		t.Fatalf("err = %v, want insert usage fact wrapping injected usage failure", err)
	}
	assertFactCounts(t, pool, 0, 0)
}

func TestFinalizeNonStreamConcurrentPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	req, result := validRequest(), validResult()

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			local := result
			local.Usage = NormalizeUsage(jsonRaw(fmt.Sprintf(`{"prompt_tokens":%d}`, index+1)))
			errs <- svc.FinalizeNonStream(context.Background(), req, local)
		}(i)
	}
	wg.Wait()
	close(errs)
	succeeded := 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrFactConflict) {
			t.Fatal(err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful finalizations = %d, want 1", succeeded)
	}
	assertFactCounts(t, pool, 1, 1)
}

func TestUsageUniqueIndexRejectsDuplicatesPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	// The unique index is introduced by migration 004; this test first creates a
	// duplicate using 001-003 only, then verifies 004 fails on it.
	_, pool := newTestService(t, "001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql")
	req := validRequest()
	for i := 0; i < 2; i++ {
		_, err := pool.Exec(context.Background(), `INSERT INTO usage_events(event_id, event_type,
			tenant_id, user_id, api_key_id, request_id, attempt_id, usage_details, usage_source, status)
			VALUES (gen_random_uuid(), 'llm_call', $1, $2, $3, $4, $5, '{}', 'unknown', 'success')`,
			req.TenantID, req.UserID, req.APIKeyID, req.RequestID, req.AttemptID)
		if err != nil {
			t.Fatal(err)
		}
	}

	migration, err := os.ReadFile(migrationPath("004_usage_idempotency.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(migration)); err == nil {
		t.Fatal("expected duplicate usage to violate migration unique index")
	}
}

func TestFinalizeStreamPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	req, result := validRequest(), validResult()

	// Streaming success and repeat idempotency.
	if err := svc.FinalizeStream(context.Background(), req, result); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeStream(context.Background(), req, result); err != nil {
		t.Fatalf("repeat finalization: %v", err)
	}
	assertFactCounts(t, pool, 1, 1)

	var source string
	var prompt int64
	if err := pool.QueryRow(context.Background(), `SELECT usage_source, (usage_details->>'prompt_tokens')::bigint
		FROM usage_events WHERE request_id = $1`, req.RequestID).Scan(&source, &prompt); err != nil {
		t.Fatal(err)
	}
	if source != "actual" || prompt != 12 {
		t.Fatalf("source=%q prompt=%d", source, prompt)
	}

	// Conflicting streaming facts return ErrFactConflict without adding rows.
	conflict := result
	conflict.Usage = NormalizeUsage(jsonRaw(`{"prompt_tokens":99}`))
	if err := svc.FinalizeStream(context.Background(), req, conflict); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("conflict error = %v, want ErrFactConflict", err)
	}
	assertFactCounts(t, pool, 1, 1)

	// Client cancellation fact fixed by the caller: error + client_cancelled,
	// retaining valid actual Usage already received before cancellation.
	cancelReq, cancel := validRequest2(), cancelResult()
	if err := svc.FinalizeStream(context.Background(), cancelReq, cancel); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeStream(context.Background(), cancelReq, cancel); err != nil {
		t.Fatalf("repeat cancellation finalization: %v", err)
	}
	assertFactCounts(t, pool, 2, 2)

	var status, errorCode string
	var httpStatus, latencyMs int
	if err := pool.QueryRow(context.Background(), `SELECT status, http_status, latency_ms, error_code
		FROM request_logs WHERE request_id = $1`, cancelReq.RequestID).Scan(
		&status, &httpStatus, &latencyMs, &errorCode); err != nil {
		t.Fatal(err)
	}
	if status != "error" || errorCode != "client_cancelled" || httpStatus != 200 || latencyMs != 55 {
		t.Fatalf("cancel request fact = %s/%d/%d/%q", status, httpStatus, latencyMs, errorCode)
	}
	var cancelSource, usageStatus string
	var cancelPrompt int64
	if err := pool.QueryRow(context.Background(), `SELECT usage_source, status, (usage_details->>'prompt_tokens')::bigint
		FROM usage_events WHERE request_id = $1`, cancelReq.RequestID).Scan(
		&cancelSource, &usageStatus, &cancelPrompt); err != nil {
		t.Fatal(err)
	}
	if cancelSource != "actual" || usageStatus != "success" || cancelPrompt != 12 {
		t.Fatalf("cancel usage fact = %q/%q/%d", cancelSource, usageStatus, cancelPrompt)
	}

	// Cancellation conflict behavior stays unchanged for both error code and usage.
	conflictCancel := cancel
	conflictCancel.ErrorCode = "other_error"
	if err := svc.FinalizeStream(context.Background(), cancelReq, conflictCancel); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("cancel error code conflict = %v, want ErrFactConflict", err)
	}
	conflictCancel = cancel
	conflictCancel.Usage = NormalizeUsage(jsonRaw(`{"prompt_tokens":99}`))
	if err := svc.FinalizeStream(context.Background(), cancelReq, conflictCancel); !errors.Is(err, ErrFactConflict) {
		t.Fatalf("cancel usage conflict = %v, want ErrFactConflict", err)
	}
	assertFactCounts(t, pool, 2, 2)

	// Streaming upstream failure may also retain valid actual Usage.
	failedReq, failed := validRequest3(), cancelResult()
	failed.ErrorCode = "upstream_error"
	if err := svc.FinalizeStream(context.Background(), failedReq, failed); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeStream(context.Background(), failedReq, failed); err != nil {
		t.Fatalf("repeat failed finalization: %v", err)
	}
	assertFactCounts(t, pool, 3, 3)

	// Cancellation with no confirmed token usage keeps unknown.
	unknownReq, unknownCancel := validRequest4(), cancelUnknownResult()
	if err := svc.FinalizeStream(context.Background(), unknownReq, unknownCancel); err != nil {
		t.Fatal(err)
	}
	assertFactCounts(t, pool, 4, 4)
	var unknownSource string
	var details []byte
	if err := pool.QueryRow(context.Background(), `SELECT usage_source, usage_details
		FROM usage_events WHERE request_id = $1`, unknownReq.RequestID).Scan(
		&unknownSource, &details); err != nil {
		t.Fatal(err)
	}
	if unknownSource != "unknown" || string(details) != "{}" {
		t.Fatalf("unknown cancel usage fact = %q/%s", unknownSource, details)
	}
}

// TestFinalizeStreamConcurrentIdenticalPostgres verifies that concurrent
// finalizations of the same streaming fact are all idempotently successful and
// produce exactly one request_logs row and one usage_events row.
func TestFinalizeStreamConcurrentIdenticalPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	req, result := validRequest(), validResult()

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- svc.FinalizeStream(context.Background(), req, result)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("identical concurrent finalization failed: %v", err)
		}
	}
	assertFactCounts(t, pool, 1, 1)
	assertStreamFacts(t, pool, req, result)
}

// TestFinalizeStreamConcurrentConflictingPostgres verifies that only one of
// concurrently finalizing different facts wins, all others observe
// ErrFactConflict, and the committed request and usage rows come from the same
// winning fact (no hybrid state).
func TestFinalizeStreamConcurrentConflictingPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	req, base := validRequest(), validResult()

	const workers = 8
	candidates := make([]Result, workers)
	for i := range candidates {
		candidate := base
		candidate.Usage = NormalizeUsage(jsonRaw(fmt.Sprintf(
			`{"prompt_tokens":%d,"completion_tokens":3}`, i+1)))
		if i == workers-1 {
			candidate.LatencyMs++ // also vary the request fact, not only usage
		}
		candidates[i] = candidate
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range candidates {
		wg.Add(1)
		go func(result Result) {
			defer wg.Done()
			<-start
			errs <- svc.FinalizeStream(context.Background(), req, result)
		}(candidates[i])
	}
	close(start)
	wg.Wait()
	close(errs)

	succeeded := 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrFactConflict) {
			t.Fatalf("conflicting concurrent finalization error = %v, want ErrFactConflict", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful finalizations = %d, want 1", succeeded)
	}
	assertFactCounts(t, pool, 1, 1)

	winner := -1
	for i, candidate := range candidates {
		if streamFactMatches(t, pool, req, candidate) {
			winner = i
			break
		}
	}
	if winner < 0 {
		t.Fatal("committed request/usage pair does not match any attempted fact (hybrid state)")
	}
}

// TestFinalizeStreamRollbackPostgres injects a usage_events insert failure and
// asserts that the whole finalization transaction rolls back, leaving no
// request_logs or usage_events row.
func TestFinalizeStreamRollbackPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	if _, err := pool.Exec(context.Background(), `CREATE FUNCTION reject_usage() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected usage failure'; END $$;
		CREATE TRIGGER reject_usage BEFORE INSERT ON usage_events FOR EACH ROW EXECUTE FUNCTION reject_usage()`); err != nil {
		t.Fatal(err)
	}

	err := svc.FinalizeStream(context.Background(), validRequest(), validResult())
	if err == nil {
		t.Fatal("expected injected usage failure")
	}
	if !strings.Contains(err.Error(), "insert usage fact") || !strings.Contains(err.Error(), "injected usage failure") {
		t.Fatalf("err = %v, want insert usage fact wrapping injected usage failure", err)
	}
	assertFactCounts(t, pool, 0, 0)
}

// TestFinalizeStreamCancellationVsUnknownConcurrentPostgres races a
// cancellation carrying confirmed actual Usage against a cancellation with
// unknown Usage for the same request. Each candidate is submitted four times:
// the winning fact group's identical finalizations are idempotent (4 nil),
// while the losing fact group's four finalizations return ErrFactConflict.
// The committed request/usage pair must stay internally consistent.
func TestFinalizeStreamCancellationVsUnknownConcurrentPostgres(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	svc, pool := newTestService(t)
	req := validRequest()
	candidates := []Result{cancelResult(), cancelUnknownResult()}

	const workersPerFact = 4
	workers := workersPerFact * len(candidates)
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(result Result) {
			defer wg.Done()
			<-start
			errs <- svc.FinalizeStream(context.Background(), req, result)
		}(candidates[i%len(candidates)])
	}
	close(start)
	wg.Wait()
	close(errs)

	succeeded, conflicts := 0, 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if errors.Is(err, ErrFactConflict) {
			conflicts++
		} else {
			t.Fatalf("cancel/unknown race error = %v, want ErrFactConflict", err)
		}
	}
	if succeeded != workersPerFact || conflicts != workersPerFact {
		t.Fatalf("successful=%d conflicts=%d, want %d/%d (one winning fact group is idempotent)",
			succeeded, conflicts, workersPerFact, workersPerFact)
	}
	assertFactCounts(t, pool, 1, 1)

	if !streamFactMatches(t, pool, req, candidates[0]) &&
		!streamFactMatches(t, pool, req, candidates[1]) {
		t.Fatal("committed cancellation fact mixes client_cancelled with inconsistent usage (actual/unknown hybrid)")
	}
}

// streamFactMatches reports whether the committed request and usage pair for
// req equals result in every persisted comparison field used by finalize.
func streamFactMatches(t *testing.T, pool *pgxpool.Pool, req Request, result Result) bool {
	t.Helper()
	var status, source, usageStatus, resource string
	var errorCode sql.NullString
	var httpStatus, latency int
	var detailsEqual bool
	err := pool.QueryRow(context.Background(), `SELECT rl.status, rl.error_code,
		rl.http_status, rl.latency_ms, ue.usage_details = $2::jsonb,
		ue.usage_source, ue.status, ue.resource_id
		FROM request_logs rl JOIN usage_events ue
		ON ue.request_id = rl.request_id AND ue.attempt_id = rl.attempt_id
		WHERE rl.request_id = $1 AND ue.event_type = 'llm_call'`,
		req.RequestID, string(result.Usage.Details)).Scan(
		&status, &errorCode, &httpStatus, &latency, &detailsEqual,
		&source, &usageStatus, &resource)
	if err != nil {
		t.Fatal(err)
	}
	expectedErrorCode := sql.NullString{String: result.ErrorCode, Valid: result.ErrorCode != ""}
	return status == result.Status && errorCode == expectedErrorCode &&
		httpStatus == result.HTTPStatus && latency == result.LatencyMs &&
		detailsEqual && source == result.Usage.Source &&
		usageStatus == "success" && resource == req.UpstreamModel
}

func assertStreamFacts(t *testing.T, pool *pgxpool.Pool, req Request, result Result) {
	t.Helper()
	if !streamFactMatches(t, pool, req, result) {
		t.Fatalf("committed streaming facts do not match result = %#v", result)
	}
}

func newTestService(t *testing.T, migrations ...string) (Service, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "fact_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	if _, err := pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if len(migrations) == 0 {
		migrations = []string{"001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql", "004_usage_idempotency.sql"}
	}
	for _, name := range migrations {
		body, err := os.ReadFile(migrationPath(name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return NewService(pool), pool
}

func migrationPath(name string) string {
	return filepath.Join("..", "..", "..", "..", "migrations", name)
}

func assertFactCounts(t *testing.T, pool *pgxpool.Pool, requests, usage int) {
	t.Helper()
	var gotRequests, gotUsage int
	if err := pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM request_logs), (SELECT count(*) FROM usage_events)`).
		Scan(&gotRequests, &gotUsage); err != nil {
		t.Fatal(err)
	}
	if gotRequests != requests || gotUsage != usage {
		t.Fatalf("counts requests=%d usage=%d, want %d/%d", gotRequests, gotUsage, requests, usage)
	}
}

func jsonRaw(value string) []byte { return []byte(value) }
