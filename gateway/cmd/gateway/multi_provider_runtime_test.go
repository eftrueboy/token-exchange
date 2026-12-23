package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"token-exchange/gateway/internal/config"
	"token-exchange/gateway/internal/httpapi"
	"token-exchange/gateway/internal/modules/auth"
	"token-exchange/gateway/internal/modules/facts"
	inferencemodule "token-exchange/gateway/internal/modules/inference"
	"token-exchange/gateway/internal/modules/routing"
	"token-exchange/gateway/internal/observability"
	"token-exchange/gateway/internal/store"
)

func TestMultiProviderRuntimeRoutingAndFactsPostgres(t *testing.T) {
	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()

	var hitsA, hitsB atomic.Int32
	serverA := newOpenAICompatStub(t, "key-a", "model-a", &hitsA)
	defer serverA.Close()
	serverB := newOpenAICompatStub(t, "key-b", "model-b", &hitsB)
	defer serverB.Close()

	t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[
		{"name":"provider-a","baseURL":%q,"apiKey":"key-a"},
		{"name":"provider-b","baseURL":%q,"apiKey":"key-b"}
	]`, serverA.URL, serverB.URL))
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)

	rawKey := seedRuntimeAPIKey(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES
		('runtime-alias-a', 'provider-a', 'model-a'),
		('runtime-alias-b', 'provider-b', 'model-b')`); err != nil {
		t.Fatal(err)
	}

	beforeReqA := testutil.ToFloat64(observability.RequestsTotal.WithLabelValues("runtime-alias-a", "provider-a", "success"))
	beforeReqB := testutil.ToFloat64(observability.RequestsTotal.WithLabelValues("runtime-alias-b", "provider-b", "success"))
	beforeProvA := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues("provider-a", "success"))
	beforeProvB := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues("provider-b", "success"))

	for _, alias := range []string{"runtime-alias-a", "runtime-alias-b"} {
		for _, stream := range []bool{false, true} {
			body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"ping"}]}`, alias, stream)
			recorder := doMultiProviderChatRequest(t, handler, rawKey, body)
			if recorder.Code != http.StatusOK {
				t.Fatalf("alias=%s stream=%t status=%d body=%s", alias, stream, recorder.Code,
					redactRuntimeSecrets(recorder.Body.String(), "key-a", "key-b", rawKey))
			}
			if strings.Contains(recorder.Body.String(), "key-a") || strings.Contains(recorder.Body.String(), "key-b") {
				t.Fatalf("response for %s leaked provider credentials", alias)
			}
			if stream {
				if !strings.Contains(recorder.Body.String(), "data:") || !strings.Contains(recorder.Body.String(), "[DONE]") {
					t.Fatalf("SSE response for %s missing data or [DONE]: %s", alias, recorder.Body.String())
				}
			}
		}
	}

	if gotA, gotB := hitsA.Load(), hitsB.Load(); gotA != 2 || gotB != 2 {
		t.Fatalf("upstream hits = (provider-a=%d, provider-b=%d), want (2,2)", gotA, gotB)
	}
	assertRuntimeProviderFacts(t, pool, "provider-a", "runtime-alias-a", 2, true)
	assertRuntimeProviderFacts(t, pool, "provider-b", "runtime-alias-b", 2, true)
	if got := testutil.ToFloat64(observability.RequestsTotal.WithLabelValues("runtime-alias-a", "provider-a", "success")) - beforeReqA; got != 2 {
		t.Fatalf("gateway_requests_total(alias-a,provider-a) delta = %v, want 2", got)
	}
	if got := testutil.ToFloat64(observability.RequestsTotal.WithLabelValues("runtime-alias-b", "provider-b", "success")) - beforeReqB; got != 2 {
		t.Fatalf("gateway_requests_total(alias-b,provider-b) delta = %v, want 2", got)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues("provider-a", "success")) - beforeProvA; got != 2 {
		t.Fatalf("gateway_provider_requests_total(provider-a) delta = %v, want 2", got)
	}
	if got := testutil.ToFloat64(observability.ProviderRequestsTotal.WithLabelValues("provider-b", "success")) - beforeProvB; got != 2 {
		t.Fatalf("gateway_provider_requests_total(provider-b) delta = %v, want 2", got)
	}
}

func TestMultiProviderRuntimeRealUpstream(t *testing.T) {
	if os.Getenv("PROVIDER_REAL_UPSTREAM") != "1" {
		t.Skip("PROVIDER_REAL_UPSTREAM=1 is not set")
	}
	baseA := strings.TrimSpace(os.Getenv("PROVIDER_A_BASE_URL"))
	keyA := strings.TrimSpace(os.Getenv("PROVIDER_A_API_KEY"))
	if baseA == "" || keyA == "" {
		t.Skip("PROVIDER_A_BASE_URL/PROVIDER_A_API_KEY are not set")
	}
	modelA := strings.TrimSpace(os.Getenv("PROVIDER_A_MODEL"))
	if modelA == "" {
		modelA = "hy4"
	}

	pool, dsn := newMultiProviderTestSchema(t)
	ctx := context.Background()
	baseB := strings.TrimSpace(os.Getenv("PROVIDER_B_BASE_URL"))
	keyB := strings.TrimSpace(os.Getenv("PROVIDER_B_API_KEY"))
	modelB := strings.TrimSpace(os.Getenv("PROVIDER_B_MODEL"))
	if baseB == "" || keyB == "" {
		t.Log("PROVIDER_B_* is not set: secondary endpoint uses a local OpenAI-compatible stub, not a second commercial upstream")
		var hitsB atomic.Int32
		stubB := newOpenAICompatStub(t, "local-secondary-key", "local-secondary-model", &hitsB)
		defer stubB.Close()
		baseB, keyB, modelB = stubB.URL, "local-secondary-key", "local-secondary-model"
	}
	if modelB == "" {
		modelB = "hy4"
	}

	t.Setenv("PROVIDERS_JSON", fmt.Sprintf(`[
		{"name":"tokenhub-real","baseURL":%q,"apiKey":%q},
		{"name":"secondary-real","baseURL":%q,"apiKey":%q}
	]`, baseA, keyA, baseB, keyB))
	t.Setenv("PROVIDER_NON_STREAM_TIMEOUT", "30s")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	handler := newMultiProviderRuntimeHandler(t, ctx, dsn, cfg)

	rawKey := seedRuntimeAPIKey(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO model_aliases(alias, provider, upstream_model) VALUES
		('runtime-real-a', 'tokenhub-real', $1),
		('runtime-real-b', 'secondary-real', $2)`, modelA, modelB); err != nil {
		t.Fatal(err)
	}

	for _, alias := range []string{"runtime-real-a", "runtime-real-b"} {
		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"Reply with OK"}]}`, alias)
		recorder := doMultiProviderChatRequest(t, handler, rawKey, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("real upstream alias=%s status=%d body=%s", alias, recorder.Code,
				redactRuntimeSecrets(recorder.Body.String(), keyA, keyB, rawKey))
		}
		if strings.Contains(recorder.Body.String(), keyA) || strings.Contains(recorder.Body.String(), keyB) {
			t.Fatal("response leaked provider credentials")
		}
	}
	assertRuntimeProviderFacts(t, pool, "tokenhub-real", "runtime-real-a", 1, false)
	assertRuntimeProviderFacts(t, pool, "secondary-real", "runtime-real-b", 1, false)
}

var bearerPattern = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._\-]+`)

func redactRuntimeSecrets(text string, secrets ...string) string {
	text = bearerPattern.ReplaceAllString(text, "Bearer [redacted]")
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func newMultiProviderTestSchema(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	parsedDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "multi_provider_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	poolCfg = poolCfg.Copy()
	poolCfg.ConnConfig.RuntimeParams["search_path"] = fmt.Sprintf(`"%s", public`, schema)
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)); err != nil {
		t.Fatal(err)
	}
	var currentSchema string
	if err := pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&currentSchema); err != nil {
		t.Fatal(err)
	}
	if currentSchema != schema {
		t.Fatalf("current_schema() = %q, want %q", currentSchema, schema)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	for _, name := range []string{"001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql", "004_usage_idempotency.sql"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	query := parsedDSN.Query()
	query.Del("options")
	query.Set("search_path", fmt.Sprintf(`"%s", public`, schema))
	parsedDSN.RawQuery = query.Encode()
	return pool, parsedDSN.String()
}

func newOpenAICompatStub(t *testing.T, expectedKey, expectedModel string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("stub path = %q, want /chat/completions", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+expectedKey {
			t.Errorf("stub Authorization mismatch (got %d bytes, want provider key)", len(got))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode stub request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Model != expectedModel {
			t.Errorf("upstream model = %q, want %q", req.Model, expectedModel)
			http.Error(w, "unexpected model", http.StatusBadRequest)
			return
		}
		hits.Add(1)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-stub\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-stub","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
}

func newMultiProviderRuntimeHandler(t *testing.T, ctx context.Context, dsn string, cfg config.Config) http.Handler {
	t.Helper()
	st, err := store.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	registry, err := newProviderRegistryWithTimeouts(cfg.Providers, cfg.ProviderNonStreamTimeout, cfg.ProviderStreamIdleTimeout)
	if err != nil {
		t.Fatal(err)
	}
	observer := observability.NewObserver()
	inferenceSvc := inferencemodule.NewService(
		routing.NewService(routing.NewPostgresRepository(st.DB())),
		registry,
		facts.NewService(st),
		observer,
	)
	return httpapi.New(httpapi.Deps{
		Cfg:              cfg,
		Store:            st,
		AuthService:      auth.NewService(auth.NewPostgresRepository(st.DB())),
		InferenceService: inferenceSvc,
	})
}

func seedRuntimeAPIKey(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	rawKey := "sk-runtime-" + uuid.NewString()
	sum := sha256.Sum256([]byte(rawKey))
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO api_keys(id, tenant_id, user_id, key_hash) VALUES ($1, 'tenant', 'user', $2)`,
		"key_runtime_"+uuid.NewString(), hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	return rawKey
}

func doMultiProviderChatRequest(t *testing.T, handler http.Handler, rawKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+rawKey)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func assertRuntimeProviderFacts(t *testing.T, pool *pgxpool.Pool, providerName, alias string, want int, requireActualUsage bool) {
	t.Helper()
	ctx := context.Background()
	var logs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM request_logs WHERE provider=$1 AND model_alias=$2 AND status='success'`,
		providerName, alias).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if logs != want {
		t.Fatalf("request_logs(provider=%s, alias=%s) = %d, want %d", providerName, alias, logs, want)
	}
	var usage int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM usage_events WHERE event_type='llm_call' AND request_id IN
		(SELECT request_id FROM request_logs WHERE provider=$1 AND model_alias=$2 AND status='success')`,
		providerName, alias).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage != want {
		t.Fatalf("usage_events(provider=%s, alias=%s) = %d, want %d", providerName, alias, usage, want)
	}
	if requireActualUsage {
		var actual int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM usage_events WHERE usage_source='actual' AND event_type='llm_call'
			AND request_id IN (SELECT request_id FROM request_logs WHERE provider=$1 AND model_alias=$2 AND status='success')`,
			providerName, alias).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if actual != want {
			t.Fatalf("usage_events(usage_source=actual, provider=%s, alias=%s) = %d, want %d", providerName, alias, actual, want)
		}
	}
}
