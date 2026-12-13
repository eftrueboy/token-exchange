package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"token-exchange/gateway/internal/auth"
	"token-exchange/gateway/internal/lifecycle"
	"token-exchange/gateway/internal/observability"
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
			// 自动注入参数，向上游索要 usage 并截获
			upstreamBody = injectStreamUsageOptions(upstreamBody)
			handleStream(w, r, deps, lc, upstreamBody, start)
			return
		}
		resp, err := deps.Provider.ChatCompletions(r.Context(), provider.ChatRequest{
			UpstreamModel: alias.UpstreamModel,
			Body:          upstreamBody,
		})

		latency := int(time.Since(start).Milliseconds())

		if err != nil {
			// 记录失败埋点
			observability.RequestsTotal.WithLabelValues(lc.ModelAlias, lc.Provider, "error").Inc()
			observability.RequestDuration.WithLabelValues(lc.ModelAlias, lc.Provider).Observe(
				time.Since(start).Seconds())
			_ = deps.Store.InsertRequestLog(r.Context(), lc, "error", 0, latency, err.Error())
			writeOpenAIError(w, http.StatusBadGateway, "upstream error: "+err.Error())
			return
		}

		// 记录成功埋点
		observability.RequestsTotal.WithLabelValues(lc.ModelAlias, lc.Provider, "success").Inc()
		observability.RequestDuration.WithLabelValues(lc.ModelAlias, lc.Provider).Observe(
			time.Since(start).Seconds())

		_ = deps.Store.InsertRequestLog(r.Context(), lc, "success", resp.HTTPStatus, latency, "")
		var parsed struct {
			Usage json.RawMessage `json:"usage"`
		}
		_ = json.Unmarshal(resp.Body, &parsed)
		_ = deps.Store.InsertUsageEvent(r.Context(), lc, parsed.Usage)

		// Token 埋点（成功才记）
		var u struct {
			PromptTokens     float64 `json:"prompt_tokens"`
			CompletionTokens float64 `json:"completion_tokens"`
		}
		json.Unmarshal(parsed.Usage, &u)
		observability.TokensTotal.WithLabelValues(lc.ModelAlias, "prompt").Add(u.PromptTokens)
		observability.TokensTotal.WithLabelValues(lc.ModelAlias, "completion").Add(u.CompletionTokens)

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

func injectStreamUsageOptions(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	// 强制要求上游在流结束时附带usage
	m["stream_options"] = map[string]any{"include_usage": true}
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
		observability.RequestsTotal.WithLabelValues(lc.ModelAlias, lc.Provider, "error").Inc()
		observability.RequestDuration.WithLabelValues(lc.ModelAlias, lc.Provider).Observe(
			time.Since(start).Seconds())
		writeOpenAIError(w, http.StatusBadGateway, "upstream error: "+err.Error())
		return
	}
	defer stream.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	var usageJSON []byte
	// 用 bufio 按行读取 SSE 流
	reader := bufio.NewReader(stream)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			// 1.原样转发给客户端
			_, writeErr := w.Write([]byte(line))
			if writeErr != nil {
				break
			}
			flusher.Flush()

			// 2. 截获 usage 数据（形如 "data: {...}"）
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				jsonData := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if !strings.HasPrefix(jsonData, "{") {
					continue
				}
				var parsed struct {
					Usage json.RawMessage `json:"usage"`
				}
				// 尝试解析这块 JSON
				if err := json.Unmarshal([]byte(jsonData), &parsed); err == nil && len(parsed.Usage) > 0 &&
					string(parsed.Usage) != "null" {
					usageJSON = parsed.Usage
				}
			}
		}
		if err != nil {
			break //流结束或网络错误
		}
	}

	latency := int(time.Since(start).Milliseconds())
	dbCtx := context.Background()

	_ = deps.Store.InsertRequestLog(dbCtx, lc, "success", http.StatusOK, latency, "")

	observability.RequestsTotal.WithLabelValues(lc.ModelAlias, lc.Provider, "success").Inc()
	observability.RequestDuration.WithLabelValues(lc.ModelAlias, lc.Provider).Observe(time.Since(start).Seconds())

	if usageJSON != nil {
		var u struct {
			PromptTokens     float64 `json:"prompt_tokens"`
			CompletionTokens float64 `json:"completion_tokens"`
		}
		json.Unmarshal(usageJSON, &u)
		observability.TokensTotal.WithLabelValues(lc.ModelAlias, "prompt").Add(u.PromptTokens)
		observability.TokensTotal.WithLabelValues(lc.ModelAlias, "completion").Add(u.CompletionTokens)
	}

	// 3. 写入真正的 Usage Event
	if usageJSON == nil {
		usageJSON = []byte(`{}`)
	}
	_ = deps.Store.InsertUsageEvent(dbCtx, lc, usageJSON)

}
