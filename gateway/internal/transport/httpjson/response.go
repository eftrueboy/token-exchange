package httpjson

import (
	"encoding/json"
	"net/http"

	contracthttp "token-exchange/gateway/internal/contracts/httpapi"
)

func WriteError(w http.ResponseWriter, status int, message string) {
	WriteErrorWithType(w, status, message, "gateway_error")
}

// WriteErrorWithType writes the existing two-level error envelope with an
// explicit error type (for example "rate_limit_error" on HTTP 429).
func WriteErrorWithType(w http.ResponseWriter, status int, message, errType string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(contracthttp.ErrorResponse{
		Error: contracthttp.ErrorDetail{Message: message, Type: errType},
	})
}

func WriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
