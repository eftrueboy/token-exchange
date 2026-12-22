package adminapi

import (
	"net/http"
	"strconv"

	contract "token-exchange/gateway/internal/contracts/adminapi"
	"token-exchange/gateway/internal/transport/httpjson"
)

// ProviderRuntime holds the non-secret runtime information exposed for one
// configured provider. API keys are never stored here or returned by Admin API.
type ProviderRuntime struct {
	BaseURL       string
	KeyConfigured bool
}

type ProviderConfig struct {
	TokenHubBaseURL string
	TokenHubKeySet  bool
	Providers       map[string]ProviderRuntime
}

func NewHandler(repo contract.Repository, cfg ProviderConfig) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/requests", listRecentRequests(repo))
	mux.HandleFunc("GET /admin/overview", getOverview(repo))
	mux.HandleFunc("GET /admin/timeseries", getTimeseries(repo))
	mux.HandleFunc("GET /admin/usage/events", listUsageEvents(repo))
	mux.HandleFunc("GET /admin/models", listModels(repo))
	mux.HandleFunc("GET /admin/providers", listProviders(repo, cfg))
	return mux
}

func listRecentRequests(repo contract.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := queryLimit(r, 20, 200)
		logs, err := repo.ListRecentRequests(r.Context(), limit)
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpjson.WriteJSON(w, http.StatusOK, map[string]any{"data": logs})
	}
}

func getOverview(repo contract.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ov, err := repo.GetOverview(r.Context())
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpjson.WriteJSON(w, http.StatusOK, ov)
	}
}

func getTimeseries(repo contract.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hours := queryInt(r, "hours", 24, 168)
		points, err := repo.GetTimeseries(r.Context(), hours)
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpjson.WriteJSON(w, http.StatusOK, map[string]any{"data": points})
	}
}

func listUsageEvents(repo contract.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := queryLimit(r, 20, 200)
		events, err := repo.ListUsageEvents(r.Context(), limit)
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpjson.WriteJSON(w, http.StatusOK, map[string]any{"data": events})
	}
}

func listModels(repo contract.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		aliases, prices, err := repo.ListModels(r.Context())
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpjson.WriteJSON(w, http.StatusOK, map[string]any{
			"aliases": aliases,
			"prices":  prices,
		})
	}
}

func listProviders(repo contract.Repository, cfg ProviderConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		providers, err := repo.ListProviders(r.Context())
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for i := range providers {
			if runtime, ok := cfg.Providers[providers[i].Name]; ok {
				providers[i].BaseURL = runtime.BaseURL
				providers[i].KeyConfigured = runtime.KeyConfigured
				continue
			}
			if providers[i].Name == "tokenhub" {
				providers[i].BaseURL = cfg.TokenHubBaseURL
				providers[i].KeyConfigured = cfg.TokenHubKeySet
				continue
			}
			providers[i].BaseURL = ""
			providers[i].KeyConfigured = false
		}
		httpjson.WriteJSON(w, http.StatusOK, map[string]any{"data": providers})
	}
}

func queryInt(r *http.Request, key string, fallback, max int) int {
	if value, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil && value > 0 && value <= max {
		return value
	}
	return fallback
}

func queryLimit(r *http.Request, fallback, max int) int {
	return queryInt(r, "limit", fallback, max)
}
