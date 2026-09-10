package response

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/livento/livento/pkg/middleware"
)

type APIResponse struct {
	Success   bool      "json:\"success\""
	Data      any       "json:\"data,omitempty\""
	Error     *APIError "json:\"error,omitempty\""
	RequestID string    "json:\"request_id,omitempty\""
}

type APIError struct {
	Code      string "json:\"code\""
	Message   string "json:\"message\""
	Retryable bool   "json:\"retryable,omitempty\""
}

func JSON(w http.ResponseWriter, r *http.Request, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	resp := APIResponse{
		Success:   status >= 200 && status < 300,
		Data:      data,
		RequestID: middleware.GetRequestID(r.Context()),
	}

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

func Error(w http.ResponseWriter, r *http.Request, status int, code string, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	resp := APIResponse{
		Success: false,
		Error: &APIError{
			Code:    code,
			Message: message,
		},
		RequestID: middleware.GetRequestID(r.Context()),
	}

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		slog.Error("failed to encode JSON error response", "error", err)
	}
}
