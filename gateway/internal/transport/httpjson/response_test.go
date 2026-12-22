package httpjson

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	contracthttp "token-exchange/gateway/internal/contracts/httpapi"
)

func TestWriteErrorPreservesGatewayErrorType(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteError(recorder, http.StatusBadRequest, "bad request")

	assertErrorPayload(t, recorder, http.StatusBadRequest, "bad request", "gateway_error")
}

func TestWriteErrorWithType(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteErrorWithType(recorder, http.StatusTooManyRequests, "rate limit exceeded", "rate_limit_error")

	assertErrorPayload(t, recorder, http.StatusTooManyRequests, "rate limit exceeded", "rate_limit_error")
}

func assertErrorPayload(t *testing.T, recorder *httptest.ResponseRecorder,
	status int, message, errType string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d", recorder.Code, status)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var payload contracthttp.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if payload.Error.Message != message || payload.Error.Type != errType {
		t.Fatalf("error = %#v, want message=%q type=%q", payload.Error, message, errType)
	}
}
