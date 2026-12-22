package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"token-exchange/gateway/internal/config"
	contractadmin "token-exchange/gateway/internal/contracts/adminapi"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	"token-exchange/gateway/internal/httpapi"
	"token-exchange/gateway/internal/modules/provider"
	ratelimitmodule "token-exchange/gateway/internal/modules/ratelimit"

	"github.com/alicebob/miniredis/v2"
)

func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PROVIDERS_JSON",
		"PROVIDER_A_BASE_URL",
		"PROVIDER_A_API_KEY",
		"PROVIDER_A_MODEL",
	} {
		t.Setenv(key, "")
	}
}

func TestNewProviderRegistryResolvesConfiguredProviders(t *testing.T) {
	providers := []config.ProviderConfig{
		{Name: "tokenhub", BaseURL: "https://example.test/v1", APIKey: "test-key"},
		{Name: "partner-a", BaseURL: "https://partner.test/v1", APIKey: "partner-key"},
	}
	reg, err := newProviderRegistry(providers)
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}
	if got := reg.Names(); !reflect.DeepEqual(got, []string{"partner-a", "tokenhub"}) {
		t.Fatalf("Names() = %v, want [partner-a tokenhub]", got)
	}

	var resolver contractinference.ProviderResolver = reg
	for _, pc := range providers {
		p, ok := resolver.Resolve(pc.Name)
		if !ok || p == nil {
			t.Fatalf("Resolve(%q) = (%v, %v), want registered provider", pc.Name, p, ok)
		}
		if got := p.Name(); got != pc.Name {
			t.Fatalf("Name() = %q, want %q", got, pc.Name)
		}
		if _, ok := p.(*provider.OpenAICompatible); !ok {
			t.Fatalf("Resolve(%q) returned %T, want *provider.OpenAICompatible", pc.Name, p)
		}
	}
}

func TestNewProviderRegistryWiresBaseURLAndAPIKey(t *testing.T) {
	var gotAuth, gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	reg, err := newProviderRegistry([]config.ProviderConfig{{
		Name:    "partner-a",
		BaseURL: upstream.URL + "/v1/",
		APIKey:  "partner-key",
	}})
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}
	p, ok := reg.Resolve("partner-a")
	if !ok || p == nil {
		t.Fatalf("Resolve(partner-a) = (%v, %v), want registered provider", p, ok)
	}
	resp, err := p.ChatCompletions(context.Background(), contractprovider.ChatRequest{Body: []byte(`{}`)})
	if err != nil {
		t.Fatalf("ChatCompletions: %v", err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions", gotPath)
	}
	if gotAuth != "Bearer partner-key" {
		t.Fatalf("Authorization = %q, want Bearer partner-key", gotAuth)
	}
	if string(resp.Body) != `{"ok":true}` {
		t.Fatalf("body = %q, want {\"ok\":true}", string(resp.Body))
	}
}

func TestNewProviderRegistryUnknownNameNotResolvable(t *testing.T) {
	reg, err := newProviderRegistry([]config.ProviderConfig{{
		Name:    "tokenhub",
		BaseURL: "https://example.test/v1",
		APIKey:  "test-key",
	}})
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}

	var resolver contractinference.ProviderResolver = reg
	for _, name := range []string{"", "unknown", "TokenHub"} {
		if p, ok := resolver.Resolve(name); ok || p != nil {
			t.Errorf("Resolve(%q) = (%v, %v), want (nil, false)", name, p, ok)
		}
	}
}

func TestNewProviderRegistryDuplicateRegistrationFails(t *testing.T) {
	providers := []config.ProviderConfig{
		{Name: "tokenhub", BaseURL: "https://example.test/v1", APIKey: "test-key"},
		{Name: "tokenhub", BaseURL: "https://other.test/v1", APIKey: "other-key"},
	}
	if _, err := newProviderRegistry(providers); err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("newProviderRegistry(duplicate) = %v, want already registered error", err)
	}

	// Existing instance is never replaced when a duplicate is registered directly.
	reg, err := newProviderRegistry(providers[:1])
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}
	original, ok := reg.Resolve("tokenhub")
	if !ok || original == nil {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want registered provider", original, ok)
	}
	duplicate := &contractprovider.MockProvider{NameFunc: func() string { return "tokenhub" }}
	err = reg.Register("tokenhub", duplicate)
	if err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("Register(duplicate) = %v, want already registered error", err)
	}
	got, ok := reg.Resolve("tokenhub")
	if !ok || got != original {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want original instance %v", got, ok, original)
	}
	if names := reg.Names(); !reflect.DeepEqual(names, []string{"tokenhub"}) {
		t.Fatalf("Names() = %v, want [tokenhub]", names)
	}
}

func TestNewProviderRegistryInvalidProviderFailsFast(t *testing.T) {
	tests := []struct {
		name string
		pc   config.ProviderConfig
	}{
		{name: "empty name", pc: config.ProviderConfig{BaseURL: "https://example.test/v1", APIKey: "test-key"}},
		{name: "blank name", pc: config.ProviderConfig{Name: "   ", BaseURL: "https://example.test/v1", APIKey: "test-key"}},
		{name: "empty base URL", pc: config.ProviderConfig{Name: "tokenhub", APIKey: "test-key"}},
		{name: "slash-only base URL", pc: config.ProviderConfig{Name: "tokenhub", BaseURL: "///", APIKey: "test-key"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := newProviderRegistry([]config.ProviderConfig{tc.pc})
			if err == nil || reg != nil {
				t.Fatalf("newProviderRegistry = (%v, %v), want (nil, error)", reg, err)
			}
		})
	}
}

func TestLoadAndRegistryMultipleProvidersFromEnv(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDERS_JSON", `[{"name":"tokenhub","baseURL":"https://example.test/v1","apiKey":"test-key"},{"name":"partner-a","baseURL":"https://partner.test/v1","apiKey":"partner-key"}]`)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg, err := newProviderRegistry(cfg.Providers)
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}
	if got := reg.Names(); !reflect.DeepEqual(got, []string{"partner-a", "tokenhub"}) {
		t.Fatalf("Names() = %v, want [partner-a tokenhub]", got)
	}
	for _, name := range []string{"tokenhub", "partner-a"} {
		p, ok := reg.Resolve(name)
		if !ok || p == nil || p.Name() != name {
			t.Fatalf("Resolve(%q) = (%v, %v), want provider named %q", name, p, ok, name)
		}
	}
}

func TestLoadAndRegistryLegacyProviderAFallback(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDER_A_BASE_URL", "https://example.test/v1")
	t.Setenv("PROVIDER_A_API_KEY", "test-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg, err := newProviderRegistry(cfg.Providers)
	if err != nil {
		t.Fatalf("newProviderRegistry: %v", err)
	}
	if got := reg.Names(); !reflect.DeepEqual(got, []string{"tokenhub"}) {
		t.Fatalf("Names() = %v, want [tokenhub]", got)
	}
	var resolver contractinference.ProviderResolver = reg
	p, ok := resolver.Resolve("tokenhub")
	if !ok || p == nil {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want registered provider", p, ok)
	}
	if _, ok := p.(*provider.TokenHub); !ok {
		t.Fatalf("Resolve(tokenhub) returned %T, want *provider.TokenHub", p)
	}
}

func TestLoadAndRegistryInvalidConfigFailsFast(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantSubstr string
	}{
		{name: "malformed json", raw: `[{"name":"tokenhub",]`, wantSubstr: "PROVIDERS_JSON"},
		{name: "empty array", raw: `[]`, wantSubstr: "non-empty JSON array"},
		{name: "missing field", raw: `[{"name":"tokenhub","baseURL":"https://example.test/v1"}]`, wantSubstr: `missing required field "apiKey"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("PROVIDERS_JSON", tc.raw)
			t.Setenv("PROVIDER_A_BASE_URL", "https://legacy.example/v1")
			t.Setenv("PROVIDER_A_API_KEY", "legacy-key")

			cfg, err := config.Load()
			if err == nil {
				t.Fatalf("config.Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("config.Load() error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
		})
	}
}

func TestLoadAndRegistryNoProvidersConfigured(t *testing.T) {
	clearProviderEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg, err := newProviderRegistry(cfg.Providers)
	if err == nil || reg != nil || !strings.Contains(err.Error(), "no providers configured") {
		t.Fatalf("newProviderRegistry(empty) = (%v, %v), want nil/no providers configured", reg, err)
	}
}

func TestNewRateLimiterUsesConfiguredRedisAndRPM(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.RequireAuth("test-redis-password")
	limiter, closeLimiter := newRateLimiter(config.Config{
		RedisAddr:        mr.Addr(),
		RedisPassword:    "test-redis-password",
		RateLimitRPM:     2,
		RateLimitTimeout: 100 * time.Millisecond,
	})
	defer closeLimiter()
	if limiter == nil {
		t.Fatal("newRateLimiter returned nil, want Redis-backed limiter")
	}
	if _, ok := limiter.(*ratelimitmodule.RedisLimiter); !ok {
		t.Fatalf("limiter type = %T, want *ratelimit.RedisLimiter", limiter)
	}

	ctx := context.Background()
	for i := 0; i < 2; i++ {
		decision, err := limiter.Allow(ctx, "key-1")
		if err != nil || !decision.Allowed {
			t.Fatalf("Allow #%d = (%+v, %v), want allowed", i, decision, err)
		}
	}
	decision, err := limiter.Allow(ctx, "key-1")
	if err != nil || decision.Allowed || decision.RetryAfterSeconds() < 1 {
		t.Fatalf("third Allow = (%+v, %v), want limited with RetryAfter >= 1s", decision, err)
	}
	decision, err = limiter.Allow(ctx, "key-2")
	if err != nil || !decision.Allowed {
		t.Fatalf("Allow(key-2) = (%+v, %v), want allowed", decision, err)
	}
}

func TestNewRateLimiterUnavailableRedisDoesNotBlock(t *testing.T) {
	cfg := config.Config{
		RedisAddr:        "127.0.0.1:1",
		RateLimitRPM:     60,
		RateLimitTimeout: 50 * time.Millisecond,
	}
	start := time.Now()
	limiter, closeLimiter := newRateLimiter(cfg)
	defer closeLimiter()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("newRateLimiter blocked for %v on unavailable Redis", elapsed)
	}
	if limiter == nil {
		t.Fatal("newRateLimiter returned nil, want limiter that reports backend errors for fail-open")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.RateLimitTimeout)
	defer cancel()
	if _, err := limiter.Allow(ctx, "key-1"); err == nil {
		t.Fatal("Allow on unavailable Redis succeeded, want error for fail-open")
	}
}

func TestNewRateLimiterWiredIntoHTTPAPI(t *testing.T) {
	mr := miniredis.RunT(t)
	limiter, closeLimiter := newRateLimiter(config.Config{
		RedisAddr:        mr.Addr(),
		RateLimitRPM:     1,
		RateLimitTimeout: 100 * time.Millisecond,
	})
	defer closeLimiter()

	inferenceCalls := 0
	handler := httpapi.New(httpapi.Deps{
		Cfg: config.Config{RateLimitTimeout: 100 * time.Millisecond},
		AdminRepository: &contractadmin.MockRepository{},
		AuthService: &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}, nil
			},
		},
		InferenceService: &contractinference.MockService{
			CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
				inferenceCalls++
				return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`)}, nil
			},
		},
		RateLimiter: limiter,
	})

	chatReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"chat-default","messages":[]}`))
		req.Header.Set("Authorization", "Bearer raw-token")
		return req
	}
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, chatReq())
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200; body=%s", first.Code, first.Body.String())
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, chatReq())
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" {
		t.Fatalf("second status = %d, Retry-After = %q, want 429 with Retry-After; body=%s",
			second.Code, second.Header().Get("Retry-After"), second.Body.String())
	}
	if !strings.Contains(second.Body.String(), `"type":"rate_limit_error"`) {
		t.Fatalf("429 error body = %s, want rate_limit_error", second.Body.String())
	}
	if inferenceCalls != 1 {
		t.Fatalf("inferenceCalls = %d, want 1 (429 must not enter inference)", inferenceCalls)
	}
}
