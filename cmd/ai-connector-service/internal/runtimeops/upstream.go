package runtimeops

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

func (h *Handler) forward(w http.ResponseWriter, r *http.Request, op Operation, path string, input execution) {
	token := h.opts.ViewerToken
	if strings.HasPrefix(op.Path, "/api/v1/admin/") || strings.HasPrefix(op.Path, "/api/v1/engines") {
		token = h.opts.AdminToken
	}
	if strings.TrimSpace(token) == "" {
		response.Error(w, r, 503, "AI_CREDENTIAL_MISSING", "Server credentials for this operation are not configured")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), op.Method, h.opts.Origin+path, bytes.NewReader(input.Body))
	if err != nil {
		response.Error(w, r, 400, "INVALID_REQUEST", "Cannot construct upstream request")
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, audio/wav, text/event-stream")
	if input.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", input.IdempotencyKey)
	}
	upstream, err := h.client.Do(req)
	if err != nil {
		response.Error(w, r, 502, "AI_UNAVAILABLE", "AI service is unavailable or timed out")
		return
	}
	defer upstream.Body.Close()
	// Log operation identity and outcome only; no scripts, resource IDs or credentials.
	h.opts.Logger.Info("ai_operator_request", "actor_id", middleware.GetUserID(r.Context()), "operation_id", op.ID, "status", upstream.StatusCode)
	if upstream.StatusCode >= 300 && upstream.StatusCode < 400 {
		response.Error(w, r, 502, "AI_REDIRECT_REJECTED", "Unexpected AI redirect")
		return
	}
	contentType := upstream.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "text/event-stream") && upstream.StatusCode == 200 {
		// Bound this response independently of the server's ordinary JSON deadline.
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(200)
		buffer := make([]byte, 8192)
		reader := io.LimitReader(upstream.Body, 8<<20)
		for {
			n, readErr := reader.Read(buffer)
			if n > 0 {
				if _, err := w.Write(buffer[:n]); err != nil {
					return
				}
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}
			if readErr != nil {
				return
			}
		}
	}
	data, err := io.ReadAll(io.LimitReader(upstream.Body, (32<<20)+1))
	if err != nil || len(data) > 32<<20 {
		response.Error(w, r, 502, "AI_RESPONSE_TOO_LARGE", "AI response exceeds the supported size")
		return
	}
	if strings.HasPrefix(contentType, "audio/") {
		w.Header().Set("Content-Type", contentType)
	} else {
		if upstream.StatusCode != http.StatusNoContent && (!strings.Contains(contentType, "json") || !json.Valid(data)) {
			response.Error(w, r, 502, "AI_INVALID_RESPONSE", "AI returned an unsupported response format")
			return
		}
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(upstream.StatusCode)
	w.Write(data)
}
