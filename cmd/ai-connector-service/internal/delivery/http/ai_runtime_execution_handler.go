package http

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/response"
)

type runtimeExecutionControl interface {
	GetExecution(context.Context, string, string) (executioncontract.State, executioncontract.Capabilities, error)
	RequestExecutionCommand(context.Context, string, string, string, string, executioncontract.Command, time.Time, string) (executioncontract.CommandOutcome, bool, error)
}

func (h *AIRuntimeHandler) GetExecution(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	control, supported := h.control.(runtimeExecutionControl)
	if !supported {
		response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "execution contract unavailable")
		return
	}
	state, capabilities, err := control.GetExecution(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, map[string]any{"state": state, "capabilities": h.withOutcomesCapability(capabilities)})
}

func (h *AIRuntimeHandler) RequestExecutionCommand(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	control, supported := h.control.(runtimeExecutionControl)
	if !supported {
		response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "execution contract unavailable")
		return
	}
	var input struct {
		executioncontract.Identity
		CommandID          string                    `json:"command_id"`
		Command            executioncontract.Command `json:"command"`
		RequestedAt        time.Time                 `json:"requested_at"`
		ExpectedGeneration string                    `json:"expected_generation"`
	}
	if err := decodeRuntimeJSON(r, &input, true); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if input.Command == executioncontract.Start {
		starter, ok := h.control.(interface {
			RequestAutonomousStart(context.Context, string, string, string, executioncontract.Identity) (executioncontract.CommandOutcome, bool, error)
		})
		if !ok {
			response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "autonomous start unavailable")
			return
		}
		outcome, replayed, err := starter.RequestAutonomousStart(r.Context(), tenantID, sessionID, actorID, input.Identity)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		response.JSON(w, r, http.StatusOK, map[string]any{"outcome": outcome, "replayed": replayed})
		return
	}
	if strings.TrimSpace(input.CommandID) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "command_id is required")
		return
	}
	if input.RequestedAt.IsZero() {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "requested_at is required")
		return
	}
	if strings.TrimSpace(input.ExpectedGeneration) == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "expected_generation is required")
		return
	}
	outcome, replayed, err := control.RequestExecutionCommand(r.Context(), tenantID, sessionID, actorID, input.CommandID, input.Command, input.RequestedAt, input.ExpectedGeneration)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, map[string]any{"outcome": outcome, "replayed": replayed})
}
