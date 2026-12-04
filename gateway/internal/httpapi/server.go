package httpapi

import (
	"net/http"
	"token-exchange/gateway/internal/config"
	"token-exchange/gateway/internal/provider"
	"token-exchange/gateway/internal/store"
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
	mux.HandleFunc("POST /v1/chat/completions", chatCompletions(deps))
	return mux
}
