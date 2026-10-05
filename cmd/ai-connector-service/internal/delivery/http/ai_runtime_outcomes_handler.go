package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/response"
)

// SetMerchantOutcomes wires the P0-FB-021 read-only facade. Unset (the default)
// means disabled: the routes answer MERCHANT_OUTCOMES_DISABLED and do no work.
func (h *AIRuntimeHandler) SetMerchantOutcomes(reader usecase.MerchantOutcomesReader) {
	if h != nil {
		h.outcomes = reader
	}
}

// withOutcomesCapability advertises merchant.outcomes.v1 only when the facade is enabled.
func (h *AIRuntimeHandler) withOutcomesCapability(c executioncontract.Capabilities) executioncontract.Capabilities {
	if h.outcomes == nil {
		return c
	}
	c.Available = append(append([]string{}, c.Available...), usecase.MerchantOutcomesCapability)
	return c
}

func (h *AIRuntimeHandler) outcomesGate(w http.ResponseWriter, r *http.Request) bool {
	if h.outcomes == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_OUTCOMES_DISABLED", "merchant outcomes are not enabled")
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (h *AIRuntimeHandler) GetMerchantOutcomes(w http.ResponseWriter, r *http.Request) {
	if !h.outcomesGate(w, r) {
		return
	}
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	out, err := h.outcomes.ReadOutcomes(r.Context(), tenantID, sessionID, r.URL.Query().Get("expected_generation"))
	if err != nil {
		h.writeOutcomesError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) GetMerchantCommand(w http.ResponseWriter, r *http.Request) {
	if !h.outcomesGate(w, r) {
		return
	}
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	out, err := h.outcomes.ReadCommand(r.Context(), tenantID, sessionID, chi.URLParam(r, "commandID"), r.URL.Query().Get("expected_generation"))
	if err != nil {
		h.writeOutcomesError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) writeOutcomesError(w http.ResponseWriter, r *http.Request, err error) {
	var stale *usecase.MerchantOutcomesStaleError
	switch {
	case errors.As(err, &stale):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false,
			"error": map[string]any{"code": "stale_generation", "message": "expected_generation does not match the current generation"},
			"data":  map[string]any{"current_generation": stale.Current}})
	case errors.Is(err, usecase.ErrMerchantOutcomesBadRequest):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "expected_generation (and command id) are required and at most 128 characters")
	case errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_SESSION_NOT_FOUND", "AI runtime session was not found")
	case errors.Is(err, domain.ErrAIRuntimeUnavailable):
		response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "execution contract unavailable")
	default:
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_OUTCOMES_UNAVAILABLE", "merchant outcomes could not be read")
	}
}
