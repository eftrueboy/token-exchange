package httpapi

import (
	"context"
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
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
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

		if req.Stream {
			handleStream(w, r, deps, lc, upstreamBody, start)
			return
		}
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

func handleStream(w http.ResponseWriter, r *http.Request, deps Deps, lc lifecycle.Request,
	upstreamBody []byte, start time.Time) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeOpenAIError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	stream, err := deps.Provider.ChatCompletionsStream(r.Context(), provider.ChatRequest{
		UpstreamModel: lc.UpstreamModel,
		Body:          upstreamBody,
	})
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream error: "+err.Error())
		return
	}
	defer stream.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	buf := make([]byte, 4096)
	for {
		n, err := stream.Read(buf)
		if n > 0 {
			_, writeErr := w.Write(buf[:n])
			if writeErr != nil {
				break
			}
			flusher.Flush()
		}
		if err != nil {
			break
		}
	}

	latency := int(time.Since(start).Milliseconds())
	dbCtx := context.Background()

	_ = deps.Store.InsertRequestLog(dbCtx, lc, "success", 200, latency, "")
	_ = deps.Store.InsertUsageEvent(dbCtx, lc, []byte(`{}`), "unknown")
}
