package httpdelivery

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

type InternalAIRuntimeHandler struct {
	streams     domain.StreamUsecase
	secret      string
	logger      *slog.Logger
	mediaHealth MediaHealthSource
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
	r.Post("/execution-ending", h.MarkExecutionEnding)
	r.Post("/execution-terminal", h.ConvergeTerminal)
	r.Get("/sessions/{tenantID}/{sessionID}/media-health", h.MediaHealth)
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
	// The callback only triggers verification: READY is decided from
	// server-owned readiness evidence for the named generation.
	session, err := h.streams.ConfirmRuntimeReady(r.Context(), req.TenantID, req.StreamSessionID, domain.RuntimeCallback{
		Generation: req.Generation, AISessionID: req.AISessionID, LiveKitURL: req.LiveKitURL,
	})
	if err != nil {
		if h.writeReadinessError(w, r, err) {
			return
		}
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
	session, err := h.streams.FailFromRuntime(r.Context(), req.TenantID, req.StreamSessionID, domain.RuntimeCallback{
		Generation: req.Generation, Reason: req.Reason,
	})
	if err != nil {
		if !h.writeReadinessError(w, r, err) {
			h.writeTransitionError(w, r, err)
		}
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

// ai-connector treats 409 as a final rejection and retries anything else, so
// a revoked binding is a conflict and a contended binding lock is a 503.
func (h *InternalAIRuntimeHandler) writeReadinessError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, domain.ErrPlatformBindingDenied):
		response.Error(w, r, http.StatusConflict, "PLATFORM_BINDING_FORBIDDEN", "Facebook connection or Page is not authorized")
	case errors.Is(err, domain.ErrFacebookLiveBindingRequired):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_BINDING_REQUIRED", "a usable Facebook Live binding is required")
	case errors.Is(err, domain.ErrFacebookLiveBindingBusy):
		w.Header().Set("Retry-After", "1")
		response.Error(w, r, http.StatusServiceUnavailable, "FACEBOOK_LIVE_BINDING_BUSY", "Facebook Live binding is being updated; retry")
	case errors.Is(err, domain.ErrStaleRuntimeGeneration):
		response.Error(w, r, http.StatusConflict, "STALE_GENERATION", "runtime generation does not match current execution")
	case errors.Is(err, domain.ErrReadinessEvidenceRequired):
		response.Error(w, r, http.StatusConflict, "READINESS_EVIDENCE_REQUIRED", "approved merchant preparation is not recorded for the current runtime generation")
	default:
		return false
	}
	return true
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

// MarkExecutionEnding: ai-connector observed Runtime ENDING after an applied
// End/Emergency End (C-RESCUE-CMD-001). Idempotent for an already-ending stream.
func (h *InternalAIRuntimeHandler) MarkExecutionEnding(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	var req runtimeFailedRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid execution-ending payload")
		return
	}
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.StreamSessionID) == "" || strings.TrimSpace(req.Generation) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id, stream_session_id and generation are required")
		return
	}
	session, err := h.streams.EndFromExecution(r.Context(), req.TenantID, req.StreamSessionID, domain.RuntimeCallback{
		Generation: req.Generation, Reason: req.Reason,
	})
	if err != nil {
		if h.writeReadinessError(w, r, err) {
			return
		}
		if errors.Is(err, domain.ErrInvalidStatusTransition) {
			existing, getErr := h.streams.GetSession(r.Context(), req.TenantID, req.StreamSessionID)
			if getErr == nil && existing.Status == domain.StatusEnding {
				response.JSON(w, r, http.StatusOK, existing)
				return
			}
		}
		h.writeTransitionError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

type executionTerminalRequest struct {
	TenantID         string    `json:"tenant_id"`
	StreamSessionID  string    `json:"stream_session_id"`
	Generation       string    `json:"generation"`
	TerminalRecordID string    `json:"terminal_record_id"`
	BusinessOutcome  string    `json:"business_outcome"`
	ReasonCode       string    `json:"reason_code"`
	FailureClass     string    `json:"failure_class,omitempty"`
	FirstAIBroadcast bool      `json:"first_ai_broadcast"`
	TerminalAt       time.Time `json:"terminal_at"`
}

// ConvergeTerminal maps a durable P0 terminal record onto the business row (P0-FB-019 step 3). Default
// off: 503 BUSINESS_CONVERGENCE_DISABLED. ai-connector retries a 503 and treats a 409 as final.
func (h *InternalAIRuntimeHandler) ConvergeTerminal(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	var req executionTerminalRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid execution-terminal payload")
		return
	}
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.StreamSessionID) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id and stream_session_id are required")
		return
	}
	session, err := h.streams.ConvergeTerminal(r.Context(), req.TenantID, req.StreamSessionID, domain.TerminalConvergence{
		Generation: req.Generation, TerminalRecordID: req.TerminalRecordID, Outcome: req.BusinessOutcome, ReasonCode: req.ReasonCode,
		FailureClass: req.FailureClass, FirstAIBroadcast: req.FirstAIBroadcast, TerminalAt: req.TerminalAt,
	})
	if errors.Is(err, domain.ErrBusinessConvergenceDisabled) {
		response.Error(w, r, http.StatusServiceUnavailable, "BUSINESS_CONVERGENCE_DISABLED", "P0 business convergence is not enabled")
		return
	}
	if err != nil {
		if !h.writeReadinessError(w, r, err) {
			h.writeTransitionError(w, r, err)
		}
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}
