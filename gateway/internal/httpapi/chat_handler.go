package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"token-exchange/gateway/internal/config"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	"token-exchange/gateway/internal/transport/httpjson"
)

type chatRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// chatCompletions is the thin HTTP adapter over contractinference.Service. It
// parses the request, reads the authenticated identity, delegates all
// orchestration to the service and maps contract error codes to HTTP.
func chatCompletions(deps Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		keyInfo, ok := r.Context().Value(KeyInfoKey).(contractauth.KeyInfo)
		if !ok {
			writeOpenAIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		limit := deps.Cfg.MaxRequestBodyBytes
		if limit <= 0 {
			limit = config.DefaultMaxRequestBodyBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)

		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOpenAIError(w, http.StatusBadRequest, "invalid body")
			return
		}
		var req chatRequest
		if err := json.Unmarshal(body, &req); err != nil || req.Model == "" {
			writeOpenAIError(w, http.StatusBadRequest, "model is required")
			return
		}

		svc := deps.InferenceService
		if svc == nil {
			writeOpenAIError(w, http.StatusInternalServerError, "alias lookup is not configured")
			return
		}

		inferenceReq := contractinference.Request{
			TenantID:   keyInfo.TenantID,
			UserID:     keyInfo.UserID,
			APIKeyID:   keyInfo.APIKeyID,
			ModelAlias: req.Model,
			Body:       body,
			Stream:     req.Stream,
			StartedAt:  start,
		}

		if req.Stream {
			flusher, ok := w.(http.Flusher)
			if !ok {
				writeOpenAIError(w, http.StatusInternalServerError, "streaming unsupported")
				return
			}
			sink := newStreamWriter(w, flusher)
			outcome, err := svc.Stream(r.Context(), inferenceReq, sink)
			// 200/SSE headers are committed once Start runs; never write an
			// HTTP error status or body after that point, even on error.
			if outcome.Started || sink.started {
				return
			}
			writeInferenceError(w, err, req.Model)
			return
		}

		resp, err := svc.Complete(r.Context(), inferenceReq)
		if err != nil {
			writeInferenceError(w, err, req.Model)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.HTTPStatus)
		_, _ = w.Write(resp.Body)
	}
}

// writeInferenceError maps HTTP-independent contract error codes to the
// existing HTTP semantics: unknown_alias→404, fact_persistence→500,
// upstream→502, client_cancelled→no response before the first chunk.
func writeInferenceError(w http.ResponseWriter, err error, modelAlias string) {
	switch {
	case err == nil:
		return
	case contractinference.IsCode(err, contractinference.CodeUnknownAlias):
		writeOpenAIError(w, http.StatusNotFound, "unknown model alias: "+modelAlias)
	case contractinference.IsCode(err, contractinference.CodeFactPersistence):
		writeOpenAIError(w, http.StatusInternalServerError, "fact persistence failed")
	case contractinference.IsCode(err, contractinference.CodeUpstream):
		writeOpenAIError(w, http.StatusBadGateway, "upstream error: "+errorCause(err))
	case contractinference.IsCode(err, contractinference.CodeClientCancelled):
		// 首包前客户端取消：不写任何响应。
	default:
		writeOpenAIError(w, http.StatusBadGateway, errorCause(err))
	}
}

// errorCause unwraps the contract error so upstream error text keeps the
// pre-refactor message rather than exposing the "inference error: ..." wrapper.
// For structured provider errors only the sanitized Cause is echoed; internal
// provider names and error kinds are not exposed to callers.
func errorCause(err error) string {
	var appErr *contractinference.Error
	if errors.As(err, &appErr) && appErr.Cause != nil {
		err = appErr.Cause
	}
	var providerErr *contractprovider.Error
	if errors.As(err, &providerErr) {
		if providerErr.Cause != nil {
			return providerErr.Cause.Error()
		}
		return "upstream failure"
	}
	return err.Error()
}

func writeOpenAIError(w http.ResponseWriter, code int, msg string) {
	httpjson.WriteError(w, code, msg)
}
