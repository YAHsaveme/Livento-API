package httpdelivery

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

type InternalAIRuntimeHandler struct {
	streams domain.StreamUsecase
	secret  string
	logger  *slog.Logger
}

type runtimeReadyRequest struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	AISessionID     string `json:"ai_session_id"`
	LiveKitURL      string `json:"livekit_url,omitempty"`
	Generation      string `json:"generation,omitempty"`
}

type runtimeFailedRequest struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	Reason          string `json:"reason"`
	Generation      string `json:"generation,omitempty"`
}

// A P0 stream must have a backend-recorded generation before any runtime
// callback can advance its business lifecycle. Legacy sessions keep their
// existing callback behavior until they are explicitly migrated.
func validRuntimeGeneration(metadata map[string]any, generation string) bool {
	if metadata["p0_execution_contract"] != "p0.execution.v1" {
		return true
	}
	current, _ := metadata["execution_generation"].(string)
	return current != "" && current == strings.TrimSpace(generation)
}

func NewInternalAIRuntimeHandler(streams domain.StreamUsecase, secret string, logger *slog.Logger) *InternalAIRuntimeHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &InternalAIRuntimeHandler{
		streams: streams,
		secret:  strings.TrimSpace(secret),
		logger:  logger,
	}
}

func (h *InternalAIRuntimeHandler) RegisterRoutes(r chi.Router) {
	r.Post("/runtime-ready", h.MarkReady)
	r.Post("/runtime-failed", h.MarkFailed)
}

func (h *InternalAIRuntimeHandler) MarkReady(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	var req runtimeReadyRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid runtime-ready payload")
		return
	}
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.StreamSessionID) == "" || strings.TrimSpace(req.AISessionID) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id, stream_session_id and ai_session_id are required")
		return
	}
	current, err := h.streams.GetSession(r.Context(), req.TenantID, req.StreamSessionID)
	if err != nil {
		h.writeTransitionError(w, r, err)
		return
	}
	if !validRuntimeGeneration(current.Metadata, req.Generation) {
		response.Error(w, r, http.StatusConflict, "STALE_GENERATION", "runtime generation does not match current execution")
		return
	}
	session, err := h.streams.MarkReady(r.Context(), req.TenantID, req.StreamSessionID, "ai-connector-service", domain.TransitionRequest{
		Reason: "ai_runtime_ready",
		Metadata: map[string]any{
			"ai_runtime_session_id":  req.AISessionID,
			"ai_runtime_livekit_url": req.LiveKitURL,
		},
	})
	if err != nil {
		if errors.Is(err, domain.ErrInvalidStatusTransition) {
			existing, getErr := h.streams.GetSession(r.Context(), req.TenantID, req.StreamSessionID)
			if getErr == nil && (existing.Status == domain.StatusReady || existing.Status == domain.StatusLive || existing.Status == domain.StatusPaused) {
				response.JSON(w, r, http.StatusOK, existing)
				return
			}
		}
		h.writeTransitionError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *InternalAIRuntimeHandler) MarkFailed(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	var req runtimeFailedRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid runtime-failed payload")
		return
	}
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.StreamSessionID) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id and stream_session_id are required")
		return
	}
	current, err := h.streams.GetSession(r.Context(), req.TenantID, req.StreamSessionID)
	if err != nil {
		h.writeTransitionError(w, r, err)
		return
	}
	if !validRuntimeGeneration(current.Metadata, req.Generation) {
		response.Error(w, r, http.StatusConflict, "STALE_GENERATION", "runtime generation does not match current execution")
		return
	}
	session, err := h.streams.FailSession(r.Context(), req.TenantID, req.StreamSessionID, "ai-connector-service", domain.FailSessionRequest{
		Reason: firstNonEmptyRuntime(req.Reason, "ai_runtime_start_failed"),
		Metadata: map[string]any{
			"source": "ai-runtime",
		},
	})
	if err != nil {
		h.writeTransitionError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *InternalAIRuntimeHandler) authorized(w http.ResponseWriter, r *http.Request) bool {
	provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if h.secret == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
		return false
	}
	return true
}

func (h *InternalAIRuntimeHandler) writeTransitionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrInvalidStatusTransition), errors.Is(err, domain.ErrTerminalSession):
		response.Error(w, r, http.StatusConflict, "INVALID_TRANSITION", err.Error())
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	default:
		h.logger.Error("AI runtime stream transition failed", "error", err)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "AI runtime stream transition failed")
	}
}

func firstNonEmptyRuntime(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
