// Package inference implements the application orchestration of chat
// completions: identity, alias/provider resolution, body rewriting,
// non-streaming and streaming upstream calls, usage selection, terminal
// classification, fact finalization and observer notification.
//
// It depends only on public contracts, transport/sse and the UUID library;
// no net/http, Prometheus, store or httpapi types appear here.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	contractrouting "token-exchange/gateway/internal/contracts/routing"
	"token-exchange/gateway/internal/transport/sse"

	"github.com/google/uuid"
)

const (
	// HTTP status values used only as upstream facts, never to write a response.
	httpStatusOK         = 200
	httpStatusBadGateway = 502

	phaseNonStream = "non_stream"
	phaseStream    = "stream"

	errorCodeUpstreamError      = "upstream_error"
	errorCodeUpstreamTransport  = "upstream_transport_error"
	errorCodeClientCancelled    = "client_cancelled"
	errorCodeDownstreamWrite    = "downstream_write_error"
	errorCodeUpstreamDisconnect = "upstream_disconnect"
	errorCodeUpstreamTimeout    = "upstream_timeout"
	errorCodeUpstreamRead       = "upstream_read_error"
)

var (
	errRoutingNotConfigured   = errors.New("routing service is not configured")
	errProvidersNotConfigured = errors.New("provider resolver is not configured")
	errFactsNotConfigured     = errors.New("facts service is not configured")
)

type service struct {
	routing   contractrouting.Service
	providers contractinference.ProviderResolver
	facts     contractfacts.Service
	observer  contractinference.Observer
}

type noopObserver struct{}

func (noopObserver) RequestCompleted(string, string, string, time.Duration, contractfacts.Usage) {}
func (noopObserver) FactPersistenceFailed(string, string, string, string, string, error)         {}
func (noopObserver) ProviderRequestCompleted(string, contractprovider.ErrorKind)                 {}

// NewService returns the real provider of contractinference.Service. A nil
// observer is replaced by a no-op; nil routing/providers/facts are handled
// defensively by Complete and Stream without panicking.
func NewService(
	routing contractrouting.Service,
	providers contractinference.ProviderResolver,
	facts contractfacts.Service,
	observer contractinference.Observer,
) contractinference.Service {
	if observer == nil {
		observer = noopObserver{}
	}
	return &service{
		routing:   routing,
		providers: providers,
		facts:     facts,
		observer:  observer,
	}
}

var (
	_ contractinference.Service  = (*service)(nil)
	_ contractinference.Observer = noopObserver{}
)

// resolveProvider guards both a missing resolver and a registered-but-nil
// provider so a misconfigured dependency never panics the gateway.
func (s *service) resolveProvider(name string) (contractprovider.Provider, error) {
	if s.providers == nil {
		return nil, errProvidersNotConfigured
	}
	prov, ok := s.providers.Resolve(name)
	if !ok {
		return nil, fmt.Errorf("provider %q is not configured", name)
	}
	if prov == nil {
		return nil, fmt.Errorf("provider %q is nil", name)
	}
	return prov, nil
}

// Complete performs one non-streaming inference call and finalizes its facts.
func (s *service) Complete(ctx context.Context, req contractinference.Request) (contractinference.Response, error) {
	start := effectiveStart(req.StartedAt)
	requestID := uuid.NewString()
	attemptID := uuid.NewString()

	if s.routing == nil {
		return contractinference.Response{}, &contractinference.Error{
			Code: contractinference.CodeUnknownAlias, Cause: errRoutingNotConfigured,
		}
	}
	alias, err := s.routing.LookupAlias(ctx, req.ModelAlias)
	if err != nil {
		return contractinference.Response{}, &contractinference.Error{
			Code: contractinference.CodeUnknownAlias, Cause: err,
		}
	}
	factReq := newFactsRequest(req, alias, requestID, attemptID, start)
	if s.facts == nil {
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, alias.Provider, phaseNonStream, errFactsNotConfigured)
		return contractinference.Response{}, &contractinference.Error{
			Code: contractinference.CodeFactPersistence, Cause: errFactsNotConfigured,
		}
	}
	prov, resolveErr := s.resolveProvider(alias.Provider)
	if resolveErr != nil {
		return s.completeUpstreamFailure(ctx, req, factReq, alias.Provider, start, resolveErr)
	}

	upstreamBody := replaceModel(req.Body, alias.UpstreamModel)
	resp, err := prov.ChatCompletions(ctx, contractprovider.ChatRequest{
		UpstreamModel: alias.UpstreamModel,
		Body:          upstreamBody,
	})
	latency := int(time.Since(start).Milliseconds())
	if err != nil || resp == nil {
		if err == nil {
			err = errors.New("provider returned no response")
		}
		s.observer.ProviderRequestCompleted(alias.Provider, classifyProviderError(ctx, err))
		return s.completeUpstreamFailure(ctx, req, factReq, alias.Provider, start, err)
	}
	s.observer.ProviderRequestCompleted(alias.Provider, "")

	var parsed struct {
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(resp.Body, &parsed)
	usage := s.facts.NormalizeUsage(parsed.Usage)
	result := contractfacts.Result{
		Status:     "success",
		HTTPStatus: resp.HTTPStatus,
		LatencyMs:  latency,
		Usage:      usage,
	}
	if finalizeErr := s.facts.FinalizeNonStream(ctx, factReq, result); finalizeErr != nil {
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, alias.Provider, phaseNonStream, finalizeErr)
		return contractinference.Response{}, &contractinference.Error{
			Code: contractinference.CodeFactPersistence, Cause: finalizeErr,
		}
	}
	s.observer.RequestCompleted(req.ModelAlias, alias.Provider, result.Status, time.Since(start), usage)
	return contractinference.Response{
		HTTPStatus: resp.HTTPStatus,
		Body:       resp.Body,
		Usage:      usage,
		Facts:      result,
	}, nil
}

// completeUpstreamFailure persists the upstream error facts (Usage=unknown)
// and reports metrics even if finalization fails; the upstream error code is
// preserved so the adapter keeps returning 502.
func (s *service) completeUpstreamFailure(ctx context.Context, req contractinference.Request,
	factReq contractfacts.Request, providerName string, start time.Time, cause error) (contractinference.Response, error) {
	usage := s.facts.NormalizeUsage(nil)
	result := contractfacts.Result{
		Status:     "error",
		HTTPStatus: httpStatusBadGateway,
		LatencyMs:  int(time.Since(start).Milliseconds()),
		ErrorCode:  errorCodeUpstreamError,
		Usage:      usage,
	}
	s.observer.RequestCompleted(req.ModelAlias, providerName, result.Status, time.Since(start), usage)
	if finalizeErr := s.facts.FinalizeNonStream(ctx, factReq, result); finalizeErr != nil {
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, providerName, phaseNonStream, finalizeErr)
	}
	return contractinference.Response{}, &contractinference.Error{
		Code: contractinference.CodeUpstream, Cause: cause,
	}
}

// Stream performs one streaming inference call. It forwards raw SSE lines
// verbatim through sink, picks the most complete usage chunk, classifies the
// terminal state and finalizes facts exactly once.
func (s *service) Stream(ctx context.Context, req contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
	start := effectiveStart(req.StartedAt)
	requestID := uuid.NewString()
	attemptID := uuid.NewString()

	if s.routing == nil {
		return contractinference.StreamOutcome{}, &contractinference.Error{
			Code: contractinference.CodeUnknownAlias, Cause: errRoutingNotConfigured,
		}
	}
	alias, err := s.routing.LookupAlias(ctx, req.ModelAlias)
	if err != nil {
		return contractinference.StreamOutcome{}, &contractinference.Error{
			Code: contractinference.CodeUnknownAlias, Cause: err,
		}
	}
	factReq := newFactsRequest(req, alias, requestID, attemptID, start)
	if s.facts == nil {
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, alias.Provider, phaseStream, errFactsNotConfigured)
		return contractinference.StreamOutcome{}, &contractinference.Error{
			Code: contractinference.CodeFactPersistence, Cause: errFactsNotConfigured,
		}
	}

	// 首包前客户端已取消：在 Resolve 之前检查，确保取消优先于 provider_not_configured，
	// 直接落 client_cancelled/http_status=0，不调用 ProviderResolver 或上游。
	if ctx.Err() != nil {
		return s.finalizeStreamBeforeFirstChunk(ctx, req, factReq, errorCodeClientCancelled, ctx.Err())
	}
	prov, resolveErr := s.resolveProvider(alias.Provider)
	if resolveErr != nil {
		return s.finalizeStreamBeforeFirstChunk(ctx, req, factReq, errorCodeUpstreamTransport, resolveErr)
	}
	upstreamBody := injectStreamUsageOptions(replaceModel(req.Body, alias.UpstreamModel))

	stream, err := prov.ChatCompletionsStream(ctx, contractprovider.ChatRequest{
		UpstreamModel: alias.UpstreamModel,
		Body:          upstreamBody,
	})
	if err != nil || stream == nil {
		// Provider 同时返回 stream 和 err 时也必须关闭响应体，避免 Body 泄漏。
		if stream != nil {
			_ = stream.Close()
		}
		if err == nil {
			err = errors.New("provider returned no stream")
		}
		s.observer.ProviderRequestCompleted(alias.Provider, classifyProviderError(ctx, err))
		// 上游建连期间客户端取消优先于传输错误。
		if ctx.Err() != nil {
			return s.finalizeStreamBeforeFirstChunk(ctx, req, factReq, errorCodeClientCancelled, ctx.Err())
		}
		return s.finalizeStreamBeforeFirstChunk(ctx, req, factReq, errorCodeUpstreamTransport, err)
	}
	defer stream.Close()

	// Provider 可能忽略 ctx：返回流后再次检查取消，不提交 200/SSE 头、不重试。
	if ctx.Err() != nil {
		return s.finalizeStreamBeforeFirstChunk(ctx, req, factReq, errorCodeClientCancelled, ctx.Err())
	}

	sink.Start()
	started := true

	var (
		readErr   error
		writeErr  error
		usage     contractfacts.Usage
		usageSeen bool
	)
	reader := sse.NewReader(stream)
	for {
		// 客户端取消优先：上游请求持有 ctx，取消时立即结束循环。
		if ctx.Err() != nil {
			break
		}
		line, rerr := reader.Read()
		readErr = rerr
		if len(line.Raw) > 0 {
			// 1. 先按完整度归并 usage；即使随后写客户端失败，本行已确认的合法 Usage 也不丢失。
			if line.HasUsage {
				candidate := s.facts.NormalizeUsage(line.Usage)
				if !usageSeen || usageRank(candidate) >= usageRank(usage) {
					usage, usageSeen = candidate, true
				}
			}
			// 2. 原样转发，不伪造 [DONE]，不新增 SSE 错误事件。
			if _, werr := sink.Write(line.Raw); werr != nil {
				writeErr = werr
				break
			}
			sink.Flush()
		}
		if rerr != nil {
			break
		}
	}

	ctxErr := ctx.Err()
	if !usageSeen {
		usage = s.facts.NormalizeUsage(nil)
	}
	result := classifyStreamResult(ctxErr, writeErr, readErr, int(time.Since(start).Milliseconds()), usage)
	if finalizeErr := s.facts.FinalizeStream(ctx, factReq, result); finalizeErr != nil {
		// 200 已发出，不改状态码、不重试、不 fail-stop；只通知 Observer。
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, alias.Provider, phaseStream, finalizeErr)
	}
	s.observer.RequestCompleted(req.ModelAlias, alias.Provider, result.Status, time.Since(start), usage)
	// 200 后终态：客户端取消与下游写失败不是 Provider 故障，不计入健康统计。
	switch {
	case ctxErr != nil, writeErr != nil:
	case result.Status == "success":
		s.observer.ProviderRequestCompleted(alias.Provider, "")
	default:
		s.observer.ProviderRequestCompleted(alias.Provider, classifyStreamReadError(readErr))
	}
	return contractinference.StreamOutcome{Started: started, Facts: result}, terminalStreamError(ctxErr, writeErr, readErr)
}

// finalizeStreamBeforeFirstChunk writes the request/usage facts for a stream
// that ended before sink.Start. Request/usage metrics are always recorded, and
// the fixed terminal facts are returned in StreamOutcome.Facts (Started=false)
// both on success and on finalization failure; a finalization failure
// additionally notifies the observer and returns fact_persistence so the
// adapter can still send 500.
func (s *service) finalizeStreamBeforeFirstChunk(ctx context.Context, req contractinference.Request,
	factReq contractfacts.Request, errorCode string, cause error) (contractinference.StreamOutcome, error) {
	httpStatus := httpStatusBadGateway
	if errorCode == errorCodeClientCancelled {
		httpStatus = 0
	}
	usage := s.facts.NormalizeUsage(nil)
	result := contractfacts.Result{
		Status:     "error",
		HTTPStatus: httpStatus,
		LatencyMs:  int(time.Since(factReq.StartedAt).Milliseconds()),
		ErrorCode:  errorCode,
		Usage:      usage,
	}
	finalizeErr := s.facts.FinalizeStream(ctx, factReq, result)
	s.observer.RequestCompleted(req.ModelAlias, factReq.Provider, result.Status, time.Since(factReq.StartedAt), usage)
	if finalizeErr != nil {
		s.observer.FactPersistenceFailed(factReq.RequestID, factReq.AttemptID, req.ModelAlias, factReq.Provider, phaseStream, finalizeErr)
		return contractinference.StreamOutcome{Facts: result}, &contractinference.Error{
			Code: contractinference.CodeFactPersistence, Cause: finalizeErr,
		}
	}
	code := contractinference.CodeUpstream
	if errorCode == errorCodeClientCancelled {
		code = contractinference.CodeClientCancelled
	}
	return contractinference.StreamOutcome{Facts: result}, &contractinference.Error{Code: code, Cause: cause}
}

func effectiveStart(startedAt time.Time) time.Time {
	if startedAt.IsZero() {
		return time.Now()
	}
	return startedAt
}

func newFactsRequest(req contractinference.Request, alias contractrouting.Alias,
	requestID, attemptID string, start time.Time) contractfacts.Request {
	return contractfacts.Request{
		RequestID:     requestID,
		AttemptID:     attemptID,
		TenantID:      req.TenantID,
		UserID:        req.UserID,
		APIKeyID:      req.APIKeyID,
		ModelAlias:    req.ModelAlias,
		Provider:      alias.Provider,
		UpstreamModel: alias.UpstreamModel,
		StartedAt:     start,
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
	// 强制要求上游在流结束时附带 usage。
	m["stream_options"] = map[string]any{"include_usage": true}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// usageRank ranks normalized usage by completeness: complete > partial >
// unknown > invalid. Invalid is retained only when no valid chunk was seen.
func usageRank(u contractfacts.Usage) int {
	switch u.Source {
	case "actual":
		if u.PromptTokens != nil && u.CompletionTokens != nil {
			return 3
		}
		return 2
	case "unknown":
		return 1
	case "invalid":
		return 0
	default:
		return -1
	}
}

// classifyStreamResult fixes the terminal fact outcome before finalization.
// Priority: client cancellation > downstream write failure > clean EOF/[DONE]
// > upstream read error.
func classifyStreamResult(ctxErr, writeErr, readErr error, latency int,
	usage contractfacts.Usage) contractfacts.Result {
	result := contractfacts.Result{
		Status:     "success",
		HTTPStatus: httpStatusOK,
		LatencyMs:  latency,
		Usage:      usage,
	}
	switch {
	case ctxErr != nil:
		result.Status, result.ErrorCode = "error", errorCodeClientCancelled
	case writeErr != nil:
		result.Status, result.ErrorCode = "error", errorCodeDownstreamWrite
	case errors.Is(readErr, io.EOF):
		// Clean EOF or [DONE]: success with no error code.
	case errors.Is(readErr, io.ErrUnexpectedEOF):
		result.Status, result.ErrorCode = "error", errorCodeUpstreamDisconnect
	case errors.Is(readErr, context.DeadlineExceeded):
		result.Status, result.ErrorCode = "error", errorCodeUpstreamTimeout
	case errors.Is(readErr, context.Canceled):
		result.Status, result.ErrorCode = "error", errorCodeUpstreamRead
	case readErr != nil:
		result.Status, result.ErrorCode = "error", errorCodeUpstreamRead
	}
	return result
}

// classifyProviderError maps a pre-first-chunk upstream failure to a stable
// ErrorKind for passive health observation. Client cancellation takes priority;
// a structured provider.Error preserves its kind; unclassified errors fall back
// to unknown.
func classifyProviderError(ctx context.Context, err error) contractprovider.ErrorKind {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return contractprovider.KindCanceled
	}
	var providerErr *contractprovider.Error
	if errors.As(err, &providerErr) && providerErr.Kind != "" {
		return providerErr.Kind
	}
	if errors.Is(err, context.Canceled) {
		return contractprovider.KindCanceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return contractprovider.KindTimeout
	}
	return contractprovider.KindUnknown
}

// classifyStreamReadError maps an abnormal post-200 upstream read failure to an
// ErrorKind. The stream has already started, so this only updates passive health
// for subsequent requests; it never changes the current response.
func classifyStreamReadError(readErr error) contractprovider.ErrorKind {
	var providerErr *contractprovider.Error
	if errors.As(readErr, &providerErr) && providerErr.Kind != "" {
		return providerErr.Kind
	}
	if errors.Is(readErr, context.DeadlineExceeded) {
		return contractprovider.KindTimeout
	}
	return contractprovider.KindStreamInterrupted
}

// terminalStreamError maps post-200 terminal states to contract error codes.
// Finalization failures never produce an error here: 200 is already committed.
func terminalStreamError(ctxErr, writeErr, readErr error) error {
	switch {
	case ctxErr != nil:
		return &contractinference.Error{Code: contractinference.CodeClientCancelled, Cause: ctxErr}
	case writeErr != nil:
		return &contractinference.Error{Code: contractinference.CodeUpstream, Cause: writeErr}
	case readErr != nil && !errors.Is(readErr, io.EOF):
		return &contractinference.Error{Code: contractinference.CodeUpstream, Cause: readErr}
	default:
		return nil
	}
}
