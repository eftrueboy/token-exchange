package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"time"
	"token-exchange/gateway/internal/auth"
	"token-exchange/gateway/internal/lifecycle"
	"token-exchange/gateway/internal/provider"
	"token-exchange/gateway/internal/store"

	"github.com/google/uuid"
)

type chatRequest struct {
	Model string `json:"model"`
}

func chatCompletions(deps Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		keyInfo, ok := r.Context().Value(auth.KeyInfoKey).(store.KeyInfo)
		if !ok {
			writeOpenAIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid body")
			return
		}
		var req chatRequest
		if err := json.Unmarshal(body, &req); err != nil || req.Model == "" {
			writeOpenAIError(w, http.StatusBadRequest, "model is required")
			return
		}

		alias, err := deps.Store.LookupAlias(r.Context(), req.Model)
		if err != nil {
			writeOpenAIError(w, http.StatusNotFound, "unknown model alias: "+req.Model)
			return
		}

		lc := lifecycle.Request{
			RequestID:     uuid.NewString(),
			AttemptID:     uuid.NewString(),
			TenantID:      keyInfo.TenantID,
			UserID:        keyInfo.UserID,
			APIKeyID:      keyInfo.APIKeyID,
			ModelAlias:    req.Model,
			Provider:      alias.Provider,
			UpstreamModel: alias.UpstreamModel,
			StartedAt:     start,
		}

		upstreamBody := replaceModel(body, alias.UpstreamModel)

		resp, err := deps.Provider.ChatCompletions(r.Context(), provider.ChatRequest{
			UpstreamModel: alias.UpstreamModel,
			Body:          upstreamBody,
		})

		latency := int(time.Since(start).Milliseconds())

		if err != nil {
			_ = deps.Store.InsertRequestLog(r.Context(), lc, "error", 0, latency, err.Error())
			writeOpenAIError(w, http.StatusBadGateway, "upstream error: "+err.Error())
			return
		}

		_ = deps.Store.InsertRequestLog(r.Context(), lc, "success", resp.HTTPStatus, latency, "")
		_ = deps.Store.InsertUsageEvent(r.Context(), lc, resp.Body, "actual")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.HTTPStatus)
		_, _ = w.Write(resp.Body)
	}
}

func replaceModel(body []byte, upstream string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["model"] = upstream
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

func writeOpenAIError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "type": "gateway_error"},
	})
}
