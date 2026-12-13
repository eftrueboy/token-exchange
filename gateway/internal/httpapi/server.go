package httpapi

import (
	"net/http"
	"token-exchange/gateway/internal/auth"
	"token-exchange/gateway/internal/config"
	"token-exchange/gateway/internal/provider"
	"token-exchange/gateway/internal/store"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Deps struct {
	Cfg      config.Config
	Store    *store.Store
	Provider provider.Provider
}

func New(deps Deps) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	chatHandler := chatCompletions(deps)
	authMiddleware := auth.Middleware(deps.Store)
	mux.Handle("POST /v1/chat/completions", authMiddleware(chatHandler))
	mux.Handle("GET /metrics", promhttp.Handler())

	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /admin/requests", listRecentRequests(deps))
	mux.Handle("/admin/", adminAuthMiddleware(deps.Cfg.AdminToken, adminMux))

	return mux
}
