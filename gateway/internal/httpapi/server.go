package httpapi

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"token-exchange/gateway/internal/config"
	contractadmin "token-exchange/gateway/internal/contracts/adminapi"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractratelimit "token-exchange/gateway/internal/contracts/ratelimit"
	adminmodule "token-exchange/gateway/internal/modules/adminapi"
	"token-exchange/gateway/internal/observability"
	"token-exchange/gateway/internal/store"
	"token-exchange/gateway/internal/transport/httpjson"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type ContextKey string

const KeyInfoKey ContextKey = "key_info"

type Deps struct {
	Cfg              config.Config
	Store            *store.Store
	InferenceService contractinference.Service
	AdminRepository  contractadmin.Repository
	AuthService      contractauth.Service
	RateLimiter      contractratelimit.Limiter
}

func New(deps Deps) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	chatHandler := rateLimitMiddleware(deps.RateLimiter, deps.Cfg.RateLimitTimeout)(chatCompletions(deps))
	authMiddleware := apiKeyAuthMiddleware(deps.AuthService)
	mux.Handle("POST /v1/chat/completions", authMiddleware(chatHandler))
	mux.Handle("GET /metrics", promhttp.Handler())

	adminRepository := deps.AdminRepository
	if adminRepository == nil {
		adminRepository = adminmodule.NewPostgresRepository(deps.Store.DB())
	}
	adminProviderCfg := adminmodule.ProviderConfig{
		Providers: providerRuntimeByConfig(deps.Cfg.Providers),
	}
	// Legacy TokenHub fields are only used when no provider list was configured;
	// a configured list must never fall back to them for unregistered names.
	if deps.Cfg.Providers == nil {
		adminProviderCfg.TokenHubBaseURL = deps.Cfg.ProviderABaseURL
		adminProviderCfg.TokenHubKeySet = deps.Cfg.ProviderAAPIKey != ""
	}
	adminHandler := adminmodule.NewHandler(adminRepository, adminProviderCfg)
	sessions := newAdminSessions(deps.Cfg.AdminSessionTTL)
	secureCookie := deps.Cfg.AdminCookieSecure
	mux.Handle("POST /admin/login", adminLoginHandler(deps.Cfg.AdminToken, sessions, secureCookie))
	mux.Handle("POST /admin/logout", adminLogoutHandler(sessions, secureCookie))
	mux.Handle("GET /admin/session", adminAuthMiddleware(sessions, adminSessionStatusHandler()))
	mux.Handle("/admin/", adminAuthMiddleware(sessions, adminHandler))

	return mux
}

// providerRuntimeByConfig builds non-secret runtime information for each
// configured provider so Admin API can enrich the provider list without ever
// exposing API keys.
func providerRuntimeByConfig(providers []config.ProviderConfig) map[string]adminmodule.ProviderRuntime {
	if len(providers) == 0 {
		return nil
	}
	runtime := make(map[string]adminmodule.ProviderRuntime, len(providers))
	for _, p := range providers {
		runtime[p.Name] = adminmodule.ProviderRuntime{
			BaseURL:       p.BaseURL,
			KeyConfigured: p.APIKey != "",
		}
	}
	return runtime
}

// apiKeyAuthMiddleware 校验 Bearer Token 并通过注入的鉴权服务解析身份。
// 契约提供方将无行、非 active 与数据库错误统一转换为
// contractauth.ErrInvalidCredentials；调用方保持 401 响应与错误结构不变。
func apiKeyAuthMiddleware(svc contractauth.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				writeAuthError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
				return
			}
			if svc == nil {
				writeAuthError(w, http.StatusUnauthorized, "invalid API key")
				return
			}

			token := strings.TrimPrefix(authHeader, "Bearer ")
			info, err := svc.Authenticate(r.Context(), token)
			if err != nil {
				writeAuthError(w, http.StatusUnauthorized, "invalid API key")
				return
			}

			ctx := context.WithValue(r.Context(), KeyInfoKey, info)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func writeAuthError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(`{"error":{"message":"` + msg + `","type":"invalid_request_error"}}`))
}

// rateLimitMiddleware enforces the RPM contract after authentication and
// before chatCompletions. It checks the server-side APIKeyID with a bounded
// context; a backend error is fail-open (logged and counted as error), while
// an explicit denial returns 429 + Retry-After without entering inference or
// writing any request/usage facts.
func rateLimitMiddleware(limiter contractratelimit.Limiter, timeout time.Duration) func(http.Handler) http.Handler {
	if timeout <= 0 {
		timeout = config.DefaultRateLimitTimeout
	}
	return func(next http.Handler) http.Handler {
		if limiter == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			keyInfo, ok := r.Context().Value(KeyInfoKey).(contractauth.KeyInfo)
			if !ok || strings.TrimSpace(keyInfo.APIKeyID) == "" {
				// No authenticated subject: let chatCompletions return 401.
				next.ServeHTTP(w, r)
				return
			}

			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			decision, err := limiter.Allow(ctx, keyInfo.APIKeyID)
			switch {
			case err != nil:
				observability.RateLimitChecksTotal.WithLabelValues("error").Inc()
				log.Printf("event=rate_limit_backend_error backend=redis fail_mode=fail_open subject_id=%s err=%v",
					keyInfo.APIKeyID, err)
				next.ServeHTTP(w, r)
			case !decision.Allowed:
				retrySeconds := decision.RetryAfterSeconds()
				observability.RateLimitChecksTotal.WithLabelValues("limited").Inc()
				log.Printf("event=rate_limit_rejected dimension=rpm scope_type=key subject_id=%s retry_after_seconds=%d",
					keyInfo.APIKeyID, retrySeconds)
				w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
				httpjson.WriteErrorWithType(w, http.StatusTooManyRequests, "rate limit exceeded", "rate_limit_error")
			default:
				observability.RateLimitChecksTotal.WithLabelValues("allowed").Inc()
				next.ServeHTTP(w, r)
			}
		})
	}
}
