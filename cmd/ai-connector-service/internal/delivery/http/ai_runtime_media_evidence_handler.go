package http

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/pkg/safeerr"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/response"
)

// P0-FB-010 internal media evidence routes (X-Livento-Internal-Secret). Only
// stream-service's media join calls them.

type mediaEvidenceControl interface {
	GetMediaExecution(context.Context, string, string) (usecase.MediaExecution, error)
	SubmitMediaEvidence(context.Context, string, string, usecase.MediaEvidenceInput) (usecase.MediaEvidenceResult, error)
}

func (h *AIRuntimeOperatorHandler) registerMediaEvidenceRoutes(r chi.Router) {
	r.With(h.authorizeMedia).Get("/sessions/{tenantID}/{sessionID}/execution", h.MediaExecution)
	r.With(h.authorizeMedia).Post("/sessions/{tenantID}/{sessionID}/execution/evidence", h.SubmitMediaEvidence)
}

func (h *AIRuntimeOperatorHandler) mediaControl(w http.ResponseWriter, r *http.Request) (mediaEvidenceControl, bool) {
	control, ok := h.control.(mediaEvidenceControl)
	if !ok || h.control == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "AI_RUNTIME_CONTROL_DISABLED", "AI runtime control is not configured")
		return nil, false
	}
	return control, true
}

func (h *AIRuntimeOperatorHandler) MediaExecution(w http.ResponseWriter, r *http.Request) {
	control, ok := h.mediaControl(w, r)
	if !ok {
		return
	}
	result, err := control.GetMediaExecution(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID")))
	if err != nil {
		h.writeMediaError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, map[string]any{"state": result.State, "opening_media": result.Opening})
}

func (h *AIRuntimeOperatorHandler) SubmitMediaEvidence(w http.ResponseWriter, r *http.Request) {
	control, ok := h.mediaControl(w, r)
	if !ok {
		return
	}
	var input usecase.MediaEvidenceInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid evidence body")
		return
	}
	result, err := control.SubmitMediaEvidence(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID")), input)
	if err != nil {
		h.writeMediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"status": result.Status, "state": result.State})
}

func (h *AIRuntimeOperatorHandler) writeMediaError(w http.ResponseWriter, r *http.Request, err error) {
	var rejected *usecase.MediaEvidenceError
	switch {
	case errors.As(err, &rejected):
		response.Error(w, r, http.StatusConflict, rejected.Code, "media evidence rejected")
	case errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_SESSION_NOT_FOUND", "AI runtime session was not found")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", safeerr.Detail(err))
	case errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
		response.Error(w, r, http.StatusConflict, string(executioncontract.ReasonInvalidLifecycleState), "execution is not in a state that accepts this evidence")
	default:
		response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_UNAVAILABLE", "AI runtime evidence is unavailable")
	}
}
