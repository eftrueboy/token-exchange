package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"token-exchange/gateway/internal/config"
	"token-exchange/gateway/internal/httpapi"
	authmodule "token-exchange/gateway/internal/modules/auth"
	"token-exchange/gateway/internal/modules/facts"
	inference "token-exchange/gateway/internal/modules/inference"
	provider "token-exchange/gateway/internal/modules/provider"
	ratelimitmodule "token-exchange/gateway/internal/modules/ratelimit"
	routingmodule "token-exchange/gateway/internal/modules/routing"
	"token-exchange/gateway/internal/observability"
	"token-exchange/gateway/internal/store"

	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractratelimit "token-exchange/gateway/internal/contracts/ratelimit"

	"github.com/redis/go-redis/v9"
)

var _ facts.Transactor = (*store.Store)(nil)

// newProviderRegistryWithTimeouts builds the startup provider registry from
// configured providers using the configured timeout budgets. Construction and
// registration errors are returned to main so startup fails explicitly instead
// of serving with a missing provider.
func newProviderRegistryWithTimeouts(providers []config.ProviderConfig, nonStreamTotal, streamIdle time.Duration) (*provider.Registry, error) {
	if len(providers) == 0 {
		return nil, fmt.Errorf("no providers configured")
	}
	reg := provider.NewRegistry()
	for _, pc := range providers {
		p, err := provider.NewOpenAICompatibleWithTimeouts(pc.Name, pc.BaseURL, pc.APIKey, nonStreamTotal, streamIdle)
		if err != nil {
			return nil, fmt.Errorf("create provider %q: %w", pc.Name, err)
		}
		if err := reg.Register(p.Name(), p); err != nil {
			return nil, fmt.Errorf("register provider %q: %w", p.Name(), err)
		}
	}
	return reg, nil
}

func newProviderRegistry(providers []config.ProviderConfig) (*provider.Registry, error) {
	return newProviderRegistryWithTimeouts(providers, 0, 0)
}

var _ contractinference.ProviderResolver = (*provider.Registry)(nil)

// newRateLimiter constructs the Redis-backed RPM limiter. Redis unavailability
// at startup must never block gateway startup: log the failure and keep a limiter
// whose backend errors let httpapi fail-open and recover when Redis returns.
func newRateLimiter(cfg config.Config) (contractratelimit.Limiter, func()) {
	addr := strings.TrimSpace(cfg.RedisAddr)
	if addr == "" {
		addr = config.DefaultRedisAddr
	}
	rpm := cfg.RateLimitRPM
	if rpm <= 0 {
		rpm = config.DefaultRateLimitRPM
	}
	timeout := cfg.RateLimitTimeout
	if timeout <= 0 {
		timeout = config.DefaultRateLimitTimeout
	}

	client := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     cfg.RedisPassword,
		DialTimeout:  timeout,
		ReadTimeout:  timeout,
		WriteTimeout: timeout,
		MaxRetries:   -1,
	})
	noopClose := func() {}

	pingCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		log.Printf("redis rate limit backend unavailable addr=%s: %v; continuing with fail-open", addr, err)
	}

	limiter, err := ratelimitmodule.NewRedisLimiter(client, ratelimitmodule.Config{
		Window: time.Minute,
		Limit:  rpm,
	})
	if err != nil {
		log.Printf("rate limiter setup failed: %v; continuing with fail-open", err)
		_ = client.Close()
		return nil, noopClose
	}
	return limiter, func() { _ = client.Close() }
}

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx := context.Background()

	registry, err := newProviderRegistryWithTimeouts(cfg.Providers, cfg.ProviderNonStreamTimeout, cfg.ProviderStreamIdleTimeout)
	if err != nil {
		log.Fatalf("provider registry: %v", err)
	}

	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer st.Close()

	var resolver contractinference.ProviderResolver = registry
	observer := observability.NewObserver()
	limiter, closeRateLimiter := newRateLimiter(cfg)
	defer closeRateLimiter()

	factsSvc := facts.NewService(st)
	var blockedKeyHashes []string
	if !cfg.AllowDemoCredentials {
		blockedKeyHashes = append(blockedKeyHashes, config.DemoAPIKeyHash)
	}
	authSvc := authmodule.NewService(authmodule.NewPostgresRepository(st.DB()), blockedKeyHashes...)
	routingSvc := routingmodule.NewService(routingmodule.NewPostgresRepository(st.DB()))
	inferenceSvc := inference.NewService(routingSvc, resolver, factsSvc, observer)

	srv := &http.Server{
		Addr: ":" + cfg.Port,
		Handler: httpapi.New(httpapi.Deps{
			Cfg:              cfg,
			Store:            st,
			InferenceService: inferenceSvc,
			AuthService:      authSvc,
			RateLimiter:      limiter,
		}),
	}
	log.Printf("gateway listening on :%s", cfg.Port)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
